package redact

import (
	"math/rand/v2"
	"regexp"
	"slices"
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
		`password=false`:                                                         "false",
		`export DB_PASSWORD=null`:                                                "null",
		`api_key=true`:                                                           "true",
		"use_token=true]":                                                        "true",
		"recovery_tokens=123456":                                                 "123456",
		"new_tokens=123456":                                                      "123456",
		`{"backup_tokens": 123456}`:                                              "123456",
		"password=first,private,more next":                                       "private",
		"password=,private":                                                      "private",
		`x "--api-key" private-1 deploy`:                                         "private-1",
		`x '--password' 'private 1' deploy`:                                      "private 1",
		`x \"--api-key\" \"private-1\"`:                                          "private-1",
		`x $'--api-key' private-1 deploy`:                                        "private-1",
		`x --api-key "--region private-1"`:                                       "private-1",
		`x --api-key --region" private-1"`:                                       "private-1",
		`x "--api-key" ,private-1`:                                               "private-1",
		"max_tokens=123)":                                                        "123",
		"max_tokens=123}]":                                                       "123",
		`{"password":null}`:                                                      "null",
		`Authorization: Basic dXNlcjpwYXNz`:                                      "dXNlcjpwYXNz",
		`curl -H 'authorization: Basic ` + `dXNlcjpwYXNz' https://x`:             "dXNlcjpwYXNz",
		`{"Proxy-Authorization": "ApiKey sensitive-suffix"}`:                     "sensitive-suffix",
		`Authorization: Digest username="u", response="sensitive-suffix"`:        "sensitive-suffix",
		`curl -H "Cookie: a=b; session=sensitive-suffix" https://x`:              "sensitive-suffix",
		`echo "it's"; TOKEN=abc' sensitive-suffix' deploy`:                       "sensitive-suffix",
		`cookie=[session=sensitive-suffix; other=b`:                              "sensitive-suffix",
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
		"max_tokens=77 use_token=false usage.cached_tokens=5",
		"llm.max_output_tokens: 512, maxTokens=77 max_new_tokens=5 --total-tokens 900",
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
		// Known: this looks like "token <credential>".
		"deploy --use-token production-europe":                 "deploy --use-token [REDACTED]",
		"password=abc,user=bob, city=Nairobi":                  "password=[REDACTED],user=bob, city=Nairobi",
		"x ${TOKEN-private} next":                              "x ${TOKEN-[REDACTED]} next",
		"x ${TOKEN[0]:=a${X}b} next":                           "x ${TOKEN[0]:=[REDACTED]} next",
		"x ${TOKEN} ${#TOKEN} ${TOKEN%%.*} ${TOKENS[@]} next":  "x ${TOKEN} ${#TOKEN} ${TOKEN%%.*} ${TOKENS[@]} next",
		"x ${TOKEN:0:4} ${#TOKEN} y":                           "x ${TOKEN:0:4} ${#TOKEN} y",
		"COOKIE[0]+=abc deploy production --force":             "COOKIE[0]+=[REDACTED] deploy production --force",
		"COOKIE=abc deploy production --force":                 "COOKIE=[REDACTED] deploy production --force",
		"cookie=a=b; session=private; deploy":                  "cookie=[REDACTED]; deploy",
		"curl -b 'cookie=a=b; session=private' https://x":      "curl -b 'cookie=[REDACTED]' https://x",
		"Cookie: a=b; session=private\nHost: example.com":      "Cookie: [REDACTED]\nHost: example.com",
		`login --password -v --region eu`:                      `login --password -v --region eu`,
		`login --password --private123 eu`:                     `login --password [REDACTED] eu`,
		`--password 'a b' --amount 500`:                        `--password [REDACTED] --amount 500`,
		`x "--api-key" private-1 deploy`:                       `x "--api-key" [REDACTED] deploy`,
		`x "--password" --region eu`:                           `x "--password" --region eu`,
		`x "--password" "--region" eu`:                         `x "--password" "--region" eu`,
		`x --password =a deploy`:                               `x --password [REDACTED] deploy`,
		`password =a deploy`:                                   `password =[REDACTED] deploy`,
		`x --password :a deploy`:                               `x --password [REDACTED] deploy`,
		`x "--password" ,a deploy`:                             `x "--password" [REDACTED] deploy`,
		"Authorization: Basic dXNlcjpwYXNz\nHost: example.com": "Authorization: [REDACTED]\nHost: example.com",
		`password="a\"b" amount=500`:                           `password=[REDACTED] amount=500`,
		`TOKEN+=private`:                                       `TOKEN+=[REDACTED]`,
		`TOKEN[api_key, 0]=private deploy`:                     `TOKEN[api_key, 0]=[REDACTED] deploy`,
		`TOKEN[a[0]+1]=private deploy`:                         `TOKEN[a[0]+1]=[REDACTED] deploy`,
		`TOKEN[$((i+1))]=private deploy`:                       `TOKEN[$((i+1))]=[REDACTED] deploy`,
		`TOKEN[$(x --api-key private)]=1`:                      `TOKEN[$(x --api-key [REDACTED]`,
		`TOKEN[a, password=private]=1`:                         `TOKEN[a, password=[REDACTED]`,
		`TOKEN[0]=private deploy`:                              `TOKEN[0]=[REDACTED] deploy`,
		`token += "a b"`:                                       `token += [REDACTED]`,
		`os.environ["API_KEY"] = "a b"`:                        `os.environ["API_KEY"] = [REDACTED]`,
		`gh auth login --with-token --git-protocol=https`:      `gh auth login --with-token --git-protocol=https`,
		"token\tabcdefghijklmnopq":                             "token\t[REDACTED]",
		`{\"password\":\"x y\",\"amount\":500}`:                `{\"password\":[REDACTED],\"amount\":500}`,
	} {
		if got := With(text, nil); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

// Only a shell variable has a part that is read: ${TOKEN:12}.
func TestANumberBehindANameIsHidden(t *testing.T) {
	for _, text := range []string{"x {token:1234} y", "token:1234}"} {
		if log, shown := With(text, nil), Shown(text); strings.Contains(log+shown, "1234") {
			t.Errorf("%q became %q and %q", text, log, shown)
		}
	}
}

// The pattern finds the same names in the part of a text that it reads.
func TestNamesEndHidesNoName(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	parts := []string{"token", "API_KEY", "api", "key", "Cookie", "x-authorization", "passwd", "to\u212aen", "pa\u017fsword", "\u023a", "--", "-", "_", ".", "a", `\`, `"`, "'", " ", "\t", "\r\n", "=", ":", ",", ";", "+=", "[", "]", "[0]", "]="}
	for range 200_000 {
		var made strings.Builder
		for range 1 + random.IntN(9) {
			made.WriteString(parts[random.IntN(len(parts))])
		}
		text := made.String()
		whole, part := assignment.FindAllStringSubmatchIndex(text, -1), assignment.FindAllStringSubmatchIndex(text[:namesEnd(text)], -1)
		if !slices.EqualFunc(whole, part, slices.Equal) {
			t.Fatalf("%q: %v, want %v", text, part, whole)
		}
	}
	if end := namesEnd("token=" + strings.Repeat("x", 1000)); end != len("token=") {
		t.Errorf("the pattern reads up to %d", end)
	}
}

// Masking twice changes nothing, and crafted text takes no longer than other
// text of its length.
func TestRedactionIsStableAndFast(t *testing.T) {
	// Every quote is escaped more often than the ones after it.
	var depths strings.Builder
	for i := 2000; i > 0; i-- {
		depths.WriteString("password=" + strings.Repeat(`\`, i) + `"`)
	}
	spaces := strings.Repeat(" ", 100_000)
	for _, text := range []string{strings.Repeat("authorization=", 10_000) + "x" + spaces + "end", strings.Repeat("password=", 10_000) + spaces, "authorization=x" + strings.Repeat(spaces+"authorization", 2), depths.String() + strings.Repeat("x", 2_000_000), "password=" + strings.Repeat("x,", 200_000)} {
		// Other text of this length sets the measure, so a busy machine does too.
		began := time.Now()
		With(strings.Repeat("word ", len(text)/5), nil)
		usual := time.Since(began)
		began = time.Now()
		With(text, nil)
		if spent := time.Since(began); spent > 10*usual+100*time.Millisecond {
			t.Errorf("%.20q and more: %v, other text %v", text, spent, usual)
		}
	}
	for _, part := range []string{`password='`, `password='\'`, `password="\"`, `token=\"`, `password=\\"`, "authorization: ", "cookie: a ", "cookie=a;", "cookie=a ", "--password ", "a.", `\`, "basic ", `"token":"x",`, "password=x ", "password=", "authorization=", "max_tokens=1 ", "--password -x ", "'authorization: ", "x_tokens=1}}}}}}", `password='x" `, `password='x'`, `password="x"`, `token=x'y'`, `token=x\ `, `token=x\`, `token='x'"y"`, `cookie=a;b+c=d`, `token="x"}`, `token=\'`, `token="\`, `'token=x'y`, `${TOKEN-`, `${TOKEN-a}`, `${TOKEN[0]`, `${TOKEN/`} {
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

// arguments masks a list of strings.
func arguments(list ...string) []string {
	items := make([]any, len(list))
	for i, text := range list {
		items[i] = text
	}
	Arguments(items, func(any) any { panic("not a string") })
	for i, item := range items {
		list[i] = item.(string)
	}
	return list
}

func TestArguments(t *testing.T) {
	// The last argument, after the one before it.
	for _, tc := range [][3]string{
		{"", "--password=first,private", "--password=[REDACTED]"},
		{"", "--password=,private", "--password=[REDACTED]"},
		{"env", "DB_PASSWORD=a b;c", "DB_PASSWORD=" + hiddenRest},
		{"--password", "first,private", Mask},
		{"--password", "-private", Mask},
		{"--password", "first private", hiddenRest},
		{"--password", "--region", "--region"},
		{"-H", "X-Api-Key: a,private", "X-Api-Key: [REDACTED]"},
		{"--proxy-header", "X-Api-Key: a,private", "X-Api-Key: [REDACTED]"},
		{"curl", "--header=X-Api-Key: first,private", "--header=X-Api-Key: [REDACTED]"},
		{"curl", "--proxy-header=X-Api-Key: first,private", "--proxy-header=X-Api-Key: [REDACTED]"},
		{"curl", "-HX-Api-Key: first,private", "-HX-Api-Key: [REDACTED]"},
		{"curl", "--header=Accept: text/html,text/plain", "--header=Accept: text/html,text/plain"},
		{"curl", "-H", "-H"},
		{"docker", "--env=DB_PASSWORD=first,private x", "--env=DB_PASSWORD=" + hiddenRest},
		{"docker", "-eDB_PASSWORD=first,private x", "-eDB_PASSWORD=" + hiddenRest},
		{"-c", "db.password=first,private second", "db.password=" + hiddenRest},
		{"", "--recovery-tokens=123456", "--recovery-tokens=[REDACTED]"},
		{"", "--password-reset-cached-tokens=123456", "--password-reset-cached-tokens=[REDACTED]"},
		{"docker", "--build-arg=ENV=TOKEN=a b", "--build-arg=ENV=TOKEN=" + hiddenRest},
		{"--header", "Accept: text/html,text/plain", "Accept: text/html,text/plain"},
		{"", "--max-tokens=77", "--max-tokens=77"},
		{"", "--use-token=true", "--use-token=true"},
		{"--use-token", "production", "production"},
		{"", "--region=eu,us", "--region=eu,us"},
		{"", "--url=https://x?token=private&page=2", "--url=https://x?token=" + hiddenMore},
		{"", "token: see the guide, page 2", "token: " + hiddenMore},
		{"", "--password=", "--password="},
	} {
		if got := arguments(tc[0], tc[1])[1]; got != tc[2] {
			t.Errorf("%q after %q became %q, want %q", tc[1], tc[0], got, tc[2])
		}
	}
	// The command of a shell is not one value: what it runs has to stay readable.
	// Anywhere else a secret can go on after a space, and the mask says that more
	// is hidden. Neither is ever silent.
	const script, masked, hidden = "DB_PASSWORD=a,b deploy production --force", "DB_PASSWORD=[REDACTED] deploy production --force", "DB_PASSWORD=" + hiddenRest
	for _, tc := range []struct {
		before string
		want   string
	}{
		{"sh -c", masked}, {"bash -ce", masked}, {"/bin/bash -lc", masked}, {"zsh -xec", masked},
		{"bash -o pipefail -c", hidden}, {"docker exec web sh -c", hidden}, {"python3.11 -c", hidden}, {"node -r dotenv/config -e", hidden},
		{"git -C /tmp/bash -c", hidden}, {"bash", hidden}, {"bash -x", hidden}, {"sh -c true -c", hidden}, {"notbash -c", hidden}, {"-c", hidden},
	} {
		list := append(strings.Fields(tc.before), script)
		got := arguments(list...)
		if got[len(got)-1] != tc.want {
			t.Errorf("after %s: %q, want %q", tc.before, got[len(got)-1], tc.want)
		}
		if again := arguments(slices.Clone(got)...); !slices.Equal(again, got) {
			t.Errorf("after %s: a second pass made %q of %q", tc.before, again, got)
		}
	}
	// Something else between two strings separates them.
	list := []any{"--password", 5, "production"}
	if Arguments(list, func(any) any { return "other" }); list[1] != "other" || list[2] != "production" {
		t.Errorf("a mixed list became %v", list)
	}
}

// A secret that the process knows can contain what separates a name from its
// value, so it is looked for in the whole argument.
func TestArgumentsMaskKnownSecretsInWhole(t *testing.T) {
	known()
	before := knownValue
	defer func() { knownValue = before }()
	knownValue = []string{"abcdefgh==", "a=b:c=defgh"}
	for text, want := range map[string]string{
		"--data=abcdefgh==":             "--data=[REDACTED]",
		"--data=x=abcdefgh==&page=2":    "--data=x=[REDACTED]&page=2",
		"--header=X-Trace: a=b:c=defgh": "--header=X-Trace: [REDACTED]",
		"a=b:c=defgh":                   "[REDACTED]",
	} {
		if got := arguments("curl", text)[1]; got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

// Crafted text of a megabyte must not keep the gateway busy.
func TestArgumentsAreFast(t *testing.T) {
	for _, part := range []string{"a=", "a:", "--a=", "--header=", "-H", "token:", "password", "x"} {
		began := time.Now()
		arguments("curl", strings.Repeat(part, 1_000_000/len(part))+"x")
		spent := time.Since(began)
		if t.Logf("%q: %v", part, spent); spent > 5*time.Second {
			t.Errorf("%q took too long", part)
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

// The shortcuts skip a pattern only where it cannot match.
func TestShortcutsMissNoSecret(t *testing.T) {
	long := strings.Repeat("aB3", 12)
	for _, text := range []string{
		"-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----", "AKIA" + strings.Repeat("Z", 16), "ASIA" + strings.Repeat("Z", 16),
		"hf_" + long, "sk-" + long, "sk-ant-" + long, "ghp_" + long, "gho_" + long, "ghu_" + long, "ghs_" + long, "ghr_" + long,
		"xoxa-" + long, "xoxb-" + long, "xoxp-" + long, "xoxr-" + long, "xoxs-" + long,
		"Bearer " + long, "bearer\t" + long, "TOKEN\n" + long, "token\f" + long, "token\r" + long, "to\u212aen " + long,
		"eyJ" + long + "." + long + "." + long, "https://user:" + long + "@example.com", "FTP://user:" + long + "@example.com",
	} {
		matches, skipped := 0, 0
		for _, pattern := range patterns {
			if pattern.MatchString(text) {
				matches++
				if !pattern.possible(text) {
					skipped++
				}
			}
		}
		if matches == 0 || skipped > 0 {
			t.Errorf("%q: %d patterns match, %d of them are skipped", text, matches, skipped)
		}
	}
	for _, name := range []string{"password", "PASSWD", "Passphrase", "client_secret", "token", "apikey", "API_KEY", "api-key", "accesskey", "ACCESS_KEY", "access-key",
		"privatekey", "PRIVATE_KEY", "private-key", "credentials", "Authorization", "cookie", "Cookies", "pa\u017f\u017fword", "to\u212aen", "my_\u017fecret"} {
		if !secretKey.MatchString(name) || !Key(name) {
			t.Errorf("%q: the pattern matches: %v, Key says %v", name, secretKey.MatchString(name), Key(name))
		}
		for _, separator := range []string{"=", ":", " ", "\t", "\n", "\f", "\r", `"=`, `\" : `} {
			if text := name + separator + "x"; !assignment.MatchString(text) || !mayName(text) {
				t.Errorf("%q: the pattern matches: %v, the shortcut lets it: %v", text, assignment.MatchString(text), mayName(text))
			}
		}
	}
}

// Names found one by one are the ones that a search of the whole text finds.
func TestNextNameMissesNoName(t *testing.T) {
	parts := []string{"token", "--api-key", "x_password", "cookie", "authorization", "=", ": ", " ", "\n", `"`, `\"`, "'", "-", "a", ",", "_", "é", "\u017f", "."}
	random := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		var text strings.Builder
		for range 12 {
			text.WriteString(parts[random.IntN(len(parts))])
		}
		all := assignment.FindAllStringSubmatchIndex(text.String(), -1)
		var found [][]int
		for at := nextName(text.String(), 0); at != nil; at = nextName(text.String(), at[1]) {
			found = append(found, at)
		}
		if !slices.EqualFunc(all, found, slices.Equal) {
			t.Fatalf("%q: %v, one by one %v", text.String(), all, found)
		}
	}
}

func TestShortcutMissesNoAttachedHeader(t *testing.T) {
	parts := []string{"-", "--", "H", "h", "=", " ", "header", "proxy-", "a", "9", ":", "\n"}
	random := rand.New(rand.NewPCG(5, 6))
	matches := 0
	for range 50_000 {
		var text strings.Builder
		for range random.IntN(7) {
			text.WriteString(parts[random.IntN(len(parts))])
		}
		if attachedHeader.MatchString(text.String()) {
			if matches++; !mayAttachHeader(text.String()) {
				t.Fatalf("%q is skipped", text.String())
			}
		}
	}
	if matches < 100 {
		t.Fatalf("only %d texts have a header", matches)
	}
}

// The scan for a name at the start of an argument agrees with the pattern that says what it is.
func TestInlineNameIsThePattern(t *testing.T) {
	pattern := regexp.MustCompile(`^(-{0,2}[A-Za-z0-9_.-]+)((?:\[[^\]]{0,64}\])?\+?=|:\s*)`)
	parts := []string{"a", "Z", "7", "_", ".", "-", "--", "=", "+=", "[", "]", "[0]", ":", " ", "\t", "\n", "\f", "\r", "\v", "\u00a0", "é", `"`}
	random := rand.New(rand.NewPCG(3, 4))
	for range 20_000 {
		var text strings.Builder
		for range random.IntN(7) {
			text.WriteString(parts[random.IntN(len(parts))])
		}
		want := append(pattern.FindStringSubmatch(text.String()), "", "", "")[1:3]
		if name, separator := inlineName(text.String()); name != want[0] || separator != want[1] {
			t.Fatalf("%q: %q %q, the pattern has %q", text.String(), name, separator, want)
		}
	}
}
