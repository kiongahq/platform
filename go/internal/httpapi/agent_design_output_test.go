package httpapi

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/pkg/api"
)

const extractionRule = `"output":{"format":"json","required_keys":["name","action"]},`

// withRule adds an output rule and a revision to the runnable design.
func withRule(rule string, revision int) string {
	return strings.Replace(runnableDesign, `"revision":0,`, fmt.Sprintf(`"revision":%d,`, revision)+rule, 1)
}

func (s *studio) evaluate(designID, body string) agentEvaluation {
	s.t.Helper()
	started := s.do("POST", "/api/v1/agent-designs/"+designID+"/evaluations", body)
	if started.Code != 202 {
		s.t.Fatalf("evaluate: %d %s", started.Code, started.Body.String())
	}
	return s.waitEvaluation(decodeInto[agentEvaluation](s.t, started).ID)
}

func (s *studio) waitEvaluation(id string) agentEvaluation {
	s.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if item := decodeInto[agentEvaluation](s.t, s.do("GET", "/api/v1/agent-evaluations/"+id, "")); item.Status == "completed" {
			return item
		}
	}
	s.t.Fatalf("evaluation %s did not finish", id)
	return agentEvaluation{}
}

func TestOutputRequirementCheck(t *testing.T) {
	rule := &outputRequirement{Format: "json", RequiredKeys: []string{"name", "action"}}
	for reply, want := range map[string]string{
		`{"name":"Amina","action":null}`:            "",
		" {\"name\":1,\"action\":{},\"extra\":2}\n": "",
		`Amina`:                        "not the required JSON object",
		``:                             "not the required JSON object",
		`null`:                         "not the required JSON object",
		`["name","action"]`:            "not the required JSON object",
		"```json\n{\"name\":1}\n```":   "not the required JSON object",
		`{"name":1,"action":2} thanks`: "not the required JSON object",
		`{"name":"Amina"}`:             "missing required keys: action.",
		`{"details":{"name":1}}`:       "missing required keys: name, action.",
	} {
		if got := rule.check(reply); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want %q", reply, got, want)
		}
	}
	var none *outputRequirement
	if none.check("Amina") != "" {
		t.Error("a design without a rule must accept any text")
	}
}

func TestRunThatIgnoresItsRequiredOutputFails(t *testing.T) {
	s := newStudio(t)
	for _, bad := range []string{`"output":{"format":"xml"},`, `"output":{"format":"","required_keys":["name"]},`, `"output":{"format":"json","required_keys":["name","name"]},`, `"output":{"format":"json","required_keys":[" "]},`} {
		if response := s.do("POST", "/api/v1/agent-designs", withRule(bad, 0)); response.Code != 422 {
			t.Fatalf("%s accepted: %d", bad, response.Code)
		}
	}
	design := s.create(withRule(extractionRule, 0))
	path := "/api/v1/agent-designs/" + design.ID
	run := func(target, body string) designRun {
		t.Helper()
		started := s.do("POST", target, body)
		if started.Code != 202 {
			t.Fatalf("run: %d %s", started.Code, started.Body.String())
		}
		return s.waitRun(design.ID, decodeInto[designRun](t, started).ID)
	}
	plain := run(path+"/runs", `{"input":"reply:Amina"}`)
	if plain.Status != "failed" || !strings.Contains(plain.Error, "not the required JSON object") || plain.Output != "Amina" {
		t.Fatalf("a plain reply passed the JSON rule: %+v", plain)
	}
	stream := s.do("GET", path+"/runs/"+plain.ID+"/events", "", "Accept", "text/event-stream")
	if !strings.Contains(stream.Body.String(), "event: end\ndata: {\"status\":\"failed\"}") {
		t.Fatalf("the stream did not report the failure: %s", stream.Body.String())
	}
	if incomplete := run(path+"/runs", `{"input":"reply:{\"name\":\"Amina\"}"}`); incomplete.Status != "failed" || !strings.Contains(incomplete.Error, "action") {
		t.Fatalf("missing key: %+v", incomplete)
	}
	if valid := run(path+"/runs", `{"input":"reply:{\"name\":\"Amina\",\"action\":null}"}`); valid.Status != "succeeded" || valid.Error != "" {
		t.Fatalf("valid reply: %+v", valid)
	}
	if partial := run(path+"/runs", `{"input":"reply:Amina","stop_after":"prompt"}`); partial.Status != "succeeded" {
		t.Fatalf("a run stopped at a node has no final reply to check: %+v", partial)
	}

	// The published version keeps the rule after the draft drops it.
	version := decodeInto[agentVersion](t, s.do("POST", path+"/publish", `{"revision":1}`))
	if saved := s.do("PUT", path, withRule("", 1)); saved.Code != 200 {
		t.Fatalf("save: %d %s", saved.Code, saved.Body.String())
	}
	if text := run(path+"/runs", `{"input":"reply:Amina"}`); text.Status != "succeeded" {
		t.Fatalf("a draft without a rule must accept text: %+v", text)
	}
	if earlier := run(path+"/runs", `{"input":"reply:Amina","revision":1}`); earlier.Status != "failed" {
		t.Fatalf("an earlier revision lost its rule: %+v", earlier)
	}
	if versioned := run("/api/v1/agent-versions/"+version.ID+"/runs", `{"input":"reply:Amina"}`); versioned.Status != "failed" {
		t.Fatalf("a version run ignored the rule: %+v", versioned)
	}
	templates := s.do("GET", "/api/v1/agent-designs/templates", "")
	if !strings.Contains(templates.Body.String(), `"required_keys":["name","order_number","action"]`) {
		t.Fatal("the structured extraction starter must carry its rule")
	}
}

func TestEvaluationVouchesOnlyForTheGraphAndOutputItTested(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	path := "/api/v1/agent-designs/" + design.ID
	cases := `"cases":[{"id":"text","input":"reply:Amina","expected":{"contains":["Amina"]}}]`
	loose := s.evaluate(design.ID, "{"+cases+"}")
	if !loose.Passed {
		t.Fatalf("evaluation without a rule: %+v", loose)
	}
	covers := func(id string) bool {
		t.Helper()
		list := decodeInto[struct {
			Items []struct {
				ID            string `json:"id"`
				CoversCurrent bool   `json:"covers_current"`
			} `json:"items"`
		}](t, s.do("GET", path+"/evaluations", ""))
		for _, item := range list.Items {
			if item.ID == id {
				return item.CoversCurrent
			}
		}
		t.Fatalf("evaluation %s is not listed", id)
		return false
	}
	if !covers(loose.ID) {
		t.Fatal("the evaluation of the saved revision must be offered")
	}
	if saved := s.do("PUT", path, withRule(extractionRule, 1)); saved.Code != 200 {
		t.Fatalf("save: %d %s", saved.Code, saved.Body.String())
	}
	if covers(loose.ID) {
		t.Fatal("an evaluation that never checked the rule was offered")
	}
	refused := s.do("POST", path+"/publish", fmt.Sprintf(`{"revision":2,"evaluation_id":%q}`, loose.ID))
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "quality_gate_failed") {
		t.Fatalf("an evaluation that never checked the rule was accepted: %d %s", refused.Code, refused.Body.String())
	}
	if strict := s.evaluate(design.ID, "{"+cases+"}"); strict.Passed || !strings.Contains(strings.Join(strict.Cases[0].Failures, " "), "JSON object") {
		t.Fatalf("the evaluation ignored the rule: %+v", strict)
	}
	good := s.evaluate(design.ID, `{"cases":[{"id":"json","input":"reply:{\"name\":\"Amina\",\"action\":\"refund\"}","expected":{}}]}`)
	published := s.do("POST", path+"/publish", fmt.Sprintf(`{"revision":2,"evaluation_id":%q}`, good.ID))
	version := decodeInto[agentVersion](t, published)
	if published.Code != 201 || version.Evaluation == nil || version.Output == nil {
		t.Fatalf("publish: %d %s", published.Code, published.Body.String())
	}

	// The deployed artifact follows the contract, which has no output rule.
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "kionga-workspaces")
	t.Setenv("KIONGA_NATIVE_AGENT_IMAGE", "ghcr.io/kiongahq/agent-runtime:test")
	t.Setenv("AGENT_RUNTIME_URL", "")
	if deployed := s.do("POST", "/api/v1/agent-versions/"+version.ID+"/deploy", `{"require_evaluation":true}`); deployed.Code != 202 {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	var agent api.Agent
	for _, item := range s.repo.Agents() {
		if item.SnapshotID == version.ID {
			agent = item
		}
	}
	if agent.FlowJSON == "" || strings.Contains(agent.FlowJSON, "required_keys") {
		t.Fatalf("deployed artifact: %s", agent.FlowJSON)
	}
}

// Publishing first and evaluating later is the usual order for a beginner.
func TestVersionPublishedWithoutEvaluationCanBeRepublishedAndDeployed(t *testing.T) {
	s := newStudio(t)
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "kionga-workspaces")
	t.Setenv("KIONGA_NATIVE_AGENT_IMAGE", "ghcr.io/kiongahq/agent-runtime:test")
	t.Setenv("AGENT_RUNTIME_URL", "")
	design := s.create(runnableDesign)
	path := "/api/v1/agent-designs/" + design.ID
	first := decodeInto[agentVersion](t, s.do("POST", path+"/publish", `{"revision":1,"notes":"first"}`))
	deploy := func(id string) *httptest.ResponseRecorder {
		return s.do("POST", "/api/v1/agent-versions/"+id+"/deploy", `{"require_evaluation":true}`)
	}
	if refused := deploy(first.ID); refused.Code != 422 {
		t.Fatalf("deployed without an evaluation: %d", refused.Code)
	}
	evaluation := s.evaluate(design.ID, `{"cases":[{"id":"greets","input":"hello","expected":{"contains":["hello"]}}]}`)
	body := fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, evaluation.ID)

	// A client that times out and retries can have both requests in flight.
	const requests = 24
	var wait sync.WaitGroup
	start := make(chan struct{})
	responses := make([]*httptest.ResponseRecorder, requests)
	for index := range responses {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			responses[index] = s.do("POST", path+"/publish", body)
		}()
	}
	close(start)
	wait.Wait()
	created, ids := 0, map[string]bool{}
	for _, response := range responses {
		if response.Code == 201 {
			created++
		} else if response.Code != 200 {
			t.Fatalf("publish: %d %s", response.Code, response.Body.String())
		}
		ids[decodeInto[agentVersion](t, response).ID] = true
	}
	versions, err := versionsOf(s.repo, design.ID)
	if err != nil {
		t.Fatal(err)
	}
	if created != 1 || len(ids) != 1 || len(versions) != 2 || versions[0].Version != 2 {
		t.Fatalf("%d created, %d IDs, %d versions", created, len(ids), len(versions))
	}
	if stored := versions[1]; stored.ID != first.ID || stored.Evaluation != nil || stored.Notes != "first" {
		t.Fatalf("the first version changed: %+v", stored)
	}
	if hash, _ := agentgraph.Hash(versions[0].Graph); versions[0].Evaluation == nil || versions[0].Evaluation.ID != evaluation.ID || hash != evaluation.ContentSHA256 {
		t.Fatalf("the new version is not what was evaluated: %+v", versions[0])
	}
	if deployed := deploy(versions[0].ID); deployed.Code != 202 {
		t.Fatalf("deploy: %d %s", deployed.Code, deployed.Body.String())
	}
	if refused := deploy(first.ID); refused.Code != 422 {
		t.Fatalf("the unevaluated version became deployable: %d", refused.Code)
	}
}

func TestOverviewReportsTheDeploymentBlockerBeforeAnythingIsSaved(t *testing.T) {
	s := newStudio(t)
	path := "/api/v1/agent-designs/overview?project_id=prj-demo"
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "")
	if body := s.do("GET", path, "").Body.String(); !strings.Contains(body, "Kubernetes managed agent runtime") {
		t.Fatalf("blocker missing: %s", body)
	}
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "kionga-workspaces")
	t.Setenv("KIONGA_NATIVE_AGENT_IMAGE", "ghcr.io/kiongahq/agent-runtime:test")
	t.Setenv("AGENT_RUNTIME_URL", "")
	if body := s.do("GET", path, "").Body.String(); !strings.Contains(body, `"deployment_blocker":""`) {
		t.Fatalf("blocker reported on a working cluster: %s", body)
	}
}
