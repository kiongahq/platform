package httpapi

import (
	"encoding/json"
	"fmt"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/pkg/api"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const validDesign = `{"project_id":"prj-demo","name":"Support agent","revision":0,"nodes":[{"id":"input","kind":"input","name":"Input","x":10,"y":20},{"id":"output","kind":"output","name":"Output","x":300,"y":20}],"edges":[{"from":"input","to":"output"}]}`

func designRequest(method, path, body, role string) *http.Request {
	r := newTestRequest(method, path, strings.NewReader(body))
	return r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "user-1", Roles: []string{role}, Provisioned: true, Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}}))
}
func TestAgentDesignCRUDAndRevisionConflict(t *testing.T) {
	server, repo := accessServer(t)
	_, err := repo.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}, Storage: api.StorageGrant{SizeGB: 10}, Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	create := httptest.NewRecorder()
	server.ServeHTTP(create, designRequest("POST", "/api/v1/agent-designs", validDesign, auth.RoleUser))
	if create.Code != 201 {
		t.Fatalf("create: %d %s", create.Code, create.Body.String())
	}
	var item agentDesign
	if err := json.Unmarshal(create.Body.Bytes(), &item); err != nil {
		t.Fatal(err)
	}
	if item.Revision != 1 || item.OwnerSubject != "user-1" {
		t.Fatalf("metadata: %#v", item)
	}
	list := httptest.NewRecorder()
	server.ServeHTTP(list, designRequest("GET", "/api/v1/agent-designs", "", auth.RoleUser))
	if !strings.Contains(list.Body.String(), item.ID) {
		t.Fatalf("missing design: %s", list.Body.String())
	}
	update := strings.Replace(validDesign, `"revision":0`, `"revision":1`, 1)
	put := httptest.NewRecorder()
	server.ServeHTTP(put, designRequest("PUT", "/api/v1/agent-designs/"+item.ID, update, auth.RoleUser))
	if put.Code != 200 {
		t.Fatalf("update: %d %s", put.Code, put.Body.String())
	}
	var revised agentDesign
	if err := json.Unmarshal(put.Body.Bytes(), &revised); err != nil {
		t.Fatal(err)
	}
	if revised.Revision != 2 || len(revised.History) != 1 || revised.History[0].Revision != 1 {
		t.Fatalf("revision history: %#v", revised)
	}
	stale := httptest.NewRecorder()
	server.ServeHTTP(stale, designRequest("PUT", "/api/v1/agent-designs/"+item.ID, update, auth.RoleUser))
	if stale.Code != 409 {
		t.Fatalf("stale update: %d", stale.Code)
	}
	if auth.Allowed(auth.Principal{Roles: []string{auth.RoleViewer}}, http.MethodPut, "/api/v1/agent-designs/"+item.ID) {
		t.Fatal("viewer should not be able to change a design")
	}
}
func TestAgentDesignRejectsCycleAndUnassignedProject(t *testing.T) {
	server, _ := accessServer(t)
	cyclic := strings.Replace(validDesign, `{"from":"input","to":"output"}`, `{"from":"input","to":"output"},{"from":"output","to":"input"}`, 1)
	var request saveDesignRequest
	if err := json.Unmarshal([]byte(cyclic), &request); err != nil {
		t.Fatal(err)
	}
	if len(validateAgentDesign(request)) == 0 {
		t.Fatal("cycle was accepted")
	}
	foreign := strings.Replace(validDesign, "prj-demo", "prj-other", 1)
	denied := httptest.NewRecorder()
	server.ServeHTTP(denied, designRequest("POST", "/api/v1/agent-designs", foreign, auth.RoleUser))
	if denied.Code != 403 {
		t.Fatalf("unassigned: %d", denied.Code)
	}
}

func TestAgentDesignSavesDisconnectedDraftNodes(t *testing.T) {
	server, repo := accessServer(t)
	_, err := repo.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}, Storage: api.StorageGrant{SizeGB: 10}, Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(validDesign, `{"id":"output"`, `{"id":"knowledge-1","kind":"knowledge","name":"Search docs","x":180,"y":160,"config":{"knowledge_base":"kb-1"}},{"id":"output"`, 1)
	create := httptest.NewRecorder()
	server.ServeHTTP(create, designRequest("POST", "/api/v1/agent-designs", body, auth.RoleUser))
	if create.Code != 201 {
		t.Fatalf("standalone node: %d %s", create.Code, create.Body.String())
	}
	var design agentDesign
	if err := json.Unmarshal(create.Body.Bytes(), &design); err != nil {
		t.Fatal(err)
	}
	if len(design.Nodes) != 3 || design.Nodes[1].Kind != "knowledge" || len(design.Edges) != 1 {
		t.Fatalf("draft graph: %#v", design)
	}
}

// The console reads the connections of what it saved, so none must be a list too.
func TestDesignWithoutConnectionsAnswersWithAnEmptyList(t *testing.T) {
	server, repo := accessServer(t)
	_, err := repo.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}, Storage: api.StorageGrant{SizeGB: 10}, Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	loose := strings.Replace(validDesign, `{"from":"input","to":"output"}`, "", 1)
	if loose == validDesign {
		t.Fatal("the design still has its connection")
	}
	send := func(method, path, body string, code, lists int) string {
		t.Helper()
		w := httptest.NewRecorder()
		server.ServeHTTP(w, designRequest(method, path, body, auth.RoleUser))
		if answer := w.Body.String(); w.Code != code || strings.Count(answer, `"edges":[]`) != lists || strings.Contains(answer, `"edges":null`) {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, answer)
		}
		return w.Body.String()
	}
	var item agentDesign
	if err := json.Unmarshal([]byte(send("POST", "/api/v1/agent-designs", loose, 201, 1)), &item); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/agent-designs/" + item.ID
	// The second save keeps the first revision in the history.
	send("PUT", path, strings.Replace(loose, `"revision":0`, `"revision":1`, 1), 200, 2)
	send("GET", path, "", 200, 2)
	send("GET", "/api/v1/agent-designs", "", 200, 2)
}

// What can be saved can also be checked, exported and imported: a save fills in
// ports and settings, and there is room for them.
func TestDesignSizeLimitsFitTogether(t *testing.T) {
	server, repo := accessServer(t)
	if _, err := repo.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}, Storage: api.StorageGrant{SizeGB: 10}, Compute: api.ComputeGrant{VCPUs: 2, MemoryGB: 4, MaxVMs: 1, MaxProjects: 1, MaxRuns: 1}}, "admin"); err != nil {
		t.Fatal(err)
	}
	// 100 nodes and 300 connections without ports, filled up to a size.
	sized := func(bytes, revision int) string {
		req := saveDesignRequest{ProjectID: "prj-demo", Name: "Large", Revision: revision, Nodes: []designNode{{ID: "input", Kind: "input", Name: "Question"}, {ID: "output", Kind: "output", Name: "Reply"}}}
		for i := range 98 {
			req.Nodes = append(req.Nodes, designNode{ID: fmt.Sprintf("n%d", i), Kind: "model", Name: "Answer", Config: map[string]string{"a": "", "b": ""}})
		}
		for i := range 98 {
			for j := i + 1; j < 98 && len(req.Edges) < 300; j++ {
				req.Edges = append(req.Edges, designEdge{From: fmt.Sprintf("n%d", i), To: fmt.Sprintf("n%d", j)})
			}
		}
		room := bytes - len(mustJSON(t, req))
		for _, node := range req.Nodes[2:] {
			for key := range node.Config {
				size := min(room, 16000)
				node.Config[key], room = strings.Repeat("x", size), room-size
			}
		}
		if body := mustJSON(t, req); len(body) == bytes {
			return body
		}
		t.Fatalf("no design of %d bytes", bytes)
		return ""
	}
	send := func(method, path, body string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		server.ServeHTTP(w, designRequest(method, path, body, auth.RoleUser))
		if w.Code != code {
			t.Fatalf("%s %s: %d %.300s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	var saved agentDesign
	if err := json.Unmarshal([]byte(send("POST", "/api/v1/agent-designs", sized(maxDesignBytes, 0), 201)), &saved); err != nil {
		t.Fatal(err)
	}
	graph := mustJSON(t, map[string]any{"project_id": "prj-demo", "nodes": saved.Nodes, "edges": saved.Edges, "settings": saved.Settings})
	if len(graph) <= maxDesignBytes {
		t.Fatalf("the save filled in nothing: %d bytes", len(graph))
	}
	path := "/api/v1/agent-designs/" + saved.ID
	send("POST", "/api/v1/agent-designs/validate", graph, 200)
	send("POST", path+"/validate", graph, 200)
	for _, refused := range []string{send("POST", "/api/v1/agent-designs", sized(maxDesignBytes+1, 0), 413), send("PUT", path, sized(maxDesignBytes+1, 1), 413)} {
		if !strings.Contains(refused, "larger than 2 MiB") {
			t.Errorf("the answer does not say why: %s", refused)
		}
	}
	send("PUT", path, sized(maxDesignBytes, 1), 200)
}

// A connection without a port and one that names the default port are the same.
func TestDesignSaveRefusesOneConnectionTwice(t *testing.T) {
	plain, named, other := designEdge{From: "input", To: "check"}, designEdge{From: "input", To: "check", FromPort: "out"}, designEdge{From: "input", To: "check", ToPort: "in"}
	yes, no := designEdge{From: "check", To: "output", FromPort: "true"}, designEdge{From: "check", To: "output", FromPort: "false"}
	for _, test := range []struct {
		edges []designEdge
		want  int
	}{
		{[]designEdge{plain, yes, no}, 0},
		{[]designEdge{plain, plain}, 1},
		{[]designEdge{plain, named}, 1},
		{[]designEdge{named, other, plain}, 2},
		{[]designEdge{plain, yes, no, no}, 1},
	} {
		issues := validateAgentDesign(saveDesignRequest{Name: "Twice", Nodes: []designNode{
			{ID: "input", Kind: "input", Name: "Question"}, {ID: "check", Kind: "condition", Name: "Check"}, {ID: "output", Kind: "output", Name: "Reply"},
		}, Edges: test.edges})
		if got := strings.Count(strings.Join(issues, "\n"), "is duplicated."); got != test.want {
			t.Errorf("%v: %d duplicates, want %d: %v", test.edges, got, test.want, issues)
		}
	}
}

func TestDesignSaveIssuesNameNodesByTheirLabels(t *testing.T) {
	req := saveDesignRequest{Name: "Labels", Nodes: []designNode{
		{ID: "input", Kind: "input", Name: "Question"},
		{ID: "retrieve", Kind: "knowledge", Name: "Search knowledge", X: -1},
		{ID: "output", Kind: "output", Name: "Reply"},
	}, Edges: []designEdge{{From: "input", To: "retrieve", FromPort: "nope"}, {From: "retrieve", To: "output"}, {From: "retrieve", To: "output"}}}
	issues := strings.Join(validateAgentDesign(req), "\n")
	for _, want := range []string{"Search knowledge is outside the canvas.", `Question has no output named "nope".`, "The connection from Search knowledge to Reply is duplicated."} {
		if !strings.Contains(issues, want) {
			t.Errorf("missing %q in:\n%s", want, issues)
		}
	}
}
