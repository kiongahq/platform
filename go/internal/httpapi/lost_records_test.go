package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// lostRecords is a person whose runs may start, unless a record is lost.
type lostRecords struct {
	*iamFixture
	flow, functions api.PipelineDefinition
	failed          api.PipelineRun
	person          auth.Principal
}

func newLostRecords(t *testing.T) lostRecords {
	t.Helper()
	engine := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(engine.Close)
	t.Setenv("PREFECT_API_URL", engine.URL)
	t.Setenv("OPENFAAS_URL", engine.URL)
	f := lostRecords{iamFixture: newIAMFixture(t)}
	services := []string{"projects", "pipelines", "functions"}
	if _, err := f.repo.UpsertUserAccess("eve", api.UpsertUserAccessRequest{
		Email: "eve@example.com", Role: "user", Services: services, ProjectIDs: []string{f.p1},
		Compute: api.ComputeGrant{VCPUs: 4, MemoryGB: 8, MaxVMs: 4, MaxRuns: 1000},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	define := func(name, mode string, job api.PipelineJob) api.PipelineDefinition {
		definition, err := f.repo.UpsertPipelineDefinition("", api.UpsertPipelineDefinitionRequest{ProjectID: f.p1, Name: name, Version: "1", ExecutionMode: mode, Jobs: []api.PipelineJob{job},
			Overridable: &api.Overridable{Nodes: true}}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		return definition
	}
	f.flow = define("nightly", "prefect", api.PipelineJob{Name: "a", Kind: "container", Image: "busybox"})
	f.functions = define("scoring", "functions", api.PipelineJob{Name: "a", Kind: "function", Function: "not-deployed"})
	run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	if f.failed, err = f.repo.UpdateRunStep(run.ID, api.UpdateRunStepRequest{Step: "a", Status: "failed"}, "system"); err != nil {
		t.Fatal(err)
	}
	f.person = auth.Principal{Subject: "eve", Roles: []string{auth.RoleUser}, Services: services, ProjectIDs: []string{f.p1}, Provisioned: true}
	return f
}

// each fails one kind of read from its nth time on, until try reads it less often.
func (f lostRecords) each(raw bool, lost string, try func(nth int, reached func() bool, traced *tracedStore)) {
	for nth, more := 1, true; more; nth++ {
		traced, count := &tracedStore{Store: f.repo, raw: raw}, 0
		traced.before = func(call string) {
			if call == "read:"+lost {
				if count++; count == nth {
					traced.fail(0, lost)
				}
			}
		}
		try(nth, func() bool { return count >= nth }, traced)
		more = count >= nth
	}
}

// Every record that a new run depends on can be lost, up to the moment when the
// run is recorded. Nothing starts then, the answer asks to try again, and what
// the database said stays in the log. An API key goes the same way.
func TestSubmissionAsksToTryAgainForEveryLostRecord(t *testing.T) {
	f := newLostRecords(t)
	key := f.person
	key.Credential = "api_token"
	for name, test := range map[string]struct {
		request api.SubmitPipelineRequest
		done    int
		reads   []string
	}{
		"training":  {api.SubmitPipelineRequest{ProjectID: f.p1, Name: "next"}, http.StatusAccepted, []string{"connections"}},
		"flow":      {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID}, http.StatusAccepted, []string{"connections", "definition"}},
		"rerun":     {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.flow.ID, Overrides: &api.RunOverrides{RerunFromRunID: f.failed.ID}}, http.StatusAccepted, []string{"run"}},
		"functions": {api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, http.StatusUnprocessableEntity, []string{"function", "connections"}},
	} {
		body, _ := json.Marshal(test.request)
		for _, person := range []auth.Principal{f.person, key} {
			for _, raw := range []bool{false, true} {
				for _, lost := range append([]string{"access", "submit"}, test.reads...) {
					if raw && lost != "access" {
						continue // only this one is read by code that cannot rely on the mark
					}
					if lost == "submit" && test.done != http.StatusAccepted {
						continue
					}
					f.each(raw, lost, func(nth int, reached func() bool, traced *tracedStore) {
						before := len(f.repo.Runs())
						r := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/submit", strings.NewReader(string(body)))
						r.Header.Set("Content-Type", "application/json")
						response := httptest.NewRecorder()
						(&Server{store: traced}).submitPipeline(response, r.WithContext(auth.WithPrincipal(r.Context(), person)))
						text, started := response.Body.String(), len(f.repo.Runs()) > before
						if strings.Contains(text, "db-7") {
							t.Errorf("%s %s, read %d of %s: shows the database: %s", name, person.Credential, nth, lost, text)
						}
						switch {
						case !reached():
							if response.Code != test.done || nth == 1 {
								t.Errorf("%s %s, %s read %d times: %d %s", name, person.Credential, lost, nth-1, response.Code, text)
							}
						case started:
							if response.Code != http.StatusAccepted {
								t.Errorf("%s %s, read %d of %s failed after the start: %d %s", name, person.Credential, nth, lost, response.Code, text)
							}
							if (lost == "connections" || lost == "definition") && !strings.Contains(text, "Retry the run.") {
								t.Errorf("%s: the run does not say why nothing started without %s: %s", name, lost, text)
							}
						case response.Code != http.StatusServiceUnavailable || !strings.Contains(text, "Try again"):
							t.Errorf("%s %s, read %d of %s failed: %d %s", name, person.Credential, nth, lost, response.Code, text)
						}
					})
				}
			}
		}
	}
}

func TestRunRoutesAskToTryAgainForALostRecord(t *testing.T) {
	f := newLostRecords(t)
	old, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, "eve")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ lost, run string }{{"run", f.failed.ID}, {"definition", old.ID}} {
		traced := &tracedStore{Store: f.repo}
		traced.fail(0, test.lost)
		r := httptest.NewRequest(http.MethodPost, "/api/v1/pipelines/runs/"+test.run+"/retry", nil)
		r.SetPathValue("id", test.run)
		response := httptest.NewRecorder()
		(&Server{store: traced}).retryRun(response, r.WithContext(auth.WithPrincipal(r.Context(), f.person)))
		if text := response.Body.String(); response.Code != http.StatusServiceUnavailable || strings.Contains(text, "db-7") {
			t.Errorf("retry without the %s: %d %s", test.lost, response.Code, text)
		}
	}
	response := httptest.NewRecorder()
	if writeMutation(response, "", errors.Join(store.ErrUnavailable, errStoreDown), 200); response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "db-7") {
		t.Errorf("a change without storage: %d %s", response.Code, response.Body)
	}
}

// An address in the environment is not the engine that somebody connected, so
// nothing is sent there when the connection cannot be read.
func TestFunctionEngineThatCannotBeReadIsNotAMissingOne(t *testing.T) {
	f := newLostRecords(t)
	calls := 0
	engine := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer engine.Close()
	t.Setenv("OPENFAAS_URL", engine.URL)
	if _, err := f.repo.UpsertFunction(api.DeployFunctionRequest{ProjectID: f.p1, Name: "score", Image: "registry.example/score:1"}, "eve", "eve"); err != nil {
		t.Fatal(err)
	}
	traced := &tracedStore{Store: f.repo}
	traced.fail(0, "connections")
	server := &Server{store: traced}
	for name, route := range map[string]struct {
		handler http.HandlerFunc
		body    string
	}{
		"list":         {server.functions, ""},
		"deploy":       {server.deployFunction, `{"project_id":"` + f.p1 + `","name":"score","image":"registry.example/score:2"}`},
		"invoke":       {server.invokeFunction, "{}"},
		"invoke later": {server.invokeFunctionAsync, "{}"},
		"delete":       {server.deleteFunction, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(route.body))
		r.Header.Set("Content-Type", "application/json")
		r.SetPathValue("name", "score")
		response := httptest.NewRecorder()
		route.handler(response, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
		if text := response.Body.String(); response.Code != http.StatusServiceUnavailable || !strings.Contains(text, "Try again") || strings.Contains(text, "db-7") {
			t.Errorf("%s: %d %s", name, response.Code, text)
		}
	}
	for name, start := range map[string]func(api.PipelineRun){
		"before the start": func(run api.PipelineRun) { server.dispatchPipeline(t.Context(), run) },
		"after the start":  func(run api.PipelineRun) { server.executeFunctionPipeline(t.Context(), run, f.functions) },
	} {
		run, err := f.repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: f.p1, DefinitionID: f.functions.ID}, "eve")
		if err != nil {
			t.Fatal(err)
		}
		start(run)
		if run, err = f.repo.Run(run.ID); err != nil || run.Status != "failed" || !strings.HasSuffix(run.Steps[0].Message, "Retry the run.") {
			t.Errorf("%s: %+v %v", name, run, err)
		}
	}
	if calls != 0 {
		t.Errorf("%d calls went to the address in the environment", calls)
	}
}

// The local administrator has no profile until somebody makes one. When it
// cannot be read, it may say "suspended": a schedule must not run as an
// administrator then.
func TestScheduleDoesNotBecomeAdministratorWhenItsOwnerCannotBeRead(t *testing.T) {
	f := newLostRecords(t)
	t.Setenv("OIDC_ISSUER", "")
	t.Setenv("KIONGA_LOCAL_USERNAME", "root")
	if owner, err := ownerPrincipal(f.repo, "root"); err != nil || len(owner.Roles) != 1 || owner.Roles[0] != auth.RoleAdmin {
		t.Fatalf("without a profile: %+v %v", owner, err)
	}
	if _, err := f.repo.UpsertUserAccess("root", api.UpsertUserAccessRequest{Email: "root@example.com", Role: "viewer", Services: []string{"pipelines"}, Disabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	definition := f.flow
	definition.OwnerSubject = "root"
	for _, raw := range []bool{false, true} {
		traced, before := &tracedStore{Store: f.repo, raw: raw}, len(f.repo.Runs())
		traced.fail(0, "access")
		if owner, err := ownerPrincipal(traced, "root"); !errors.Is(err, store.ErrUnavailable) || len(owner.Roles) != 0 {
			t.Errorf("raw %v: %+v %v; want ErrUnavailable", raw, owner, err)
		}
		if _, err := (&Server{store: traced}).submitScheduledRun(t.Context(), definition, time.Now()); !errors.Is(err, store.ErrUnavailable) || len(f.repo.Runs()) != before {
			t.Errorf("raw %v: the schedule answered %v and left %d new runs", raw, err, len(f.repo.Runs())-before)
		}
	}
	if _, err := ownerPrincipal(f.repo, "root"); err == nil || !strings.Contains(err.Error(), "suspended") {
		t.Errorf("a suspended owner: %v", err)
	}
}
