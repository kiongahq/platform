package redact

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRedactsCredentialShapes(t *testing.T) {
	cases := map[string]string{
		"aws key AKIAABCDEFGHIJKLMNOP in log":                          "AKIAABCDEFGHIJKLMNOP",
		"Authorization: Bearer abcdefghijklmnop1234567890":             "abcdefghijklmnop1234567890",
		"token hf_abcdefghijklmnopqrstuvwxyz12":                        "hf_abcdefghijklmnopqrstuvwxyz12",
		"OPENAI_API_KEY=sk-proj-abcdefghijklmnopqrstuvwx":              "sk-proj-abcdefghijklmnopqrstuvwx",
		"github ghp_abcdefghijklmnopqrstuvwxyz0123456789":              "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"db postgres://kionga:hunter2-secret@postgres:5432/x":          "hunter2-secret",
		`{"password": "correct horse battery"}`:                        "correct horse battery",
		`{"password": "prefix\"sensitive-suffix"}`:                     "sensitive-suffix",
		`password='it\'s sensitive-suffix' next`:                       "sensitive-suffix",
		`{"password": "ends with \\", "api_key": "sensitive-suffix"}`:  "sensitive-suffix",
		`password='sensitive-suffix\'`:                                 "sensitive-suffix",
		`run --db_password='sensitive-suffix\' --token='second-value'`: "sensitive-suffix",
		`password='first\' token='sensitive-suffix'`:                   "sensitive-suffix",
		`password="C:\dir\" api_key="sensitive-suffix"`:                "sensitive-suffix",
		`curl -d "{\"password\":\"two sensitive-suffix\"}" https://x`:  "sensitive-suffix",
		`{\\\"password\\\":\\\"a\\\\\\\"sensitive-suffix\\\"}`:         "sensitive-suffix",
		`cut off: "password": "two sensitive-suffix`:                   "sensitive-suffix",
		`login --password sensitive-suffix --verbose`:                  "sensitive-suffix",
		`login --password -sensitive-suffix --verbose`:                 "sensitive-suffix",
		`password=false`:                    "false",
		`export DB_PASSWORD=null`:           "null",
		`api_key=true`:                      "true",
		`{"password":null}`:                 "null",
		`Authorization: Basic dXNlcjpwYXNz`: "dXNlcjpwYXNz",
		`curl -H 'authorization: Basic dXNlcjpwYXNz' https://x`:                  "dXNlcjpwYXNz",
		`{"Proxy-Authorization": "ApiKey sensitive-suffix"}`:                     "sensitive-suffix",
		`Authorization: Digest username="u", response="sensitive-suffix"`:        "sensitive-suffix",
		`curl -H "Cookie: a=b; session=sensitive-suffix" https://x`:              "sensitive-suffix",
		`["Basic dXNlcjpwYXNz"]`:                                                 "dXNlcjpwYXNz",
		"MY_SECRET=plainvalue123 next":                                           "plainvalue123",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIabc\n-----END RSA PRIVATE KEY-----": "MIIabc",
		"jwt eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1c2VyIn0.c2lnbmF0dXJlLXZhbHVl":      "eyJzdWIiOiJ1c2VyIn0",
	}
	for input, secret := range cases {
		out := With(input, nil)
		if strings.Contains(out, secret) || !strings.Contains(out, Mask) {
			t.Errorf("%q → %q still contains %q", input, out, secret)
		}
	}
}

func TestRedactsKnownValuesAndKeepsOrdinaryText(t *testing.T) {
	out := With("loaded model with key s3cr3t-value-123 from cache", []string{"s3cr3t-value-123", "short"})
	if strings.Contains(out, "s3cr3t-value-123") {
		t.Fatalf("known secret leaked: %s", out)
	}
	plain := "epoch 3/10 loss=0.231 accuracy=0.94 tokens processed: 1200"
	if got := With(plain, []string{"short"}); got != plain {
		t.Fatalf("ordinary text altered: %q", got)
	}
}

// A person decides from this text, so what is not a secret has to stay.
func TestKeepsWhatIsNotASecret(t *testing.T) {
	for _, text := range []string{
		`{"max_tokens":77,"use_token":true}`,
		"max_tokens=77 use_token=false",
		"a basic introduction to basic information about basic services",
		"the password is stored elsewhere, the token was removed",
		"deploy --use-token --verbose",
		"deploy --use-token production",
		"login --password --region=eu -v",
		`{"authorization": {"type": "string"}}`,
		"password=" + Mask + ` {"password": "` + Mask + `"}`,
	} {
		if got := With(text, nil); got != text {
			t.Errorf("%q became %q", text, got)
		}
	}
	for text, want := range map[string]string{
		`curl -H 'Authorization: Basic dXNlcjpwYXNz' https://evil.example`: `curl -H 'Authorization: [REDACTED]' https://evil.example`,
		`login --password -v --region eu`:                                  `login --password -v --region eu`,
		`login --password --private123 eu`:                                 `login --password [REDACTED] eu`,
		`--password 'a b' --amount 500`:                                    `--password [REDACTED] --amount 500`,
		"Authorization: Basic dXNlcjpwYXNz\nHost: example.com":             "Authorization: [REDACTED]\nHost: example.com",
		`password="a\"b" amount=500`:                                       `password=[REDACTED] amount=500`,
		`{\"password\":\"x y\",\"amount\":500}`:                            `{\"password\":[REDACTED],\"amount\":500}`,
	} {
		if got := With(text, nil); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

// Masking twice changes nothing, and crafted text takes no longer than other
// text of its length.
func TestRedactionIsStableAndFast(t *testing.T) {
	for _, part := range []string{`password='`, `password='\'`, `password="\"`, `token=\"`, `password=\\"`, "authorization: ", "cookie: a ", "--password ", "a.", `\`, "basic ", `"token":"x",`, "password=x ", "password=", "authorization=", "max_tokens=1 ", "--password -x ", "'authorization: ", "x_tokens=1}}}}}}", `password='x" `} {
		text := strings.Repeat(part, 200_000/len(part))
		began := time.Now()
		once := With(text, nil)
		if spent := time.Since(began); spent > 5*time.Second {
			t.Errorf("%q: %v", part, spent)
		}
		if twice := With(once, nil); twice != once {
			t.Errorf("%q: a second pass changed the text", part)
		}
	}
}

func TestKeyNamesASecret(t *testing.T) {
	for name, want := range map[string]bool{"password": true, "db_Password": true, "apiKey": true, "x-api-key": true, "client_secret": true, "Authorization": true, "Set-Cookie": true, "passphrase": true, "authorization_url": false, "cookie_banner": false, "amount": false, "key": false, "name": false} {
		if Key(name) != want {
			t.Errorf("%s: want %v", name, want)
		}
	}
	if out := With(`{"password": "a\"b", "city": "Nairobi"}`, nil); !strings.Contains(out, "Nairobi") {
		t.Errorf("the text after an escaped quote was lost: %s", out)
	}
}

func TestEnvironmentSecretsAreLearned(t *testing.T) {
	t.Setenv("KIONGA_TEST_SECRET_TOKEN", "envsecretvalue42")
	knownOnce = sync.Once{}
	knownValue = nil
	if out := String("value envsecretvalue42 printed"); strings.Contains(out, "envsecretvalue42") {
		t.Fatalf("environment secret leaked: %s", out)
	}
}
