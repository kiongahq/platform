package integrations

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestKafkaRecordAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		pass   bool
	}{
		{200, `{"offsets":[{"partition":0,"offset":0,"error_code":null,"error":null}]}`, true},
		{200, `{"offsets":[{"partition":0,"offset":1,"error_code":3}]}`, false},
		{200, `{"offsets":[{"partition":0,"offset":-1}]}`, false},
		{200, `{"offsets":[{}]}`, false}, {204, "", false}, {502, "upstream diagnostic", false}, {307, "", false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/topics/kionga.audit.operations" || r.Method != "POST" {
				t.Error("unexpected request")
			}
			var body struct {
				Records []struct {
					Value struct {
						ID string `json:"id"`
					} `json:"value"`
				} `json:"records"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Records) != 1 || body.Records[0].Value.ID != "sample" {
				t.Error("wrong envelope")
			}
			if tc.status == 307 {
				w.Header().Set("Location", "/other")
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		err := NewKafkaREST(server.URL, "").PublishConfirmed(context.Background(), "kionga.audit.operations", json.RawMessage(`{"id":"sample"}`))
		server.Close()
		if tc.status == 502 && err != relayError("http_502") {
			t.Fatal("unsafe HTTP error classification")
		}
		if (err == nil) != tc.pass {
			t.Fatal(tc, err)
		}
	}
}
