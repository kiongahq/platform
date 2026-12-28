package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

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
	// documentsErr fails the reading of documents only.
	documentsErr error
	// beforeCreate runs after a token request was checked, before it is stored.
	beforeCreate func()
	// beforeChange runs after a profile change was requested, before the store
	// checks and writes it. changeErr fails the change.
	beforeChange func()
	changeErr    error
}

func (s *lookupStore) UpsertUserAccess(subject string, req api.UpsertUserAccessRequest, actor string, checks ...store.AccessCheck) (api.UserAccess, error) {
	if s.beforeChange != nil {
		s.beforeChange()
	}
	if s.changeErr != nil {
		return api.UserAccess{}, s.changeErr
	}
	return s.Repository.UpsertUserAccess(subject, req, actor, checks...)
}

func (s *lookupStore) DeleteUserAccess(subject, actor string, checks ...store.AccessCheck) error {
	if s.beforeChange != nil {
		s.beforeChange()
	}
	if s.changeErr != nil {
		return s.changeErr
	}
	return s.Repository.DeleteUserAccess(subject, actor, checks...)
}

func (s *lookupStore) DeleteLocalPassword(subject, actor string, checks ...store.AccessCheck) error {
	if s.beforeChange != nil {
		s.beforeChange()
	}
	if s.changeErr != nil {
		return s.changeErr
	}
	return s.Repository.DeleteLocalPassword(subject, actor, checks...)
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
	if s.documentsErr != nil {
		return nil, s.documentsErr
	}
	return s.Repository.ReadDocuments(kind)
}

func (s *lookupStore) ReadDocumentsTogether(kinds ...string) ([]store.Document, error) {
	if err := cmp.Or(s.listErr, s.documentsErr); err != nil {
		return nil, err
	}
	return s.Repository.ReadDocumentsTogether(kinds...)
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

// anyHash is the hash of "long-enough-password".
var anyHash = sync.OnceValue(func() string {
	hash, err := bcrypt.GenerateFromPassword([]byte("long-enough-password"), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return string(hash)
})

// password gives subject a password login.
func (f tokenFixture) password(subject string) {
	f.t.Helper()
	f.passwordHash(subject, anyHash())
}

func (f tokenFixture) passwordHash(subject, hash string) {
	f.t.Helper()
	if _, err := store.UpdateDoc(f.repository, store.LocalAccountKind, subject, func(store.LocalAccount, bool) (store.LocalAccount, error) {
		return store.LocalAccount{Subject: subject, PasswordHash: hash}, nil
	}, "test", "root"); err != nil {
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
// administrator counts as another one only while they have no profile: here
// they have one that restricts them.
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
		// The store trims the subject, so this is the same person.
		"demote with a padded name": func() *httptest.ResponseRecorder {
			return f.signedIn("operator", auth.RoleOperator, http.MethodPut, "/api/v1/admin/users/%20last-admin", `{"email":"last-admin@example.com","role":"viewer"}`)
		},
	}
	for name, change := range changes {
		for _, unreadable := range []bool{true, false} {
			lookup.changeErr = nil
			if unreadable {
				lookup.changeErr = errors.Join(store.ErrUnavailable, errLookup)
				expectUnavailable(t, name+" while the profiles are unreadable", change())
			} else if response := change(); response.Code != http.StatusConflict {
				t.Errorf("%s = %d, want 409: %s", name, response.Code, response.Body.String())
			}
			if access, err := f.repository.AccessFor("last-admin"); err != nil || access.Role != auth.RoleAdmin || access.Disabled {
				t.Fatalf("%s took the last administrator away: %+v %v", name, access, err)
			}
		}
	}
}

// Two administrators take each other's access away at the same moment. Both
// requests have passed every check on the caller before either change is
// made. One succeeds, the other is refused, and an administrator is left.
func TestAdministratorsRemovingEachOtherLeaveOne(t *testing.T) {
	const suspend, demote, remove = "suspend", "demote", "remove"
	for name, test := range map[string]struct {
		issuer string
		people [2]string
		// profiles says who has a stored administrator profile. The others
		// are administrators through their sign-in only.
		profiles [2]bool
	}{
		"both have profiles":                       {"https://idp.example.com", [2]string{"ada", "bea"}, [2]bool{true, true}},
		"bootstrap administrator and a profile":    {"", [2]string{"admin", "bea"}, [2]bool{false, true}},
		"identity provider and a profile":          {"https://idp.example.com", [2]string{"ida", "bea"}, [2]bool{false, true}},
		"both known to the identity provider only": {"https://idp.example.com", [2]string{"ida", "ivo"}, [2]bool{}},
	} {
		for _, actions := range [][2]string{{suspend, suspend}, {demote, demote}, {remove, remove}, {suspend, remove}, {demote, suspend}} {
			t.Run(name+"/"+actions[0]+" and "+actions[1], func(t *testing.T) {
				t.Setenv("OIDC_ISSUER", test.issuer)
				t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
				t.Setenv("KIONGA_LOCAL_ROLE", "")
				t.Setenv("KIONGA_LOCAL_LOGIN", "")
				for round := 0; round < 5; round++ {
					f, lookup := newLookupFixture(t)
					for i, person := range test.people {
						if test.profiles[i] {
							f.profile(person, auth.RoleAdmin, false)
							f.password(person)
						}
					}
					var arrived sync.WaitGroup
					arrived.Add(2)
					lookup.beforeChange = func() { arrived.Done(); arrived.Wait() }
					codes := make(chan int, 2)
					for i, person := range test.people {
						target, action := test.people[1-i], actions[i]
						if action == remove && !test.profiles[1-i] {
							action = suspend // there is no profile to remove
						}
						go func() {
							method, body := http.MethodPut, `{"role":"admin","disabled":true}`
							switch action {
							case demote:
								body = `{"role":"viewer"}`
							case remove:
								method, body = http.MethodDelete, ""
							}
							codes <- f.signedIn(person, auth.RoleAdmin, method, "/api/v1/admin/users/"+target, body).Code
						}()
					}
					done, refused := 0, 0
					for range test.people {
						switch code := <-codes; code {
						case http.StatusOK, http.StatusNoContent:
							done++
						case http.StatusForbidden, http.StatusConflict:
							refused++
						default:
							t.Errorf("unexpected status %d", code)
						}
					}
					left := 0
					for i, person := range test.people {
						access, err := f.repository.AccessFor(person)
						if err == nil && access.Role == auth.RoleAdmin && !access.Disabled || errors.Is(err, store.ErrNotFound) && !test.profiles[i] {
							left++
						}
					}
					if done != 1 || refused != 1 || left != 1 {
						t.Fatalf("round %d: %d done, %d refused, %d administrators left; want one of each", round, done, refused, left)
					}
				}
			})
		}
	}
}

// Who counts as an administrator that remains, and whose request is refused
// because their own access has changed.
func TestAdministratorCheckCounts(t *testing.T) {
	admin := func(subject string) api.UserAccess { return api.UserAccess{Subject: subject, Role: auth.RoleAdmin} }
	suspended := func(subject string) api.UserAccess {
		return api.UserAccess{Subject: subject, Role: auth.RoleAdmin, Disabled: true}
	}
	viewer := func(subject string) api.UserAccess { return api.UserAccess{Subject: subject, Role: auth.RoleViewer} }
	operator := func(subject string) api.UserAccess { return api.UserAccess{Subject: subject, Role: auth.RoleOperator} }
	stored := func(subject, role string) auth.Principal {
		return auth.Principal{Subject: subject, Roles: []string{role}, Provisioned: true}
	}
	directory := auth.Principal{Subject: "ida", Roles: []string{auth.RoleAdmin}}
	const sso, local, both = "sso", "local", "both"
	for name, test := range map[string]struct {
		signIn, localRole string
		caller            auth.Principal
		target            string
		profiles          []api.UserAccess
		grant             bool
		want              error
	}{
		"another administrator profile remains":      {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), admin("bea"), operator("olga")}, false, nil},
		"the caller's own profile remains":           {sso, "", stored("bea", auth.RoleAdmin), "ada", []api.UserAccess{admin("ada"), admin("bea")}, false, nil},
		"a suspended administrator does not remain":  {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), suspended("bea"), operator("olga")}, false, errLastAdmin},
		"an operator does not count":                 {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), operator("olga")}, false, errLastAdmin},
		"only the first record of a person counts":   {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), viewer("bea"), admin("bea"), operator("olga")}, false, errLastAdmin},
		"a calling directory administrator remains":  {sso, "", directory, "ada", []api.UserAccess{admin("ada")}, false, nil},
		"a directory operator does not":              {sso, "", auth.Principal{Subject: "ida", Roles: []string{auth.RoleOperator}}, "ada", []api.UserAccess{admin("ada")}, false, errLastAdmin},
		"no local sign-in, no bootstrap":             {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), operator("olga")}, false, errLastAdmin},
		"the bootstrap administrator remains":        {local, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), operator("olga")}, false, nil},
		"also next to single sign-on":                {both, "admin", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), operator("olga")}, false, nil},
		"a bootstrap viewer does not":                {local, "viewer", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), operator("olga")}, false, errLastAdmin},
		"a bootstrap with a profile goes by it":      {local, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{admin("ada"), viewer("admin"), operator("olga")}, false, errLastAdmin},
		"the bootstrap administrator is the last":    {local, "", stored("olga", auth.RoleOperator), "admin", []api.UserAccess{operator("olga")}, false, errLastAdmin},
		"without single sign-on they are nobody":     {local, "viewer", stored("olga", auth.RoleOperator), "new", []api.UserAccess{operator("olga")}, false, nil},
		"a person the directory may make one":        {sso, "", stored("olga", auth.RoleOperator), "ida", []api.UserAccess{operator("olga")}, false, errMaybeLastAdmin},
		"the same next to an administrator profile":  {sso, "", stored("olga", auth.RoleOperator), "ida", []api.UserAccess{admin("ada"), operator("olga")}, false, nil},
		"next to a suspended administrator":          {sso, "", stored("olga", auth.RoleOperator), "ida", []api.UserAccess{suspended("ada"), operator("olga")}, false, errMaybeLastAdmin},
		"next to the bootstrap administrator":        {both, "", stored("olga", auth.RoleOperator), "ida", []api.UserAccess{operator("olga")}, false, nil},
		"next to a calling directory administrator":  {sso, "", auth.Principal{Subject: "ivo", Roles: []string{auth.RoleAdmin}}, "ida", nil, false, nil},
		"a profile says they are not one":            {sso, "", stored("olga", auth.RoleOperator), "vic", []api.UserAccess{viewer("vic"), operator("olga")}, false, nil},
		"the caller was suspended":                   {sso, "", stored("bea", auth.RoleAdmin), "ada", []api.UserAccess{admin("ada"), suspended("bea"), admin("cleo")}, false, store.ErrAccessWithdrawn},
		"the caller was demoted":                     {sso, "", stored("bea", auth.RoleAdmin), "ada", []api.UserAccess{admin("ada"), viewer("bea"), admin("cleo")}, false, store.ErrAccessWithdrawn},
		"the caller was removed":                     {sso, "", stored("bea", auth.RoleAdmin), "ada", []api.UserAccess{admin("ada"), admin("cleo")}, false, store.ErrAccessWithdrawn},
		"a directory administrator was suspended":    {sso, "", directory, "ivo", []api.UserAccess{suspended("ida")}, false, store.ErrAccessWithdrawn},
		"a suspended caller cannot restore themself": {sso, "", stored("bea", auth.RoleAdmin), "bea", []api.UserAccess{admin("ada"), suspended("bea")}, true, store.ErrAccessWithdrawn},
		"granting needs no other administrator":      {sso, "", stored("olga", auth.RoleOperator), "ada", []api.UserAccess{operator("olga")}, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			issuer, login, password := "https://idp.example.com", "", ""
			if test.signIn == local {
				issuer = ""
			}
			if test.signIn == both {
				login, password = "true", "break-glass-password"
			}
			t.Setenv("OIDC_ISSUER", issuer)
			t.Setenv("KIONGA_LOCAL_LOGIN", login)
			t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
			t.Setenv("KIONGA_LOCAL_PASSWORD", password)
			t.Setenv("KIONGA_LOCAL_ROLE", test.localRole)
			if err := administratorCheck(profileChange{caller: test.caller, target: test.target, removes: !test.grant})(store.StoredProfiles{Access: test.profiles}); !errors.Is(err, test.want) || test.want == nil && err != nil {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
}

// An administrator decides on a person while that person signs up. The
// decision stands.
// An administrator without a profile is known only while they act. After they
// suspended the last administrator with one, nobody else may suspend them.
func TestLastKnownAdministratorIsKept(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("KIONGA_LOCAL_LOGIN", "")
	for name, body := range map[string]string{"suspend": `{"role":"admin","disabled":true}`, "demote": `{"role":"viewer"}`} {
		t.Run(name, func(t *testing.T) {
			f, _ := newLookupFixture(t)
			f.profile("ada", auth.RoleAdmin, false)
			f.profile("olga", auth.RoleOperator, false)
			put := func(caller, role, target, body string) *httptest.ResponseRecorder {
				return f.signedIn(caller, role, http.MethodPut, "/api/v1/admin/users/"+target, body)
			}
			if response := put("bea", auth.RoleAdmin, "ada", body); response.Code != http.StatusOK {
				t.Fatalf("a directory administrator on the last profile = %d: %s", response.Code, response.Body.String())
			}
			response := put("olga", auth.RoleOperator, "bea", body)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "last_admin") || !strings.Contains(response.Body.String(), "give someone an administrator profile first") {
				t.Errorf("an operator on the directory administrator = %d: %s", response.Code, response.Body.String())
			}
			if access, err := f.repository.AccessFor("bea"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("no administrator is left: %+v %v", access, err)
			}
			// The advice in the message works.
			if response := put("olga", auth.RoleOperator, "cleo", `{"role":"admin"}`); response.Code != http.StatusOK {
				t.Fatalf("a new administrator = %d: %s", response.Code, response.Body.String())
			}
			if response := put("olga", auth.RoleOperator, "bea", body); response.Code != http.StatusOK {
				t.Errorf("with another administrator = %d: %s", response.Code, response.Body.String())
			}
		})
	}
}

// Nobody may rely on a profile that does not decode, and nobody may take its
// owner for a person without a profile.
func TestUnreadableProfilesAreNotAdministrators(t *testing.T) {
	ada, olga := api.UserAccess{Subject: "ada", Role: auth.RoleAdmin}, api.UserAccess{Subject: "olga", Role: auth.RoleOperator}
	operator := auth.Principal{Subject: "olga", Roles: []string{auth.RoleOperator}, Provisioned: true}
	for name, test := range map[string]struct {
		login, password string
		caller          auth.Principal
		target          string
		unreadable      []string
		want            error
	}{
		"the bootstrap administrator":              {"true", "break-glass-password", operator, "ada", []string{"admin"}, errLastAdmin},
		"the bootstrap administrator, readable":    {"true", "break-glass-password", operator, "ada", nil, nil},
		"a bootstrap account that cannot sign in":  {"true", "", operator, "ada", nil, errLastAdmin},
		"somebody else":                            {"", "", operator, "ada", []string{"bea"}, errLastAdmin},
		"the person who is changed":                {"", "", operator, "bea", []string{"bea"}, store.ErrUnavailable},
		"a directory administrator who is calling": {"", "", auth.Principal{Subject: "ida", Roles: []string{auth.RoleAdmin}}, "ada", []string{"ida"}, store.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OIDC_ISSUER", "https://idp.example.com")
			t.Setenv("KIONGA_LOCAL_LOGIN", test.login)
			t.Setenv("KIONGA_LOCAL_PASSWORD", test.password)
			t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
			t.Setenv("KIONGA_LOCAL_ROLE", "")
			err := administratorCheck(profileChange{caller: test.caller, target: test.target, removes: true})(store.StoredProfiles{Access: []api.UserAccess{ada, olga}, Unreadable: test.unreadable})
			if !errors.Is(err, test.want) || test.want == nil && err != nil {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
}

// Without single sign-on an administrator who has no password cannot sign in,
// so they are not the one who remains. The bootstrap administrator signs in
// with the password from the settings.
func TestAdministratorsWhoCannotSignInDoNotRemain(t *testing.T) {
	profile := func(subject, role string) api.UserAccess { return api.UserAccess{Subject: subject, Role: role} }
	ada, bea, olga := profile("ada", auth.RoleAdmin), profile("bea", auth.RoleAdmin), profile("olga", auth.RoleOperator)
	admin, viewer := profile("admin", auth.RoleAdmin), profile("admin", auth.RoleViewer)
	suspended := profile("admin", auth.RoleAdmin)
	suspended.Disabled = true
	operator := auth.Principal{Subject: "olga", Roles: []string{auth.RoleOperator}, Provisioned: true}
	const idp = "https://idp.example.com"
	for name, test := range map[string]struct {
		issuer    string
		password  bool // the change removes the password, not the role
		target    string
		profiles  []api.UserAccess
		passwords []string
		want      error
	}{
		"password: the last login":                       {"", true, "ada", []api.UserAccess{ada, suspended, olga}, []string{"ada", "olga"}, errLastLogin},
		"password: the other one has none":               {"", true, "ada", []api.UserAccess{ada, bea, viewer, olga}, []string{"ada"}, errLastLogin},
		"password: the other one has one":                {"", true, "ada", []api.UserAccess{ada, bea, viewer, olga}, []string{"ada", "bea"}, nil},
		"password: the bootstrap administrator remains":  {"", true, "ada", []api.UserAccess{ada, olga}, []string{"ada"}, nil},
		"password: also with an administrator profile":   {"", true, "ada", []api.UserAccess{ada, admin, olga}, []string{"ada"}, nil},
		"password: of somebody else":                     {"", true, "olga", []api.UserAccess{ada, viewer, olga}, []string{"ada", "olga"}, nil},
		"password: of somebody without a profile":        {"", true, "eve", []api.UserAccess{ada, viewer, olga}, []string{"eve"}, nil},
		"password: a stored one of the bootstrap":        {"", true, "admin", []api.UserAccess{admin, olga}, []string{"admin"}, nil},
		"password: there is none":                        {"", true, "ada", []api.UserAccess{ada, viewer, olga}, nil, nil},
		"password: with single sign-on":                  {idp, true, "ada", []api.UserAccess{ada, olga}, []string{"ada"}, nil},
		"role: the other one has no password":            {"", false, "admin", []api.UserAccess{admin, ada, olga}, []string{"olga"}, errLastLogin},
		"role: the other one has a password":             {"", false, "admin", []api.UserAccess{admin, ada, olga}, []string{"ada"}, nil},
		"role: the bootstrap administrator remains":      {"", false, "ada", []api.UserAccess{admin, ada, olga}, []string{"ada"}, nil},
		"role: nobody else is one":                       {"", false, "ada", []api.UserAccess{viewer, ada, olga}, []string{"ada", "olga"}, errLastAdmin},
		"role: single sign-on needs no password":         {idp, false, "ada", []api.UserAccess{ada, bea, olga}, nil, nil},
		"role: neither had a password":                   {"", false, "ada", []api.UserAccess{viewer, ada, bea, olga}, nil, errLastLogin},
		"role: an administrator who could not sign in":   {"", false, "ada", []api.UserAccess{viewer, ada, bea, olga}, []string{"bea"}, nil},
		"role: a bootstrap without a profile, no login":  {"", false, "admin", []api.UserAccess{ada, olga}, nil, errLastLogin},
		"role: a bootstrap without a profile, one login": {"", false, "admin", []api.UserAccess{ada, olga}, []string{"ada"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OIDC_ISSUER", test.issuer)
			t.Setenv("KIONGA_LOCAL_LOGIN", "")
			t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
			t.Setenv("KIONGA_LOCAL_PASSWORD", "")
			t.Setenv("KIONGA_LOCAL_ROLE", "")
			err := administratorCheck(profileChange{caller: operator, target: test.target, removes: !test.password, removesPassword: test.password})(store.StoredProfiles{Access: test.profiles, Passwords: test.passwords})
			if !errors.Is(err, test.want) || test.want == nil && err != nil {
				t.Errorf("got %v, want %v", err, test.want)
			}
		})
	}
	t.Setenv("OIDC_ISSUER", "")
	withdrawn := auth.Principal{Subject: "bea", Roles: []string{auth.RoleAdmin}, Provisioned: true}
	if err := administratorCheck(profileChange{caller: withdrawn, target: "olga", removesPassword: true})(store.StoredProfiles{Access: []api.UserAccess{ada, olga}}); !errors.Is(err, store.ErrAccessWithdrawn) {
		t.Errorf("a removed administrator removes a password: %v", err)
	}
}

// The bootstrap account is suspended and the password of the other
// administrator removed, one after the other and at the same moment. Somebody
// who can sign in as an administrator is always left.
func TestLastAdministratorLoginIsKept(t *testing.T) {
	const change = "/api/v1/admin/users/"
	type step struct{ method, path, body string }
	suspend := step{http.MethodPut, change + "admin", `{"role":"admin","disabled":true}`}
	remove := step{http.MethodDelete, change + "ada/local-password", ""}
	setup := func(t *testing.T, issuer string) (tokenFixture, *lookupStore, func(string, step) *httptest.ResponseRecorder) {
		t.Setenv("OIDC_ISSUER", issuer)
		t.Setenv("KIONGA_LOCAL_LOGIN", "true")
		t.Setenv("KIONGA_LOCAL_USERNAME", "admin")
		t.Setenv("KIONGA_LOCAL_PASSWORD", "")
		t.Setenv("KIONGA_LOCAL_ROLE", "")
		f, lookup := newLookupFixture(t)
		f.profile("admin", auth.RoleAdmin, false)
		f.profile("ada", auth.RoleAdmin, false)
		f.profile("bea", auth.RoleAdmin, false)
		f.profile("olga", auth.RoleOperator, false)
		f.password("ada")
		f.password("olga")
		return f, lookup, func(caller string, s step) *httptest.ResponseRecorder {
			return f.signedIn(caller, auth.RoleUser, s.method, s.path, s.body)
		}
	}
	refused := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		if body := response.Body.String(); response.Code != http.StatusConflict || !strings.Contains(body, "last_admin") || !strings.Contains(body, "another administrator has a local password") {
			t.Errorf("the second change = %d: %s", response.Code, body)
		}
	}
	for name, steps := range map[string][2]step{"suspend, then remove": {suspend, remove}, "remove, then suspend": {remove, suspend}} {
		for _, caller := range []string{"ada", "olga"} {
			t.Run(name+" by "+caller, func(t *testing.T) {
				f, _, do := setup(t, "")
				if response := do(caller, steps[0]); response.Code >= 300 {
					t.Fatalf("the first change = %d: %s", response.Code, response.Body.String())
				}
				refused(t, do(caller, steps[1]))
				access, err := f.repository.AccessFor("admin")
				if err != nil || access.Disabled && !store.LocalAccountExists(f.repository, "ada") {
					t.Errorf("no administrator can sign in: %+v %v", access, err)
				}
				// The advice in the message works.
				if response := do(caller, step{http.MethodPut, change + "bea/local-password", `{"password":"a-long-enough-password"}`}); response.Code != http.StatusOK {
					t.Fatalf("set a password = %d: %s", response.Code, response.Body.String())
				}
				if response := do(caller, steps[1]); response.Code >= 300 {
					t.Errorf("with another login = %d: %s", response.Code, response.Body.String())
				}
			})
		}
	}
	// Nobody signs in with a hash that cannot be verified.
	for name, broken := range map[string]string{
		"the other password is broken":           "x",
		"the other password has a damaged end":   anyHash()[:59] + "B",
		"the other password is one letter short": anyHash()[:59],
	} {
		t.Run(name, func(t *testing.T) {
			f, _, do := setup(t, "")
			f.passwordHash("ada", broken)
			if store.VerifyLocalPassword(f.repository, "ada", "long-enough-password") {
				t.Fatal("a broken hash signs in")
			}
			refused(t, do("olga", suspend))
			if access, err := f.repository.AccessFor("admin"); err != nil || access.Disabled {
				t.Errorf("the bootstrap administrator is gone: %+v %v", access, err)
			}
			f.password("ada")
			if response := do("olga", suspend); response.Code != http.StatusOK {
				t.Errorf("with a password that works = %d: %s", response.Code, response.Body.String())
			}
		})
	}
	t.Run("at the same moment", func(t *testing.T) {
		for range 10 {
			f, lookup, do := setup(t, "")
			var arrived sync.WaitGroup
			arrived.Add(2)
			lookup.beforeChange = func() { arrived.Done(); arrived.Wait() }
			codes := make(chan int, 2)
			for _, s := range []step{suspend, remove} {
				go func() { codes <- do("olga", s).Code }()
			}
			first, second := <-codes, <-codes
			if (first == http.StatusConflict) == (second == http.StatusConflict) {
				t.Fatalf("%d and %d, want one refusal", first, second)
			}
			if access, err := f.repository.AccessFor("admin"); err != nil || access.Disabled && !store.LocalAccountExists(f.repository, "ada") {
				t.Fatalf("no administrator can sign in: %+v %v", access, err)
			}
		}
	})
	t.Run("other passwords can go", func(t *testing.T) {
		f, _, do := setup(t, "")
		for _, person := range []string{"olga", "ada"} { // the bootstrap administrator remains
			if response := do("ada", step{http.MethodDelete, change + person + "/local-password", ""}); response.Code != http.StatusNoContent || store.LocalAccountExists(f.repository, person) {
				t.Errorf("%s = %d: %s", person, response.Code, response.Body.String())
			}
		}
		if response := do("ada", remove); response.Code != http.StatusNotFound {
			t.Errorf("a missing password = %d: %s", response.Code, response.Body.String())
		}
	})
	t.Run("single sign-on", func(t *testing.T) {
		f, _, do := setup(t, "https://idp.example.com")
		for _, s := range []step{suspend, {http.MethodDelete, change + "bea", ""}, remove} {
			if response := do("ada", s); response.Code >= 300 {
				t.Errorf("%s %s = %d: %s", s.method, s.path, response.Code, response.Body.String())
			}
		}
		if store.LocalAccountExists(f.repository, "ada") {
			t.Error("the password is still there")
		}
	})
	t.Run("the store fails", func(t *testing.T) {
		f, lookup, do := setup(t, "")
		lookup.changeErr = errors.Join(store.ErrUnavailable, errLookup)
		expectUnavailable(t, "remove a password", do("ada", remove))
		if !store.LocalAccountExists(f.repository, "ada") {
			t.Error("the password is gone")
		}
	})
}

// An attachment is stored under the canonical subject, so the list finds it
// with the spelling that made it.
func TestAttachmentsAreFoundWithTheSpellingThatMadeThem(t *testing.T) {
	f, _ := newLookupFixture(t)
	f.profile("ada", auth.RoleViewer, false)
	f.profile("bea", auth.RoleViewer, false)
	if _, err := store.CreatePolicy(f.repository, policy.Policy{ID: "read-demo", Name: "Read demo", Statements: []policy.Statement{{Effect: policy.Allow, Actions: []string{policy.PipelineRead}, Resources: []string{"*"}}}}, "root"); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/admin/iam/attachments"
	for _, subject := range []string{" ada ", "bea"} {
		if response := f.signedIn("root", auth.RoleAdmin, http.MethodPost, path, `{"policy_id":" read-demo ","principal_type":"user","principal_id":"`+subject+`"}`); response.Code != http.StatusCreated {
			t.Fatalf("attach = %d: %s", response.Code, response.Body.String())
		}
	}
	for query, want := range map[string]int{
		"principal_type=user&principal_id=%20ada%20": 1, "principal_id=ada": 1, "principal_id=%20bea": 1, "policy_id=%20read-demo%20": 2, "": 2,
		"principal_type=group&principal_id=%20ada%20": 0, "principal_id=a%20da": 0, "policy_id=other": 0,
	} {
		response := f.signedIn("root", auth.RoleAdmin, http.MethodGet, path+"?"+query, "")
		if page := decodeBody[api.Page[store.PolicyAttachment]](t, response); response.Code != http.StatusOK || page.Total != want || len(page.Items) != want {
			t.Errorf("%q finds %+v, want %d", query, page, want)
		}
	}
}

// Every route about one person means the person that the store changes.
func TestAdministrationUsesTheStoredSpelling(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "")
	f, _ := newLookupFixture(t)
	f.profile("ada", auth.RoleAdmin, false)
	f.profile("bea", auth.RoleAdmin, false)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		return f.signedIn("ada", auth.RoleAdmin, method, "/api/v1/admin/users/"+path, body)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"demote themself": call(http.MethodPut, "%20ada%20", `{"role":"viewer"}`),
		"remove themself": call(http.MethodDelete, "%20ada%20", ""),
	} {
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s = %d: %s", name, response.Code, response.Body.String())
		}
	}
	if response := call(http.MethodPut, "%20bea/local-password", `{"password":"a-long-enough-password"}`); response.Code != http.StatusOK || !store.LocalAccountExists(f.repository, "bea") {
		t.Errorf("set a password = %d: %s", response.Code, response.Body.String())
	}
	if response := call(http.MethodDelete, "bea%20/local-password", ""); response.Code != http.StatusNoContent || store.LocalAccountExists(f.repository, "bea") {
		t.Errorf("remove a password = %d: %s", response.Code, response.Body.String())
	}
	if response := call(http.MethodDelete, "%20bea", ""); response.Code != http.StatusNoContent {
		t.Errorf("remove a profile = %d: %s", response.Code, response.Body.String())
	}
	if _, err := f.repository.AccessFor("bea"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the profile is still there: %v", err)
	}
	t.Setenv("KIONGA_LOCAL_USERNAME", " root ")
	if name := bootstrapUsername(); name != "root" {
		t.Errorf("the bootstrap administrator is called %q", name)
	}
}

// The store writes a profile without surrounding spaces. Signing up as
// " ada " must not write over the profile of ada, or make one for them.
func TestSignupDoesNotWriteAnotherPersonsProfile(t *testing.T) {
	for _, mode := range []string{"open", "approval"} {
		for _, exists := range []bool{true, false} {
			data := store.New()
			if exists {
				if _, err := data.UpsertUserAccess("ada", api.UpsertUserAccessRequest{Role: auth.RoleAdmin}, "root"); err != nil {
					t.Fatal(err)
				}
			}
			person := newcomer("github")
			person.Subject = " ada "
			if outcome, err := mustPolicy(t, mode, "").SignUp(data, person); outcome != SignupSkipped || err == nil {
				t.Errorf("%s sign-up = %s, %v; want it skipped with an error", mode, outcome, err)
			}
			access, err := data.AccessFor("ada")
			if exists && (err != nil || access.Role != auth.RoleAdmin) || !exists && !errors.Is(err, store.ErrNotFound) {
				t.Errorf("%s sign-up changed another person's profile: %+v %v", mode, access, err)
			}
			if requests, err := data.AccessRequests(); err != nil || len(requests) != 0 {
				t.Errorf("%s sign-up asked for access: %+v %v", mode, requests, err)
			}
		}
	}
}

// Open sign-up goes on when the gateway knows no administrator: the sign-in
// has just said that this person is none.
func TestSignupDoesNotNeedAKnownAdministrator(t *testing.T) {
	t.Setenv("OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("KIONGA_LOCAL_LOGIN", "true")
	t.Setenv("KIONGA_LOCAL_PASSWORD", "break-glass-password")
	t.Setenv("KIONGA_LOCAL_ROLE", "")
	person := newcomer("github")
	t.Setenv("KIONGA_LOCAL_USERNAME", person.Subject)
	if outcome, err := mustPolicy(t, "open", "").SignUp(store.New(), person); outcome != SignupSkipped || !errors.Is(err, errLastAdmin) {
		t.Errorf("sign-up over the bootstrap administrator = %s, %v", outcome, err)
	}
	t.Setenv("KIONGA_LOCAL_LOGIN", "")
	if outcome, err := mustPolicy(t, "open", "").SignUp(store.New(), person); outcome != SignupProvisioned || err != nil {
		t.Errorf("sign-up without a known administrator = %s, %v", outcome, err)
	}
}

func TestSignupDoesNotReplaceAProfileMadeMeanwhile(t *testing.T) {
	subject := newcomer("github").Subject
	for name, decision := range map[string]api.UpsertUserAccessRequest{"administrator": {Role: auth.RoleAdmin}, "suspended": {Role: auth.RoleUser, Disabled: true}} {
		data := store.New()
		lookup := &lookupStore{Repository: data}
		lookup.beforeChange = func() {
			if _, err := data.UpsertUserAccess(subject, decision, "admin"); err != nil {
				t.Error(err)
			}
		}
		if outcome, err := mustPolicy(t, "open", "").SignUp(lookup, newcomer("github")); err != nil || outcome != SignupSkipped {
			t.Errorf("%s: sign-up = %s, %v; want skipped", name, outcome, err)
		}
		if access, err := data.AccessFor(subject); err != nil || access.Role != decision.Role || access.Disabled != decision.Disabled {
			t.Errorf("%s: sign-up replaced the profile: %+v %v", name, access, err)
		}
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
