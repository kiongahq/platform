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
