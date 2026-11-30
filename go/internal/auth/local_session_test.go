package auth

import (
	"context"
	"github.com/kiongahq/platform/internal/store"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLocalConsoleRequiresLogin(t *testing.T) {
	manager := NewLocalSessionManager("admin", "correct-password", store.New())
	handler := manager.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/console", nil))
	if anonymous.Code != http.StatusFound || !strings.HasPrefix(anonymous.Header().Get("Location"), "/login") {
		t.Fatalf("anonymous console response: %d %s", anonymous.Code, anonymous.Header().Get("Location"))
	}

	form := url.Values{"username": {"admin"}, "password": {"correct-password"}, "return_to": {"/console"}}
	login := httptest.NewRecorder()
	loginRequest := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader(form.Encode()))
	loginRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(login, loginRequest)
	if login.Code != http.StatusFound || login.Header().Get("Location") != "/console" {
		t.Fatalf("login response: %d %s", login.Code, login.Header().Get("Location"))
	}
	request := httptest.NewRequest(http.MethodGet, "/console", nil)
	for _, cookie := range login.Result().Cookies() {
		request.AddCookie(cookie)
	}
	authenticated := httptest.NewRecorder()
	handler.ServeHTTP(authenticated, request)
	if authenticated.Code != http.StatusOK {
		t.Fatalf("authenticated console response: %d", authenticated.Code)
	}
}

func TestLocalLoginRejectsInvalidCredentials(t *testing.T) {
	manager := NewLocalSessionManager("admin", "correct-password", store.New())
	form := url.Values{"username": {"admin"}, "password": {"wrong"}, "return_to": {"/workspace?tool=ide"}}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	manager.Handler(http.NotFoundHandler()).ServeHTTP(response, request)
	if response.Code != http.StatusFound || response.Header().Get("Location") != "/login?error=invalid&return_to="+url.QueryEscape("/workspace?tool=ide") {
		t.Fatalf("invalid login response: %d %s", response.Code, response.Header().Get("Location"))
	}
}

func TestLocalAPIRequiresSessionAndLogoutRevokesIt(t *testing.T) {
	manager := NewLocalSessionManager("admin", "password", store.New())
	handler := manager.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/me" {
			p, ok := PrincipalFrom(r.Context())
			if !ok || p.Subject != "admin" {
				t.Errorf("missing authenticated identity: %+v", p)
			}
		}
		w.WriteHeader(200)
	}))
	for _, path := range []string{"/api/v1/me", "/api/v1/projects", "/api/v1/settings/tokens"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != 401 {
			t.Fatalf("anonymous %s = %d", path, response.Code)
		}
	}
	request := httptest.NewRequest("POST", "/auth/local/login", strings.NewReader("username=admin&password=password"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	login := httptest.NewRecorder()
	handler.ServeHTTP(login, request)
	cookie := login.Result().Cookies()[0]
	for _, test := range []struct {
		path string
		want int
	}{{"/api/v1/me", 200}, {"/auth/logout", 302}, {"/api/v1/projects", 401}} {
		request := httptest.NewRequest("GET", test.path, nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.want {
			t.Fatalf("%s = %d, want %d", test.path, response.Code, test.want)
		}
	}
}

func TestLocalAPIAllowsServiceCredentialButRejectsInvalidBearer(t *testing.T) {
	t.Setenv("KIONGA_INTERNAL_TOKEN", "test-internal-token")
	handler := NewLocalSessionManager("admin", "password", store.New()).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := PrincipalFrom(r.Context())
		if !hasRole(p, RoleService) {
			t.Errorf("expected service identity")
		}
		w.WriteHeader(200)
	}))
	for _, test := range []struct {
		token string
		want  int
	}{{"test-internal-token", 200}, {"invalid", 401}} {
		request := httptest.NewRequest("POST", "/api/v1/features", nil)
		request.Header.Set("Authorization", "Bearer "+test.token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.want {
			t.Fatalf("got %d want %d", response.Code, test.want)
		}
	}
}

type fakeAccounts struct{ passwords map[string]string }

func (f *fakeAccounts) VerifyLocalAccount(subject, password string) bool {
	expected, ok := f.passwords[subject]
	return ok && expected == password
}
func (f *fakeAccounts) LocalAccountActive(subject string) bool {
	_, ok := f.passwords[subject]
	return ok
}

func localLogin(t *testing.T, handler http.Handler, username, password string) []*http.Cookie {
	t.Helper()
	form := url.Values{"username": {username}, "password": {password}, "return_to": {"/console"}}
	request := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if strings.Contains(response.Header().Get("Location"), "error=invalid") {
		return nil
	}
	return response.Result().Cookies()
}

func TestProvisionedLocalAccountsSignInAsNormalUsers(t *testing.T) {
	accounts := &fakeAccounts{passwords: map[string]string{"alice": "alice-password-123"}}
	var seen Principal
	handler := NewLocalSessionManager("admin", "admin-password", store.New(), accounts).Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = PrincipalFrom(r.Context())
	}))
	if localLogin(t, handler, "alice", "wrong") != nil {
		t.Fatal("wrong password accepted")
	}
	// An account named like the bootstrap admin must never be honored.
	accounts.passwords["admin"] = "account-password-1"
	if localLogin(t, handler, "admin", "account-password-1") != nil {
		t.Fatal("account shadowing the bootstrap administrator was accepted")
	}
	cookies := localLogin(t, handler, "alice", "alice-password-123")
	if cookies == nil {
		t.Fatal("provisioned account rejected")
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seen.Subject != "alice" || len(seen.Roles) != 1 || seen.Roles[0] != RoleUser {
		t.Fatalf("account principal: %+v", seen)
	}
	// Removing the password login ends existing sessions.
	delete(accounts.passwords, "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("revoked account session still valid: %d", response.Code)
	}
}

func postLogin(handler http.Handler, username, password string, header http.Header) *httptest.ResponseRecorder {
	form := url.Values{"username": {username}, "password": {password}, "return_to": {"/console"}}
	request := httptest.NewRequest(http.MethodPost, "/auth/local/login", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for key, values := range header {
		request.Header[key] = values
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestLocalLoginThrottlesRepeatedFailuresPerAccount(t *testing.T) {
	manager := NewLocalSessionManager("admin", "correct-password", store.New())
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	handler := manager.Handler(http.NotFoundHandler())

	for i := 0; i < loginFreeFailures; i++ {
		if got := postLogin(handler, "admin", "guess", nil); !strings.Contains(got.Header().Get("Location"), "error=invalid") {
			t.Fatalf("attempt %d: %d %s", i, got.Code, got.Header().Get("Location"))
		}
	}
	// Even the right password waits once the account is throttled, so a
	// guesser cannot tell a hit from a throttle.
	throttled := postLogin(handler, "admin", "correct-password", nil)
	if !strings.Contains(throttled.Header().Get("Location"), "error=throttled") || throttled.Header().Get("Retry-After") == "" {
		t.Fatalf("throttled response: %d %s retry=%q", throttled.Code, throttled.Header().Get("Location"), throttled.Header().Get("Retry-After"))
	}
	// Another account is unaffected.
	if other := postLogin(handler, "someone-else", "guess", nil); !strings.Contains(other.Header().Get("Location"), "error=invalid") {
		t.Fatalf("other account was throttled: %s", other.Header().Get("Location"))
	}

	clock = clock.Add(2 * time.Second)
	if ok := postLogin(handler, "admin", "correct-password", nil); ok.Header().Get("Location") != "/console" {
		t.Fatalf("login after the delay: %d %s", ok.Code, ok.Header().Get("Location"))
	}
	// Success clears the counter.
	if got := postLogin(handler, "admin", "guess", nil); !strings.Contains(got.Header().Get("Location"), "error=invalid") {
		t.Fatalf("counter not reset after success: %s", got.Header().Get("Location"))
	}
}

func TestLocalLoginDelayIsCapped(t *testing.T) {
	manager := NewLocalSessionManager("admin", "correct-password", store.New())
	clock := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return clock }
	ctx := context.Background()
	account := loginAccountKey("admin")
	// Fail 45 times, each attempt as soon as the throttle allows.
	for i := 0; i < loginFreeFailures+40; i++ {
		wait, err := manager.reserve(ctx, account)
		if err != nil {
			t.Fatal(err)
		}
		if wait > 0 {
			clock = clock.Add(wait)
			if wait, err = manager.reserve(ctx, account); err != nil || wait != 0 {
				t.Fatalf("attempt %d after waiting: wait=%s err=%v", i, wait, err)
			}
		}
	}
	if wait, err := manager.reserve(ctx, account); err != nil || wait != loginMaxDelay {
		t.Fatalf("delay = %s (%v), want %s", wait, err, loginMaxDelay)
	}
	clock = clock.Add(loginFailureTTL + time.Second)
	if wait, err := manager.reserve(ctx, account); err != nil || wait != 0 {
		t.Fatalf("stale failures were not forgotten: %s (%v)", wait, err)
	}
	if wait, err := manager.reserve(ctx, account); err != nil || wait != 0 {
		t.Fatalf("the count did not start again after the window: %s (%v)", wait, err)
	}
}

func TestLocalSessionCookieIsSecureBehindTLS(t *testing.T) {
	manager := NewLocalSessionManager("admin", "correct-password", store.New())
	handler := manager.Handler(http.NotFoundHandler())
	for proto, want := range map[string]bool{"": false, "https": true} {
		header := http.Header{}
		if proto != "" {
			header.Set("X-Forwarded-Proto", proto)
		}
		cookies := postLogin(handler, "admin", "correct-password", header).Result().Cookies()
		if len(cookies) != 1 || cookies[0].Secure != want || !cookies[0].HttpOnly {
			t.Fatalf("proto %q: cookies %+v, want Secure=%v", proto, cookies, want)
		}
	}
}
