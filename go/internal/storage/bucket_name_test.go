package storage

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBrowserRefusesBucketsThatAddressAnotherBucket(t *testing.T) {
	requested := 0
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requested++
		_, _ = w.Write([]byte("hello"))
	}))
	defer s3.Close()
	b := NewBrowser(Config{Endpoint: s3.URL, AccessKey: "a", SecretKey: "b"})
	for _, bucket := range []string{"restricted/reports", "/restricted", "restricted/", "Restricted", "re..stricted", "ab", ""} {
		if ValidBucket(bucket) {
			t.Errorf("ValidBucket(%q) = true", bucket)
		}
		if _, err := b.PreviewObject(bucket, "q1.csv"); err == nil {
			t.Errorf("PreviewObject accepted bucket %q", bucket)
		}
		if _, err := b.ListObjects(bucket, ""); err == nil {
			t.Errorf("ListObjects accepted bucket %q", bucket)
		}
	}
	if requested != 0 {
		t.Fatalf("sent %d object-store requests for invalid buckets", requested)
	}
	for _, bucket := range []string{"kionga-models", "a.b-c", "abc"} {
		if !ValidBucket(bucket) {
			t.Errorf("ValidBucket(%q) = false", bucket)
		}
	}
}
