package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func hexString(value []byte) string { return hex.EncodeToString(value) }

// Browser reaches the S3-compatible object store: bucket listing, prefix
// listing, bounded object previews, and adding one new object. It signs every request itself (SigV4 query signing via
// Presign), so callers never see credentials.
type Browser struct {
	Config Config
	Client *http.Client
	// BucketInHost uses virtual-hosted S3 URLs for an external bucket.
	BucketInHost bool
	// PreviewLimit caps object preview bytes; defaults to 64 KiB.
	PreviewLimit int64
}

func NewBrowser(config Config) *Browser {
	return &Browser{Config: config, Client: &http.Client{Timeout: 15 * time.Second}, PreviewLimit: 64 << 10}
}

type Bucket struct {
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

type Object struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
}

type Listing struct {
	Bucket   string   `json:"bucket"`
	Prefix   string   `json:"prefix"`
	Objects  []Object `json:"objects"`
	Prefixes []string `json:"prefixes"`
}

type Preview struct {
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Truncated   bool   `json:"truncated"`
	Content     string `json:"content"`
}

// signedURL builds a presigned URL for an arbitrary path + query. Presign
// covers bucket/key operations; bucket-level listings sign the raw path here
// with the same key-derivation helpers.
func (b *Browser) signedURL(method, rawPath string, query url.Values, now time.Time) (string, error) {
	if b.Config.Endpoint == "" || b.Config.AccessKey == "" || b.Config.SecretKey == "" {
		return "", errNotConfigured
	}
	endpoint, err := url.Parse(b.Config.Endpoint)
	if err != nil {
		return "", err
	}
	region := b.Config.Region
	if region == "" {
		region = "us-east-1"
	}
	now = now.UTC()
	date, timestamp := now.Format("20060102"), now.Format("20060102T150405Z")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", date, region)
	endpoint.Path = rawPath
	signable := url.Values{}
	for name, values := range query {
		signable[name] = values
	}
	signable.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	signable.Set("X-Amz-Credential", b.Config.AccessKey+"/"+scope)
	signable.Set("X-Amz-Date", timestamp)
	signable.Set("X-Amz-Expires", "300")
	signable.Set("X-Amz-SignedHeaders", "host")
	canonical := strings.Join([]string{method, endpoint.EscapedPath(), encodeQuery(signable), "host:" + endpoint.Host + "\n", "host", "UNSIGNED-PAYLOAD"}, "\n")
	hash := sha256Hex(canonical)
	toSign := "AWS4-HMAC-SHA256\n" + timestamp + "\n" + scope + "\n" + hash
	key := hmacSHA([]byte("AWS4"+b.Config.SecretKey), date)
	key = hmacSHA(key, region)
	key = hmacSHA(key, "s3")
	key = hmacSHA(key, "aws4_request")
	signable.Set("X-Amz-Signature", hexString(hmacSHA(key, toSign)))
	endpoint.RawQuery = encodeQuery(signable)
	return endpoint.String(), nil
}

func (b *Browser) get(rawPath string, query url.Values) (*http.Response, error) {
	signed, err := b.signedURL(http.MethodGet, rawPath, query, time.Now())
	if err != nil {
		return nil, err
	}
	response, err := b.Client.Get(signed)
	if err != nil {
		return nil, fmt.Errorf("object store unreachable: %w", err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		defer func() { _ = response.Body.Close() }()
		return nil, storeError(response)
	}
	return response, nil
}

func storeError(response *http.Response) *StoreError {
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxStoreError+1))
	code := ""
	if err == nil && len(raw) <= maxStoreError {
		code = errorCode(raw)
	}
	return &StoreError{Status: response.StatusCode, Code: code, text: fmt.Sprintf("object store returned %s: %s", response.Status, strings.TrimSpace(string(raw)))}
}

// MaxImport is the largest file one import accepts, in bytes.
const MaxImport = 10 << 20

// ErrExists means the store already has an object with that key.
var ErrExists = errors.New("an object with this key already exists")

// ErrUnconfirmed means a write was sent and the store did not say whether it
// kept the object. After any other error, nothing was written.
var ErrUnconfirmed = errors.New("the object store did not confirm the write")

// CreateObject stores a new object and never replaces one. It looks for the key
// first, then asks the store to refuse if the key appeared meanwhile. A store
// that ignores If-None-Match leaves a short gap between the two.
func (b *Browser) CreateObject(ctx context.Context, bucket, key, contentType string, content []byte) error {
	if !ValidBucket(bucket) || key == "" || strings.Contains(key, "..") {
		return errors.New("valid bucket and key are required")
	}
	status, err := b.send(ctx, http.MethodHead, bucket, key, "", nil)
	if status == http.StatusOK {
		return ErrExists
	}
	// A HEAD answer has no body, so 404 may also be a missing bucket. The
	// write then says which.
	if status != http.StatusNotFound {
		return err
	}
	status, err = b.send(ctx, http.MethodPut, bucket, key, contentType, content)
	switch {
	case status == http.StatusPreconditionFailed:
		return ErrExists
	case err != nil && (status < 400 || status >= 500):
		return ErrUnconfirmed
	}
	return err
}

// send makes one signed request for an object. Any status but 200 is an error.
// It does not follow redirects: one could turn a write into a read that works.
func (b *Browser) send(ctx context.Context, method, bucket, key, contentType string, content []byte) (int, error) {
	path := "/" + bucket + "/" + key
	if b.BucketInHost {
		path = "/" + key
	}
	signed, err := b.signedURL(method, path, nil, time.Now())
	if err != nil {
		return 0, err
	}
	request, err := http.NewRequestWithContext(ctx, method, signed, bytes.NewReader(content))
	if err != nil {
		return 0, errors.New("the object store address is not valid")
	}
	if method == http.MethodPut {
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("If-None-Match", "*")
	}
	client := *b.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := client.Do(request)
	if err != nil {
		return 0, fmt.Errorf("object store unreachable: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return response.StatusCode, storeError(response)
	}
	return http.StatusOK, nil
}

const maxStoreError = 8 << 10

var xmlDeclaration = regexp.MustCompile(`^version=["']1\.[0-9]["'](\s+encoding=["'][A-Za-z0-9._-]+["'])?(\s+standalone=["'](yes|no)["'])?\s*$`)

// errorCode reads the code from a store's error document. Anything that is not
// one whole document proves nothing, so it gives no code.
func errorCode(raw []byte) string {
	code, found := "", false
	decoder := xml.NewDecoder(bytes.NewReader(raw))
	for first := true; ; first = false {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return code
		}
		if err != nil {
			return ""
		}
		switch item := token.(type) {
		case xml.StartElement:
			var body struct {
				XMLName xml.Name `xml:"Error"`
				Code    string   `xml:"Code"`
			}
			if found || decoder.DecodeElement(&body, &item) != nil {
				return ""
			}
			code, found = body.Code, true
		case xml.Directive:
			return ""
		case xml.ProcInst:
			// Only the XML declaration, and only at the start.
			if !first || item.Target != "xml" || !xmlDeclaration.Match(item.Inst) {
				return ""
			}
		case xml.CharData:
			if len(bytes.TrimSpace(item)) > 0 {
				return ""
			}
		}
	}
}

var errNotConfigured = errors.New("storage endpoint and credentials must be configured")

// StoreError is a refusal from the object store.
type StoreError struct {
	Status int
	Code   string // The store's own code, such as NoSuchBucket.
	text   string
}

func (e *StoreError) Error() string { return e.text }

// Problem names the cause of a failed read, for callers that must tell a wrong
// location from a store they could not ask.
func Problem(err error) string {
	var refused *StoreError
	switch {
	case errors.Is(err, ErrExists):
		return "exists"
	case errors.Is(err, ErrUnconfirmed):
		return "unconfirmed"
	case errors.Is(err, errNotConfigured):
		return "not_configured"
	case !errors.As(err, &refused):
		return "unreachable"
	case refused.Status == http.StatusNotFound && refused.Code == "NoSuchBucket":
		return "missing_bucket"
	case refused.Status == http.StatusNotFound:
		return "not_found"
	case refused.Status == http.StatusUnauthorized || refused.Status == http.StatusForbidden:
		return "access_denied"
	}
	return "unreachable"
}

type listBucketsXML struct {
	Buckets struct {
		Bucket []struct {
			Name         string `xml:"Name"`
			CreationDate string `xml:"CreationDate"`
		} `xml:"Bucket"`
	} `xml:"Buckets"`
}

func (b *Browser) ListBuckets() ([]Bucket, error) {
	response, err := b.get("/", nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	var decoded listBucketsXML
	if err := xml.NewDecoder(response.Body).Decode(&decoded); err != nil {
		return nil, fmt.Errorf("invalid bucket listing: %w", err)
	}
	buckets := make([]Bucket, 0, len(decoded.Buckets.Bucket))
	for _, bucket := range decoded.Buckets.Bucket {
		buckets = append(buckets, Bucket{Name: bucket.Name, CreatedAt: bucket.CreationDate})
	}
	return buckets, nil
}

type listObjectsXML struct {
	Contents []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
}

func (b *Browser) ListObjects(bucket, prefix string) (Listing, error) {
	if !ValidBucket(bucket) {
		return Listing{}, errors.New("valid bucket is required")
	}
	query := url.Values{}
	query.Set("list-type", "2")
	query.Set("delimiter", "/")
	query.Set("max-keys", "500")
	if prefix != "" {
		query.Set("prefix", prefix)
	}
	path := "/" + bucket
	if b.BucketInHost {
		path = "/"
	}
	response, err := b.get(path, query)
	if err != nil {
		return Listing{}, err
	}
	defer func() { _ = response.Body.Close() }()
	var decoded listObjectsXML
	if err := xml.NewDecoder(response.Body).Decode(&decoded); err != nil {
		return Listing{}, fmt.Errorf("invalid object listing: %w", err)
	}
	listing := Listing{Bucket: bucket, Prefix: prefix, Objects: []Object{}, Prefixes: []string{}}
	for _, object := range decoded.Contents {
		listing.Objects = append(listing.Objects, Object{Key: object.Key, Size: object.Size, LastModified: object.LastModified})
	}
	for _, common := range decoded.CommonPrefixes {
		listing.Prefixes = append(listing.Prefixes, common.Prefix)
	}
	return listing, nil
}

func (b *Browser) PreviewObject(bucket, key string) (Preview, error) {
	if !ValidBucket(bucket) || key == "" || strings.Contains(key, "..") {
		return Preview{}, errors.New("valid bucket and key are required")
	}
	limit := b.PreviewLimit
	if limit <= 0 {
		limit = 64 << 10
	}
	path := "/" + bucket + "/" + key
	if b.BucketInHost {
		path = "/" + key
	}
	response, err := b.get(path, nil)
	if err != nil {
		return Preview{}, err
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return Preview{}, err
	}
	preview := Preview{
		Bucket:      bucket,
		Key:         key,
		ContentType: response.Header.Get("Content-Type"),
		Size:        response.ContentLength,
	}
	if int64(len(content)) > limit {
		preview.Truncated = true
		content = content[:limit]
	}
	preview.Content = string(content)
	return preview, nil
}
