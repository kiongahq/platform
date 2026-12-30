package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/auth"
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
			query := r.URL.Query() // like the real proxy, repeat what was asked
			_ = json.NewEncoder(w).Encode(map[string]any{"bucket": query.Get("bucket"), "prefix": query.Get("prefix"), "objects": []any{}, "prefixes": []any{}})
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

// importRequest sends a file the way the console does.
func importRequest(path string, content io.Reader) *http.Request {
	request := httptest.NewRequest("POST", path, content)
	request.Header.Set("Content-Type", "text/csv")
	return request
}

func (f *iamFixture) importAs(subject, role, path, content string) *httptest.ResponseRecorder {
	request := importRequest(path, strings.NewReader(content))
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: subject, Roles: []string{role}})))
	return response
}

func (f *iamFixture) adminImport(path, content string) *httptest.ResponseRecorder {
	return f.importAs("root", auth.RoleAdmin, path, content)
}

func (f *iamFixture) userImport(path, content string) *httptest.ResponseRecorder {
	return f.importAs(f.userName, auth.RoleUser, path, content)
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
			got := f.userImport(importPath(id, "a.csv"), csv)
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

// A token carries the user role, so its owner's current role must also allow it.
func TestDatasetImportFollowsTheTokenOwnersRole(t *testing.T) {
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	allowImport(t, f, f.userName, policy.DatasetBucketResource(f.p1, "team-data"))
	become := func(role string) {
		t.Helper()
		if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: role, Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	token := func() string {
		t.Helper()
		created, err := f.repo.CreateAPIToken(f.userName, api.CreateAPITokenRequest{Name: "cli", Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, ExpiresInDays: 1})
		if err != nil {
			t.Fatal(err)
		}
		return created.Secret
	}
	handler := auth.APITokenMiddleware(f.repo.ResolveAPIToken, f.handler)
	send := func(secret, name string) *httptest.ResponseRecorder {
		request := importRequest(importPath(id, name), strings.NewReader("id\n1\n"))
		request.Header.Set("Authorization", "Bearer "+secret)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	become("user")
	early := token()
	expectStatus(t, send(early, "a.csv"), 201, "a user's token")
	if records := store.ListDocs[datasetImport](f.repo, datasetImportKind); len(records) != 1 || records[0].Credential != "api_token" || records[0].Bucket != "team-data" {
		t.Errorf("record: %+v", records)
	}
	become("viewer")
	expectStatus(t, send(early, "b.csv"), 403, "a token from before its owner became a viewer")
	expectStatus(t, send(token(), "c.csv"), 403, "a viewer's token")
	if len(files) != 1 {
		t.Errorf("stored %v", files)
	}
}

func TestDatasetImportNeedsACSVContentType(t *testing.T) {
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	for kind, want := range map[string]int{"text/csv; charset=utf-8": 201, "text/plain": 415, "": 415} {
		request := importRequest(importPath(id, "a.csv"), strings.NewReader("id\n1\n"))
		request.Header.Set("Content-Type", kind)
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
		expectStatus(t, response, want, "type "+kind)
	}
	if len(files) != 1 {
		t.Errorf("stored %v", files)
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
		"long folder":    {strings.Repeat("a", 512) + "/a.csv", long, 422},
		"too long":       {strings.Repeat("a", 1100) + ".csv", long, 422},
	} {
		got := f.adminImport(importPath(id, test.file), test.content)
		if got.Code != test.want || strings.Contains(got.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s, want %d", name, got.Code, got.Body, test.want)
		}
	}
	if len(files) != 0 || len(store.ListDocs[datasetImport](f.repo, datasetImportKind)) != 0 {
		t.Fatalf("a refused file was sent: %v", files)
	}
	saved := decodeBody[datasetImport](t, f.adminImport(importPath(id, "2026/Jan sales.CSV"), long))
	expectStatus(t, f.adminImport(importPath(id, strings.Repeat("a", 511)+"/a.csv"), long), 201, "the longest folder that opens")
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
		"new code":      {refuse(502, `{"code":"upstream_timeout"}`), 502, "storage_unconfirmed", "unknown", false},
		"odd status":    {refuse(500, `{"code":"exists"}`), 502, "storage_unconfirmed", "unknown", false},
		"unconfirmed":   {refuse(502, `{"code":"unconfirmed"}`), 502, "storage_unconfirmed", "unknown", false},
		"wrong size":    {refuse(201, `{"size":3}`), 502, "storage_unconfirmed", "unknown", false},
		"not an answer": {refuse(200, `<html>`), 502, "storage_unconfirmed", "unknown", false},
		"cut off":       {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, 502, "storage_unconfirmed", "unknown", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, answer := importStore(t)
			f := newIAMFixture(t)
			id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
			*answer = func(w http.ResponseWriter) {
				if records := store.ListDocs[datasetImport](f.repo, datasetImportKind); len(records) != 1 || records[0].State != "started" {
					t.Errorf("before the store was asked: %+v", records)
				}
				test.answer(w)
			}
			got := f.adminImport(importPath(id, "a.csv"), "id\n1\n")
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
		if got := f.adminImport(importPath(id, "a.csv"), "id\n1\n"); !strings.Contains(got.Body.String(), "storage_refused") {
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
	body, got := &readSpy{Reader: strings.NewReader("id\n1\n")}, httptest.NewRecorder()
	request := importRequest(importPath(id, "a.csv"), body)
	f.handler.ServeHTTP(got, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
	for range cap(datasetImports) {
		<-datasetImports
	}
	if got.Code != 503 || got.Header().Get("Retry-After") == "" || body.read || cap(datasetImports) > 4 {
		t.Errorf("%d %s, body read: %v", got.Code, got.Body, body.read)
	}
	expectStatus(t, f.adminImport(importPath(id, "a.csv"), "id\n1\n"), 201, "a free slot")
}

type readSpy struct {
	io.Reader
	read bool
}

func (b *readSpy) Read(p []byte) (int, error) { b.read = true; return b.Reader.Read(p) }

// A store may ignore If-None-Match, so this gateway must not send both.
func TestTwoImportsCannotTakeOneName(t *testing.T) {
	_, answer := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	arrived, finish := make(chan struct{}, 2), make(chan struct{})
	*answer = func(w http.ResponseWriter) {
		arrived <- struct{}{}
		<-finish
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"size":5}`))
	}
	first := make(chan int, 1)
	go func() { first <- f.adminImport(importPath(id, "a.csv"), "id\n1\n").Code }()
	<-arrived
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- f.adminImport(importPath(id, "a.csv"), "id\n2\n") }()
	select {
	case got := <-second:
		if got.Code != 409 || !strings.Contains(got.Body.String(), "already_importing") {
			t.Errorf("second import: %d %s", got.Code, got.Body)
		}
	case <-arrived:
		t.Error("both files were sent")
	}
	close(finish)
	if got := <-first; got != 201 {
		t.Errorf("first import: %d", got)
	}
	expectStatus(t, f.adminImport(importPath(id, "a.csv"), "id\n3\n"), 201, "the name is free again")
}

// The server's limits are shorter than a slow upload. The import extends them
// through every wrapper around the connection.
func TestSlowImportOutlivesTheServersLimits(t *testing.T) {
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	created, err := f.repo.CreateAPIToken(f.userName, api.CreateAPITokenRequest{Name: "cli", Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, ExpiresInDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "user", Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	allowImport(t, f, f.userName, policy.DatasetBucketResource(f.p1, "team-data"))
	server := httptest.NewUnstartedServer(auth.APITokenMiddleware(f.repo.ResolveAPIToken, f.handler))
	server.Config.ReadTimeout, server.Config.WriteTimeout = 300*time.Millisecond, 300*time.Millisecond
	server.Start()
	defer server.Close()
	body, writer := io.Pipe()
	go func() {
		_, _ = writer.Write([]byte("id\n"))
		time.Sleep(700 * time.Millisecond)
		_, _ = writer.Write([]byte("1\n"))
		_ = writer.Close()
	}()
	request, err := http.NewRequest("POST", server.URL+importPath(id, "a.csv"), body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "text/csv")
	request.Header.Set("Authorization", "Bearer "+created.Secret)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 201 || files["team-data/orders/a.csv"] != "id\n1\n" {
		t.Errorf("%d, stored %v", response.StatusCode, files)
	}
}

// importRepo fails the parts of the store that a test names.
type importRepo struct {
	*store.Store
	accessErr error
	reads     *int // With gone, the profile disappears after this many reads.
	gone      int
	hold      chan struct{} // While open, no import record is saved.
	from      string        // The first action to hold.
}

// UserAccess answers like PostgreSQL does when the query fails.
func (r *importRepo) UserAccess() ([]api.UserAccess, error) { return nil, r.accessErr }

func (r *importRepo) AccessFor(subject string) (api.UserAccess, error) {
	if r.accessErr != nil {
		return api.UserAccess{}, r.accessErr
	}
	if r.reads != nil {
		if *r.reads++; *r.reads > r.gone {
			return api.UserAccess{}, store.ErrNotFound
		}
	}
	return r.Store.AccessFor(subject)
}

func (r *importRepo) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if kind == datasetImportKind && r.hold != nil && (r.from == "" || r.from == action) {
		<-r.hold
	}
	return r.Store.UpdateDocument(kind, id, fn, action, actor)
}

func TestImportRefusesATokenWhoseOwnerCannotBeChecked(t *testing.T) {
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	allowImport(t, f, f.userName, policy.DatasetBucketResource(f.p1, "team-data"))
	if _, err := f.repo.UpsertUserAccess(f.userName, api.UpsertUserAccessRequest{Role: "viewer", Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, Storage: api.StorageGrant{SizeGB: 1, Buckets: []string{"team-data"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	created, err := f.repo.CreateAPIToken(f.userName, api.CreateAPITokenRequest{Name: "cli", Services: []string{"langflow"}, ProjectIDs: []string{f.p1}, ExpiresInDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	repo := &importRepo{Store: f.repo}
	static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
	request := importRequest(importPath(id, "a.csv"), strings.NewReader("id\n1\n"))
	request.Header.Set("Authorization", "Bearer "+created.Secret)
	response := httptest.NewRecorder()
	auth.APITokenMiddleware(f.repo.ResolveAPIToken, New(repo, static)).ServeHTTP(response, request)
	expectStatus(t, response, 403, "a viewer's token while the list of people is empty")
	if len(files) != 0 {
		t.Errorf("stored %v", files)
	}

	// The profile can be deleted between any two reads of one request.
	for gone := range 12 {
		request := importRequest(importPath(id, "a.csv"), strings.NewReader("id\n1\n"))
		request.Header.Set("Authorization", "Bearer "+created.Secret)
		response, reads := httptest.NewRecorder(), 0
		auth.APITokenMiddleware(f.repo.ResolveAPIToken, New(&importRepo{Store: f.repo, reads: &reads, gone: gone}, static)).ServeHTTP(response, request)
		if response.Code < 400 || len(files) != 0 {
			t.Fatalf("profile gone after %d reads: %d, stored %v", gone, response.Code, files)
		}
	}

	person := auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}}
	token := person
	token.Credential = "api_token"
	for name, test := range map[string]struct {
		caller auth.Principal
		err    error
		want   bool
	}{
		"failed lookup":        {token, errors.New("connection reset"), false},
		"profile deleted":      {token, store.ErrNotFound, false},
		"a session, no lookup": {person, errors.New("connection reset"), true},
	} {
		if got := tokenMayWrite(&authorizer{store: &importRepo{Store: f.repo, accessErr: test.err}, principal: test.caller}); got != test.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A stalled database must not hold an import slot, and the answer must stay true.
func TestImportRecordsAreBounded(t *testing.T) {
	previous := datasetRecordTime
	datasetRecordTime = 50 * time.Millisecond
	t.Cleanup(func() { datasetRecordTime = previous })
	for from, want := range map[string]int{"dataset.import_started": 500, "dataset.imported": 201} {
		t.Run(from, func(t *testing.T) {
			files, _ := importStore(t)
			f := newIAMFixture(t)
			id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
			repo := &importRepo{Store: f.repo, hold: make(chan struct{}), from: from}
			static, _ := fs.Sub(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}}, ".")
			request := importRequest(importPath(id, "a.csv"), strings.NewReader("id\n1\n"))
			response, done := httptest.NewRecorder(), make(chan struct{})
			go func() {
				defer close(done)
				New(repo, static).ServeHTTP(response, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				close(repo.hold)
				t.Fatal("the import waited for the database")
			}
			close(repo.hold)
			expectStatus(t, response, want, from)
			if (len(files) == 1) != (want == 201) || len(datasetImports) != 0 {
				t.Errorf("stored %v, %d slots held", files, len(datasetImports))
			}
		})
	}
}

// An upload that stops halfway ends at the limit and gives its slot back.
func TestStalledImportEnds(t *testing.T) {
	previous := datasetImportTime
	datasetImportTime = 200 * time.Millisecond
	t.Cleanup(func() { datasetImportTime = previous })
	files, _ := importStore(t)
	f := newIAMFixture(t)
	id, _ := registerDataset(t, f, f.p1, "orders", "team-data", "orders")
	ended := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		f.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: "root", Roles: []string{auth.RoleAdmin}})))
	}))
	defer server.Close()
	body, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	go func() { _, _ = writer.Write([]byte("id\n")) }()
	request, err := http.NewRequest("POST", server.URL+importPath(id, "a.csv"), body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "text/csv")
	go func() {
		if response, err := server.Client().Do(request); err == nil {
			_ = response.Body.Close()
		}
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		_ = writer.Close()
		t.Fatal("the stalled upload kept its slot")
	}
	if len(files) != 0 || len(datasetImports) != 0 {
		t.Errorf("stored %v, %d slots held", files, len(datasetImports))
	}
}
