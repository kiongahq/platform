package main

import (
	"bytes"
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
