package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakePrefect(t *testing.T, deploymentFound bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/deployments/name/training-pipeline/kionga":
			if !deploymentFound {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"id":"dep-1"}`))
		case "/api/deployments/dep-1/create_flow_run":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["name"] != "run-42" {
				t.Errorf("run name not forwarded: %v", payload)
			}
			parameters := payload["parameters"].(map[string]any)
			if parameters["run_id"] != "run-42" {
				t.Errorf("run_id parameter missing: %v", payload)
			}
			_, _ = w.Write([]byte(`{"id":"fr-9"}`))
		case "/api/flow_runs/fr-9/set_state":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			state := payload["state"].(map[string]any)
			if state["type"] != "CANCELLING" {
				t.Errorf("unexpected cancel state: %v", payload)
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected prefect path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestPrefectCreateFlowRun(t *testing.T) {
	server := fakePrefect(t, true)
	defer server.Close()
	prefect := NewPrefect(server.URL, "")
	id, err := prefect.CreateFlowRun(context.Background(), "training-pipeline", "kionga", "run-42", map[string]any{"run_id": "run-42"})
	if err != nil || id != "fr-9" {
		t.Fatalf("unexpected result: %q %v", id, err)
	}
	if err := prefect.CancelFlowRun(context.Background(), "fr-9"); err != nil {
		t.Fatalf("cancel failed: %v", err)
	}
}

func TestPrefectAcceptsAPIConventionURL(t *testing.T) {
	server := fakePrefect(t, true)
	defer server.Close()
	// PREFECT_API_URL conventionally ends in /api; the client must not
	// produce /api/api/... paths.
	prefect := NewPrefect(server.URL+"/api", "")
	id, err := prefect.CreateFlowRun(context.Background(), "training-pipeline", "kionga", "run-42", map[string]any{"run_id": "run-42"})
	if err != nil || id != "fr-9" {
		t.Fatalf("unexpected result: %q %v", id, err)
	}
}

func TestPrefectMissingDeploymentFailsClosed(t *testing.T) {
	server := fakePrefect(t, false)
	defer server.Close()
	prefect := NewPrefect(server.URL, "")
	if _, err := prefect.CreateFlowRun(context.Background(), "training-pipeline", "kionga", "run-42", nil); err == nil {
		t.Fatal("expected deployment resolution error")
	}
}

func TestPrefectFlowRunState(t *testing.T) {
	answer, status := `{"id":"fr-9","state":{"type":"FAILED","id":"st-1","timestamp":"2026-01-01T00:00:00Z","name":"Failed","message":"boom"}}`, http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/flow_runs/fr-9" || r.Header.Get("Authorization") != "Bearer key" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	prefect := NewPrefect(server.URL+"/api", "key")
	state, err := prefect.FlowRunState(context.Background(), "fr-9")
	if err != nil || state != (FlowRunState{Type: "FAILED", ID: "st-1", Timestamp: "2026-01-01T00:00:00Z"}) {
		t.Fatalf("state %+v %v", state, err)
	}
	for _, unclear := range []string{`{}`, `{"id":"fr-9","state":null}`, `{"id":"fr-9","state":{}}`, `<html>sign in</html>`} {
		answer = unclear
		if state, err := prefect.FlowRunState(context.Background(), "fr-9"); err == nil || HTTPStatus(err) != 0 {
			t.Fatalf("%s read as %+v %v", unclear, state, err)
		}
	}
	for _, id := range []string{`"id":"fr-8",`, ""} {
		answer = `{` + id + `"state":{"type":"FAILED"}}`
		if state, err := prefect.FlowRunState(context.Background(), "fr-9"); !errors.Is(err, ErrOtherFlowRun) {
			t.Fatalf("%s read as %+v %v", answer, state, err)
		}
	}
	answer = `{"id":"FR-9","state":{"type":"RUNNING"}}`
	if _, err := prefect.FlowRunState(context.Background(), "fr-9"); err != nil {
		t.Fatalf("the same id in capitals: %v", err)
	}
	status = http.StatusNotFound
	if _, err := prefect.FlowRunState(context.Background(), "fr-9"); HTTPStatus(err) != http.StatusNotFound {
		t.Fatalf("missing flow run: %v", err)
	}
}
