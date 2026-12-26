package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestPersonalDefinition(t *testing.T) {
	h := newTeamHarness(t, store.New())
	const base = "/api/v1/agent-definitions"
	const body = `{"project_id":"personal","name":"notes","description":"Summarize","instructions":"Summarize notes","workspace":"none"}`
	d := decodeTeam[agentDefinitionDoc](t, h.api("POST", base, body, 201))
	if d.ProjectID != "personal" || d.OwnerSubject != h.starter.Subject {
		t.Fatal("missing owner")
	}
	path := base + "/" + d.ID
	h.api("GET", path, "", 200)
	h.api("PUT", path, strings.Replace(body, `"name"`, `"revision":1,"name"`, 1), 200)
	h.api("PUT", path, strings.Replace(body, `"name"`, `"revision":2,"tools":[{"kind":"sandbox"}],"name"`, 1), 422)
	h.api("POST", "/api/v1/agent-teams", mustJSON(t, map[string]any{"project_id": h.project, "name": "example", "coordinator": map[string]string{"instructions": "Lead"}, "members": []string{d.ID}}), 422)
	for _, other := range []auth.Principal{{Subject: "bob", Roles: []string{auth.RoleAdmin}}, {Subject: h.starter.Subject, WorkspaceProjectID: h.project}, {Subject: h.starter.Subject, Credential: "api_token", ProjectIDs: []string{h.project}}} {
		if other.Subject == h.starter.Subject && h.callAs(other, "POST", base, body).Code != 403 {
			t.Fatal("restricted credential created personal definition")
		}
		for _, req := range [][2]string{{"GET", path}, {"GET", path + "/revisions"}, {"PUT", path}, {"DELETE", path}} {
			if res := h.callAs(other, req[0], req[1], body); res.Code != 404 {
				t.Fatalf("%v got %d", req, res.Code)
			}
		}
		if strings.Contains(h.callAs(other, "GET", base, "").Body.String(), d.ID) {
			t.Fatal("private definition listed")
		}
	}
	h.starter.Subject = "bob"
	h.api("POST", base, body, 201)
}

func TestPersonalTrial(t *testing.T) {
	h := newTeamHarness(t, store.New())
	const base = "/api/v1/agent-definitions"
	d := decodeTeam[agentDefinitionDoc](t, h.api("POST", base, `{"project_id":"personal","name":"notes","description":"Summarize","instructions":"Summarize notes","workspace":"none"}`, 201))
	path := base + "/" + d.ID + "/trial"
	const body = `{"revision":1,"question":"Summarize apples"}`
	reply := "Apples"
	h.runner.script = func(_ context.Context, r turnRequest) (turnResponse, error) {
		if len(r.Tools) != 1 || r.Tools[0].Name != "finish" || !strings.Contains(r.System, "Summarize notes") {
			t.Fatal("trial grants or instructions")
		}
		return turnResponse{Model: "fixture", Content: reply}, nil
	}
	if res := h.callAs(auth.Principal{Subject: "bob", Roles: []string{auth.RoleAdmin}}, "POST", path, body); res.Code != 404 {
		t.Fatal(res.Code)
	}
	h.api("POST", path, `{"revision":2,"question":"stale"}`, 409)
	h.api("POST", path, `{"revision":1,"question":" "}`, 422)
	if len(h.runner.calls) != 0 {
		t.Fatal("premature execution")
	}
	h.api("POST", path, body, 200)
	reply = "<kionga-data>private</kionga-data>"
	h.api("POST", path, body, 422)
	h.runner.script = func(_ context.Context, r turnRequest) (turnResponse, error) {
		if _, err := h.repository.UpsertUserAccess(h.starter.Subject, api.UpsertUserAccessRequest{Role: auth.RoleViewer}, "admin"); err != nil {
			t.Fatal(err)
		}
		return turnResponse{Model: "fixture", Content: "must not return"}, nil
	}
	h.api("POST", path, body, 422)
}
