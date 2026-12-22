package agentteam

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func triggerFixture() (TriggerScope, http.Header, time.Time) {
	return TriggerScope{Tenant: "tenant", Project: "project", Deployment: "atd-aaaaaaaaaaaaaaaaaaaaaaaa", Activator: "owner", SecretRef: "sec-example"}, http.Header{
		"X-Kionga-Timestamp": {"1700000000"},
		"X-Kionga-Delivery":  {"example-42"},
		"X-Kionga-Signature": {"v1=5126bd472d8df4aa40607a654d77a1745e9314e6a6a5c4a587bb496eb1901953"},
	}, time.Unix(1700000000, 0)
}

func TestTriggerAuthentication(t *testing.T) {
	for _, mode := range []string{"valid", "edge", "stale", "future", "unsigned", "changed", "repeated", "empty", "encoded", "large", "mixed", "tenant", "project", "deployment", "revoked", "secret", "zero", "newline", "prefix"} {
		t.Run(mode, func(t *testing.T) {
			scope, h, now := triggerFixture()
			expected := scope
			body := []byte("{}")
			resolve := func(s TriggerScope) ([]byte, bool) {
				if s != expected || mode == "revoked" {
					return nil, false
				}
				if mode == "empty" {
					return nil, true
				}
				return []byte("public-example"), true
			}
			switch mode {
			case "edge":
				now = now.Add(300 * time.Second)
			case "stale":
				now = now.Add(301 * time.Second)
			case "future":
				now = now.Add(-301 * time.Second)
			case "unsigned":
				h.Del("X-Kionga-Signature")
			case "changed":
				body = []byte("{ }")
			case "repeated":
				h.Add("X-Kionga-Delivery", "example-42")
			case "encoded":
				h.Set("Content-Encoding", "gzip")
			case "large":
				body = make([]byte, 65537)
			case "mixed":
				h["x-kionga-timestamp"] = []string{"1700000000"}
			case "tenant":
				scope.Tenant = "other"
			case "project":
				scope.Project = "other"
			case "deployment":
				scope.Deployment = "atd-" + strings.Repeat("b", 24)
				expected = scope
			case "secret":
				scope.SecretRef = "sec-other"
			case "zero":
				h.Set("X-Kionga-Timestamp", "01700000000")
			case "newline":
				h.Set("X-Kionga-Delivery", "example-42\n")
			case "prefix":
				h.Set("X-Kionga-Signature", "v2="+h.Get("X-Kionga-Signature")[3:])
			}
			key, err := VerifyDelivery(scope, h, body, now, resolve)
			if mode == "valid" || mode == "edge" {
				if err != nil || key != "example-42" {
					t.Fatal(err)
				}
			} else if err == nil || key != "" {
				t.Fatal("admitted invalid delivery")
			}
		})
	}
}

func TestTriggerAPI(t *testing.T) {
	s, _, _ := triggerFixture()
	allow := func(scope TriggerScope, caller string) bool { return scope == s && caller == "invoker" }
	for _, key := range []string{"", strings.Repeat("a", 129), "two words", "x\n", "a/b"} {
		if CheckInvocation(s, "invoker", key, allow) == nil {
			t.Fatal("bad key")
		}
	}
	if CheckInvocation(s, "invoker", "req-1", allow) != nil || CheckInvocation(s, "owner", "req-1", allow) == nil || CheckInvocation(s, "invoker", "req-1", nil) == nil {
		t.Fatal("invocation authority")
	}
}
