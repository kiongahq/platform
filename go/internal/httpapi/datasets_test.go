package httpapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/storage"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/internal/tabular"
	"github.com/kiongahq/platform/pkg/api"
)

func TestDatasetCatalogScopesProjectBucketAndPrefix(t *testing.T) {
	seen := []url.Values{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Query())
		if r.URL.Path == "/object" {
			_, _ = w.Write([]byte(`{"content":"dataset text"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(storage.Listing{Bucket: r.URL.Query().Get("bucket"), Prefix: r.URL.Query().Get("prefix"), Objects: []storage.Object{{Key: "training/churn/part.csv"}}})
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	repository := store.New()
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Dataset project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	other, err := repository.CreateProject(api.CreateProjectRequest{Name: "Other project"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	admin := domainServer(repository, auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}})
	create := func(projectID, name, bucket string) projectDataset {
		t.Helper()
		body := `{"project_id":"` + projectID + `","name":"` + name + `","bucket":"` + bucket + `","prefix":"training/churn/"}`
		response := call(t, admin, "POST", "/api/v1/admin/datasets", body)
		if response.Code != 201 {
			t.Fatalf("create: %d %s", response.Code, response.Body.String())
		}
		var item projectDataset
		if err := json.Unmarshal(response.Body.Bytes(), &item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	allowed := create(project.ID, "churn-training", "team-data")
	canonical := call(t, admin, "POST", "/api/v1/admin/datasets", `{"project_id":"`+project.ID+`","name":"raw-prefix","bucket":"team-data","prefix":"training/churn"}`)
	if canonical.Code != 201 || !strings.Contains(canonical.Body.String(), `"prefix":"training/churn/"`) {
		t.Fatalf("dataset prefix must include a path boundary: %d %s", canonical.Code, canonical.Body.String())
	}
	create(project.ID, "restricted-bucket", "other-data")
	create(other.ID, "other-project", "team-data")
	_, err = repository.UpsertUserAccess("alice", api.UpsertUserAccessRequest{
		Email: "alice@example.com", Role: "user", Services: []string{"langflow"},
		ProjectIDs: []string{project.ID}, Storage: api.StorageGrant{SizeGB: 10, Buckets: []string{"team-data"}},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	alice := domainServer(repository, auth.Principal{Subject: "alice", Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"langflow"}, ProjectIDs: []string{project.ID}})
	listed := call(t, alice, "GET", "/api/v1/datasets", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), allowed.ID) || strings.Contains(listed.Body.String(), "restricted-bucket") || strings.Contains(listed.Body.String(), "other-project") {
		t.Fatalf("catalog leaked inaccessible dataset: %d %s", listed.Code, listed.Body.String())
	}
	seen = nil // Registration checked each location.
	objects := call(t, alice, "GET", "/api/v1/datasets/"+allowed.ID+"/objects?prefix=part", "")
	if objects.Code != 200 || len(seen) != 1 || seen[0].Get("bucket") != "team-data" || seen[0].Get("prefix") != "training/churn/part" {
		t.Fatalf("object listing escaped assigned prefix: %d, upstream=%v", objects.Code, seen)
	}
	preview := call(t, alice, "GET", "/api/v1/datasets/"+allowed.ID+"/object?key=training/churn/part.csv", "")
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), "dataset text") {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body.String())
	}
	for _, path := range []string{
		"/api/v1/datasets/" + allowed.ID + "/objects?prefix=../private",
		"/api/v1/datasets/" + allowed.ID + "/object?key=training/private.csv",
		"/api/v1/datasets/" + allowed.ID + "/object?key=training/churn-private.csv",
	} {
		response := call(t, alice, "GET", path, "")
		if response.Code != 422 || len(seen) != 2 {
			t.Fatalf("out-of-prefix read reached proxy: %d, upstream=%v", response.Code, seen)
		}
	}
}

// datasetStore stands in for the storage proxy, with one real bucket.
func datasetStore(t *testing.T, files map[string]string) {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, refuse := r.URL.Query(), func(code string) {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "raw store text", "code": code})
		}
		switch bucket := query.Get("bucket"); {
		case bucket == "locked-data":
			refuse("access_denied")
		case bucket == "offline-data":
			refuse("unreachable")
		case bucket != "team-data":
			refuse("missing_bucket")
		case r.URL.Path == "/objects":
			listing := storage.Listing{Bucket: bucket, Prefix: query.Get("prefix"), Objects: []storage.Object{}, Prefixes: []string{}}
			for key, content := range files {
				if rest, ok := strings.CutPrefix(key, query.Get("prefix")); ok && !strings.Contains(rest, "/") {
					listing.Objects = append(listing.Objects, storage.Object{Key: key, Size: int64(len(content))})
				} else if ok {
					folder, _, _ := strings.Cut(rest, "/")
					listing.Prefixes = append(listing.Prefixes, query.Get("prefix")+folder+"/")
				}
			}
			_ = json.NewEncoder(w).Encode(listing)
		default:
			content, ok := files[query.Get("key")]
			if !ok {
				refuse("not_found")
				return
			}
			_ = json.NewEncoder(w).Encode(storage.Preview{Bucket: bucket, Key: query.Get("key"), Content: content, Truncated: strings.Contains(query.Get("key"), "large")})
		}
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
}

func registerDataset(t *testing.T, f *iamFixture, project, name, bucket, prefix string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	response := f.admin("POST", "/api/v1/admin/datasets", mustJSON(t, map[string]string{"project_id": project, "name": name, "bucket": bucket, "prefix": prefix}))
	if response.Code != http.StatusCreated {
		return "", response
	}
	return decodeBody[projectDataset](t, response).ID, response
}

func TestDatasetRegistrationChecksTheLocation(t *testing.T) {
	datasetStore(t, map[string]string{"orders/a.csv": "id\n1\n"})
	f := newIAMFixture(t)
	if _, refused := registerDataset(t, f, f.p1, "missing", "no-such-bucket", ""); refused.Code != 422 || !strings.Contains(refused.Body.String(), "bucket_not_found") {
		t.Fatalf("missing bucket: %d %s", refused.Code, refused.Body)
	}
	if listed := f.admin("GET", "/api/v1/datasets", ""); !strings.Contains(listed.Body.String(), `"total":0`) {
		t.Fatal("a refused dataset was saved: ", listed.Body)
	}
	for name, test := range map[string]struct{ bucket, prefix, state string }{
		"listed":  {"team-data", "orders", "listed"},
		"empty":   {"team-data", "nothing-here", "empty"},
		"locked":  {"locked-data", "", "access_denied"},
		"offline": {"offline-data", "", "unverified"},
	} {
		if _, saved := registerDataset(t, f, f.p1, name, test.bucket, test.prefix); saved.Code != 201 || !strings.Contains(saved.Body.String(), `"state":"`+test.state+`"`) {
			t.Errorf("%s: %d %s", name, saved.Code, saved.Body)
		}
	}
	t.Setenv("STORAGE_PROXY_URL", "http://127.0.0.1:1")
	if _, saved := registerDataset(t, f, f.p1, "no-proxy", "team-data", ""); saved.Code != 201 || !strings.Contains(saved.Body.String(), `"state":"unverified"`) {
		t.Errorf("without a storage proxy: %d %s", saved.Code, saved.Body)
	}
}

// Two people can register the same name while the store is being asked.
func TestDatasetNamesStayUniqueUnderConcurrency(t *testing.T) {
	f := newIAMFixture(t)
	const requests = 2
	var arrived sync.WaitGroup
	arrived.Add(requests)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived.Done()
		arrived.Wait() // Every request has passed the first name check.
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	body := mustJSON(t, map[string]string{"project_id": f.p1, "name": "orders", "bucket": "team-data"})
	codes := make(chan int, requests)
	for range requests {
		go func() { codes <- f.admin("POST", "/api/v1/admin/datasets", body).Code }()
	}
	if first, second := <-codes, <-codes; first+second != 201+409 {
		t.Fatalf("got %d and %d, want 201 and 409", first, second)
	}
	if saved := store.ListDocs[projectDataset](f.repo, datasetKind); len(saved) != 1 {
		t.Fatalf("saved %+v", saved)
	}
}

// A success status alone proves nothing: another service may be at the address.
func TestDatasetLocationNeedsARealAnswer(t *testing.T) {
	body, objectBody := "", ""
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/object" {
			_, _ = w.Write([]byte(objectBody))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	const listing, object = `{"bucket":"team-data","prefix":"orders/","objects":[{"key":"orders/a.csv","size":5}]}`, `{"bucket":"team-data","key":"orders/a.csv","content":"id"}`
	for _, test := range []struct{ list, object, want string }{
		{listing, object, "readable"},
		{listing, `{}`, "listed"},
		{listing, `null`, "listed"},
		{listing, `{"bucket":"team-data","key":"orders/b.csv"}`, "listed"},
		{`{}`, object, "unverified"},
		{`null`, object, "unverified"},
		{`[]`, object, "unverified"},
		{`{"bucket":"other-data","prefix":"orders/","objects":[]}`, object, "unverified"},
	} {
		body, objectBody = test.list, test.object
		if got := f.admin("GET", "/api/v1/datasets/"+id+"/location", ""); !strings.Contains(got.Body.String(), `"state":"`+test.want+`"`) {
			t.Errorf("%s then %s: %s, want %s", test.list, test.object, got.Body, test.want)
		}
	}
}

func TestDatasetLocationStates(t *testing.T) {
	datasetStore(t, map[string]string{"orders/a.csv": "id\n1\n", "blank/a.csv": "", "nested/deep/a.csv": "id\n"})
	f := newIAMFixture(t)
	for prefix, want := range map[string]string{"orders": "readable", "blank": "listed", "nested": "listed", "nothing": "empty"} {
		id, _ := registerDataset(t, f, f.p1, "at-"+prefix, "team-data", prefix)
		if got := f.admin("GET", "/api/v1/datasets/"+id+"/location", ""); got.Code != 200 || !strings.Contains(got.Body.String(), `"state":"`+want+`"`) {
			t.Errorf("%s: %d %s, want %s", prefix, got.Code, got.Body, want)
		}
	}
}

func TestDatasetAccessByReader(t *testing.T) {
	datasetStore(t, map[string]string{"orders/a.csv": "id,name\n1,Ada\n"})
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders-secret-name", "team-data", "orders")
	grant := func(projects []string, storage api.StorageGrant) {
		t.Helper()
		if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "user", Services: []string{"langflow", "catalog"}, ProjectIDs: projects, Storage: storage}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	reads := []string{"/objects", "/object?key=orders/a.csv", "/location", "/preview?key=orders/a.csv"}
	for name, test := range map[string]struct {
		projects []string
		storage  api.StorageGrant
		withheld string
		open     bool
	}{
		"assigned":         {[]string{f.p1}, api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}, "", true},
		"no allocation":    {[]string{f.p1}, api.StorageGrant{}, "no_storage_allocation", false},
		"no bucket":        {[]string{f.p1}, api.StorageGrant{SizeGB: 1, Buckets: []string{"other"}}, "bucket_not_assigned", false},
		"another project":  {[]string{f.p2}, api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}, "", false},
		"access withdrawn": {nil, api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			grant(test.projects, test.storage)
			for _, path := range []string{"/api/v1/datasets", "/api/v1/catalog?kind=dataset"} {
				body := f.user("GET", path, "").Body.String()
				if strings.Contains(body, "orders-secret-name") != test.open {
					t.Errorf("%s: %s", path, body)
				}
				if !test.open && strings.Contains(body, "team-data") {
					t.Errorf("%s names a bucket: %s", path, body)
				}
			}
			listed := f.user("GET", "/api/v1/datasets", "").Body.String()
			if strings.Contains(listed, "withheld") != (test.withheld != "") || !strings.Contains(listed, test.withheld) {
				t.Errorf("withheld: %s", listed)
			}
			for _, read := range reads {
				want := 404
				if test.open {
					want = 200
				}
				if got := f.user("GET", "/api/v1/datasets/"+id+read, ""); got.Code != want {
					t.Errorf("%s: %d %s, want %d", read, got.Code, got.Body, want)
				}
			}
			if got := f.user("POST", "/api/v1/admin/datasets", `{}`); got.Code != 403 {
				t.Errorf("registration by a project user: %d", got.Code)
			}
		})
	}
	// A deny on reading contents stops the preview and is not called readable.
	grant([]string{f.p1}, api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}})
	denied := createPolicy(t, f, `{"name":"No contents","statements":[{"effect":"deny","actions":["storage:Read"],"resources":["*"]}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", mustJSON(t, map[string]string{"policy_id": denied.ID, "principal_type": "user", "principal_id": f.userName})), 201, "attach")
	expectStatus(t, f.user("GET", "/api/v1/datasets/"+id+"/preview?key=orders/a.csv", ""), 403, "preview without storage:Read")
	if got := f.user("GET", "/api/v1/datasets/"+id+"/location", ""); !strings.Contains(got.Body.String(), `"state":"listed"`) {
		t.Errorf("location without storage:Read: %d %s", got.Code, got.Body)
	}
}

func TestDatasetPreview(t *testing.T) {
	datasetStore(t, map[string]string{
		"orders/a.csv": "id,name\n1,\"Ada, L\"\n2,Bo\n", "orders/large.csv": "id\n1\n2\n3",
		"orders/twice.csv": "id,id\n1,2\n", "orders/readme.txt": "hi", "orders-private/a.csv": "id\n1\n",
	})
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	get := func(key string) *httptest.ResponseRecorder {
		return f.admin("GET", "/api/v1/datasets/"+id+"/preview?key="+url.QueryEscape(key), "")
	}
	if table := decodeBody[tabular.Table](t, get("orders/a.csv")); len(table.Rows) != 2 || table.Rows[0][1] != "Ada, L" || table.Columns[0].Type != "integer" || table.Partial {
		t.Fatalf("%+v", table)
	}
	if table := decodeBody[tabular.Table](t, get("orders/large.csv")); len(table.Rows) != 2 || !table.Partial {
		t.Fatalf("cut file: %+v", table)
	}
	for key, want := range map[string]int{"orders/twice.csv": 422, "orders/readme.txt": 422, "orders/gone.csv": 404, "orders-private/a.csv": 422, "orders/../orders-private/a.csv": 422, "": 422} {
		if got := get(key); got.Code != want || strings.Contains(got.Body.String(), "raw store text") {
			t.Errorf("%q: %d %s, want %d", key, got.Code, got.Body, want)
		}
	}
}

// denyStorage attaches a policy that denies one storage action to a person.
func denyStorage(t *testing.T, f *iamFixture, subject, action string) {
	t.Helper()
	denied := createPolicy(t, f, mustJSON(t, map[string]any{"name": "Deny " + subject + " " + strings.ReplaceAll(action, ":", " "), "statements": []map[string]any{{"effect": "deny", "actions": []string{action}, "resources": []string{"*"}}}}))
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", mustJSON(t, map[string]string{"policy_id": denied.ID, "principal_type": "user", "principal_id": subject})), 201, "attach")
}

func TestDatasetListFollowsStoragePolicy(t *testing.T) {
	datasetStore(t, nil)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders-secret-name", "team-data", "orders")
	registerDataset(t, f, f.p2, "other-secret-name", "offline-data", "")
	if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "user", Services: []string{"langflow", "catalog"}, ProjectIDs: []string{f.p1, f.p2}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	usable := func() bool {
		return (&Server{store: f.repo}).resourceCheckerFor(auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"langflow", "catalog"}, ProjectIDs: []string{f.p1, f.p2}}, f.p1)("dataset", id)
	}
	if !usable() {
		t.Fatal("an agent design cannot use a dataset its author can open")
	}
	denyStorage(t, f, f.userName, policy.StorageList)
	if usable() {
		t.Error("an agent design can name a dataset its author cannot see")
	}
	for _, path := range []string{"/api/v1/datasets", "/api/v1/catalog?kind=dataset"} {
		response := f.user("GET", path, "")
		if body := response.Body.String(); response.Code != 200 || strings.Contains(body, "secret-name") || strings.Contains(body, "team-data") {
			t.Errorf("%s after a deny: %d %s", path, response.Code, body)
		}
	}
	// Each project gets its own reason.
	withheld := decodeBody[struct {
		Withheld map[string]map[string]int `json:"withheld"`
	}](t, f.user("GET", "/api/v1/datasets", "")).Withheld
	if want := map[string]map[string]int{f.p1: {"denied_by_policy": 1}, f.p2: {"bucket_not_assigned": 1}}; !reflect.DeepEqual(withheld, want) {
		t.Errorf("withheld %v, want %v", withheld, want)
	}
	// An ID kept from before answers exactly like one that never existed.
	for _, read := range []string{"/objects", "/object?key=orders/a.csv", "/location", "/preview?key=orders/a.csv"} {
		kept, unknown := f.user("GET", "/api/v1/datasets/"+id+read, ""), f.user("GET", "/api/v1/datasets/ds-unknown"+read, "")
		if kept.Code != 404 || kept.Body.String() != unknown.Body.String() {
			t.Errorf("%s: %d %s", read, kept.Code, kept.Body)
		}
	}
}

// Someone who may register but not list a bucket gets no answer about it.
func TestDatasetRegistrationFollowsStoragePolicy(t *testing.T) {
	datasetStore(t, nil)
	f := newIAMFixture(t)
	f.provision("operator-1", auth.RoleOperator, nil, "langflow")
	denyStorage(t, f, "operator-1", policy.StorageList)
	response := f.as("operator-1", []string{auth.RoleOperator}, "POST", "/api/v1/admin/datasets", mustJSON(t, map[string]string{"project_id": f.p1, "name": "blind", "bucket": "no-such-bucket"}))
	if response.Code != 201 || !strings.Contains(response.Body.String(), `"state":"unverified"`) {
		t.Fatalf("%d %s", response.Code, response.Body)
	}
}

// The check must not open an object outside the prefix, whatever a listing says.
func TestDatasetLocationIgnoresObjectsOutsideThePrefix(t *testing.T) {
	opened := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/object" {
			opened++
		}
		_ = json.NewEncoder(w).Encode(storage.Listing{Bucket: r.URL.Query().Get("bucket"), Prefix: r.URL.Query().Get("prefix"), Objects: []storage.Object{{Key: "private/a.csv", Size: 9}}, Prefixes: []string{"private/more/"}})
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	if got := f.admin("GET", "/api/v1/datasets/"+id+"/location", ""); !strings.Contains(got.Body.String(), `"state":"empty"`) || opened != 0 {
		t.Fatalf("%s, %d opened", got.Body, opened)
	}
	if got := f.admin("GET", "/api/v1/datasets/"+id+"/objects", ""); got.Code != 200 || strings.Contains(got.Body.String(), "private") {
		t.Fatalf("browsing showed other files: %d %s", got.Code, got.Body)
	}
}

// Browsing one folder shows that folder only, whatever a listing says.
func TestDatasetBrowsingStaysInTheFolder(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(storage.Listing{Bucket: r.URL.Query().Get("bucket"), Prefix: r.URL.Query().Get("prefix"), Objects: []storage.Object{{Key: "orders/2025/old.csv"}, {Key: "orders/2026/new.csv"}}, Prefixes: []string{"orders/2025/q1/", "orders/2026/q1/"}})
	}))
	defer proxy.Close()
	t.Setenv("STORAGE_PROXY_URL", proxy.URL)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	got := f.admin("GET", "/api/v1/datasets/"+id+"/objects?prefix=2026/", "")
	if body := got.Body.String(); got.Code != 200 || strings.Contains(body, "2025") || !strings.Contains(body, "orders/2026/new.csv") || !strings.Contains(body, "orders/2026/q1/") {
		t.Fatalf("%d %s", got.Code, body)
	}
}

// Validating a design must not confirm a dataset to someone whose services do
// not open datasets, even though the storage service lets them list the bucket.
func TestAgentDesignsFollowTheDatasetService(t *testing.T) {
	datasetStore(t, nil)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "user", Services: []string{"agents", "storage"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	usable := func(services ...string) bool {
		return (&Server{store: f.repo}).resourceCheckerFor(auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Provisioned: true, Services: services, ProjectIDs: []string{f.p1}}, f.p1)("dataset", id)
	}
	if usable("agents", "storage") || !usable("agents", "langflow") {
		t.Fatal("the design check and the dataset API disagree")
	}
}

// An agent run reads for a person, but not from their address. A deny for some
// addresses cannot be checked there, so it applies.
func TestAgentRunReadsKeepAddressDenies(t *testing.T) {
	datasetStore(t, map[string]string{"orders/a.csv": "id\n1\n"})
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "user", Services: []string{"langflow", "agents"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	starter := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"langflow", "agents"}, ProjectIDs: []string{f.p1}}
	path, token := "/api/v1/datasets/"+id+"/object", strings.Repeat("t", 64)
	run := "agr-" + strings.Repeat("c", 24)
	if _, err := store.UpdateDoc(f.repo, designRunKind, run, func(designRun, bool) (designRun, error) {
		return designRun{ID: run, ProjectID: f.p1, Subject: f.userName, Status: "running", TokenHash: hashToken(token), ExpiresAt: time.Now().Add(time.Hour)}, nil
	}, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	reads := map[string]func() bool{
		"team run": func() bool {
			return !f.server.internalCall(t.Context(), starter, f.server.datasetObject, "GET", path, map[string]string{"id": id}, url.Values{"key": {"orders/a.csv"}}, nil).failed
		},
		"designer run": func() bool {
			request := newTestRequest("GET", path+"?key=orders/a.csv", nil)
			request.RemoteAddr = "10.9.9.9:4000" // The runner's address.
			request.Header.Set("X-Kionga-Run-ID", run)
			request.Header.Set("X-Kionga-Run-Token", token)
			response := httptest.NewRecorder()
			DesignerRunIdentity(http.NotFoundHandler(), f.handler, f.repo).ServeHTTP(response, request)
			return response.Code == 200
		},
	}
	for name, read := range reads {
		if !read() {
			t.Fatalf("%s cannot read a dataset its starter can", name)
		}
	}
	denied := createPolicy(t, f, `{"name":"Not from the office","statements":[{"effect":"deny","actions":["storage:Read"],"resources":["*"],"conditions":{"ip_cidr":["192.0.2.0/24"]}}]}`)
	expectStatus(t, f.admin("POST", "/api/v1/admin/iam/attachments", mustJSON(t, map[string]string{"policy_id": denied.ID, "principal_type": "user", "principal_id": f.userName})), 201, "attach")
	for name, read := range reads {
		if read() {
			t.Errorf("%s avoided an address deny", name)
		}
	}
}

func TestDatasetRefusalNamesEveryWrongField(t *testing.T) {
	repository := store.New()
	project, err := repository.CreateProject(api.CreateProjectRequest{Name: "Dataset fields"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	admin := domainServer(repository, auth.Principal{Subject: "admin", Roles: []string{auth.RoleAdmin}})
	good := map[string]string{"project_id": project.ID, "name": "harbor-demand", "bucket": "team-data", "prefix": "harbor/", "description": "Demand"}
	for _, test := range []struct {
		change map[string]string
		fields []string
	}{
		{map[string]string{"name": "Harbor-Demand"}, []string{"name"}},
		{map[string]string{"bucket": "team..data"}, []string{"bucket"}},
		{map[string]string{"bucket": "Team"}, []string{"bucket"}},
		{map[string]string{"prefix": "/harbor"}, []string{"prefix"}},
		{map[string]string{"prefix": "a/../b"}, []string{"prefix"}},
		{map[string]string{"prefix": strings.Repeat("a", 513)}, []string{"prefix"}},
		{map[string]string{"prefix": strings.Repeat("é", 257)}, []string{"prefix"}},
		{map[string]string{"name": "long-prefix", "prefix": strings.Repeat("é", 256)}, nil},
		{map[string]string{"description": strings.Repeat("a", 501)}, []string{"description"}},
		{map[string]string{"description": strings.Repeat("é", 501)}, []string{"description"}},
		{map[string]string{"name": "long-description", "description": strings.Repeat("é", 500)}, nil},
		{map[string]string{"name": "", "bucket": "", "prefix": "/"}, []string{"name", "bucket", "prefix"}},
		{nil, nil},
	} {
		body := maps.Clone(good)
		maps.Copy(body, test.change)
		data, _ := json.Marshal(body)
		response := call(t, admin, "POST", "/api/v1/admin/datasets", string(data))
		var got struct {
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := 201
		if test.fields != nil {
			want = 422
		}
		if response.Code != want || len(got.Fields) != len(test.fields) {
			t.Errorf("%v: %d %s", test.change, response.Code, response.Body.String())
		}
		for _, field := range test.fields {
			if got.Fields[field] == "" || !strings.Contains(got.Message, got.Fields[field]) {
				t.Errorf("%v: nothing about %s in %s", test.change, field, response.Body.String())
			}
		}
	}
}
