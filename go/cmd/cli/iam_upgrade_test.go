package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/httpapi"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func TestIAMUpgradeCheckReportsAttachedWildcardDenies(t *testing.T) {
	data := store.New()
	if _, err := data.UpsertUserAccess("ops-bot", api.UpsertUserAccessRequest{Email: "ops-bot@example.com", Role: "engineer", Storage: api.StorageGrant{SizeGB: 1}, Compute: api.ComputeGrant{Profile: "starter"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	handler := httpapi.New(data, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}})))
	}))
	defer server.Close()
	post := func(path, body string) {
		t.Helper()
		response, err := server.Client().Post(server.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("POST %s: %d", path, response.StatusCode)
		}
	}

	var out, errs bytes.Buffer
	if code := iamUpgradeCheck(server.Client(), server.URL, nil, &out, &errs); code != 0 || !strings.Contains(out.String(), `"findings": []`) {
		t.Fatalf("built-in baselines alone must pass: %d %s %s", code, out.String(), errs.String())
	}

	post("/api/v1/admin/iam/policies", `{"name":"Change freeze","statements":[{"sid":"Freeze","effect":"deny","actions":["*"],"resources":["kionga:*"]}]}`)
	post("/api/v1/admin/iam/policies", `{"name":"No pipelines","statements":[{"effect":"deny","actions":["pipeline:*"],"resources":["*"]}]}`)
	post("/api/v1/admin/iam/attachments", `{"policy_id":"change-freeze","principal_type":"user","principal_id":"ops-bot"}`)
	out.Reset()
	errs.Reset()
	code := iamUpgradeCheck(server.Client(), server.URL, nil, &out, &errs)
	if code != 3 {
		t.Fatalf("want exit 3, got %d: %s %s", code, out.String(), errs.String())
	}
	var result struct {
		Findings []struct {
			PolicyID   string   `json:"policy_id"`
			Actions    []string `json:"newly_denied_actions"`
			AttachedTo []string `json:"attached_to"`
		} `json:"findings"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 1 || result.Findings[0].PolicyID != "change-freeze" || len(result.Findings[0].Actions) != 17 ||
		len(result.Findings[0].AttachedTo) != 1 || result.Findings[0].AttachedTo[0] != "user:ops-bot" {
		t.Fatalf("unexpected findings: %s", out.String())
	}

	// A saved policies response works offline.
	saved := filepath.Join(t.TempDir(), "policies.json")
	_ = os.WriteFile(saved, []byte(`{"items":[{"id":"bucket","name":"Bucket","statements":[{"effect":"deny","actions":["storage:*"],"resources":["kionga:storage/bucket/raw"]}]}]}`), 0o600)
	out.Reset()
	if code := iamUpgradeCheck(nil, "", []string{saved}, &out, &errs); code != 3 || !strings.Contains(out.String(), "storage:Read") {
		t.Fatalf("file mode: %d %s", code, out.String())
	}
}
