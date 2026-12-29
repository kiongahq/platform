package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestFailedTrialSaysWhy(t *testing.T) {
	h := newTeamHarness(t, store.New())
	const base = "/api/v1/agent-definitions"
	d := decodeTeam[agentDefinitionDoc](t, h.api("POST", base, `{"project_id":"personal","name":"notes","description":"Summarize","instructions":"Summarize notes","workspace":"none"}`, 201))
	failed := func(code string, wait int) turnResponse {
		return turnResponse{Error: &turnError{Code: code, Message: "VIOLET provider detail", RetryAfterSeconds: wait}}
	}
	for _, test := range []struct {
		name       string
		reply      turnResponse
		err        error
		code, says string
	}{
		{"slow", turnResponse{}, fmt.Errorf("VIOLET: %w", context.DeadlineExceeded), "runner_timeout", "did not answer in time"},
		{"runner away", turnResponse{}, errors.New("VIOLET dial"), "runner_unavailable", "cannot be reached"},
		{"runner status", turnResponse{}, fmt.Errorf("VIOLET 500: %w", errRunnerResponse), "runner_unavailable", "cannot use"},
		{"no model named", turnResponse{Content: "Apples"}, nil, "runner_unavailable", "which model"},
		{"busy", failed("rate_limited", 0), nil, "rate_limited", "busy. Try again later"},
		{"busy for a time", failed("rate_limited", 30), nil, "rate_limited", "in 30 seconds"},
		{"model away", failed("provider_unavailable", 0), nil, "provider_unavailable", "cannot be reached"},
		{"refused", failed("invalid_request", 0), nil, "invalid_request", "token limit"},
		{"model error", failed("model_error", 0), nil, "model_error", "no usable answer"},
		{"a code of a later runner", failed("VIOLET", 0), nil, "model_error", "no usable answer"},
	} {
		h.runner.script = func(context.Context, turnRequest) (turnResponse, error) { return test.reply, test.err }
		res := h.api("POST", base+"/"+d.ID+"/trial", `{"revision":1,"question":"Summarize apples"}`, 503)
		got := decodeTeam[api.APIError](t, res)
		if got.Error != test.code || !strings.Contains(got.Message, test.says) || strings.Contains(string(res), "VIOLET") {
			t.Errorf("%s: %+v", test.name, got)
		}
	}
}

func TestSlowPersonalTrial(t *testing.T) {
	h := newTeamHarness(t, store.New())
	const base = "/api/v1/agent-definitions"
	d := decodeTeam[agentDefinitionDoc](t, h.api("POST", base, `{"project_id":"personal","name":"notes","description":"Summarize","instructions":"Summarize notes","workspace":"none"}`, 201))
	h.runner.script = func(context.Context, turnRequest) (turnResponse, error) {
		time.Sleep(120 * time.Millisecond)
		return turnResponse{Model: "fixture", Content: "Apples"}, nil
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), h.starter)))
	}))
	ts.Config.WriteTimeout = 40 * time.Millisecond
	ts.Start()
	defer ts.Close()
	res, err := ts.Client().Post(ts.URL+base+"/"+d.ID+"/trial", "application/json", strings.NewReader(`{"revision":1,"question":"Summarize apples"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || !strings.Contains(string(body), "Apples") {
		t.Fatal(res.StatusCode, err)
	}
}
func TestReportBoundaries(t *testing.T) {
	if boundaryLeak("quoted &lt;kionga-data") || boundaryLeak("</kionga-data>") || !boundaryLeak("＜ KIONGA_DATA") || !boundaryLeak(`&lt;kionga-data nonce="secret"`) {
		t.Fatal("frame check")
	}
}
