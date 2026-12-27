package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"github.com/kiongahq/platform/internal/runtimeconfig"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/storage"
)

func main() {
	if err := runtimeconfig.Load(); err != nil {
		log.Fatal(err)
	}
	config := storage.Config{Endpoint: os.Getenv("S3_ENDPOINT"), Region: env("S3_REGION", "us-east-1"), AccessKey: os.Getenv("S3_ACCESS_KEY"), SecretKey: os.Getenv("S3_SECRET_KEY")}
	server := &http.Server{Addr: ":" + env("PORT", "8084"), Handler: routes(config), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	log.Printf("storage proxy listening on %s", server.Addr)
	log.Fatal(server.ListenAndServe())
}

func routes(config storage.Config) http.Handler {
	browser := storage.NewBrowser(config)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /buckets", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		buckets, err := browser.ListBuckets()
		if err != nil {
			refuse(w, err)
			return
		}
		write(w, http.StatusOK, map[string]any{"buckets": buckets})
	})
	mux.HandleFunc("GET /objects", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		listing, err := browser.ListObjects(r.URL.Query().Get("bucket"), r.URL.Query().Get("prefix"))
		if err != nil {
			refuse(w, err)
			return
		}
		write(w, http.StatusOK, listing)
	})
	mux.HandleFunc("GET /object", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		preview, err := browser.PreviewObject(r.URL.Query().Get("bucket"), r.URL.Query().Get("key"))
		if err != nil {
			refuse(w, err)
			return
		}
		write(w, http.StatusOK, preview)
	})
	mux.HandleFunc("PUT /object", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		// Longer than the server's own limit, so a slow store still gets its
		// answer back to the gateway.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(45 * time.Second))
		content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, storage.MaxImport))
		if err != nil {
			write(w, http.StatusBadRequest, map[string]string{"error": "The file is too large or was not received in full.", "code": "not_received"})
			return
		}
		if err := browser.CreateObject(r.Context(), r.URL.Query().Get("bucket"), r.URL.Query().Get("key"), r.Header.Get("Content-Type"), content); err != nil {
			refuse(w, err)
			return
		}
		write(w, http.StatusCreated, map[string]int{"size": len(content)})
	})
	mux.HandleFunc("POST /presign", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var request storage.Request
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			write(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		signed, err := storage.Presign(config, request, time.Now())
		if err != nil {
			write(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		write(w, http.StatusOK, map[string]any{"url": signed, "expires_in": request.TTLSeconds})
	})
	return mux
}

// authorized fails closed: the proxy holds the object-store credentials, so
// without KIONGA_INTERNAL_TOKEN it refuses every call instead of serving all.
func authorized(r *http.Request) bool {
	token := os.Getenv("KIONGA_INTERNAL_TOKEN")
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token != "" && ok && subtle.ConstantTimeCompare([]byte(bearer), []byte(token)) == 1
}

// refuse answers a failed store request. The store's own text and the signed request URL
// can hold private details, so neither is sent or logged.
func refuse(w http.ResponseWriter, err error) {
	code := storage.Problem(err)
	var store *storage.StoreError
	if errors.As(err, &store) {
		log.Printf("object store request failed: %s, status %d, store code %s", code, store.Status, knownCode(store.Code))
	} else {
		log.Printf("object store request failed: %s", code)
	}
	write(w, http.StatusBadGateway, map[string]string{"error": "The object store request failed.", "code": code})
}

// knownCode keeps the store's code only if it is one of S3's own, because a
// store or a proxy in front of it can put any text there.
func knownCode(code string) string {
	switch code {
	case "AccessDenied", "BadDigest", "EntityTooLarge", "ExpiredToken", "InternalError", "InvalidAccessKeyId", "InvalidArgument",
		"InvalidBucketName", "InvalidDigest", "InvalidObjectName", "InvalidRequest", "InvalidToken", "KeyTooLongError", "MethodNotAllowed",
		"MissingContentLength", "NoSuchBucket", "NoSuchKey", "NotImplemented", "PermanentRedirect", "PreconditionFailed", "RequestTimeTooSkewed",
		"RequestTimeout", "ServiceUnavailable", "SignatureDoesNotMatch", "SlowDown", "TemporaryRedirect", "XAmzContentSHA256Mismatch":
		return code
	case "":
		return "none"
	}
	return "unrecognized"
}

func write(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
