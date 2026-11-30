package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

type functionSSOHarness struct {
	*kubeHarness
	router   http.Handler
	repo     *store.Store
	received chan *http.Request
}

// newFunctionSSOHarness deploys the function reports (visibility sso) in
// prj-demo through the API and plays the operator: status.internalURL points
// at a test server, as it does for a function scaled on CPU.
//
// carol may use functions in prj-demo, dave only applications in prj-demo,
// erin functions in prj-other.
func newFunctionSSOHarness(t *testing.T) *functionSSOHarness {
	t.Helper()
	harness := newKubeHarness(t)
	t.Setenv("KIONGA_ALLOWED_ORIGIN", "https://console.example.com")
	repo := store.New()
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	harness.server = New(repo, static)
	for subject, access := range map[string]api.UpsertUserAccessRequest{
		"carol": {Services: []string{"functions"}, ProjectIDs: []string{"prj-demo"}},
		"dave":  {Services: []string{"applications"}, ProjectIDs: []string{"prj-demo"}},
		"erin":  {Services: []string{"functions"}, ProjectIDs: []string{"prj-other"}},
	} {
		access.Email, access.Role = subject+"@example.com", "user"
		if _, err := repo.UpsertUserAccess(subject, access, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	if deployed := harness.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"reports","image":"registry/reports:1","visibility":"sso","scaling":{"metric":"cpu","target":70},"replicas":{"min":1,"max":2}}`); deployed.Code != http.StatusAccepted {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	received := make(chan *http.Request, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Clone(context.Background())
		_, _ = w.Write([]byte("reports says hello"))
	}))
	t.Cleanup(upstream.Close)
	harness.setStatus(t, functionsGVR, "reports", map[string]any{"phase": "Ready", "internalURL": upstream.URL})
	return &functionSSOHarness{kubeHarness: harness, router: ApplicationHostRouter(harness.server, repo), repo: repo, received: received}
}

func (h *functionSSOHarness) get(target string, principal *auth.Principal, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	if principal != nil {
		request = request.WithContext(auth.WithPrincipal(request.Context(), *principal))
	}
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, request)
	return recorder
}

func (h *functionSSOHarness) nothingReachedTheFunction(t *testing.T) {
	t.Helper()
	select {
	case <-h.received:
		t.Fatal("a refused request reached the function")
	default:
	}
}

func user(subject string) *auth.Principal {
	return &auth.Principal{Subject: subject, Roles: []string{auth.RoleUser}}
}

// signInToFunction runs the console handoff and the ticket redemption and
// returns the session cookie.
func (h *functionSSOHarness) signInToFunction(t *testing.T, who *auth.Principal, next string) *http.Cookie {
	t.Helper()
	handoff := h.get("https://console.example.com/functions/reports/sso?next="+url.QueryEscape(next), who)
	location, _ := url.Parse(handoff.Header().Get("Location"))
	if handoff.Code != http.StatusFound || location == nil || location.Host != "reports.apps.example.com" || location.Path != "/_kionga/sso" || location.Query().Get("ticket") == "" {
		t.Fatalf("handoff: %d %s", handoff.Code, handoff.Header().Get("Location"))
	}
	redeemed := h.get("http://reports.apps.example.com"+location.RequestURI(), nil)
	cookies := redeemed.Result().Cookies()
	if redeemed.Code != http.StatusSeeOther || redeemed.Header().Get("Location") != next || len(cookies) != 1 || cookies[0].Name != appSessionCookie || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("redeem: %d %s %v", redeemed.Code, redeemed.Header().Get("Location"), cookies)
	}
	return cookies[0]
}

// A function deployed with visibility sso is served at its host through the
// same sign-in as an application.
func TestFunctionSignInRedirectsAndProxies(t *testing.T) {
	h := newFunctionSSOHarness(t)

	first := h.get("http://reports.apps.example.com/daily?day=3", nil)
	if first.Code != http.StatusFound || first.Header().Get("Location") != "https://console.example.com/functions/reports/sso?next=%2Fdaily%3Fday%3D3" {
		t.Fatalf("unauthenticated function request: %d %s", first.Code, first.Header().Get("Location"))
	}
	signedOut := h.get("https://console.example.com/functions/reports/sso?next=%2Fdaily", nil)
	if signedOut.Code != http.StatusFound || signedOut.Header().Get("Location") != "/auth/login?return_to="+url.QueryEscape("/functions/reports/sso?next=%2Fdaily") {
		t.Fatalf("signed-out console: %d %s", signedOut.Code, signedOut.Header().Get("Location"))
	}

	session := h.signInToFunction(t, user("carol"), "/daily?day=3")
	proxied := h.get("http://reports.apps.example.com/daily", nil, session, &http.Cookie{Name: "theirs", Value: "kept"})
	if proxied.Code != http.StatusOK || proxied.Body.String() != "reports says hello" {
		t.Fatalf("proxy: %d %s", proxied.Code, proxied.Body.String())
	}
	seen := <-h.received
	if seen.Header.Get("X-Kionga-Subject") != "carol" || seen.URL.Path != "/daily" || seen.Header.Get("Cookie") != "theirs=kept" {
		t.Fatalf("function saw: %v %s", seen.Header, seen.URL)
	}

	// Revoking access applies on the next request.
	if _, err := h.repo.UpsertUserAccess("carol", api.UpsertUserAccessRequest{Email: "carol@example.com", Role: "user", Services: []string{"functions"}, ProjectIDs: []string{"prj-demo"}, Disabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if revoked := h.get("http://reports.apps.example.com/daily", nil, session); revoked.Code != http.StatusForbidden {
		t.Fatalf("suspended user: %d", revoked.Code)
	}
	h.nothingReachedTheFunction(t)
}

// Who may reach an sso function: the functions service and the function's
// project, as the API decides for the function itself.
func TestFunctionSignInNeedsFunctionsServiceAndProject(t *testing.T) {
	h := newFunctionSSOHarness(t)
	for _, who := range []string{"dave", "erin"} {
		if denied := h.get("https://console.example.com/functions/reports/sso", user(who)); denied.Code != http.StatusForbidden {
			t.Fatalf("%s console handoff: %d", who, denied.Code)
		}
		forged := signAppToken(appToken{Kind: "session", Workload: workloadFunction, App: "reports", Subject: who, Expires: 1 << 40})
		if denied := h.get("http://reports.apps.example.com/", nil, &http.Cookie{Name: appSessionCookie, Value: forged}); denied.Code != http.StatusForbidden {
			t.Fatalf("%s session at the function host: %d", who, denied.Code)
		}
	}
	// An identity-provider administrator without a profile passes.
	session := h.signInToFunction(t, &auth.Principal{Subject: "idp-admin", Roles: []string{auth.RoleAdmin}}, "/")
	if proxied := h.get("http://reports.apps.example.com/", nil, session); proxied.Code != http.StatusOK {
		t.Fatalf("admin proxy: %d", proxied.Code)
	}
	<-h.received
	h.nothingReachedTheFunction(t)
}

// Internal and public functions are never served by the gateway, and the
// console route for one kind never hands out a ticket for the other.
func TestFunctionHostsServeOnlySSOFunctions(t *testing.T) {
	h := newFunctionSSOHarness(t)
	for _, visibility := range []string{"internal", "public"} {
		name := "fn-" + visibility
		if deployed := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"`+name+`","image":"registry/x:1","visibility":"`+visibility+`"}`); deployed.Code != http.StatusAccepted {
			t.Fatalf("deploy %s: %d %s", name, deployed.Code, deployed.Body.String())
		}
		if got := h.get("http://"+name+".apps.example.com/", nil); got.Code != http.StatusNotFound {
			t.Fatalf("%s host: %d", visibility, got.Code)
		}
		if got := h.get("https://console.example.com/functions/"+name+"/sso", user("carol")); got.Code != http.StatusNotFound {
			t.Fatalf("%s console route: %d", visibility, got.Code)
		}
	}
	if got := h.get("https://console.example.com/applications/reports/sso", user("carol")); got.Code != http.StatusNotFound {
		t.Fatalf("application route for a function: %d", got.Code)
	}
	h.nothingReachedTheFunction(t)
}

// Tickets and sessions name the kind of workload. Application tokens keep
// their old form (no kind), so sessions issued before the upgrade stay valid
// on applications and are refused on functions.
func TestWorkloadTokensAreBoundToTheirKind(t *testing.T) {
	h := newFunctionSSOHarness(t)
	appSession := signAppToken(appToken{Kind: "session", App: "reports", Subject: "carol", Expires: 1 << 40})
	if refused := h.get("http://reports.apps.example.com/", nil, &http.Cookie{Name: appSessionCookie, Value: appSession}); refused.Code != http.StatusFound {
		t.Fatalf("an application session at a function host: %d", refused.Code)
	}
	appTicket := signAppToken(appToken{Kind: "ticket", ID: "app-ticket", App: "reports", Subject: "carol", Next: "/", Expires: 1 << 40})
	if refused := h.get("http://reports.apps.example.com/_kionga/sso?ticket="+url.QueryEscape(appTicket), nil); refused.Code != http.StatusUnauthorized {
		t.Fatalf("an application ticket at a function host: %d", refused.Code)
	}
	h.nothingReachedTheFunction(t)

	if _, err := verifyWorkloadToken(appSession, "session", workloadApplication, "reports", time.Now()); err != nil {
		t.Fatalf("an application session without a kind must stay valid: %v", err)
	}
	functionSession := signAppToken(appToken{Kind: "session", Workload: workloadFunction, App: "billing", Subject: "carol", Expires: 1 << 40})
	if _, err := verifyAppToken(functionSession, "session", "billing", time.Now()); err == nil {
		t.Fatal("a function session was accepted for an application of the same name")
	}
	for _, kind := range []string{"Function", "agent", "application"} {
		odd := signAppToken(appToken{Kind: "session", Workload: kind, App: "billing", Subject: "carol", Expires: 1 << 40})
		if _, err := verifyAppToken(odd, "session", "billing", time.Now()); err == nil && kind != "application" {
			t.Fatalf("a %q session was accepted for an application", kind)
		}
	}
}

// One name, one host. A function never takes an application's name or the
// reverse, and a name that both already carry (records from before this
// rule) is served as neither.
func TestFunctionAndApplicationNamesNeverShareAHost(t *testing.T) {
	h := newFunctionSSOHarness(t)

	if created := h.do(t, http.MethodPost, "/api/v1/applications", createAppBody("prj-demo", "")); created.Code != http.StatusCreated {
		t.Fatalf("create application: %d %s", created.Code, created.Body.String())
	}
	if taken := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"billing","image":"registry/x:1","visibility":"sso"}`); taken.Code != http.StatusConflict {
		t.Fatalf("function with an application's name: %d %s", taken.Code, taken.Body.String())
	}
	if _, err := h.dynamic.Resource(functionsGVR).Namespace(testNamespace).Get(context.Background(), "billing", metav1.GetOptions{}); err == nil {
		t.Fatal("a refused function deploy still created its KiongaFunction")
	}
	reports := strings.Replace(createAppBody("prj-demo", ""), `"name":"billing"`, `"name":"reports"`, 1)
	if taken := h.do(t, http.MethodPost, "/api/v1/applications", reports); taken.Code != http.StatusConflict {
		t.Fatalf("application with a function's name: %d %s", taken.Code, taken.Body.String())
	}
	if got := h.get("http://reports.apps.example.com/", nil); got.Code != http.StatusFound || got.Header().Get("Location") != "https://console.example.com/functions/reports/sso?next=%2F" {
		t.Fatalf("function host after the refused application: %d %s", got.Code, got.Header().Get("Location"))
	}

	// Both records exist (written before the rule): fail closed on both
	// routes and at the host, whatever the caller holds.
	if _, err := store.SaveApplication(h.repo, normalizedApplication(t, "reports"), true, "admin", "apps.example.com", "test"); err != nil {
		t.Fatal(err)
	}
	session := signAppToken(appToken{Kind: "session", Workload: workloadFunction, App: "reports", Subject: "carol", Expires: 1 << 40})
	if got := h.get("http://reports.apps.example.com/", nil, &http.Cookie{Name: appSessionCookie, Value: session}); got.Code != http.StatusConflict {
		t.Fatalf("ambiguous host: %d", got.Code)
	}
	for _, route := range []string{"/functions/reports/sso", "/applications/reports/sso"} {
		if got := h.get("https://console.example.com"+route, &auth.Principal{Subject: "idp-admin", Roles: []string{auth.RoleAdmin}}); got.Code != http.StatusConflict {
			t.Fatalf("ambiguous console route %s: %d", route, got.Code)
		}
	}
	h.nothingReachedTheFunction(t)
}

// normalizedApplication is the request the API would store for name.
func normalizedApplication(t *testing.T, name string) api.ApplicationRequest {
	t.Helper()
	req := api.ApplicationRequest{Name: name, ProjectID: "prj-demo", Image: "registry/x:1", Visibility: "sso"}
	if err := api.NormalizeApplicationRequest(&req); err != nil {
		t.Fatal(err)
	}
	return req
}

// unreadableApplications is a store that cannot read application records.
type unreadableApplications struct{ store.Repository }

func (u unreadableApplications) GetDocument(kind, id string) (json.RawMessage, error) {
	if kind == store.ApplicationKind {
		return nil, errors.New("connection refused")
	}
	return u.Repository.GetDocument(kind, id)
}

// A store failure reading applications is never taken for "no application":
// the host answers 503 and does not fall through to a function of the name.
func TestFunctionHostFailsClosedWhenApplicationsCannotBeRead(t *testing.T) {
	h := newFunctionSSOHarness(t)
	router := ApplicationHostRouter(http.NotFoundHandler(), unreadableApplications{h.repo})
	session := signAppToken(appToken{Kind: "session", Workload: workloadFunction, App: "reports", Subject: "carol", Expires: 1 << 40})
	request := httptest.NewRequest(http.MethodGet, "http://reports.apps.example.com/", nil)
	request.AddCookie(&http.Cookie{Name: appSessionCookie, Value: session})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("store down: %d", recorder.Code)
	}
	h.nothingReachedTheFunction(t)
}

// unreadableFunctions is a store that cannot read function records.
type unreadableFunctions struct{ store.Repository }

func (unreadableFunctions) Function(string) (api.Function, error) {
	return api.Function{}, errors.New("connection refused")
}

// A store failure reading functions is never taken for "no function": an sso
// application of the name is not served past an unseen function.
func TestApplicationHostFailsClosedWhenFunctionsCannotBeRead(t *testing.T) {
	h := newSSOHarness(t)
	router := ApplicationHostRouter(http.NotFoundHandler(), unreadableFunctions{h.repo})
	session := signAppToken(appToken{Kind: "session", App: "billing", Subject: "alice", Expires: 1 << 40})
	request := httptest.NewRequest(http.MethodGet, "http://billing.apps.example.com/", nil)
	request.AddCookie(&http.Cookie{Name: appSessionCookie, Value: session})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("function store down: %d", recorder.Code)
	}
	select {
	case <-h.received:
		t.Fatal("the application was served past an unreadable function store")
	default:
	}
}

// racingApplication plays a concurrent application create that lands between
// a function deploy's first name check and its save.
type racingApplication struct {
	*store.Store
	t *testing.T
}

func (r racingApplication) UpsertFunction(req api.DeployFunctionRequest, owner, actor string) (api.Function, error) {
	if _, err := store.SaveApplication(r.Store, normalizedApplication(r.t, req.Name), true, "admin", "apps.example.com", "race"); err != nil {
		r.t.Fatal(err)
	}
	return r.Store.UpsertFunction(req, owner, actor)
}

// racingFunction plays a concurrent function deploy that lands between an
// application create's first name check and its save.
type racingFunction struct {
	*store.Store
	t    *testing.T
	once *bool
}

func (r racingFunction) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if kind == store.ApplicationKind && !*r.once {
		*r.once = true
		if _, err := r.Store.UpsertFunction(api.DeployFunctionRequest{ProjectID: "prj-demo", Name: id, Image: "registry/x:1", Visibility: "sso"}, "admin", "race"); err != nil {
			r.t.Fatal(err)
		}
	}
	return r.Store.UpdateDocument(kind, id, fn, action, actor)
}

// Two deploys of different kinds racing for one name never both stay: the
// one that saves second sees the other in its check after the save, removes
// its resource and record, and answers 409.
func TestNameRaceBetweenKindsLeavesOneWorkload(t *testing.T) {
	t.Run("function deploy loses to an application", func(t *testing.T) {
		harness := newKubeHarness(t)
		repo := store.New()
		harness.server = New(racingApplication{repo, t}, nil)
		if got := harness.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"ledger","image":"registry/x:1","visibility":"sso"}`); got.Code != http.StatusConflict {
			t.Fatalf("racing function deploy: %d %s", got.Code, got.Body.String())
		}
		if _, err := repo.Function("ledger"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the function record stayed: %v", err)
		}
		if _, err := harness.dynamic.Resource(functionsGVR).Namespace(testNamespace).Get(context.Background(), "ledger", metav1.GetOptions{}); err == nil {
			t.Fatal("the KiongaFunction stayed")
		}
		if _, err := store.GetApplication(repo, "ledger"); err != nil {
			t.Fatalf("the application must stay: %v", err)
		}
	})
	t.Run("application create loses to a function", func(t *testing.T) {
		harness := newKubeHarness(t)
		repo := store.New()
		once := false
		harness.server = New(racingFunction{repo, t, &once}, nil)
		if got := harness.do(t, http.MethodPost, "/api/v1/applications", createAppBody("prj-demo", "")); got.Code != http.StatusConflict {
			t.Fatalf("racing application create: %d %s", got.Code, got.Body.String())
		}
		if _, err := store.GetApplication(repo, "billing"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("the application record stayed: %v", err)
		}
		if _, err := harness.dynamic.Resource(applicationsGVR).Namespace(testNamespace).Get(context.Background(), "billing", metav1.GetOptions{}); err == nil {
			t.Fatal("the KiongaApplication stayed")
		}
		if _, err := repo.Function("billing"); err != nil {
			t.Fatalf("the function must stay: %v", err)
		}
	})
}

// A function with a host follows the application host rules; an internal
// function keeps the wider function name rules.
func TestFunctionsWithAHostFollowHostNameRules(t *testing.T) {
	h := newFunctionSSOHarness(t)
	for _, visibility := range []string{"sso", "public"} {
		for _, name := range []string{"1reports", "api", "workbench-x"} {
			if got := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"`+name+`","image":"registry/x:1","visibility":"`+visibility+`"}`); got.Code != http.StatusBadRequest {
				t.Fatalf("%s function %q: %d %s", visibility, name, got.Code, got.Body.String())
			}
		}
	}
	t.Setenv("KIONGA_ALLOWED_ORIGIN", "https://ops.apps.example.com")
	if got := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"ops","image":"registry/x:1","visibility":"sso"}`); got.Code != http.StatusBadRequest {
		t.Fatalf("function on the console host: %d", got.Code)
	}
	if got := h.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"1reports","image":"registry/x:1"}`); got.Code != http.StatusAccepted {
		t.Fatalf("internal function with a digit first: %d %s", got.Code, got.Body.String())
	}
}

// unreadableProfiles is a store that cannot read access profiles.
type unreadableProfiles struct{ store.Repository }

func (unreadableProfiles) AccessFor(string) (api.UserAccess, error) {
	return api.UserAccess{}, errors.New("connection refused")
}

// A profile that cannot be read denies: the roles a session carries never
// stand in for it, so an administrator suspended in the store stays out.
func TestSignInDeniesWhenTheProfileCannotBeRead(t *testing.T) {
	h := newFunctionSSOHarness(t)
	router := ApplicationHostRouter(http.NotFoundHandler(), unreadableProfiles{h.repo})
	session := signAppToken(appToken{Kind: "session", Workload: workloadFunction, App: "reports", Subject: "suspended-admin", Roles: []string{auth.RoleAdmin}, Expires: 1 << 40})
	request := httptest.NewRequest(http.MethodGet, "http://reports.apps.example.com/", nil)
	request.AddCookie(&http.Cookie{Name: appSessionCookie, Value: session})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("profile store down: %d", recorder.Code)
	}
	h.nothingReachedTheFunction(t)
}

// unreadableFunctionRecords fails the function read a deploy makes before it
// applies anything.
type unreadableFunctionRecords struct{ *store.Store }

func (unreadableFunctionRecords) Function(string) (api.Function, error) {
	return api.Function{}, errors.New("connection refused")
}

// A function deploy that cannot tell whether its name is new answers 503
// and applies nothing, so the check after the save is never skipped.
func TestFunctionDeployFailsClosedWhenFunctionsCannotBeRead(t *testing.T) {
	harness := newKubeHarness(t)
	harness.server = New(unreadableFunctionRecords{store.New()}, nil)
	if got := harness.do(t, http.MethodPost, "/api/v1/functions", `{"project_id":"prj-demo","name":"ledger","image":"registry/x:1","visibility":"sso"}`); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("function store down: %d %s", got.Code, got.Body.String())
	}
	if _, err := harness.dynamic.Resource(functionsGVR).Namespace(testNamespace).Get(context.Background(), "ledger", metav1.GetOptions{}); err == nil {
		t.Fatal("a KiongaFunction was applied without the name check")
	}
}
