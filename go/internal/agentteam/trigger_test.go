package agentteam

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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
	for _, mode := range []string{"valid", "edge", "stale", "future", "unsigned", "changed", "repeated", "empty", "encoded", "large", "mixed", "tenant", "project", "deployment", "revoked", "secret", "zero", "newline", "prefix", "boundary", "blank", "badref", "nil", "epoch", "different", "shifted"} {
		t.Run(mode, func(t *testing.T) {
			scope, h, now := triggerFixture()
			expected := scope
			body := []byte("{}")
			calls := 0
			resolve := func(s TriggerScope) ([]byte, bool) {
				calls++
				if s != expected || mode == "revoked" {
					return nil, false
				}
				if mode == "empty" {
					return nil, true
				}
				return []byte("public-example"), true
			}
			switch mode {
			case "boundary":
				body = make([]byte, 65536)
			case "blank":
				scope.Project = ""
			case "badref":
				scope.SecretRef = "invalid"
			case "nil":
				resolve = nil
			case "epoch":
				now = time.Time{}
			case "different":
				h.Set("X-Kionga-Delivery", "example-43")
			case "shifted":
				h.Set("X-Kionga-Timestamp", "1700000001")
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
			switch mode {
			case "empty", "large", "boundary", "zero", "newline":
				key := []byte("public-example")
				if mode == "empty" {
					key = nil
				}
				mac := hmac.New(sha256.New, key)
				mac.Write([]byte("v1\n" + scope.Deployment + "\n" + h.Get("X-Kionga-Timestamp") + "\n" + h.Get("X-Kionga-Delivery") + "\n"))
				mac.Write(body)
				h.Set("X-Kionga-Signature", "v1="+hex.EncodeToString(mac.Sum(nil)))
			}
			key, err := VerifyDelivery(scope, h, body, now, resolve)
			switch mode {
			case "blank", "badref", "epoch", "stale", "future", "unsigned", "repeated", "encoded", "large", "mixed", "zero", "newline", "prefix":
				if calls != 0 {
					t.Fatal("premature secret lookup")
				}
			}
			if mode == "boundary" || mode == "valid" || mode == "edge" {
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
	if CheckInvocation(s, " ", "req-1", func(TriggerScope, string) bool { return true }) == nil {
		t.Fatal("blank caller")
	}
	if CheckInvocation(s, "invoker", "req-1", allow) != nil || CheckInvocation(s, "owner", "req-1", allow) == nil || CheckInvocation(s, "invoker", "req-1", nil) == nil {
		t.Fatal("invocation authority")
	}
}

func TestTriggerLiveDenial(t *testing.T) {
	s, h, now := triggerFixture()
	resolve := func(TriggerScope) ([]byte, bool) { return []byte("public-example"), false }
	if _, err := VerifyDelivery(s, h, []byte("{}"), now, resolve); err == nil {
		t.Fatal("revoked key")
	}
	if _, err := VerifyDelivery(s, h, []byte("{}"), now.Add(-300*time.Second), func(TriggerScope) ([]byte, bool) { return []byte("public-example"), true }); err != nil {
		t.Fatal(err)
	}
	s.Project = ""
	if CheckInvocation(s, "invoker", "req", func(TriggerScope, string) bool { return true }) == nil {
		t.Fatal("empty project")
	}
}
