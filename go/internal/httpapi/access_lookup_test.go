package httpapi

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// lookupStore lets a test decide what happens when an access profile is read.
type lookupStore struct {
	store.Repository
	before func()
	err    error
	// only limits err to one subject's profile.
	only string
	// beforeCreate runs after a token request was checked, before it is stored.
	beforeCreate func()
}

func (s *lookupStore) CreateAPIToken(subject string, req api.CreateAPITokenRequest) (api.CreatedAPIToken, error) {
	if s.beforeCreate != nil {
		s.beforeCreate()
	}
	return s.Repository.CreateAPIToken(subject, req)
}

func (s *lookupStore) AccessFor(subject string) (api.UserAccess, error) {
	if s.before != nil {
		before := s.before
		s.before = nil
		before()
	}
	if s.err != nil && (s.only == "" || s.only == subject) {
		return api.UserAccess{}, s.err
	}
	return s.Repository.AccessFor(subject)
}

var errLookup = errors.New("connection refused")

func newLookupFixture(t *testing.T) (tokenFixture, *lookupStore) {
	t.Helper()
	f := newTokenFixture(t)
	lookup := &lookupStore{Repository: f.repository}
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	f.handler = auth.APITokenMiddleware(f.repository.ResolveAPIToken, New(lookup, static))
	return f, lookup
}

// A profile that cannot be read is not a missing profile: the request is
// refused, and works again once the profile can be read.
func TestUnreadableProfileRefusesTheRequest(t *testing.T) {
	f, lookup := newLookupFixture(t)
	f.setRole(auth.RoleViewer)
	secret := f.createToken()
	session := func(method, path, body string) *httptest.ResponseRecorder {
		request := newTestRequest(method, path, strings.NewReader(body))
		// The identity provider still says administrator; the profile says viewer.
		request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "owner", Roles: []string{auth.RoleAdmin}, Credential: auth.CredentialSSOSession}))
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		return response
	}
	callers := map[string]func(method, path, body string) *httptest.ResponseRecorder{
		"token":   func(method, path, body string) *httptest.ResponseRecorder { return f.call(secret, method, path, body) },
		"session": session,
	}
	lookup.err = errLookup
	for name, call := range callers {
		for _, write := range tokenWrites {
			if response := call(write.method, write.path, write.body); response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s: %s %s = %d (Cache-Control %q), want 503 no-store: %s", name, write.method, write.path, response.Code, response.Header().Get("Cache-Control"), response.Body.String())
			}
		}
		if response := call(http.MethodGet, "/api/v1/projects", ""); response.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: GET projects = %d, want 503", name, response.Code)
		}
	}
	lookup.err = nil
	f.expectReads(secret)
	f.expectWrites(secret, false)
}

// The owner is removed after the token was accepted and before their profile is
// read. The missing profile must not pass for an owner who never had one.
func TestTokenRefusedWhenOwnerIsRemovedDuringTheRequest(t *testing.T) {
	f, lookup := newLookupFixture(t)
	f.setRole(auth.RoleViewer)
	secret := f.createToken()
	lookup.before = func() {
		if err := f.repository.DeleteUserAccess("owner", "admin"); err != nil {
			t.Error(err)
		}
	}
	write := tokenWrites[len(tokenWrites)-1]
	if response := f.call(secret, write.method, write.path, write.body); response.Code != http.StatusUnauthorized {
		t.Fatalf("%s %s = %d, want 401: %s", write.method, write.path, response.Code, response.Body.String())
	}
}

// The owner is removed or suspended after their token request was checked and
// before the token is stored.
func TestTokenNotCreatedForAnOwnerWithdrawnMeanwhile(t *testing.T) {
	for name, withdraw := range map[string]func(*store.Store) error{
		"removed": func(data *store.Store) error { return data.DeleteUserAccess("owner", "admin") },
		"suspended": func(data *store.Store) error {
			_, err := data.UpsertUserAccess("owner", api.UpsertUserAccessRequest{Email: "owner@example.com", Role: auth.RoleViewer, Services: tokenServices, Disabled: true}, "admin")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, lookup := newLookupFixture(t)
			f.setRole(auth.RoleViewer)
			lookup.beforeCreate = func() {
				if err := withdraw(f.repository); err != nil {
					t.Error(err)
				}
			}
			request := newTestRequest(http.MethodPost, "/api/v1/settings/tokens", strings.NewReader(`{"name":"laptop CLI","services":["catalog"],"expires_in_days":30}`))
			request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "owner", Roles: []string{auth.RoleUser}}))
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden || strings.Contains(response.Body.String(), "nxs_") {
				t.Errorf("create token = %d, want 403 without a secret: %s", response.Code, response.Body.String())
			}
			if tokens := f.repository.APITokensFor("owner"); len(tokens) != 0 {
				t.Errorf("a token was stored for a withdrawn owner: %+v", tokens)
			}
		})
	}
}

// A request that already passed the role gate keeps no projects once its
// owner's profile is gone.
func TestTokenKeepsNoProjectsAfterOwnerProfileIsRemoved(t *testing.T) {
	data := store.New()
	token := auth.Principal{Subject: "owner", Roles: []string{auth.RoleUser}, ProjectIDs: []string{"prj-demo"}, Provisioned: true, Credential: "api_token"}
	if !projectAllowed(data, token, "prj-demo") {
		t.Fatal("an owner who never had a profile keeps the token's projects")
	}
	token.OwnerRoles = []string{auth.RoleUser}
	if projectAllowed(data, token, "prj-demo") {
		t.Fatal("project still allowed after the owner's profile was removed")
	}
}

// Work that runs without a request fails closed in the same way.
func TestScheduleOwnerProfileUnreadable(t *testing.T) {
	data := store.New()
	definition := scheduledDefinition(t, data, "admin")
	s := &Server{store: &lookupStore{Repository: data, err: errLookup}}
	if _, err := s.submitScheduledRun(context.Background(), definition, time.Now()); err == nil || !strings.Contains(err.Error(), "could not read the access profile") {
		t.Fatalf("schedule ran with an unreadable owner profile: %v", err)
	}
}

func TestTeamRunNotStartedWhenProfileUnreadable(t *testing.T) {
	h := newTeamHarness(t, store.New())
	team := h.team([]string{h.definition("writer", nil)}, nil)
	h.server.store = &lookupStore{Repository: h.repository, err: errLookup}
	response := h.callAs(h.starter, http.MethodPost, "/api/v1/team-runs", mustJSON(t, map[string]any{"team_id": team, "input": "Do the work"}))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("start = %d, want 503: %s", response.Code, response.Body.String())
	}
}

// Conditions on the resource profile cannot be judged without the profile, so
// a deny that depends on them must not be skipped.
func TestPolicyDeniesWhenProfileUnreadable(t *testing.T) {
	data := store.New()
	caller := auth.Principal{Subject: "owner", Roles: []string{auth.RoleEngineer}, Provisioned: true}
	resource := policy.PipelineResource("prj-demo", "flow")
	if a := newAuthorizer(&lookupStore{Repository: data}, caller, policy.Context{}); !a.allowed(policy.PipelineRun, resource) {
		t.Fatal("a missing profile must not change the role baseline")
	}
	a := newAuthorizer(&lookupStore{Repository: data, err: errLookup}, caller, policy.Context{})
	if a.allowed(policy.PipelineRun, resource) || a.permitsDelegatedUse(policy.PipelineRun, resource) {
		t.Fatal("allowed without knowing the caller's resource profile")
	}
}

// signedIn sends a request as a person whose identity provider grants roles.
func (f tokenFixture) signedIn(subject, role, method, path, body string) *httptest.ResponseRecorder {
	request := newTestRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: subject, Roles: []string{role}, Credential: auth.CredentialSSOSession}))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func (f tokenFixture) profile(subject, role string, disabled bool) {
	f.t.Helper()
	if _, err := f.repository.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Email: subject + "@example.com", Role: role, Services: tokenServices, Disabled: disabled}, "root"); err != nil {
		f.t.Fatal(err)
	}
}

// expectUnavailable checks for an answer that invites a retry and does not say
// what failed.
func expectUnavailable(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s = %d (Cache-Control %q), want 503 no-store: %s", what, response.Code, response.Header().Get("Cache-Control"), response.Body.String())
	}
	if strings.Contains(response.Body.String(), errLookup.Error()) {
		t.Errorf("%s names the cause: %s", what, response.Body.String())
	}
}

// An operator may not take away the last administrator. The bootstrap
// administrator counts as another one only when they certainly have no
// profile: here they have one that restricts them.
func TestLastAdministratorCheckFailsClosed(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
	t.Setenv("KIONGA_LOCAL_ROLE", "")
	f, lookup := newLookupFixture(t)
	f.profile("last-admin", auth.RoleAdmin, false)
	f.profile("admin", auth.RoleViewer, false)
	f.profile("operator", auth.RoleOperator, false)
	changes := map[string]func() *httptest.ResponseRecorder{
		"demote": func() *httptest.ResponseRecorder {
			return f.signedIn("operator", auth.RoleOperator, http.MethodPut, "/api/v1/admin/users/last-admin", `{"email":"last-admin@example.com","role":"viewer"}`)
		},
		"suspend": func() *httptest.ResponseRecorder {
			return f.signedIn("operator", auth.RoleOperator, http.MethodPut, "/api/v1/admin/users/last-admin", `{"email":"last-admin@example.com","role":"admin","disabled":true}`)
		},
		"remove": func() *httptest.ResponseRecorder {
			return f.signedIn("operator", auth.RoleOperator, http.MethodDelete, "/api/v1/admin/users/last-admin", "")
		},
	}
	stillAdmin := func(what string) {
		t.Helper()
		if access, err := f.repository.AccessFor("last-admin"); err != nil || access.Role != auth.RoleAdmin || access.Disabled {
			t.Fatalf("%s took the last administrator away: %+v %v", what, access, err)
		}
	}
	for name, change := range changes {
		for _, unread := range []string{"admin", "last-admin"} {
			lookup.err, lookup.only = errLookup, unread
			expectUnavailable(t, name+" with the profile of "+unread+" unreadable", change())
			stillAdmin(name)
		}
		lookup.err = nil
		if response := change(); response.Code != http.StatusConflict {
			t.Errorf("%s = %d, want 409: %s", name, response.Code, response.Body.String())
		}
		stillAdmin(name)
	}
}
