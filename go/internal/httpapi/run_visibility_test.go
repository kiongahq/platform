package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/pkg/api"
)

// denyOn attaches a policy that denies one action on one pipeline to a user.
func denyOn(t *testing.T, f *iamFixture, name, action, resource, subject string) {
	t.Helper()
	createPolicy(t, f, `{"name":"`+name+`","statements":[{"sid":"Hide","effect":"deny","actions":["`+action+`"],"resources":["`+resource+`"]}]}`)
	expectStatus(t, f.admin(http.MethodPost, "/api/v1/admin/iam/attachments", `{"policy_id":"`+name+`","principal_type":"user","principal_id":"`+subject+`"}`), http.StatusCreated, "attach deny")
}

// streamed returns what the log stream sends until the marker entry, which the
// caller may read, has arrived.
func streamed(t *testing.T, f *iamFixture, subject, path, marker string) (int, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: subject, Roles: []string{auth.RoleEngineer}})))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var out strings.Builder
	for lines := bufio.NewScanner(response.Body); lines.Scan(); {
		out.WriteString(lines.Text() + "\n")
		if strings.Contains(lines.Text(), marker) {
			return response.StatusCode, out.String()
		}
	}
	if response.StatusCode == http.StatusOK {
		t.Fatalf("the stream ended before %q: %s", marker, out.String())
	}
	return response.StatusCode, out.String()
}

// What the run page hides stays hidden everywhere else. Each deny is tried on a
// run of a saved pipeline and on one without, which is protected by its name.
func TestLogsAndStepAnswersHideWhatTheRunPageHides(t *testing.T) {
	const secret = "loss of the hidden run"
	for _, action := range []string{"pipeline:Read", "logs:Read"} {
		for _, saved := range []bool{true, false} {
			name := action + " on an unsaved pipeline"
			if saved {
				name = action + " on a saved pipeline"
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv("PREFECT_API_URL", "http://127.0.0.1:1")
				f := newIAMFixture(t)
				f.provision("eve", "engineer", []string{f.p1})
				request := api.SubmitPipelineRequest{ProjectID: f.p1, Name: "hidden-flow"}
				pipeline := "hidden-flow"
				if saved {
					request.DefinitionID, pipeline = f.def1, f.def1
				}
				run, err := f.repo.SubmitPipeline(request, "admin")
				if err != nil {
					t.Fatal(err)
				}
				if saved != (run.DefinitionID != "") {
					t.Fatalf("definition %q", run.DefinitionID)
				}
				line := api.LogEntry{ProjectID: run.ProjectID, PipelineID: run.DefinitionID, RunID: run.ID, Source: "runner", Severity: "info", Message: secret}
				other := api.LogEntry{ProjectID: f.p1, RunID: f.run1, Source: "runner", Severity: "info", Message: "open line"}
				if err := f.repo.AppendLogs([]api.LogEntry{line, other}); err != nil {
					t.Fatal(err)
				}
				eve := func(method, path, body string) *httptest.ResponseRecorder {
					return f.as("eve", []string{auth.RoleEngineer}, method, path, body)
				}
				page, logs := "/api/v1/pipelines/runs/"+run.ID, "/api/v1/logs?run_id="+run.ID
				if before := eve(http.MethodGet, logs, ""); !strings.Contains(before.Body.String(), secret) {
					t.Fatalf("readable before the deny: %d %s", before.Code, before.Body)
				}
				denyOn(t, f, "hide-it", action, "kionga:project/"+f.p1+"/pipeline/"+pipeline, "eve")

				hidden := action == "pipeline:Read"
				want := http.StatusOK
				if hidden {
					want = http.StatusNotFound
				}
				expectStatus(t, eve(http.MethodGet, page, ""), want, "run page")
				one := eve(http.MethodGet, logs, "")
				expectStatus(t, one, want, "logs of the run")
				all := eve(http.MethodGet, "/api/v1/logs", "")
				if strings.Contains(one.Body.String()+all.Body.String(), secret) || !strings.Contains(all.Body.String(), "open line") {
					t.Fatalf("log query: %s\n%s", one.Body, all.Body)
				}
				if _, text := streamed(t, f, "eve", "/api/v1/logs/stream", "open line"); strings.Contains(text, secret) {
					t.Fatalf("log stream: %s", text)
				}
				if hidden {
					if status, _ := streamed(t, f, "eve", "/api/v1/logs/stream?run_id="+run.ID, "never sent"); status != http.StatusNotFound {
						t.Fatalf("stream of the hidden run: %d", status)
					}
				}

				// Changing a run answers with the run: the same rule applies.
				check := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					var got map[string]json.RawMessage
					if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if logs := string(got["logs"]); logs != "null" && logs != "" {
						t.Fatalf("%s answered with logs: %s", what, response.Body)
					}
					if hidden && (string(got["steps"]) != "[]" || got["provenance"] != nil) {
						t.Fatalf("%s answered with the hidden run: %s", what, response.Body)
					}
				}
				for _, change := range []struct {
					path, body string
					status     int
				}{
					{"/steps", `{"step":"first","status":"running","message":"` + secret + `"}`, http.StatusOK},
					{"/retry", "", http.StatusAccepted},
					{"/cancel", "", http.StatusOK},
				} {
					response := eve(http.MethodPost, page+change.path, change.body)
					if hidden {
						expectStatus(t, response, http.StatusNotFound, change.path)
						continue
					}
					expectStatus(t, response, change.status, change.path)
					check(change.path, response)
				}
				// Submitting needs only pipeline:Run. The engine refuses it here.
				body, _ := json.Marshal(request)
				submitted := eve(http.MethodPost, "/api/v1/pipelines/submit", string(body))
				expectStatus(t, submitted, http.StatusAccepted, "submit")
				check("submit", submitted)
				// The runner itself is not limited by a person's policy.
				report := f.as("pipeline-engine", []string{auth.RoleService}, http.MethodPost, page+"/steps", `{"step":"other","status":"running"}`)
				expectStatus(t, report, http.StatusOK, "the runner's report")
			})
		}
	}
}
