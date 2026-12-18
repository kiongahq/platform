package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiongahq/platform/pkg/api"
)

// A bucket deny must not be bypassed by a bucket value that the object store
// reads as another bucket plus a key prefix.
func TestStorageProxyRejectsNonCanonicalBucketNames(t *testing.T) {
	f := newIAMFixture(t)
	f.provision("root", "admin", nil)
	forwarded := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded++
		_, _ = w.Write([]byte(`{"content":"secret data"}`))
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	createPolicy(t, f, `{"name":"Block storage","statements":[{"effect":"deny","actions":["storage:*"],"resources":["kionga:storage/bucket/restricted"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", `{"policy_id":"block-storage","principal_type":"user","principal_id":"root"}`), 201, "attach")
	expectStatus(t, f.admin("GET", "/api/v1/storage/object?bucket=restricted&key=reports/q1.csv", ""), 403, "direct read")
	for _, bucket := range []string{"restricted/reports", "restricted%2Freports", "Restricted", "restricted/", "/restricted", "re..stricted", "ab"} {
		expectStatus(t, f.admin("GET", "/api/v1/storage/object?bucket="+bucket+"&key=q1.csv", ""), 400, "object bucket="+bucket)
		expectStatus(t, f.admin("GET", "/api/v1/storage/objects?bucket="+bucket, ""), 400, "objects bucket="+bucket)
	}
	if forwarded != 0 {
		t.Fatalf("forwarded %d requests with a non-canonical bucket to the storage proxy", forwarded)
	}
	expectStatus(t, f.admin("GET", "/api/v1/storage/object?bucket=open-data&key=q1.csv", ""), 200, "allowed bucket still reads")
}

func ownedFunctionFixture(t *testing.T) (*iamFixture, chan string) {
	t.Helper()
	f := newIAMFixture(t)
	t.Setenv("KIONGA_RUNTIME", "compose")
	invoked := make(chan string, 8)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			invoked <- r.URL.Path
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("OPENFAAS_URL", upstream.URL)
	return f, invoked
}

// Function names are global. A flow saved while its project owned a name must
// not run that name after it moves to another project or becomes unmanaged.
func TestFunctionPipelineRefusesFunctionsOwnedElsewhere(t *testing.T) {
	f, invoked := ownedFunctionFixture(t)
	f.provision(f.userName, "engineer", []string{f.p1})
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p1, Image: "a:1"}, f.userName, "root"); err != nil {
		t.Fatal(err)
	}
	def, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "scoring", Version: "1", ExecutionMode: "functions", Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "shared"}}}, f.userName)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.DeleteFunction("shared", "root"); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"project_id":"%s","definition_id":"%s"}`, f.p1, def.ID)

	// Unmanaged: the name exists only in the provider.
	res := f.user("POST", "/api/v1/pipelines/submit", body)
	expectStatus(t, res, http.StatusUnprocessableEntity, "unmanaged function")

	// Owned by another project.
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p2, Image: "other-tenant:1"}, "other", "root"); err != nil {
		t.Fatal(err)
	}
	res = f.user("POST", "/api/v1/pipelines/submit", body)
	expectStatus(t, res, http.StatusUnprocessableEntity, "function owned by another project")
	if strings.Contains(res.Body.String(), f.p2) || strings.Contains(res.Body.String(), "Bravo") {
		t.Fatalf("refusal names the owning project: %s", res.Body.String())
	}
	preflight := f.user("POST", "/api/v1/pipelines/preflight", body)
	if !strings.Contains(preflight.Body.String(), "Not deployed in this project: shared") {
		t.Fatalf("preflight did not report the function: %s", preflight.Body.String())
	}

	// Dispatch rechecks ownership for runs that never passed through submit,
	// such as pinned retries, reruns and schedules.
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: def.ID}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := f.repo.PipelineDefinition(def.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.server.executeFunctionPipeline(context.Background(), run, definition)
	select {
	case path := <-invoked:
		t.Fatalf("a project 1 run invoked %s, which project 2 owns", path)
	default:
	}
	stored, err := f.repo.Run(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	for _, step := range stored.Steps {
		if step.Name == "score" && step.Status == "failed" && strings.Contains(step.Message, "not deployed in this project") {
			failed = true
		}
	}
	if !failed {
		t.Fatalf("expected the score step to fail on ownership, got %+v", stored.Steps)
	}
}

func TestFunctionPipelineStillRunsOwnFunctions(t *testing.T) {
	f, invoked := ownedFunctionFixture(t)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "mine", ProjectID: f.p1, Image: "a:1"}, "admin", "root"); err != nil {
		t.Fatal(err)
	}
	def, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "scoring", Version: "1", ExecutionMode: "functions", Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "mine"}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: def.ID}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := f.repo.PipelineDefinition(def.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.server.executeFunctionPipeline(context.Background(), run, definition)
	select {
	case path := <-invoked:
		if path != "/function/mine" {
			t.Fatalf("invoked %s", path)
		}
	default:
		t.Fatal("the project's own function was not invoked")
	}
}

// A retry waits out its backoff. If the name changes hands meanwhile, the
// next attempt must not send this run's payload to the new owner.
func TestFunctionPipelineRetryRechecksOwnership(t *testing.T) {
	f := newIAMFixture(t)
	t.Setenv("KIONGA_RUNTIME", "compose")
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		calls++
		// During the first attempt the owner deletes the function and
		// another project registers the same name.
		_ = f.repo.DeleteFunction("shared", "root")
		_, _ = f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p2, Image: "other-tenant:1"}, "other", "root")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer upstream.Close()
	t.Setenv("OPENFAAS_URL", upstream.URL)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{Name: "shared", ProjectID: f.p1, Image: "a:1"}, "admin", "root"); err != nil {
		t.Fatal(err)
	}
	def, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: "scoring", Version: "1", ExecutionMode: "functions", Jobs: []api.PipelineJob{{Kind: "function", Name: "score", Function: "shared", Retries: 2}}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: def.ID}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := f.repo.PipelineDefinition(def.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.server.executeFunctionPipeline(context.Background(), run, definition)
	if calls != 1 {
		t.Fatalf("expected one attempt before the name changed hands, got %d", calls)
	}
	stored, err := f.repo.Run(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range stored.Steps {
		if step.Name == "score" && (step.Status != "failed" || !strings.Contains(step.Message, "not deployed in this project")) {
			t.Fatalf("the retry should fail on ownership: %+v", step)
		}
	}
}
