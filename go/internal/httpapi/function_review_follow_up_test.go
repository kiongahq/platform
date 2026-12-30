package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// lockWatchStore records whether any registry lookup of name happened while
// the gateway held that name's write lock, and can fail lookups on demand.
type lockWatchStore struct {
	store.Repository
	server    *Server
	name      string
	underLock atomic.Int32
	failures  atomic.Int32 // lookups of name left to fail
}

func (l *lockWatchStore) Function(name string) (api.Function, error) {
	if name == l.name {
		if _, held := l.server.functionWrites.Load(name); held {
			l.underLock.Add(1)
		}
		for left := l.failures.Load(); left > 0; left = l.failures.Load() {
			if l.failures.CompareAndSwap(left, left-1) {
				return api.Function{}, errors.New("connection reset by peer")
			}
		}
	}
	return l.Repository.Function(name)
}

func watchedServer(f *iamFixture, name string) (*Server, *lockWatchStore) {
	watch := &lockWatchStore{Repository: f.repo, name: name}
	server := &Server{store: watch, realtime: map[string]map[string]any{}}
	watch.server = server
	return server, watch
}

func callAs(handler http.HandlerFunc, subject string, roles []string, method, path, body string, values map[string]string) *httptest.ResponseRecorder {
	request := newTestRequest(method, path, strings.NewReader(body))
	for key, value := range values {
		request.SetPathValue(key, value)
	}
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: subject, Roles: roles}))
	response := httptest.NewRecorder()
	handler(response, request)
	return response
}

// A caller who cannot have a name must be refused before the name's write
// lock, or repeated attempts could hold the lock and block the owner.
func TestFunctionNameLockIsOnlyTakenByCallersWhoMayWrite(t *testing.T) {
	f, _ := ownedFunctionFixture(t)
	f.provision(f.userName, "engineer", []string{f.p1})
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "theirs", ProjectID: f.p2, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}
	admin := []string{auth.RoleAdmin}

	server, watch := watchedServer(f, "shared")
	foreign := callAs(server.deployFunction, "root", admin, "POST", "/api/v1/functions", `{"project_id":"`+f.p2+`","name":"shared","image":"other:1"}`, nil)
	expectStatus(t, foreign, http.StatusConflict, "deploy of another project's name")
	if got := watch.underLock.Load(); got != 0 {
		t.Fatalf("a deploy into another project's name took the write lock (%d lookups under it)", got)
	}
	// The watcher does see the lock when the owner redeploys, so the zero
	// above is a real observation.
	owner := callAs(server.deployFunction, "root", admin, "POST", "/api/v1/functions", `{"project_id":"`+f.p1+`","name":"shared","image":"a:2"}`, nil)
	expectStatus(t, owner, http.StatusAccepted, "owner redeploy")
	if watch.underLock.Load() == 0 {
		t.Fatal("the owner's redeploy should recheck ownership under the lock")
	}

	server, watch = watchedServer(f, "theirs")
	denied := callAs(server.deleteFunction, f.userName, []string{auth.RoleUser}, "DELETE", "/api/v1/functions/theirs", "", map[string]string{"name": "theirs"})
	expectStatus(t, denied, http.StatusNotFound, "delete of another project's function")
	if got := watch.underLock.Load(); got != 0 {
		t.Fatalf("an unauthorized delete took the write lock (%d lookups under it)", got)
	}
	if _, err := f.repo.Function("theirs"); err != nil {
		t.Fatalf("the function must survive a refused delete: %v", err)
	}
}

func functionRun(t *testing.T, f *iamFixture, job api.PipelineJob) (api.PipelineRun, api.PipelineDefinition) {
	t.Helper()
	def, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "scoring", Version: "1", ExecutionMode: "functions", Jobs: []api.PipelineJob{job}}, "root")
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: def.ID}, "root")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := f.repo.PipelineDefinition(def.ID)
	if err != nil {
		t.Fatal(err)
	}
	return run, definition
}

func stepOf(t *testing.T, f *iamFixture, runID, name string) api.PipelineStep {
	t.Helper()
	stored, err := f.repo.Run(runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range stored.Steps {
		if step.Name == name {
			return step
		}
	}
	t.Fatalf("no step %s in %+v", name, stored.Steps)
	return api.PipelineStep{}
}

// A registry outage is not evidence that a project lost its function. The
// step retries, and a run that never gets an answer says what happened.
func TestFunctionPipelineRetriesWhenOwnershipCannotBeChecked(t *testing.T) {
	f, invoked := ownedFunctionFixture(t)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
		t.Fatal(err)
	}

	server, watch := watchedServer(f, "shared")
	watch.failures.Store(1)
	run, definition := functionRun(t, f, api.PipelineJob{Kind: "function", Name: "score", Function: "shared", Retries: 1})
	server.executeFunctionPipeline(context.Background(), run, definition)
	if step := stepOf(t, f, run.ID, "score"); step.Status != "succeeded" || len(invoked) != 1 {
		t.Fatalf("one failed lookup should cost one attempt, not the step: %+v, %d invocations", step, len(invoked))
	}
	<-invoked

	watch.failures.Store(10)
	run, definition = functionRun(t, f, api.PipelineJob{Kind: "function", Name: "score", Function: "shared", Retries: 1})
	server.executeFunctionPipeline(context.Background(), run, definition)
	step := stepOf(t, f, run.ID, "score")
	if step.Status != "failed" || !strings.Contains(step.Message, "could not check") || strings.Contains(step.Message, "not deployed") || strings.Contains(step.Message, "connection reset") {
		t.Fatalf("an unanswered ownership check must fail as unknown, without store details: %+v", step)
	}
	if len(invoked) != 0 {
		t.Fatalf("nothing may be invoked while ownership is unknown, got %d", len(invoked))
	}

	watch.failures.Store(10)
	preflight := callAs(server.preflightRun, "root", []string{auth.RoleAdmin}, "POST", "/api/v1/pipelines/preflight", `{"project_id":"`+f.p1+`","definition_id":"`+definition.ID+`"}`, nil)
	if !strings.Contains(preflight.Body.String(), "could not check which project owns each function. Try again.") || strings.Contains(preflight.Body.String(), "Not deployed in this project") {
		t.Fatalf("preflight must report an unknown owner, not a missing function: %d %s", preflight.Code, preflight.Body.String())
	}
}

// A timeout is the attempt's own deadline passing. Text in a function's
// error body must not be reported as one.
func TestFunctionPipelineTimeoutComesFromTheDeadline(t *testing.T) {
	f := newIAMFixture(t)
	t.Setenv("KIONGA_RUNTIME", "compose")
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/function/slow":
			select {
			case <-release:
			case <-r.Context().Done():
			}
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("upstream said: context deadline exceeded"))
		}
	}))
	defer upstream.Close()
	defer close(release)
	t.Setenv("OPENFAAS_URL", upstream.URL)
	for _, name := range []string{"slow", "chatty"} {
		if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: name, ProjectID: f.p1, Image: "a:1"}, "root", "root"); err != nil {
			t.Fatal(err)
		}
	}

	run, definition := functionRun(t, f, api.PipelineJob{Kind: "function", Name: "score", Function: "chatty"})
	f.server.executeFunctionPipeline(context.Background(), run, definition)
	if step := stepOf(t, f, run.ID, "score"); strings.Contains(step.Message, "timed out") || !strings.Contains(step.Message, "upstream said") {
		t.Fatalf("a function's own error text was reported as a timeout: %+v", step)
	}

	run, definition = functionRun(t, f, api.PipelineJob{Kind: "function", Name: "score", Function: "slow", TimeoutSeconds: 1})
	started := time.Now()
	f.server.executeFunctionPipeline(context.Background(), run, definition)
	if step := stepOf(t, f, run.ID, "score"); !strings.Contains(step.Message, "timed out after 1s") {
		t.Fatalf("a passed deadline must be reported as a timeout: %+v", step)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("the timeout did not cut the call short: %s", elapsed)
	}
}

// The engine's error can name internal hosts. Run steps are visible to every
// project member, so the detail stays in the gateway log.
func TestEngineSubmitFailureKeepsEngineDetailsOutOfTheRun(t *testing.T) {
	const internal = "http://prefect-server.kionga-system.svc:4200 token=abc"
	prefect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(internal))
	}))
	defer prefect.Close()
	t.Setenv("PREFECT_API_URL", prefect.URL)

	server := testServer()
	projectID := createTestProject(t, server)
	submitted := httptest.NewRecorder()
	server.ServeHTTP(submitted, newTestRequest(http.MethodPost, "/api/v1/pipelines/submit", strings.NewReader(`{"project_id":"`+projectID+`","name":"nightly"}`)))
	body := submitted.Body.String()
	if strings.Contains(body, "prefect-server") || strings.Contains(body, "token=abc") || strings.Contains(body, prefect.URL) {
		t.Fatalf("engine details reached the run: %s", body)
	}
	if !strings.Contains(body, "Could not submit the run to the pipeline engine") {
		t.Fatalf("the run should say the engine refused it: %d %s", submitted.Code, body)
	}
}

// Kubernetes client errors can name cluster hosts and service account files.
func TestKubernetesExecutorFailureKeepsClientDetailsOutOfTheRun(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	f := newIAMFixture(t)
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, Name: "train"}, "root")
	if err != nil {
		t.Fatal(err)
	}
	failed := f.server.dispatchKubernetes(run)
	for _, step := range failed.Steps {
		if step.Name != "submit-to-engine" {
			continue
		}
		if step.Status != "failed" || strings.Contains(step.Message, "KUBERNETES_SERVICE") || !strings.Contains(step.Message, "Check the gateway log") {
			t.Fatalf("executor failure: %+v", step)
		}
		return
	}
	t.Fatalf("no submit-to-engine step in %+v", failed.Steps)
}
