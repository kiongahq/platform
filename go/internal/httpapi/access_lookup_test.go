package httpapi

import (
	"context"
	"encoding/json"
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
	// listErr fails every list that has to report a failed read.
	listErr error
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

func (s *lookupStore) UserAccess() ([]api.UserAccess, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Repository.UserAccess()
}

func (s *lookupStore) AccessRequests() ([]api.AccessRequest, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Repository.AccessRequests()
}

func (s *lookupStore) AccessRequestsFor(subject string) ([]api.AccessRequest, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Repository.AccessRequestsFor(subject)
}

func (s *lookupStore) APITokensFor(subject string) ([]api.APIToken, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Repository.APITokensFor(subject)
}

func (s *lookupStore) ReadDocuments(kind string) ([]json.RawMessage, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Repository.ReadDocuments(kind)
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
			if tokens, _ := f.repository.APITokensFor("owner"); len(tokens) != 0 {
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

func TestLastAdministratorCheckNeedsTheProfileList(t *testing.T) {
	f, lookup := newLookupFixture(t)
	f.profile("one", auth.RoleAdmin, false)
	f.profile("two", auth.RoleAdmin, false)
	server := &Server{store: lookup}
	request := newTestRequest(http.MethodDelete, "/api/v1/admin/users/one", nil)
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "operator", Roles: []string{auth.RoleOperator}}))
	lookup.listErr = errLookup
	if _, err := server.wouldRemoveLastAdmin(request, "one"); !errors.Is(err, errLookup) {
		t.Errorf("unreadable profiles: %v, want the error", err)
	}
	lookup.listErr = nil
	if last, err := server.wouldRemoveLastAdmin(request, "one"); err != nil || last {
		t.Errorf("with a second administrator: %v %v, want false", last, err)
	}
}

// A key whose owner has no profile is checked against the token list. When
// that cannot be read the key may still be good.
func TestUnreadableTokenListIsNotARevokedToken(t *testing.T) {
	f, lookup := newLookupFixture(t)
	created, err := f.repository.CreateAPIToken("directory-admin", api.CreateAPITokenRequest{Name: "automation", Services: []string{"projects"}, ExpiresInDays: 30})
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]func() *httptest.ResponseRecorder{
		"a request with the key": func() *httptest.ResponseRecorder {
			return f.call(created.Secret, http.MethodGet, "/api/v1/projects", "")
		},
		"the key list": func() *httptest.ResponseRecorder {
			return f.signedIn("directory-admin", auth.RoleAdmin, http.MethodGet, "/api/v1/settings/tokens", "")
		},
	}
	for name, call := range calls {
		lookup.listErr = errLookup
		expectUnavailable(t, name, call())
		lookup.listErr = nil
		if response := call(); response.Code != http.StatusOK {
			t.Errorf("%s = %d once the tokens can be read, want 200: %s", name, response.Code, response.Body.String())
		}
	}
}

// A storage failure while a key or a profile is saved is not a mistake in the
// request, and its cause stays in the log.
func TestStorageFailureIsNotAValidationError(t *testing.T) {
	response := httptest.NewRecorder()
	writeMutation(response, struct{}{}, errors.Join(store.ErrUnavailable, errLookup), http.StatusOK)
	expectUnavailable(t, "a failed write", response)
}

// Published articles are open to everyone, whatever happens to the profile of
// the person or key that reads them. Everything else about the blog is not.
func TestPublicArticlesDoNotNeedAProfile(t *testing.T) {
	t.Setenv("KIONGA_BLOG_AUTHORING_ENABLED", "true")
	t.Setenv("KIONGA_BLOG_MEDIA_DIR", t.TempDir())
	f, lookup := newLookupFixture(t)
	f.setRole(auth.RoleUser)
	secret := f.createToken()
	lookup.err, lookup.listErr = errLookup, errLookup
	for name, call := range map[string]func(method, path string) *httptest.ResponseRecorder{
		"token": func(method, path string) *httptest.ResponseRecorder { return f.call(secret, method, path, "{}") },
		"session": func(method, path string) *httptest.ResponseRecorder {
			return f.signedIn("owner", auth.RoleAdmin, method, path, "{}")
		},
	} {
		for _, path := range []string{"/api/v1/blogs", "/api/v1/blogs/mounting-s3-as-a-filesystem-in-jupyter"} {
			if response := call(http.MethodGet, path); response.Code != http.StatusOK {
				t.Errorf("%s: GET %s = %d, want 200: %s", name, path, response.Code, response.Body.String())
			}
			expectUnavailable(t, name+": POST "+path, call(http.MethodPost, path))
		}
		for _, path := range []string{"/api/v1/editorial/posts", "/api/v1/projects", "/api/v1/blogsfoo", "/api/v1/me"} {
			expectUnavailable(t, name+": GET "+path, call(http.MethodGet, path))
		}
	}
}

// Open sign-up writes a profile, so it must never run on a missing answer.
func TestSignupStopsWhenEarlierDecisionsAreUnreadable(t *testing.T) {
	subject := newcomer("github").Subject
	t.Run("suspended profile", func(t *testing.T) {
		data := store.New()
		if _, err := data.UpsertUserAccess(subject, api.UpsertUserAccessRequest{Role: auth.RoleUser, Disabled: true}, "admin"); err != nil {
			t.Fatal(err)
		}
		// As when the database fails: the profile and every list.
		unreadable := &lookupStore{Repository: data, err: errLookup, listErr: errLookup}
		if outcome, err := mustPolicy(t, "open", "").SignUp(unreadable, newcomer("github")); !errors.Is(err, errLookup) || outcome != SignupSkipped {
			t.Errorf("sign-up = %s, %v; want skipped with the error", outcome, err)
		}
		if access, err := data.AccessFor(subject); err != nil || !access.Disabled {
			t.Errorf("sign-up restored a suspended account: %+v %v", access, err)
		}
	})
	t.Run("rejected request", func(t *testing.T) {
		data := store.New()
		request, err := data.CreateAccessRequest(subject, "new@example.com", api.CreateAccessRequest{Reason: "Signed up with github", RequestedServices: []string{"projects"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := data.ReviewAccessRequest(request.ID, api.ReviewAccessRequest{Status: "rejected"}, "admin"); err != nil {
			t.Fatal(err)
		}
		if outcome, err := mustPolicy(t, "open", "").SignUp(&lookupStore{Repository: data, listErr: errLookup}, newcomer("github")); !errors.Is(err, errLookup) || outcome != SignupSkipped {
			t.Errorf("sign-up = %s, %v; want skipped with the error", outcome, err)
		}
		if _, err := data.AccessFor(subject); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("sign-up let a rejected person in: %v", err)
		}
	})
}

// A policy that denies must not disappear because it could not be read, and
// the caller is told to try again rather than that they have no access.
func TestUnreadablePoliciesRefuseTheRequest(t *testing.T) {
	f, lookup := newLookupFixture(t)
	f.profile("root", auth.RoleAdmin, false)
	lookup.listErr = errLookup
	expectUnavailable(t, "granting access", f.signedIn("root", auth.RoleAdmin, http.MethodPut, "/api/v1/admin/users/someone", `{"email":"someone@example.com","role":"viewer"}`))
	if _, err := f.repository.AccessFor("someone"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("access was granted without the caller's policies: %v", err)
	}
	lookup.listErr = nil
	if response := f.signedIn("root", auth.RoleAdmin, http.MethodPut, "/api/v1/admin/users/someone", `{"email":"someone@example.com","role":"viewer"}`); response.Code != http.StatusOK {
		t.Errorf("granting access = %d, want 200: %s", response.Code, response.Body.String())
	}
}

type tagStore struct{ store.Repository }

func (tagStore) Project(string) (api.Project, error) { return api.Project{}, errLookup }

func TestUnreadableProjectTagsAllowNothing(t *testing.T) {
	caller := auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}}
	resource := policy.PipelineResource("prj-demo", "flow")
	if !newAuthorizer(store.New(), caller, policy.Context{}).allowed(policy.PipelineRun, resource) {
		t.Fatal("an administrator may run a pipeline")
	}
	if newAuthorizer(tagStore{store.New()}, caller, policy.Context{}).allowed(policy.PipelineRun, resource) {
		t.Fatal("allowed without the tags a deny may depend on")
	}
}

// Administration that depends on another person's profile answers 503, not
// "this person has no profile".
func TestAdministrationWithAnUnreadableProfile(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "")
	f, lookup := newLookupFixture(t)
	f.profile("someone", auth.RoleViewer, false)
	if _, err := store.CreatePolicy(f.repository, policy.Policy{ID: "read-demo", Name: "Read demo", Statements: []policy.Statement{{Effect: policy.Allow, Actions: []string{policy.PipelineRead}, Resources: []string{"*"}}}}, "root"); err != nil {
		t.Fatal(err)
	}
	lookup.err, lookup.only = errLookup, "someone"
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/v1/admin/users/someone/local-password", `{"password":"a long enough password"}`},
		{http.MethodPost, "/api/v1/admin/iam/attachments", `{"policy_id":"read-demo","principal_type":"user","principal_id":"someone"}`},
		{http.MethodGet, "/api/v1/iam/explain?principal=someone&action=" + policy.PipelineRead + "&resource=" + policy.PipelineResource("prj-demo", "flow"), ""},
		{http.MethodGet, "/api/v1/iam/effective?principal=someone", ""},
	} {
		expectUnavailable(t, call.method+" "+call.path, f.signedIn("root", auth.RoleAdmin, call.method, call.path, call.body))
	}
}

func TestReviewNeedsTheAccessRequests(t *testing.T) {
	data := store.New()
	request, err := data.CreateAccessRequest("someone", "someone@example.com", api.CreateAccessRequest{Reason: "I need to see the project", RequestedServices: []string{"projects"}})
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{store: &lookupStore{Repository: data, listErr: errLookup}}
	review := newTestRequest(http.MethodPatch, "/api/v1/admin/access-requests/"+request.ID, strings.NewReader(`{"status":"approved"}`))
	review.SetPathValue("id", request.ID)
	response := httptest.NewRecorder()
	server.reviewAccessRequest(response, review.WithContext(auth.WithPrincipal(review.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
	expectUnavailable(t, "review", response)
	if requests, _ := data.AccessRequests(); len(requests) != 1 || requests[0].Status != "pending" {
		t.Errorf("the request was reviewed without the caller's permission check: %+v", requests)
	}
}

// The policies a new member would receive must be known before the member is
// added.
func TestGroupPoliciesMustBeReadable(t *testing.T) {
	server := &Server{store: &lookupStore{Repository: store.New(), listErr: errLookup}}
	if _, err := server.groupPolicies("team"); !errors.Is(err, errLookup) {
		t.Errorf("group policies: %v, want the error", err)
	}
}
