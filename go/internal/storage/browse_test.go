package storage

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fakeS3(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("X-Amz-Signature") == "" {
			t.Errorf("request %s not signed", r.URL.Path)
		}
		switch {
		case r.URL.Path == "/":
			_, _ = w.Write([]byte(`<?xml version="1.0"?><ListAllMyBucketsResult><Buckets>
				<Bucket><Name>kionga-models</Name><CreationDate>2026-01-01T00:00:00Z</CreationDate></Bucket>
				<Bucket><Name>kionga-artifacts</Name><CreationDate>2026-01-02T00:00:00Z</CreationDate></Bucket>
			</Buckets></ListAllMyBucketsResult>`))
		case r.URL.Path == "/kionga-models" && r.URL.Query().Get("list-type") == "2":
			if got := r.URL.Query().Get("prefix"); got != "churn/" {
				t.Errorf("prefix not forwarded, got %q", got)
			}
			_, _ = w.Write([]byte(`<?xml version="1.0"?><ListBucketResult>
				<Contents><Key>churn/model.pkl</Key><Size>1024</Size><LastModified>2026-06-01T10:00:00Z</LastModified></Contents>
				<CommonPrefixes><Prefix>churn/v2/</Prefix></CommonPrefixes>
			</ListBucketResult>`))
		case r.URL.Path == "/kionga-models/churn/metrics.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"auc": 0.94}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code></Error>`))
		}
	}))
}

func testBrowser(url string) *Browser {
	return NewBrowser(Config{Endpoint: url, AccessKey: "test", SecretKey: "secret"})
}

func TestListBuckets(t *testing.T) {
	server := fakeS3(t)
	defer server.Close()
	buckets, err := testBrowser(server.URL).ListBuckets()
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 2 || buckets[0].Name != "kionga-models" {
		t.Fatalf("unexpected buckets: %v", buckets)
	}
}

func TestListObjectsWithPrefixesAndDelimiter(t *testing.T) {
	server := fakeS3(t)
	defer server.Close()
	listing, err := testBrowser(server.URL).ListObjects("kionga-models", "churn/")
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.Objects) != 1 || listing.Objects[0].Key != "churn/model.pkl" || listing.Objects[0].Size != 1024 {
		t.Fatalf("unexpected objects: %v", listing.Objects)
	}
	if len(listing.Prefixes) != 1 || listing.Prefixes[0] != "churn/v2/" {
		t.Fatalf("unexpected prefixes: %v", listing.Prefixes)
	}
}

func TestVirtualHostedBrowserUsesBucketRoot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("X-Amz-Signature") == "" {
			t.Error("unsigned request")
		}
		switch r.URL.Path {
		case "/":
			_, _ = w.Write([]byte(`<ListBucketResult><Contents><Key>reports/a.txt</Key></Contents></ListBucketResult>`))
		case "/reports/a.txt":
			_, _ = w.Write([]byte("hello"))
		default:
			t.Errorf("unexpected bucket path: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	browser := testBrowser(server.URL)
	browser.BucketInHost = true
	listing, err := browser.ListObjects("data", "reports/")
	if err != nil || len(listing.Objects) != 1 {
		t.Fatalf("virtual-hosted browse: %+v %v", listing, err)
	}
	preview, err := browser.PreviewObject("data", "reports/a.txt")
	if err != nil || preview.Content != "hello" {
		t.Fatalf("virtual-hosted preview: %+v %v", preview, err)
	}
}

func TestPreviewObjectBounded(t *testing.T) {
	server := fakeS3(t)
	defer server.Close()
	browser := testBrowser(server.URL)
	browser.PreviewLimit = 5
	preview, err := browser.PreviewObject("kionga-models", "churn/metrics.json")
	if err != nil {
		t.Fatal(err)
	}
	if !preview.Truncated || preview.Content != `{"auc` {
		t.Fatalf("preview not bounded: %+v", preview)
	}
	if preview.ContentType != "application/json" {
		t.Fatalf("content type missing: %+v", preview)
	}
}

func TestBrowseFailsClosedOnUpstreamError(t *testing.T) {
	server := fakeS3(t)
	defer server.Close()
	_, err := testBrowser(server.URL).PreviewObject("kionga-models", "missing.txt")
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("expected upstream 404 error, got %v", err)
	}
}

func TestBrowseRequiresConfiguration(t *testing.T) {
	_, err := NewBrowser(Config{}).ListBuckets()
	if err == nil {
		t.Fatal("expected configuration error")
	}
}

func TestPreviewRejectsTraversal(t *testing.T) {
	server := fakeS3(t)
	defer server.Close()
	_, err := testBrowser(server.URL).PreviewObject("bucket", "../../etc/passwd")
	if err == nil {
		t.Fatal("expected traversal rejection")
	}
}

func TestProblemNamesTheCause(t *testing.T) {
	answer := func(status int, body string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()
		_, err := testBrowser(server.URL).ListObjects("team-data", "")
		return Problem(err)
	}
	for _, test := range []struct {
		status     int
		body, want string
	}{
		{404, `<?xml version="1.0"?><Error><Code>NoSuchBucket</Code><Message>gone</Message></Error>`, "missing_bucket"},
		{404, `<Error><Code>NoSuchKey</Code></Error>`, "not_found"},
		// A proxy or a wrong endpoint also answers 404. It is not proof.
		{404, `<html>Not found</html>`, "not_found"},
		{403, `<Error><Code>AccessDenied</Code></Error>`, "access_denied"},
		{503, `busy`, "unreachable"},
		{503, `<Error><Code>NoSuchBucket</Code></Error>`, "unreachable"},
		{404, `<Error><Code>NoSuchBucket</Code><Mess`, "not_found"},
		{404, `<Error><Code>NoSuchBucket</Code></Error><broken`, "not_found"},
		{404, `<Error><Code>NoSuchBucket</Code></Error><Error/>`, "not_found"},
		{404, "<?xml version=\"1.0\"?>\n<Error><Code>NoSuchBucket</Code></Error>\n", "missing_bucket"},
		{404, `<Error><Code>NoSuchBucket</Code>` + strings.Repeat(" ", 9000) + `</Error>`, "not_found"},
		{404, `<html><Code>NoSuchBucket</Code></html>`, "not_found"},
		{404, `junk<Error><Code>NoSuchBucket</Code></Error>`, "not_found"},
		{404, `<Error><Code>NoSuchBucket</Code></Error>junk`, "not_found"},
		{404, `<Error><Code>NoSuchBucket</Code></Error><!DOCTYPE Error>`, "not_found"},
		{404, `<!DOCTYPE Error><Error><Code>NoSuchBucket</Code></Error>`, "not_found"},
		{404, `<Error><Code>NoSuchBucket</Code></Error><?xml version="1.0"?>`, "not_found"},
		{404, `<?xml garbage?><Error><Code>NoSuchBucket</Code></Error>`, "not_found"},
		{404, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchBucket</Code></Error>`, "missing_bucket"},
		{404, `<?other?><Error><Code>NoSuchBucket</Code></Error>`, "not_found"},
	} {
		if got := answer(test.status, test.body); got != test.want {
			t.Errorf("%d %s: %s, want %s", test.status, test.body, got, test.want)
		}
	}
	if _, err := NewBrowser(Config{}).ListObjects("team-data", ""); Problem(err) != "not_configured" {
		t.Error("missing configuration:", err)
	}
	if _, err := testBrowser("http://127.0.0.1:1").ListObjects("team-data", ""); Problem(err) != "unreachable" {
		t.Error("refused connection:", err)
	}
}

func TestCreateObjectNeverReplacesAndSaysWhatIsCertain(t *testing.T) {
	for name, test := range map[string]struct {
		head, put int
		body      string
		want      string
		puts      int
	}{
		"new":                    {404, 200, "", "", 1},
		"already there":          {200, 200, "", "exists", 0},
		"appeared meanwhile":     {404, 412, "", "exists", 1},
		"cannot look":            {403, 200, "", "access_denied", 0},
		"look fails":             {500, 200, "", "unreachable", 0},
		"no bucket":              {404, 404, "<Error><Code>NoSuchBucket</Code></Error>", "missing_bucket", 1},
		"write refused":          {404, 403, "", "access_denied", 1},
		"write fails":            {404, 500, "", "unconfirmed", 1},
		"redirect is no success": {404, 303, "", "unconfirmed", 1},
	} {
		t.Run(name, func(t *testing.T) {
			puts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodHead:
					w.WriteHeader(test.head)
				case http.MethodPut:
					puts++
					content, _ := io.ReadAll(r.Body)
					if string(content) != "id\n1\n" || r.URL.Path != "/team-data/orders/Jan sales.csv" || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "text/csv" || r.URL.Query().Get("X-Amz-Signature") == "" {
						t.Errorf("%s %v %q", r.URL, r.Header, content)
					}
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(test.put)
					_, _ = w.Write([]byte(test.body))
				}
			}))
			defer server.Close()
			err := testBrowser(server.URL).CreateObject(t.Context(), "team-data", "orders/Jan sales.csv", "text/csv", []byte("id\n1\n"))
			if got := ""; err != nil {
				got = Problem(err)
				if got != test.want {
					t.Errorf("%s: %v, want %q", got, err, test.want)
				}
			} else if test.want != "" {
				t.Errorf("succeeded, want %q", test.want)
			}
			if puts != test.puts {
				t.Errorf("%d writes, want %d", puts, test.puts)
			}
		})
	}
	asked := false
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer server.Close()
	if err := testBrowser(server.URL).CreateObject(t.Context(), "team-data", "../a.csv", "text/csv", nil); err == nil || asked {
		t.Errorf("a key outside the bucket: %v, store asked: %v", err, asked)
	}
}
