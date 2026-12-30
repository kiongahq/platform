package httpapi

import (
	"context"
	"fmt"
	"github.com/kiongahq/platform/internal/agentteam"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/rag"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestTeamKnowledgeLocal(t *testing.T) {
	f := newIAMFixture(t)
	f.provision(f.userName, "user", []string{f.p1}, "agents", "langflow")
	makeBase := func(name string) string {
		return decodeBody[knowledgeSummary](t, f.admin("POST", ragPath+"/bases", ragJSON(t, map[string]string{"name": name, "project_id": f.p1}))).ID
	}
	a, b := makeBase("Shipping"), makeBase("Billing")
	cfg := rag.Defaults()
	cfg.BlockedTerms = []string{"private"}
	id := decodeBody[ragSummary](t, f.admin("POST", ragPath, ragJSON(t, map[string]any{"project_id": f.p1, "knowledge_base_ids": []string{a, b}, "settings": cfg, "name": "Manual"}))).ID
	path := ragPath + "/" + id + "/sources"
	add := func(base, name, text string) ragSummary {
		res := f.admin("POST", path, ragJSON(t, map[string]string{"knowledge_base_id": base, "name": name, "text": text}))
		expectStatus(t, res, 201, "source")
		return decodeBody[ragSummary](t, res)
	}
	first := add(a, "Orders", "Orders arrive Monday.")
	add(b, "Other", "Orders arrive Tuesday.")
	ref := "kb-" + id[4:] + a[6:]
	list := func() string { return f.user("GET", "/api/v1/knowledge-bases?for=agents", "").Body.String() }
	if !strings.Contains(list(), ref) || strings.Contains(list(), "Monday") || strings.Contains(f.user("GET", "/api/v1/knowledge-bases", "").Body.String(), ref) {
		t.Fatal(list())
	}
	body := fmt.Sprintf(`{"name":"shipper","instructions":"Search orders","description":"Search","project_id":%q,"tools":[{"kind":"knowledge","ref":%q}]}`, f.p1, ref)
	expectStatus(t, f.user("POST", "/api/v1/agent-definitions", body), 201, "grant")
	expectStatus(t, f.admin("POST", "/api/v1/agent-definitions", strings.Replace(body, f.p1, f.p2, 1)), 422, "wrong project")
	p, _ := f.server.teamCallPrincipal(auth.Principal{Subject: f.userName}, "GET", "/api/v1/knowledge-bases")
	query := func(q string) toolOutcome { return f.server.searchLocal(context.Background(), p, f.p1, ref, q, 5) }
	result := query("orders")
	if result.failed || !strings.Contains(result.content, "Monday") || strings.Contains(result.content, "Tuesday") || !strings.Contains(result.content, a) {
		t.Fatal(result)
	}
	if !query("private").failed {
		t.Fatal("guardrail bypass")
	}
	source := path + "/" + first.Sources[0]["id"].(string)
	expectStatus(t, f.admin("PUT", source, `{"name":"Orders","text":"Orders arrive Friday.","revision":1}`), 200, "update")
	if current := query("orders"); !strings.Contains(current.content, "Friday") || strings.Contains(current.content, "Monday") {
		t.Fatal(current)
	}
	run := agentteam.Run{ID: "atr-fixture", ProjectID: f.p1, Snapshot: agentteam.Snapshot{Members: []agentteam.MemberSnapshot{{DefinitionContent: agentteam.DefinitionContent{Tools: []agentteam.ToolGrant{{Kind: "knowledge", Ref: ref}}}}}}}
	r := httptest.NewRequest("GET", "/api/v1/team-runs", nil)
	r = r.WithContext(auth.WithPrincipal(r.Context(), p))
	if !f.server.canReadRun(r, run) {
		t.Fatal("expected run access")
	}
	// The owner can read the run, but a token must also hold both services.
	for services, want := range map[string]bool{"agents": false, "agents,langflow": true} {
		scope := strings.Split(services, ",")
		created, err := f.repo.CreateAPIToken(f.userName, api.CreateAPITokenRequest{Name: "scoped", Services: scope, ProjectIDs: []string{f.p1}, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		token := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Services: scope, ProjectIDs: []string{f.p1}, Provisioned: true, Credential: "api_token", TokenID: created.Token.ID}
		if got := f.server.canReadRun(r.WithContext(auth.WithPrincipal(r.Context(), token)), run); got != want {
			t.Fatalf("token with %s: read %v, want %v", services, got, want)
		}
	}
	attach := func(id string) {
		expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", fmt.Sprintf(`{"policy_id":%q,"principal_type":"user","principal_id":%q}`, id, f.userName)), 201, "attach")
	}
	createPolicy(t, f, `{"name":"Network evidence","statements":[{"effect":"deny","actions":["rag:Query"],"resources":["*"],"conditions":{"ip_cidr":["203.0.113.0/24"]}}]}`)
	attach("network-evidence")
	if !query("orders").failed || !f.server.canReadRun(r, run) {
		t.Fatal("wrong IP handling")
	}
	r.RemoteAddr = "203.0.113.2:8080"
	if f.server.canReadRun(r, run) {
		t.Fatal("IP deny bypassed")
	}
	r.RemoteAddr = "192.0.2.1:8080"
	hour := time.Now().UTC().Hour()
	createPolicy(t, f, fmt.Sprintf(`{"name":"Timed evidence","statements":[{"effect":"deny","actions":["rag:Query"],"resources":["*"],"conditions":{"utc_hours":{"start":%d,"end":%d}}}]}`, hour, (hour+2)%24))
	attach("timed-evidence")
	if !query("orders").failed || f.server.canReadRun(r, run) {
		t.Fatal("conditional deny bypass")
	}
	createPolicy(t, f, `{"name":"No agent evidence","statements":[{"effect":"deny","actions":["rag:Query"],"resources":["*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", fmt.Sprintf(`{"policy_id":"no-agent-evidence","principal_type":"user","principal_id":%q}`, f.userName)), 201, "attach")
	if strings.Contains(list(), ref) || !query("orders").failed {
		t.Fatal("revoked knowledge still accessible")
	}
}

func TestTeamKnowledgeHiddenRun(t *testing.T) {
	h := newTeamHarness(t, store.New())
	team := h.team([]string{h.definition("worker", nil)}, nil)
	body := mustJSON(t, map[string]any{"team_id": team, "input": "question", "idempotency_key": "repeat"})
	const runs = "/api/v1/team-runs"
	run := decodeTeam[teamRunView](t, h.api("POST", runs, body, 202))
	// Simulate a historical snapshot with a removed index. The current
	// team no longer has that grant and still passes ordinary admission.
	_, err := store.UpdateDoc(h.server.store, teamRunKind, run.ID, func(r agentteam.Run, _ bool) (agentteam.Run, error) {
		r.Snapshot.Members[0].Tools = []agentteam.ToolGrant{{Kind: "knowledge", Ref: "kb-" + strings.Repeat("a", 64)}}
		r.Report = "restricted-passage"
		return r, nil
	}, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	const id = "apr-123456781234567812345678"
	_, err = store.UpdateDoc(h.server.store, agentApprovalKind, id, func(_ agentApproval, _ bool) (agentApproval, error) {
		return agentApproval{ID: id, ProjectID: h.project, RunID: run.ID, Source: "team_run", Status: "pending", Message: "restricted-passage"}, nil
	}, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	const approvals = "/api/v1/agent-approvals"
	for _, path := range []string{runs, approvals + "?run_id=" + run.ID} {
		if strings.Contains(string(h.api("GET", path, "", 200)), run.ID) {
			t.Fatal("hidden item in list")
		}
	}
	for _, path := range []string{runs + "/" + run.ID, runs + "/" + run.ID + "/workers", runs + "/" + run.ID + "/events", approvals + "/" + id} {
		h.api("GET", path, "", 404)
	}
	h.api("POST", approvals+"/"+id+"/decision", `{"decision":"approve"}`, 404)
	h.api("POST", runs, body, 404)
	if strings.Contains(string(h.api("POST", runs+"/"+run.ID+"/cancel", "{}", 202)), "restricted-passage") {
		t.Fatal("report in cancellation")
	}
}

func TestTeamRunsCountHiddenKnowledge(t *testing.T) {
	f := newIAMFixture(t)
	const viewer, other = "viewer-1", "viewer-2"
	// The viewer role cannot search knowledge. A project member can until a policy denies it.
	f.provision(f.userName, "user", []string{f.p1}, "agents", "langflow")
	f.provision(viewer, "viewer", []string{f.p1}, "agents", "langflow")
	f.provision(other, "viewer", []string{f.p2}, "agents", "langflow")
	base := decodeBody[knowledgeSummary](t, f.admin("POST", ragPath+"/bases", ragJSON(t, map[string]string{"name": "Shipping", "project_id": f.p1}))).ID
	manual := decodeBody[ragSummary](t, f.admin("POST", ragPath, ragJSON(t, map[string]any{"project_id": f.p1, "knowledge_base_ids": []string{base}, "settings": rag.Defaults(), "name": "Manual"}))).ID
	expectStatus(t, f.admin("POST", ragPath+"/"+manual+"/sources", ragJSON(t, map[string]string{"knowledge_base_id": base, "name": "Orders", "text": "Orders arrive Monday."})), 201, "source")
	ref, gone := "kb-"+manual[4:]+base[6:], "kb-"+strings.Repeat("a", 64)
	start := time.Now().UTC()
	hex := func(n int) string { return fmt.Sprintf("%024x", n) }
	addTeam := func(n int, project string) string {
		id := "atm-" + hex(n)
		if _, err := store.UpdateDoc(f.repo, agentTeamKind, id, func(agentTeamDoc, bool) (agentTeamDoc, error) {
			return agentTeamDoc{ID: id, ProjectID: project, Revision: 1}, nil
		}, "fixture", "fixture"); err != nil {
			t.Fatal(err)
		}
		return id
	}
	added := 0
	addRun := func(project, team, ref string, age time.Duration) string {
		added++
		run := agentteam.Run{ID: "atr-" + hex(added), ProjectID: project, TeamID: team, Status: agentteam.RunSucceeded, CreatedAt: start.Add(-age)}
		if ref != "" {
			run.Subject, run.Report = "restricted-starter", "restricted-passage"
			run.Snapshot.Members = []agentteam.MemberSnapshot{{DefinitionContent: agentteam.DefinitionContent{Tools: []agentteam.ToolGrant{{Kind: "knowledge", Ref: ref}}}}}
		}
		if _, err := store.UpdateDoc(f.repo, teamRunKind, run.ID, func(agentteam.Run, bool) (agentteam.Run, error) { return run, nil }, "fixture", "fixture"); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	one, two, foreign := addTeam(1, f.p1), addTeam(2, f.p1), addTeam(3, f.p2)
	open := addRun(f.p1, one, "", 0)
	restricted := addRun(f.p1, one, ref, 0)
	deleted := addRun(f.p1, "atm-"+hex(9), ref, 0)
	addRun(f.p2, foreign, gone, 0)

	type listing struct {
		Items  []agentteam.Run `json:"items"`
		Hidden []hiddenRuns    `json:"hidden"`
	}
	list := func(subject, query string) (listing, string) {
		t.Helper()
		res := f.as(subject, []string{auth.RoleViewer}, "GET", "/api/v1/team-runs"+query, "")
		expectStatus(t, res, 200, "runs")
		return decodeBody[listing](t, res), res.Body.String()
	}
	want := func(subject, query string, items int, hidden ...hiddenRuns) string {
		t.Helper()
		got, body := list(subject, query)
		if len(got.Items) != items || got.Hidden == nil || fmt.Sprint(got.Hidden) != fmt.Sprint(append([]hiddenRuns{}, hidden...)) {
			t.Fatalf("%s %q: %d items, hidden %v, want %d and %v", subject, query, len(got.Items), got.Hidden, items, hidden)
		}
		return body
	}
	// With search access nothing is left out, and other projects are not mentioned.
	want(f.userName, "", 3)
	want(other, "", 0, hiddenRuns{f.p2, 1})

	createPolicy(t, f, `{"name":"No search","statements":[{"effect":"deny","actions":["rag:Query"],"resources":["*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", fmt.Sprintf(`{"policy_id":"no-search","principal_type":"user","principal_id":%q}`, f.userName)), 201, "attach")
	want(f.userName, "", 1, hiddenRuns{f.p1, 2})
	body := want(viewer, "", 1, hiddenRuns{f.p1, 2})
	for _, secret := range []string{restricted, deleted, ref, manual, base, "restricted-", f.p2} {
		if strings.Contains(body, secret) {
			t.Fatalf("list reveals %q: %s", secret, body)
		}
	}
	if !strings.Contains(body, open) {
		t.Fatal("readable run missing")
	}
	// A hidden run answers exactly like an unknown ID.
	hidden := f.as(viewer, nil, "GET", "/api/v1/team-runs/"+restricted, "")
	unknown := f.as(viewer, nil, "GET", "/api/v1/team-runs/atr-"+hex(999), "")
	if hidden.Code != 404 || unknown.Code != 404 || hidden.Body.String() != unknown.Body.String() {
		t.Fatalf("hidden %d %s, unknown %d %s", hidden.Code, hidden.Body, unknown.Code, unknown.Body)
	}
	// Filters narrow the count. A team that is foreign, deleted or invented says nothing.
	want(viewer, "?team_id="+one, 1, hiddenRuns{f.p1, 1})
	want(viewer, "?team_id="+two, 0)
	want(viewer, "?project_id="+f.p1, 1, hiddenRuns{f.p1, 2})
	want(viewer, "?project_id="+f.p2, 0)
	missing := want(viewer, "?team_id=atm-"+hex(777), 0)
	for _, id := range []string{foreign, "atm-" + hex(9)} {
		if got := want(viewer, "?team_id="+id, 0); got != missing {
			t.Fatalf("team %s answers %s, unknown team answers %s", id, got, missing)
		}
	}
	// A full list drops older runs because of its length. Those are not hidden by knowledge.
	for range teamRunListLimit {
		addRun(f.p1, two, "", time.Minute)
	}
	addRun(f.p1, two, ref, time.Hour)
	want(viewer, "", teamRunListLimit, hiddenRuns{f.p1, 2})
}
