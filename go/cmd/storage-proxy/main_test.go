package main

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/storage"
)

func TestAuthorizedFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		token, header string
		want          bool
	}{
		{"", "", false},
		{"", "Bearer ", false},
		{"secret-token", "", false},
		{"secret-token", "Bearer wrong", false},
		{"secret-token", "secret-token", false},
		{"secret-token", "Bearer secret-token", true},
	} {
		t.Setenv("KIONGA_INTERNAL_TOKEN", tc.token)
		r := httptest.NewRequest("GET", "/buckets", nil)
		if tc.header != "" {
			r.Header.Set("Authorization", tc.header)
		}
		if got := authorized(r); got != tc.want {
			t.Errorf("token %q header %q: authorized = %v, want %v", tc.token, tc.header, got, tc.want)
		}
	}
}

func TestRefuseKeepsStoreDetailsPrivate(t *testing.T) {
	t.Setenv("KIONGA_INTERNAL_TOKEN", "internal")
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>private-detail</Message></Error>`))
	}))
	defer server.Close()
	for endpoint, code := range map[string]string{server.URL: "access_denied", "http://127.0.0.1:1": "unreachable"} {
		handler := routes(storage.Config{Endpoint: endpoint, AccessKey: "key-id", SecretKey: "secret"})
		for _, path := range []string{"/buckets", "/objects?bucket=team-data", "/object?bucket=team-data&key=a.csv"} {
			request := httptest.NewRequest("GET", path, nil)
			request.Header.Set("Authorization", "Bearer internal")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusBadGateway || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
				t.Errorf("%s %s: %d %s", path, code, response.Code, response.Body)
			}
			for _, private := range []string{"private-detail", "X-Amz", "key-id", "127.0.0.1"} {
				if strings.Contains(response.Body.String()+logged.String(), private) {
					t.Errorf("%s %s: %q was sent or logged", path, code, private)
				}
			}
		}
	}
}

func TestUnknownStoreCodesAreNotLogged(t *testing.T) {
	for code, want := range map[string]string{"NoSuchBucket": "NoSuchBucket", "": "none", "customer 4411 was refused": "unrecognized"} {
		if got := knownCode(code); got != want {
			t.Errorf("%q became %q, want %q", code, got, want)
		}
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	refuse(httptest.NewRecorder(), &storage.StoreError{Status: 500, Code: "customer-4411"})
	if text := logged.String(); strings.Contains(text, "4411") || !strings.Contains(text, "unrecognized") {
		t.Errorf("logged %q", text)
	}
}

func TestPutObjectStoresOneWholeFile(t *testing.T) {
	t.Setenv("KIONGA_INTERNAL_TOKEN", "internal")
	stored := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		content, _ := io.ReadAll(r.Body)
		stored[r.Method+" "+r.URL.Path] = string(content)
	}))
	defer server.Close()
	handler := routes(storage.Config{Endpoint: server.URL, AccessKey: "key-id", SecretKey: "secret"})
	text := func(size int) string { return strings.Repeat("id,1\n", size/5+1)[:size] }
	put := func(token string, size int) *httptest.ResponseRecorder {
		request := httptest.NewRequest("PUT", "/object?bucket=team-data&key=a.csv", strings.NewReader(text(size)))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "text/csv")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if got := put("wrong", 5); got.Code != 401 || len(stored) != 0 {
		t.Fatalf("no token: %d, %v", got.Code, stored)
	}
	if got := put("internal", storage.MaxImport+1); got.Code != 400 || !strings.Contains(got.Body.String(), "not_received") || len(stored) != 0 {
		t.Fatalf("too large: %d %s, %v", got.Code, got.Body, stored)
	}
	if got := put("internal", storage.MaxImport); got.Code != 201 || stored["PUT /team-data/a.csv"] != text(storage.MaxImport) {
		t.Fatalf("whole file: %d %s, %d stored", got.Code, got.Body, len(stored))
	}
}
