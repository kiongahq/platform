package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestAdminSetsLocalPasswordOnlyForProvisionedUsersInLocalMode(t *testing.T) {
	data := store.New()
	s := &Server{store: data}
	put := func(subject, body string) int {
		request := newTestRequest(http.MethodPut, "/api/v1/admin/users/"+subject+"/local-password", strings.NewReader(body))
		request.SetPathValue("subject", subject)
		// Handlers authorize the resolved principal; RBAC middleware sets it.
		request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}}))
		response := httptest.NewRecorder()
		s.setLocalPassword(response, request)
		return response.Code
	}
	if code := put("alice", `{"password":"long-enough-password"}`); code != http.StatusNotFound {
		t.Fatalf("unprovisioned subject: %d", code)
	}
	if _, err := data.UpsertUserAccess("alice", api.UpsertUserAccessRequest{Role: "user", Services: []string{"projects"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	if code := put("alice", `{"password":"short"}`); code != http.StatusBadRequest {
		t.Fatalf("weak password: %d", code)
	}
	if code := put("alice", `{"password":"long-enough-password"}`); code != http.StatusOK {
		t.Fatalf("valid password: %d", code)
	}
	if !store.VerifyLocalPassword(data, "alice", "long-enough-password") {
		t.Fatal("password not stored")
	}
	t.Setenv("OIDC_ISSUER", "https://idp.example")
	if code := put("alice", `{"password":"another-long-password"}`); code != http.StatusConflict {
		t.Fatalf("OIDC mode must refuse local passwords: %d", code)
	}
}

// The list says that an account has no password only where that is known to
// mean that nobody can sign in with it, only to administrators, and without
// anything else about the password.
func TestUserListTellsWhoHasNoPassword(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("KIONGA_LOCAL_LOGIN", "")
	t.Setenv("KIONGA_LOCAL_USERNAME", "root")
	data := store.New()
	for _, subject := range []string{"root", "with", "without", "broken"} {
		if _, err := data.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: "user"}, "root"); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetLocalPassword(data, "with", "long-enough-password", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateDoc(data, store.LocalAccountKind, "broken", func(store.LocalAccount, bool) (store.LocalAccount, error) {
		return store.LocalAccount{Subject: "broken", PasswordHash: "x"}, nil
	}, "test", "root"); err != nil {
		t.Fatal(err)
	}
	s := &Server{store: data}
	list := func(role string) (map[string]string, string) {
		t.Helper()
		request := newTestRequest(http.MethodGet, "/api/v1/admin/users", nil)
		request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "root", Roles: []string{role}}))
		response := httptest.NewRecorder()
		s.userAccess(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("list = %d: %s", response.Code, response.Body.String())
		}
		raw := response.Body.String()
		page := decodeBody[struct {
			Items []struct {
				Subject string `json:"subject"`
				Role    string `json:"role"`
				SignIn  string `json:"sign_in"`
			} `json:"items"`
		}](t, response)
		signIn := map[string]string{}
		for _, item := range page.Items {
			if item.Role != "user" {
				t.Errorf("the profile fields are gone: %s", raw)
			}
			signIn[item.Subject] = item.SignIn
		}
		if len(signIn) != 4 {
			t.Fatalf("list: %s", raw)
		}
		return signIn, raw
	}
	got, raw := list(auth.RoleAdmin)
	if got["without"] != "no_password" || got["broken"] != "no_password" || got["with"] != "" || got["root"] != "" {
		t.Errorf("sign-in state: %v", got)
	}
	if strings.Contains(raw, "hash") || strings.Contains(raw, "$2a$") {
		t.Errorf("the list carries a password hash: %s", raw)
	}
	if got, _ := list(auth.RoleOperator); got["without"] != "" {
		t.Errorf("an operator is told about passwords: %v", got)
	}
	// Password logins that cannot be read are not missing ones.
	s.store = &lookupStore{Repository: data, documentsErr: errLookup}
	request := newTestRequest(http.MethodGet, "/api/v1/admin/users", nil)
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}))
	response := httptest.NewRecorder()
	if s.userAccess(response, request); response.Code != http.StatusServiceUnavailable {
		t.Errorf("unreadable password logins: %d %s", response.Code, response.Body.String())
	}
	s.store = data
	// With single sign-on the identity provider may know the subject, also
	// when local sign-in is on next to it.
	t.Setenv("OIDC_ISSUER", "https://idp.example")
	for _, local := range []string{"", "true"} {
		t.Setenv("KIONGA_LOCAL_LOGIN", local)
		if got, _ := list(auth.RoleAdmin); got["without"] != "" {
			t.Errorf("single sign-on, local login %q: the list guesses: %v", local, got)
		}
	}
}
