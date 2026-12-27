//go:build integration

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/httpapi"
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
