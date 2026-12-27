package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/storage"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// importStore stands in for the storage proxy. answer replaces its reply to a
// write; files holds what it kept.
func importStore(t *testing.T) (files map[string]string, answer *func(http.ResponseWriter)) {
	t.Helper()
	files, answer = map[string]string{}, new(func(http.ResponseWriter))
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			_, _ = w.Write([]byte(`{"objects":[],"prefixes":[]}`))
			return
		}
		content, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Type") != "text/csv" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		if *answer != nil {
			(*answer)(w)
			return
		}
		files[r.URL.Query().Get("bucket")+"/"+r.URL.Query().Get("key")] = string(content)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]int{"size": len(content)})
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	return files, answer
}

func importPath(id, name string) string {
	return "/api/v1/datasets/" + id + "/files?name=" + url.QueryEscape(name)
}

func allowImport(t *testing.T, f *iamFixture, subject, resource string) {
	t.Helper()
	granted := createPolicy(t, f, mustJSON(t, map[string]any{"name": "Import " + knowledgeID(), "statements": []map[string]any{{"effect": "allow", "actions": []string{"dataset:Import"}, "resources": []string{resource}}}}))
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", mustJSON(t, map[string]string{"policy_id": granted.ID, "principal_type": "user", "principal_id": subject})), 201, "attach")
}

func TestDatasetImportNeedsItsOwnPermission(t *testing.T) {
	const csv = "id,name\n1,Ada\n"
	for name, test := range map[string]struct {
		role     string
		resource func(f *iamFixture) string
		buckets  []string
		want     int
	}{
		"no grant":        {"user", nil, []string{"team-data"}, 403},
		"engineer":        {"engineer", nil, []string{"team-data"}, 403},
		"granted":         {"user", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p1, "team-data") }, []string{"team-data"}, 201},
		"engineer grant":  {"engineer", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p1, "team-data") }, []string{"team-data"}, 201},
		"other project":   {"user", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p2, "team-data") }, []string{"team-data"}, 403},
		"other bucket":    {"user", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p1, "more-data") }, []string{"team-data"}, 403},
		"bucket not held": {"user", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p1, "team-data") }, []string{"more-data"}, 404},
		"viewer":          {"viewer", func(f *iamFixture) string { return policy.DatasetBucketResource(f.p1, "team-data") }, []string{"team-data"}, 403},
	} {
		t.Run(name, func(t *testing.T) {
			files, _ := importStore(t)
			f := newIAMFixture(t)
			id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
			if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: test.role, Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: test.buckets}}, "admin"); err != nil {
				t.Fatal(err)
			}
			if test.resource != nil {
				allowImport(t, f, f.userName, test.resource(f))
			}
			got := f.user("POST", importPath(id, "a.csv"), csv)
			if got.Code != test.want || (len(files) == 1) != (test.want == 201) {
				t.Fatalf("%d %s, stored %v", got.Code, got.Body, files)
			}
			listed := f.user("GET", "/api/v1/datasets", "").Body.String()
			if test.want != 404 && strings.Contains(listed, `"can_import":true`) != (test.want == 201) {
				t.Errorf("the list disagrees with the import: %s", listed)
			}
		})
	}
}

func TestDatasetImportChecksTheWholeFile(t *testing.T) {
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	long := "id,name\n" + strings.Repeat("1,Ada\n", 20000)
	for name, test := range map[string]struct {
		file, content string
		want          int
	}{
		"late bad row":   {"a.csv", long + "hunter2\n", 422},
		"header only":    {"a.csv", "id,name\n", 422},
		"empty":          {"a.csv", "", 422},
		"too large":      {"a.csv", "id\n" + strings.Repeat("1\n", storage.MaxImport/2), 413},
		"not csv":        {"a.txt", long, 422},
		"parent":         {"../a.csv", long, 422},
		"hidden parent":  {"b/../../a.csv", long, 422},
		"absolute":       {"/a.csv", long, 422},
		"unsigned chars": {"a+b.csv", long, 422},
		"no name":        {"", long, 422},
		"too long":       {strings.Repeat("a", 1100) + ".csv", long, 422},
	} {
		got := f.admin("POST", importPath(id, test.file), test.content)
		if got.Code != test.want || strings.Contains(got.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s, want %d", name, got.Code, got.Body, test.want)
		}
	}
	if len(files) != 0 || len(store.ListDocs[datasetImport](f.repo, datasetImportKind)) != 0 {
		t.Fatalf("a refused file was sent: %v", files)
	}
	saved := decodeBody[datasetImport](t, f.admin("POST", importPath(id, "2026/Jan sales.CSV"), long))
	if saved.Rows != 20000 || saved.State != "saved" || files["team-data/orders/2026/Jan sales.CSV"] != long {
		t.Fatalf("%+v", saved)
	}
}

func TestDatasetImportSaysWhatHappened(t *testing.T) {
	refuse := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) { w.WriteHeader(status); _, _ = w.Write([]byte(body)) }
	}
	for name, test := range map[string]struct {
		answer      func(http.ResponseWriter)
		want        int
		code, state string
		nothing     bool
	}{
		"exists":        {refuse(502, `{"code":"exists"}`), 409, "already_exists", "refused", true},
		"refused":       {refuse(502, `{"code":"access_denied"}`), 502, "storage_refused", "refused", true},
		"store down":    {refuse(502, `{"code":"unreachable"}`), 502, "storage_refused", "refused", true},
		"old proxy":     {refuse(405, "Method Not Allowed"), 502, "storage_outdated", "refused", true},
		"unconfirmed":   {refuse(502, `{"code":"unconfirmed"}`), 502, "storage_unconfirmed", "unknown", false},
		"wrong size":    {refuse(201, `{"size":3}`), 502, "storage_unconfirmed", "unknown", false},
		"not an answer": {refuse(200, `<html>`), 502, "storage_unconfirmed", "unknown", false},
		"cut off":       {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, 502, "storage_unconfirmed", "unknown", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, answer := importStore(t)
			f := newIAMFixture(t)
			id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
			*answer = test.answer
			got := f.admin("POST", importPath(id, "a.csv"), "id\n1\n")
			if got.Code != test.want || !strings.Contains(got.Body.String(), `"`+test.code+`"`) || strings.Contains(got.Body.String(), "Nothing was") != test.nothing {
				t.Errorf("%d %s", got.Code, got.Body)
			}
			records := store.ListDocs[datasetImport](f.repo, datasetImportKind)
			if len(records) != 1 || records[0].State != test.state || records[0].Actor != "root" || records[0].Key != "orders/a.csv" {
				t.Errorf("record %+v, want %s", records, test.state)
			}
			seen := map[string]bool{}
			for _, event := range f.repo.Audit() {
				seen[event.Action] = true
			}
			if !seen["dataset.import_started"] || !seen["dataset.import_"+test.state] {
				t.Errorf("audit: %v", seen)
			}
		})
	}
	t.Run("no proxy", func(t *testing.T) {
		importStore(t)
		f := newIAMFixture(t)
		id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
		t.Setenv("STORAGE_PROXY_URL", "http://127.0.0.1:1")
		if got := f.admin("POST", importPath(id, "a.csv"), "id\n1\n"); !strings.Contains(got.Body.String(), "storage_refused") {
			t.Errorf("%d %s", got.Code, got.Body)
		}
	})
}

func TestDatasetImportLimitsFilesInMemory(t *testing.T) {
	importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	for range cap(datasetImports) {
		datasetImports <- struct{}{}
	}
	got := f.admin("POST", importPath(id, "a.csv"), "id\n1\n")
	for range cap(datasetImports) {
		<-datasetImports
	}
	if got.Code != 503 || got.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s", got.Code, got.Body)
	}
	expectStatus(t, f.admin("POST", importPath(id, "a.csv"), "id\n1\n"), 201, "a free slot")
}
