//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/httpapi"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// Two administrators suspend, demote or remove each other through two
// requests that both start before either change is committed. The second one
// waits for the first and is refused.
func TestPostgresAdministratorsRemovingEachOtherLeaveOne(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "https://idp.example.com") // no bootstrap administrator
	t.Setenv("KIONGA_LOCAL_LOGIN", "")
	for name, call := range map[string]struct{ method, body string }{
		"suspend": {http.MethodPut, `{"role":"admin","disabled":true}`},
		"demote":  {http.MethodPut, `{"role":"viewer"}`},
		"remove":  {http.MethodDelete, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTokenRace(t)
			people := []string{"ada", "bea"}
			for _, person := range people {
				if _, err := r.db.UpsertUserAccess(person, api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "setup"); err != nil {
					t.Fatal(err)
				}
			}
			handler := httpapi.New(r.db, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
			change := func(caller, target string) func() error {
				return func() error {
					request := httptest.NewRequest(call.method, "/api/v1/admin/users/"+target, strings.NewReader(call.body))
					request.Header.Set("Content-Type", "application/json")
					request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: caller, Roles: []string{auth.RoleUser}, Credential: auth.CredentialSSOSession}))
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if response.Code >= 300 {
						return fmt.Errorf("%d %s", response.Code, response.Body.String())
					}
					return nil
				}
			}
			r.pauseAudit()
			first := r.start("the first change", change("ada", "bea"), waitsFor(waitTable))
			second := r.start("the second change", change("bea", "ada"), waitsFor(waitSubject, waitTable))
			r.release()
			if err := r.wait(first); err != nil {
				t.Errorf("the first change: %v", err)
			}
			if err := r.wait(second); err == nil || !strings.HasPrefix(err.Error(), "403 ") {
				t.Errorf("the second change: %v, want 403", err)
			}
			if access, err := r.db.AccessFor("ada"); err != nil || access.Role != auth.RoleAdmin || access.Disabled {
				t.Errorf("no administrator is left: %+v %v", access, err)
			}
		})
	}
}

// The rule about the last administrator holds for people whose role the store
// does not know, and does not count a profile that does not decode.
func TestPostgresLastKnownAdministratorIsKept(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("KIONGA_LOCAL_LOGIN", "true")
	t.Setenv("KIONGA_LOCAL_PASSWORD", "break-glass-password")
	t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
	t.Setenv("KIONGA_LOCAL_ROLE", "")
	r := newTokenRace(t)
	for person, role := range map[string]string{"ada": auth.RoleAdmin, "olga": auth.RoleOperator, "admin": auth.RoleAdmin} {
		if _, err := r.db.UpsertUserAccess(person, api.UpsertUserAccessRequest{Role: role}, "setup"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.holder.Exec(r.ctx, `UPDATE platform_resources SET payload='{"role":7}' WHERE tenant_id=$1 AND kind='user_access' AND id='admin'`, r.name); err != nil {
		t.Fatal(err)
	}
	handler := httpapi.New(r.db, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	suspend := func(caller, role, target string) int {
		request := httptest.NewRequest(http.MethodPut, "/api/v1/admin/users/"+target, strings.NewReader(`{"role":"admin","disabled":true}`))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: caller, Roles: []string{role}, Credential: auth.CredentialSSOSession}))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	if code := suspend("olga", auth.RoleUser, "ada"); code != http.StatusConflict {
		t.Errorf("the unreadable bootstrap administrator counts: %d, want 409", code)
	}
	if code := suspend("bea", auth.RoleAdmin, "ada"); code != http.StatusOK {
		t.Errorf("a directory administrator suspends the last profile: %d, want 200", code)
	}
	if code := suspend("olga", auth.RoleUser, "bea"); code != http.StatusConflict {
		t.Errorf("the directory administrator is suspended: %d, want 409", code)
	}
}

// A team run holds a profile's row while a suspension, a new token and a
// change to somebody else pile up behind it. They all finish: every one takes
// its locks in the same order.
func TestPostgresAccessChangesDoNotDeadlock(t *testing.T) {
	r := newTokenRace(t)
	r.grant()
	r.hold(`SELECT payload FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id='owner' FOR SHARE`, r.name)
	suspension := r.start("suspension", func() error { return r.access(true) }, sessions(1))
	creation := r.start("creation", func() error { _, err := r.create(false); return err }, sessions(2))
	other := r.start("another person's grant", func() error {
		_, err := r.db.UpsertUserAccess("other", api.UpsertUserAccessRequest{Role: auth.RoleViewer}, "admin")
		return err
	}, sessions(3))
	r.release()
	if err := r.wait(suspension); err != nil {
		t.Errorf("suspension: %v", err)
	}
	if err := r.wait(creation); err == nil {
		t.Error("a suspended owner got a token")
	}
	if err := r.wait(other); err != nil {
		t.Errorf("another person's grant: %v", err)
	}
	r.tokens(0)
}

// Without single sign-on, one administrator is suspended while the other one's
// password is removed. Whichever comes first, the second change is refused:
// somebody who can sign in as an administrator remains.
func TestPostgresLastAdministratorLoginIsKept(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
	t.Setenv("KIONGA_LOCAL_ROLE", "")
	for _, suspendFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("suspend first %v", suspendFirst), func(t *testing.T) {
			r := newTokenRace(t)
			for person, role := range map[string]string{"admin": auth.RoleAdmin, "ada": auth.RoleAdmin, "olga": auth.RoleOperator} {
				if _, err := r.db.UpsertUserAccess(person, api.UpsertUserAccessRequest{Role: role}, "setup"); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.SetLocalPassword(r.db, "ada", "a-long-enough-password", "setup"); err != nil {
				t.Fatal(err)
			}
			handler := httpapi.New(r.db, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
			call := func(method, path, body string) func() error {
				return func() error {
					request := httptest.NewRequest(method, "/api/v1/admin/users/"+path, strings.NewReader(body))
					request.Header.Set("Content-Type", "application/json")
					request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "olga", Roles: []string{auth.RoleUser}, Credential: auth.CredentialLocalSession}))
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request)
					if response.Code >= 300 {
						return fmt.Errorf("%d %s", response.Code, response.Body.String())
					}
					return nil
				}
			}
			changes := []func() error{call(http.MethodPut, "admin", `{"role":"admin","disabled":true}`), call(http.MethodDelete, "ada/local-password", "")}
			if !suspendFirst {
				slices.Reverse(changes)
			}
			r.pauseAudit()
			first := r.start("the first change", changes[0], waitsFor(waitTable))
			second := r.start("the second change", changes[1], waitsFor(waitSubject, waitTable))
			r.release()
			if err := r.wait(first); err != nil {
				t.Errorf("the first change: %v", err)
			}
			if err := r.wait(second); err == nil || !strings.HasPrefix(err.Error(), "409 ") {
				t.Errorf("the second change: %v, want 409", err)
			}
		})
	}
}
