package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const passage = "Orders arrive Monday."

// designerKnowledge is a gateway with an indexed local base and a runner that
// calls back with the run credential the way agent-runtime does: it finds the
// base in the agents list, sends the text, and quotes what it found.
type designerKnowledge struct {
	*iamFixture
	ref, rag, source string
	started, resume  chan struct{} // used by a run whose input is "wait"
	tokens           chan string   // node.delta texts of a run whose input is "quote"
	faults           *faultyStore
}

// faultyStore is the gateway's store. Reads fail while broken says so.
type faultyStore struct {
	*store.Store
	broken atomic.Pointer[func(kind, id string) bool]
	before atomic.Pointer[func(ctx context.Context, action, id string)] // called before every write
}

var errStoreDown = errors.New("the database is unavailable")

func (s *faultyStore) fail(broken func(kind, id string) bool) { s.broken.Store(&broken) }

func (s *faultyStore) down(kind, id string) bool {
	broken := s.broken.Load()
	return broken != nil && (*broken)(kind, id)
}

func (s *faultyStore) GetDocument(kind, id string) (json.RawMessage, error) {
	if s.down(kind, id) {
		return nil, errStoreDown
	}
	return s.Store.GetDocument(kind, id)
}

// UpdateDocument can fail before the write ("update <action>") or after it, as
// when the reply of the database is lost ("updated <action>").
func (s *faultyStore) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	return s.UpdateDocumentContext(context.Background(), kind, id, fn, action, actor)
}

func (s *faultyStore) UpdateDocumentContext(ctx context.Context, kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	if before := s.before.Load(); before != nil {
		(*before)(ctx, action, id)
	}
	if s.down("update "+action, id) {
		return nil, errStoreDown
	}
	raw, err := s.Store.UpdateDocumentContext(ctx, kind, id, fn, action, actor)
	if err == nil && s.down("updated "+action, id) {
		return nil, errStoreDown
	}
	return raw, err
}

func (s *faultyStore) AccessFor(subject string) (api.UserAccess, error) {
	if s.down("user_access", subject) {
		return api.UserAccess{}, errStoreDown
	}
	return s.Store.AccessFor(subject)
}

func newDesignerKnowledge(t *testing.T) *designerKnowledge {
	t.Helper()
	f := &designerKnowledge{iamFixture: newIAMFixture(t), started: make(chan struct{}, 1), resume: make(chan struct{}), tokens: make(chan string)}
	f.faults = &faultyStore{Store: f.repo}
	f.handler = New(f.faults, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	f.provision(f.userName, "user", []string{f.p1}, "agents", "langflow")
	base := decodeBody[knowledgeSummary](t, f.admin("POST", ragPath+"/bases", ragJSON(t, map[string]string{"name": "Shipping", "project_id": f.p1}))).ID
	f.rag = decodeBody[ragSummary](t, f.admin("POST", ragPath, ragJSON(t, map[string]any{"project_id": f.p1, "knowledge_base_ids": []string{base}, "name": "Manual"}))).ID
	for name, text := range map[string]string{"Orders": passage, "Old": "Orders arrive Tuesday."} {
		saved := f.admin("POST", ragPath+"/"+f.rag+"/sources", ragJSON(t, map[string]string{"knowledge_base_id": base, "name": name, "text": text}))
		expectStatus(t, saved, 201, "source")
		for _, source := range decodeBody[ragSummary](t, saved).Sources {
			if source["name"] == name && name == "Old" {
				expectStatus(t, f.admin("PUT", ragPath+"/"+f.rag+"/sources/"+source["id"].(string)+"/selection", `{"enabled":false,"revision":1}`), 200, "exclude")
			}
		}
	}
	f.ref = "kb-" + strings.TrimPrefix(f.rag, "rag-") + strings.TrimPrefix(base, "local-")
	reject := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "workspace credential required", 401) })
	internal := httptest.NewServer(DesignerRunIdentity(reject, f.handler, f.repo))
	runner := httptest.NewServer(http.HandlerFunc(f.run))
	t.Cleanup(internal.Close)
	t.Cleanup(runner.Close)
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_URL", runner.URL)
	t.Setenv("KIONGA_AGENT_DESIGNER_RUNNER_TOKEN", "runner-secret-token")
	t.Setenv("KIONGA_AGENT_DESIGNER_CALLBACK_URL", internal.URL+"/api/v1")
	return f
}

func (f *designerKnowledge) run(w http.ResponseWriter, r *http.Request) {
	var payload runnerPayload
	_ = json.NewDecoder(r.Body).Decode(&payload)
	seq := 0
	emit := func(event map[string]any) {
		event["seq"], event["run_id"], event["ts"] = seq, payload.RunID, time.Now().UTC().Format(time.RFC3339Nano)
		seq++
		_ = json.NewEncoder(w).Encode(event)
		w.(http.Flusher).Flush()
	}
	call := func(method, path string, body any) (int, []byte) {
		raw, _ := json.Marshal(body)
		request, _ := http.NewRequest(method, payload.Gateway.URL+path, bytes.NewReader(raw))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Kionga-Run-ID", payload.RunID)
		request.Header.Set("X-Kionga-Run-Token", payload.Gateway.RunToken)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, nil
		}
		defer response.Body.Close()
		var out bytes.Buffer
		_, _ = out.ReadFrom(response.Body)
		return response.StatusCode, out.Bytes()
	}
	emit(map[string]any{"type": "run.started"})
	graphs := []agentgraph.Graph{payload.Graph}
	for _, flow := range payload.Subflows {
		graphs = append(graphs, flow)
	}
	output := ""
	for _, graph := range graphs {
		for _, node := range graph.Nodes {
			if node.Kind != "knowledge" {
				continue
			}
			_, list := call("GET", "/knowledge-bases?for=agents", nil)
			if payload.Input == "wait" {
				f.started <- struct{}{}
				<-f.resume
			}
			status, found := call("POST", "/knowledge-bases/"+node.Config["knowledge_base"]+"/search", map[string]any{"query": "orders", "limit": 4})
			if !bytes.Contains(list, []byte(node.Config["knowledge_base"])) || status != 200 {
				emit(map[string]any{"type": "run.failed", "error": map[string]string{"code": "resource_denied", "message": fmt.Sprintf("rejected (%d)", status)}})
				return
			}
			output += string(found)
		}
	}
	if payload.Input == "approve" {
		call("POST", "/agent-approvals", map[string]any{"run_id": payload.RunID, "node_id": "ok", "message": output, "timeout_seconds": 60})
	}
	if payload.Input == "quote" {
		// Stay active and quote the passage until the test ends the reply.
		f.started <- struct{}{}
		for open := true; open; {
			select {
			case text := <-f.tokens:
				if open = text != ""; open {
					emit(map[string]any{"type": "node.delta", "node_id": "model", "kind": "model", "delta": text})
				}
			case <-r.Context().Done():
				return
			}
		}
	}
	emit(map[string]any{"type": "node.completed", "node_id": "kb", "kind": "knowledge", "output_preview": output})
	emit(map[string]any{"type": "run.completed", "output": output})
}

func (f *designerKnowledge) design(project, ref string) string {
	return fmt.Sprintf(`{"project_id":%q,"name":"RAG","revision":0,"nodes":[{"id":"input","kind":"input","name":"In"},{"id":"kb","kind":"knowledge","name":"KB","config":{"knowledge_base":%q}},{"id":"output","kind":"output","name":"Out"}],"edges":[{"from":"input","to":"kb"},{"from":"kb","to":"output"}]}`, project, ref)
}

func (f *designerKnowledge) save(body string) string {
	f.t.Helper()
	saved := f.user("POST", "/api/v1/agent-designs", body)
	expectStatus(f.t, saved, 201, "save design")
	return "/api/v1/agent-designs/" + decodeBody[agentDesign](f.t, saved).ID
}

// finish waits on the stored run, so it also works for hidden runs.
func (f *designerKnowledge) finish(started *httptest.ResponseRecorder) designRun {
	f.t.Helper()
	expectStatus(f.t, started, 202, "start run")
	id := decodeBody[designRun](f.t, started).ID
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if run, err := store.GetDoc[designRun](f.repo, designRunKind, id); err == nil && run.terminal() {
			return run
		}
	}
	f.t.Fatalf("run %s did not finish", id)
	return designRun{}
}

func (f *designerKnowledge) revoke() {
	f.t.Helper()
	createPolicy(f.t, f.iamFixture, `{"name":"No evidence","statements":[{"effect":"deny","actions":["rag:Query"],"resources":["*"]}]}`)
	expectStatus(f.t, f.admin("POST", "/api/v1/admin/iam/attachments", fmt.Sprintf(`{"policy_id":"no-evidence","principal_type":"user","principal_id":%q}`, f.userName)), 201, "revoke")
}

// say makes the active run emit one live token. An empty text ends the reply.
func (f *designerKnowledge) say(text string) {
	f.t.Helper()
	select {
	case f.tokens <- text:
	case <-time.After(5 * time.Second):
		f.t.Fatal("no active run took the token")
	}
}

// quoting starts a run that has searched the index and is still replying.
func (f *designerKnowledge) quoting(design string) designRun {
	f.t.Helper()
	started := f.user("POST", design+"/runs", `{"input":"quote"}`)
	expectStatus(f.t, started, 202, "start run")
	run := decodeBody[designRun](f.t, started)
	f.t.Cleanup(func() { runner.cancel(run.ID) }) // before the servers close
	select {
	case <-f.started:
	case <-time.After(5 * time.Second):
		f.t.Fatal("the run never searched the index")
	}
	return run
}

// follow opens a run's event stream over HTTP. The channel closes with it.
func (f *designerKnowledge) follow(path string) <-chan string {
	f.t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.handler.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}})))
	}))
	f.t.Cleanup(server.Close)
	ctx, stop := context.WithCancel(context.Background())
	f.t.Cleanup(stop)
	request, _ := http.NewRequestWithContext(ctx, "GET", server.URL+path+"/events", nil)
	request.Header.Set("Accept", "text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		f.t.Fatal(err)
	}
	if response.StatusCode != 200 {
		f.t.Fatalf("stream: %d", response.StatusCode)
	}
	lines := make(chan string, 1000)
	go func() {
		defer close(lines)
		defer response.Body.Close()
		for scanner := bufio.NewScanner(response.Body); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	return lines
}

// until reads a stream up to a line that contains text, or to its end when
// text is empty, and returns everything it read.
func (f *designerKnowledge) until(lines <-chan string, text string) string {
	f.t.Helper()
	read, timeout := "", time.After(5*time.Second)
	for {
		select {
		case line, open := <-lines:
			read += line + "\n"
			if !open && text != "" {
				f.t.Fatalf("the stream ended before %q: %s", text, read)
			}
			if !open || (text != "" && strings.Contains(line, text)) {
				return read
			}
		case <-timeout:
			f.t.Fatalf("the stream did not reach %q: %s", text, read)
		}
	}
}

func TestDesignRunSearchesLocalKnowledge(t *testing.T) {
	f := newDesignerKnowledge(t)
	valid := f.user("POST", "/api/v1/agent-designs/validate", strings.Replace(strings.Replace(f.design(f.p1, f.ref), `"name":"RAG",`, "", 1), `"revision":0,`, "", 1))
	if !strings.Contains(valid.Body.String(), `"runnable":true`) {
		t.Fatalf("validate: %d %s", valid.Code, valid.Body.String())
	}
	run := f.finish(f.user("POST", f.save(f.design(f.p1, f.ref))+"/runs", `{"input":"When?"}`))
	if run.Status != "succeeded" || !strings.Contains(run.Output, passage) {
		t.Fatalf("run: %+v", run)
	}
	if strings.Contains(run.Output, "Tuesday") {
		t.Fatal("an excluded source was searched")
	}
}

func TestLocalKnowledgeSearchRoute(t *testing.T) {
	f := newDesignerKnowledge(t)
	vector := knowledgeBase{ID: "kb-" + strings.Repeat("c", 32), ProjectID: f.p1, Name: "vectors", Backend: "pgvector", DSNRef: "env:UNSET", Dimensions: 3}
	if _, err := store.UpdateDoc(f.repo, knowledgeKind, vector.ID, func(knowledgeBase, bool) (knowledgeBase, error) { return vector, nil }, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	search := func(id, body string) *httptest.ResponseRecorder {
		return f.user("POST", "/api/v1/knowledge-bases/"+id+"/search", body)
	}
	found := search(f.ref, `{"query":"orders","limit":5}`)
	expectStatus(t, found, 200, "text search")
	items := decodeBody[struct{ Items []knowledgeMatch }](t, found).Items
	if len(items) != 1 || items[0].Text != passage || items[0].ID == "" || items[0].Score <= 0 || items[0].Metadata["source"] != "Orders" {
		t.Fatalf("items: %s", found.Body.String())
	}
	if none := search(f.ref, `{"query":"volcano","limit":5}`); none.Code != 200 || !strings.Contains(none.Body.String(), `"items":[]`) {
		t.Fatalf("no match: %d %s", none.Code, none.Body.String())
	}
	for name, c := range map[string]struct{ id, body, want string }{
		"vector to a local base":   {f.ref, `{"vector":[1,0,0],"limit":5}`, "searches by text"},
		"both to a local base":     {f.ref, `{"query":"orders","vector":[1],"limit":5}`, "searches by text"},
		"empty text":               {f.ref, `{"query":" ","limit":5}`, "1-4000"},
		"limit":                    {f.ref, `{"query":"orders","limit":21}`, "1-20"},
		"text to a vector base":    {vector.ID, `{"query":"orders","limit":5}`, "searches by embedding"},
		"vector of the wrong size": {vector.ID, `{"vector":[1],"limit":5}`, "matching embedding"},
	} {
		if got := search(c.id, c.body); got.Code != 422 || !strings.Contains(got.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, got.Code, got.Body.String())
		}
	}
	// SDK and Langflow clients read dimensions from the ordinary list, so it
	// must hold vector bases only, in the shape it always had.
	want := fmt.Sprintf(`{"items":[{"id":%q,"project_id":%q,"name":"vectors","backend":"pgvector","dimensions":3}],"total":1}`, vector.ID, f.p1)
	if got := strings.TrimSpace(f.user("GET", "/api/v1/knowledge-bases", "").Body.String()); got != want {
		t.Fatalf("ordinary list changed:\n%s\n%s", got, want)
	}
	if list := f.user("GET", "/api/v1/knowledge-bases?for=agents", "").Body.String(); !strings.Contains(list, f.ref) || !strings.Contains(list, vector.ID) {
		t.Fatalf("agents list: %s", list)
	}
}

func TestLocalKnowledgeDeniedToDesigns(t *testing.T) {
	f := newDesignerKnowledge(t)
	f.provision("viewer", "viewer", []string{f.p1}, "agents", "langflow")
	f.provision("neighbour", "user", []string{f.p2}, "agents", "langflow")
	f.provision("both", "user", []string{f.p1, f.p2}, "agents", "langflow")
	unsaved := func(project string) string {
		return strings.Replace(strings.Replace(f.design(project, f.ref), `"name":"RAG",`, "", 1), `"revision":0,`, "", 1)
	}
	for subject, project := range map[string]string{"viewer": f.p1, "neighbour": f.p2, "both": f.p2} {
		role := []string{auth.RoleUser}
		if subject == "viewer" {
			role = []string{auth.RoleViewer}
		}
		if got := f.as(subject, role, "POST", "/api/v1/agent-designs/validate", unsaved(project)); strings.Contains(got.Body.String(), `"runnable":true`) {
			t.Errorf("%s may use the index in %s: %s", subject, project, got.Body.String())
		}
		if subject == "both" {
			continue // may search it, but only from its own project
		}
		if list := f.as(subject, role, "GET", "/api/v1/knowledge-bases?for=agents", ""); strings.Contains(list.Body.String(), f.ref) {
			t.Errorf("%s sees the index", subject)
		}
		if got := f.as(subject, role, "POST", "/api/v1/knowledge-bases/"+f.ref+"/search", `{"query":"orders","limit":5}`); got.Code != 403 && got.Code != 404 {
			t.Errorf("%s searched: %d %s", subject, got.Code, got.Body.String())
		}
	}
	// A run credential is confined to the design's project, even when the
	// person behind it may search the index elsewhere.
	foreign := httptest.NewRecorder()
	request := newTestRequest("POST", "/api/v1/knowledge-bases/"+f.ref+"/search", strings.NewReader(`{"query":"orders","limit":5}`))
	f.handler.ServeHTTP(foreign, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: "both", Roles: []string{auth.RoleUser}, Credential: designRunCredential, WorkspaceProjectID: f.p2})))
	expectStatus(t, foreign, 404, "run in another project")
	design := f.save(f.design(f.p1, f.ref))
	f.revoke()
	expectStatus(t, f.user("POST", "/api/v1/knowledge-bases/"+f.ref+"/search", `{"query":"orders","limit":5}`), 404, "revoked search")
	refused := f.user("POST", design+"/runs", `{"input":"When?"}`)
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "resource_not_authorized") {
		t.Fatalf("run after revocation: %d %s", refused.Code, refused.Body.String())
	}
}

func TestLocalKnowledgeRevokedDuringRun(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	started := f.user("POST", design+"/runs", `{"input":"wait"}`)
	expectStatus(t, started, 202, "start")
	<-f.started
	stream := newTestRequest("GET", design+"/runs/"+decodeBody[designRun](t, started).ID+"/events", nil)
	stream.Header.Set("Accept", "text/event-stream")
	stream = stream.WithContext(auth.WithPrincipal(stream.Context(), auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}}))
	events, closed := httptest.NewRecorder(), make(chan struct{})
	go func() { f.handler.ServeHTTP(events, stream); close(closed) }()
	time.Sleep(100 * time.Millisecond) // the stream is open before access goes
	f.revoke()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the event stream stayed open after access was removed")
	}
	f.resume <- struct{}{}
	if run := f.finish(started); run.Status != "failed" || strings.Contains(fmt.Sprintf("%s %s", run.Output, run.Events), "Monday") {
		t.Fatalf("searched with removed access: %+v", run)
	}
	<-closed
	if !strings.Contains(events.Body.String(), `"missing"`) {
		t.Fatalf("stream: %s", events.Body.String())
	}
}

// A live token can quote a passage, so the stream looks at access again for
// every token, and a check that cannot finish ends the stream.
func TestLiveTokensStopWithKnowledgeAccess(t *testing.T) {
	for name, lose := range map[string]func(*designerKnowledge){
		"access removed":     (*designerKnowledge).revoke,
		"profile unreadable": func(f *designerKnowledge) { f.faults.fail(func(kind, _ string) bool { return kind == "user_access" }) },
		"index unreadable": func(f *designerKnowledge) {
			f.faults.fail(func(kind, _ string) bool { return kind == store.RAGSummaryKind })
		},
		"index base unlisted": func(f *designerKnowledge) { f.faults.fail(func(kind, _ string) bool { return kind == ragBaseKind }) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			design := f.save(f.design(f.p1, f.ref))
			run := f.quoting(design)
			lines := f.follow(design + "/runs/" + run.ID)
			f.until(lines, "run.started") // subscribed, and past the first check
			for _, text := range []string{"Orders ", "arrive "} {
				f.say(text)
				f.until(lines, text)
			}
			lose(f)
			// Straight to the subscribers, well inside the 250 ms between the
			// stream's own checks.
			deltas.publish(run.ID, 0, []byte(`{"seq":90,"type":"node.delta","node_id":"model","delta":"Monday."}`))
			f.say("Monday.")
			rest := f.until(lines, "")
			if strings.Contains(rest, "Monday") || !strings.Contains(rest, `"missing"`) {
				t.Fatalf("after access was lost the stream sent: %s", rest)
			}
		})
	}
}

// Tokens that queue while the stream is busy arrive complete and in order.
func TestQueuedTokensStreamInOrder(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	run := f.quoting(design)
	lines := f.follow(design + "/runs/" + run.ID)
	f.until(lines, "run.started")
	want := ""
	for i := range 100 {
		word := fmt.Sprintf("w%d.", i)
		want += word
		f.say(word)
	}
	got := ""
	for _, line := range strings.Split(f.until(lines, "w99."), "\n") {
		var event struct{ Delta string }
		if data, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(data), &event) == nil {
			got += event.Delta
		}
	}
	if got != want {
		t.Fatalf("live text: %q", got)
	}
	f.say("")
	if rest := f.until(lines, ""); !strings.Contains(rest, `"succeeded"`) || !strings.Contains(rest, passage) {
		t.Fatalf("end of the stream: %s", rest)
	}
}

// heldWriter is a client that stops reading at the first text with a marker.
type heldWriter struct {
	*httptest.ResponseRecorder
	marker        string
	held, release chan struct{}
	once          sync.Once
}

func (w *heldWriter) Write(raw []byte) (int, error) {
	if strings.Contains(string(raw), w.marker) {
		w.once.Do(func() { close(w.held); <-w.release })
	}
	return w.ResponseRecorder.Write(raw)
}

func (w *heldWriter) WriteString(text string) (int, error) { return w.Write([]byte(text)) }

// hold opens a run's stream for a client that stops reading at the marker, and
// returns once it has stopped. resume lets it read on and returns all it got.
func (f *designerKnowledge) hold(path, marker string) (resume func() string) {
	f.t.Helper()
	w := &heldWriter{ResponseRecorder: httptest.NewRecorder(), marker: marker, held: make(chan struct{}), release: make(chan struct{})}
	request := newTestRequest("GET", path+"/events", nil)
	request.Header.Set("Accept", "text/event-stream")
	request = request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}}))
	closed, let := make(chan struct{}), sync.OnceFunc(func() { close(w.release) })
	f.t.Cleanup(let) // a failed test must not leave the stream waiting
	go func() { f.handler.ServeHTTP(w, request); close(closed) }()
	select {
	case <-w.held:
	case <-time.After(5 * time.Second):
		f.t.Fatalf("the stream never sent %q", marker)
	}
	return func() string {
		let()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			f.t.Fatal("the stream did not end")
		}
		return w.Body.String()
	}
}

// Access can go while a slow client holds up the first of many stored events.
func TestStoredEventsStopWithKnowledgeAccess(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	run := f.finish(f.user("POST", design+"/runs", `{"input":"When?"}`))
	path := design + "/runs/" + run.ID
	if all := f.hold(path, "run.started")(); !strings.Contains(all, passage) || !strings.Contains(all, `"succeeded"`) {
		t.Fatalf("with access: %s", all)
	}
	resume := f.hold(path, "run.started")
	f.revoke()
	time.Sleep(2 * knowledgeCheckAge)
	if rest := resume(); strings.Contains(rest, passage) || !strings.Contains(rest, `"missing"`) {
		t.Fatalf("after access was lost the stream sent: %s", rest)
	}
}

// Tokens that are still queued when the run ends are sent, each in its place
// among the stored events. They arrive here while the stream reads the ended
// run, which is the last time it looks.
func TestQueuedTokensArriveBeforeTheEnd(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	run := f.quoting(design)
	for _, text := range []string{"Orders ", "arrive ", "Monday.", ""} {
		f.say(text)
	}
	for deadline := time.Now().Add(5 * time.Second); !run.terminal(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the run did not finish")
		}
		if stored, err := store.GetDoc[designRun](f.repo, designRunKind, run.ID); err == nil {
			run = stored
		}
	}
	stored, last := map[int]bool{}, 0
	for _, raw := range run.Events {
		var head runEventHead
		_ = json.Unmarshal(raw, &head)
		stored[head.Seq], last = true, head.Seq
	}
	want := []int{}
	for seq := range last + 1 {
		want = append(want, seq)
	}
	if len(stored)+3 != len(want) || !stored[last] {
		t.Fatalf("the run stored %d of %d events, want all but its 3 tokens", len(stored), len(want))
	}
	path, reads := design+"/runs/"+run.ID, 0
	f.faults.fail(func(kind, id string) bool {
		if kind == designRunKind && id == run.ID {
			if reads++; reads == 2 { // the first read opens the stream
				for seq := range last {
					if !stored[seq] {
						deltas.publish(run.ID, 0, fmt.Appendf(nil, `{"seq":%d,"type":"node.delta","node_id":"model","delta":"."}`, seq))
					}
				}
			}
		}
		return false
	})
	got := []int{}
	body := f.until(f.follow(path), "")
	for _, line := range strings.Split(body, "\n") {
		var event struct {
			Seq *int
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(data), &event) == nil && event.Seq != nil {
			got = append(got, *event.Seq)
		}
	}
	if !slices.Equal(got, want) || !strings.HasSuffix(strings.TrimSpace(body), `{"status":"succeeded"}`) {
		t.Fatalf("sequence %v, want %v: %s", got, want, body)
	}
}

// A token overtakes the event before it, because events are stored in groups.
// The stream sends it after that event, and loses nothing when a run ends or
// stores no more events.
func TestTokensWaitForTheEventBeforeThem(t *testing.T) {
	for name, tc := range map[string]struct {
		store func(*designRun)
		want  string
	}{
		"event stored later": {func(run *designRun) {
			run.Events = append(run.Events, json.RawMessage(`{"seq":1,"type":"node.started"}`))
		}, "0 1 2:Orders 3:arrive"},
		"later event stored in the same group": {func(run *designRun) {
			run.Events = append(run.Events, json.RawMessage(`{"seq":1,"type":"node.started"}`), json.RawMessage(`{"seq":4,"type":"node.completed"}`))
		}, "0 1 2:Orders 3:arrive 4"},
		"run ended without it": {func(run *designRun) { run.Status = "failed" }, "0 2:Orders 3:arrive"},
		"no room for events": {func(run *designRun) {
			for len(run.Events) < maxRunEvents {
				run.Events = append(run.Events, json.RawMessage(`{"seq":0}`))
			}
		}, "0 2:Orders 3:arrive"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			design := f.save(f.design(f.p1, f.ref))
			// Only this test writes to the run.
			run := designRun{ID: "agr-" + strings.Repeat("a", 24), DesignID: strings.TrimPrefix(design, "/api/v1/agent-designs/"), ProjectID: f.p1, Mode: "playground", Status: "running", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
				LocalKnowledge: []string{f.ref}, Events: []json.RawMessage{json.RawMessage(`{"seq":0,"type":"run.started"}`)}}
			write := func(change func(*designRun)) {
				t.Helper()
				if _, err := store.UpdateDoc(f.repo, designRunKind, run.ID, func(current designRun, exists bool) (designRun, error) {
					if !exists {
						current = run
					}
					change(&current)
					return current, nil
				}, "test", "test"); err != nil {
					t.Fatal(err)
				}
			}
			write(func(*designRun) {})
			lines := f.follow(design + "/runs/" + run.ID)
			got := f.until(lines, "run.started")
			deltas.publish(run.ID, 1, []byte(`{"seq":2,"type":"node.delta","delta":"Orders"}`))
			f.drained(run.ID) // the stream has it, and the event is not stored
			deltas.publish(run.ID, 1, []byte(`{"seq":3,"type":"node.delta","delta":"arrive"}`))
			write(tc.store)
			marker := "arrive"
			if strings.HasSuffix(tc.want, " 4") {
				marker = "node.completed"
			}
			got += f.until(lines, marker)
			order := []string{}
			for _, line := range strings.Split(got, "\n") {
				var event struct {
					Seq   *int
					Delta string
				}
				if data, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(data), &event) == nil && event.Seq != nil {
					order = append(order, strings.TrimSuffix(fmt.Sprintf("%d:%s", *event.Seq, event.Delta), ":"))
				}
			}
			if strings.Join(order, " ") != tc.want {
				t.Fatalf("sent %v, want %s", order, tc.want)
			}
			write(func(run *designRun) { run.Status = "succeeded" })
			f.until(lines, "")
		})
	}
}

// drained waits until the streams of a run took every token from their queue.
func (f *designerKnowledge) drained(runID string) { f.t.Helper(); f.queued(runID, 0) }

// queued waits until so many tokens are left in the queues of a run's streams.
func (f *designerKnowledge) queued(runID string, want int) {
	f.t.Helper()
	left := 0
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		left = 0
		deltas.mu.Lock()
		for queue := range deltas.subs[runID] {
			left += len(queue)
		}
		deltas.mu.Unlock()
		if left == want {
			return
		}
	}
	f.t.Fatalf("%d tokens are queued, want %d", left, want)
}

// storedRun is a run that only the test writes to.
func (f *designerKnowledge) storedRun(letter string) (run designRun, path string) {
	f.t.Helper()
	design := f.save(f.design(f.p1, f.ref))
	run = designRun{ID: "agr-" + strings.Repeat(letter, 24), DesignID: strings.TrimPrefix(design, "/api/v1/agent-designs/"), ProjectID: f.p1, Mode: "playground", Status: "running", CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute),
		LocalKnowledge: []string{f.ref}, Events: []json.RawMessage{json.RawMessage(`{"seq":0,"type":"run.started"}`)}}
	return run, design + "/runs/" + run.ID
}

// More tokens than fit wait for one event. None of those that were taken may
// come after a later event, and the rest is dropped instead of piling up.
func TestWaitingTokensAreLimitedAndInOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		tokens int
		status string
		want   int
	}{
		"run goes on":      {tokenQueue + 100, "running", tokenQueue + 100},
		"run ends":         {tokenQueue + 100, "failed", tokenQueue + 100},
		"too many to keep": {4 * tokenQueue, "running", 2 * tokenQueue},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			run, path := f.storedRun("b")
			write := func() {
				t.Helper()
				if _, err := store.UpdateDoc(f.repo, designRunKind, run.ID, func(designRun, bool) (designRun, error) { return run, nil }, "test", "test"); err != nil {
					t.Fatal(err)
				}
			}
			write()
			var reads atomic.Int64 // only the stream reads the run
			f.faults.fail(func(kind, id string) bool {
				if kind == designRunKind && id == run.ID {
					reads.Add(1)
				}
				return false
			})
			lines := f.follow(path)
			f.until(lines, "run.started")
			for i := range tc.tokens {
				if i == tokenQueue {
					f.drained(run.ID) // the stream holds as many as it may
				}
				if i >= 2*tokenQueue && i%tokenQueue == 0 {
					// The stream takes what it can between two reads.
					for want, end := reads.Load()+2, time.Now().Add(5*time.Second); reads.Load() < want; time.Sleep(time.Millisecond) {
						if time.Now().After(end) {
							t.Fatal("the stream stopped reading the run")
						}
					}
				}
				deltas.publish(run.ID, 1, fmt.Appendf(nil, `{"seq":%d,"type":"node.delta","delta":"."}`, 2+i))
			}
			f.queued(run.ID, tc.want-tokenQueue)
			run.Status = tc.status
			run.Events = append(run.Events, json.RawMessage(`{"seq":1,"type":"node.started"}`), json.RawMessage(`{"seq":9999,"type":"node.completed"}`))
			write()
			tokens, last := 0, 0
			for _, line := range strings.Split(f.until(lines, "node.completed"), "\n") {
				var head runEventHead
				if data, ok := strings.CutPrefix(line, "data: "); ok && json.Unmarshal([]byte(data), &head) == nil {
					if head.Seq <= last {
						t.Fatalf("%d came after %d", head.Seq, last)
					}
					if last = head.Seq; head.Type == "node.delta" {
						tokens++
					}
				}
			}
			if tokens != tc.want {
				t.Fatalf("%d tokens before the last event, want %d", tokens, tc.want)
			}
			run.Status = "failed"
			write()
			if rest := f.until(lines, ""); strings.Contains(rest, "event: delta") {
				t.Fatalf("tokens came late: %s", rest)
			}
		})
	}
}

// The end of a run is stored once although the database is away for a moment.
func TestEndOfRunIsWrittenAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		stage string
		tries int64 // the second one reads a run that is stored, and ends the retries
	}{"nothing stored": {"update ", 3}, "stored, reply lost": {"updated ", 2}} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			var tries atomic.Int64
			f.faults.fail(func(kind, _ string) bool {
				return kind == tc.stage+"agent_design_run.finished" && tries.Add(1) <= 2
			})
			var unlimited atomic.Bool
			before := func(ctx context.Context, action, _ string) {
				if end, ok := ctx.Deadline(); action == "agent_design_run.finished" && (!ok || time.Until(end) > runWriteTime) {
					unlimited.Store(true)
				}
			}
			f.faults.before.Store(&before)
			result := f.finish(f.user("POST", f.save(f.design(f.p1, f.ref))+"/runs", `{"input":"When?"}`))
			for deadline := time.Now().Add(5 * time.Second); tries.Load() < tc.tries && time.Now().Before(deadline); {
				time.Sleep(time.Millisecond)
			}
			stored, err := store.GetDoc[designRun](f.repo, designRunKind, result.ID)
			if err != nil || tries.Load() != tc.tries || unlimited.Load() || stored.Status != "succeeded" || !stored.FinishedAt.Equal(*result.FinishedAt) || !strings.Contains(fmt.Sprintf("%s", stored.Events), "run.completed") {
				t.Fatalf("%d tries, unlimited: %v, stored: %+v %v", tries.Load(), unlimited.Load(), stored, err)
			}
			finished := 0
			for _, event := range f.repo.Audit() {
				if event.Action == "agent_design_run.finished" && event.ResourceID == result.ID {
					finished++
				}
			}
			if finished != 1 {
				t.Fatalf("the run finished %d times in the audit log", finished)
			}
		})
	}
}

func TestTryAgainEndsWithItsContext(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	began, tries := time.Now(), 0
	if tryAgain(ctx, func() bool { tries++; return true }) || tries != 1 || time.Since(began) > 5*time.Second {
		t.Fatalf("%d tries in %s", tries, time.Since(began))
	}
	if tries = 0; !tryAgain(ctx, func() bool { tries++; return false }) || tries != 1 {
		t.Fatalf("%d tries for a success", tries)
	}
}

// A write that hangs ends with the run, and the last write stores its events.
func TestHangingWriteDoesNotHoldUpTheEnd(t *testing.T) {
	f := newDesignerKnowledge(t)
	hanging := make(chan struct{}, 1)
	before := func(ctx context.Context, action, id string) {
		if action == "" && strings.HasPrefix(id, "agr-") {
			select {
			case hanging <- struct{}{}:
			default:
			}
			<-ctx.Done()
		}
	}
	f.faults.before.Store(&before)
	run := f.quoting(f.save(f.design(f.p1, f.ref)))
	select {
	case <-hanging:
	case <-time.After(5 * time.Second):
		t.Fatal("no write started")
	}
	f.say("")
	began := time.Now()
	for {
		stored, err := store.GetDoc[designRun](f.repo, designRunKind, run.ID)
		if err == nil && stored.terminal() {
			if len(stored.Events) != 3 {
				t.Fatalf("stored events: %s", stored.Events)
			}
			return
		}
		if time.Since(began) > runWriteTime/2 {
			t.Fatal("the hanging write holds up the end of the run")
		}
		time.Sleep(time.Millisecond)
	}
}

// Writes can fail again and again while events keep coming.
func TestWaitingRunEventsAreLimited(t *testing.T) {
	var waiting runEvents
	next := 0
	more := func(count int) {
		for range count {
			waiting.add(json.RawMessage(strconv.Itoa(next)))
			next++
		}
	}
	more(maxRunEvents - 10)
	for range 3 {
		taken := waiting.take()
		more(maxRunEvents + 5)
		waiting.putBack(taken)
	}
	if len(waiting) != maxRunEvents {
		t.Fatalf("%d events wait", len(waiting))
	}
	for i, raw := range waiting {
		if string(raw) != strconv.Itoa(i) {
			t.Fatalf("event %d is %s", i, raw)
		}
	}
}

// Events of a write that failed are stored by the next one, once each.
func TestFailedWriteKeepsRunEvents(t *testing.T) {
	for name, stage := range map[string]string{"nothing stored": "update ", "stored, reply lost": "updated "} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			design := f.save(f.design(f.p1, f.ref))
			var failed atomic.Int64
			f.faults.fail(func(kind, id string) bool {
				if kind != stage || !strings.HasPrefix(id, "agr-") {
					return false
				}
				failed.Add(1)
				return true
			})
			run := f.quoting(design)
			lines := f.follow(design + "/runs/" + run.ID)
			f.say("Orders ")
			before := failed.Load()
			for deadline := time.Now().Add(5 * time.Second); failed.Load() == before; time.Sleep(time.Millisecond) {
				if stage == "updated " && before > 0 {
					break // one lost reply is enough, nothing new is written
				}
				if time.Now().After(deadline) {
					t.Fatal("no write failed")
				}
			}
			f.faults.fail(func(string, string) bool { return false })
			f.until(lines, "Orders ")
			f.say("")
			got := f.until(lines, "")
			stored, err := store.GetDoc[designRun](f.repo, designRunKind, run.ID)
			if err != nil || stored.Status != "succeeded" {
				t.Fatalf("run: %+v %v", stored, err)
			}
			kinds, last := "", -1
			for _, raw := range stored.Events {
				var head runEventHead
				if json.Unmarshal(raw, &head) != nil || head.Seq <= last {
					t.Fatalf("event out of order: %s", stored.Events)
				}
				last = head.Seq
				kinds += head.Type + " "
			}
			if kinds != "run.started node.completed run.completed " {
				t.Fatalf("stored events: %s", kinds)
			}
			if !strings.Contains(got, "run.completed") {
				t.Fatalf("stream: %s", got)
			}
		})
	}
}

// Steady tokens share access checks instead of reading the store for each one.
func TestPacedTokensShareAccessChecks(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	run := f.quoting(design)
	lines := f.follow(design + "/runs/" + run.ID)
	f.until(lines, "run.started")
	var reads atomic.Int64
	f.faults.fail(func(kind, _ string) bool {
		if kind == store.RAGSummaryKind {
			reads.Add(1)
		}
		return false
	})
	started := time.Now()
	for i := range 300 {
		deltas.publish(run.ID, 0, fmt.Appendf(nil, `{"seq":%d,"type":"node.delta","node_id":"model","delta":"t%d."}`, 100+i, i))
		time.Sleep(time.Millisecond)
	}
	f.until(lines, "t299.")
	// One check for each 50 ms, one for each 250 ms tick, and the edges.
	limit := int64(time.Since(started)/knowledgeCheckAge) + int64(time.Since(started)/(250*time.Millisecond)) + 3
	if got := reads.Load(); got == 0 || got > limit {
		t.Errorf("300 tokens read the index %d times, want 1 to %d", got, limit)
	}
	f.say("")
}

func TestCancelActiveKnowledgeRun(t *testing.T) {
	for name, revoked := range map[string]bool{"with access": false, "after access was removed": true} {
		t.Run(name, func(t *testing.T) {
			f := newDesignerKnowledge(t)
			design := f.save(f.design(f.p1, f.ref))
			run := f.quoting(design)
			path := design + "/runs/" + run.ID
			lines := f.follow(path)
			f.until(lines, "run.started")
			f.say("Orders ")
			f.until(lines, "Orders ")
			end := `"cancelled"`
			if revoked {
				f.revoke()
				end = `"missing"`
				expectStatus(t, f.user("GET", path, ""), 404, "read the active run")
				expectStatus(t, f.user("GET", path+"/events", ""), 404, "poll the active run")
			}
			reply := f.user("POST", path+"/cancel", "{}")
			expectStatus(t, reply, 202, "cancel")
			fields := decodeBody[map[string]any](t, reply)
			if fields["id"] != run.ID || (fields["status"] != "cancelling" && fields["status"] != "cancelled") {
				t.Fatalf("cancel: %s", reply.Body.String())
			}
			if revoked && len(fields) != 2 {
				t.Fatalf("the reply shows a hidden run: %s", reply.Body.String())
			}
			if rest := f.until(lines, ""); !strings.Contains(rest, end) || strings.Contains(rest, "Monday") {
				t.Fatalf("stream after cancel: %s", rest)
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if stored, _ := store.GetDoc[designRun](f.repo, designRunKind, run.ID); stored.Status == "cancelled" {
					break
				} else if time.Now().After(deadline) {
					t.Fatalf("the run was not stopped: %+v", stored)
				}
			}
		})
	}
}

func (f *designerKnowledge) finishEvaluation(id string) agentEvaluation {
	f.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if item, err := store.GetDoc[agentEvaluation](f.repo, agentEvaluationKind, id); err == nil && item.FinishedAt != nil {
			return item
		}
	}
	f.t.Fatalf("evaluation %s did not finish", id)
	return agentEvaluation{}
}

func TestCancelActiveKnowledgeEvaluation(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	started := f.user("POST", design+"/evaluations", `{"cases":[{"id":"one","input":"quote"},{"id":"two","input":"When?"}]}`)
	expectStatus(t, started, 202, "evaluate")
	id := decodeBody[agentEvaluation](t, started).ID
	<-f.started
	f.revoke()
	reply := f.user("POST", "/api/v1/agent-evaluations/"+id+"/cancel", "{}")
	expectStatus(t, reply, 202, "cancel")
	if fields := decodeBody[map[string]any](t, reply); len(fields) != 2 || fields["id"] != id || fields["status"] != "cancelling" {
		t.Fatalf("cancel: %s", reply.Body.String())
	}
	f.say("")
	if item := f.finishEvaluation(id); item.Status != "cancelled" || !strings.Contains(item.Cases[0].Output, passage) || item.Cases[1].Status != "pending" {
		t.Fatalf("evaluation: %+v", item)
	}
	expectStatus(t, f.user("GET", "/api/v1/agent-evaluations/"+id, ""), 404, "read the hidden evaluation")
}

// subflow is a design that runs one published version.
func (f *designerKnowledge) subflow(name, version string) string {
	return fmt.Sprintf(`{"project_id":%q,"name":%q,"revision":0,"nodes":[{"id":"input","kind":"input","name":"In"},{"id":"flow","kind":"subflow","name":"Flow","config":{"subflow":%q}},{"id":"output","kind":"output","name":"Out"}],"edges":[{"from":"input","to":"flow"},{"from":"flow","to":"output"}]}`, f.p1, name, version)
}

func (f *designerKnowledge) publish(design string) string {
	f.t.Helper()
	published := f.user("POST", design+"/publish", `{"revision":1}`)
	expectStatus(f.t, published, 201, "publish")
	return decodeBody[agentVersion](f.t, published).ID
}

// An evaluation is hidden by the indexes its nested flows search. If one flow
// cannot be read, they are unknown and the evaluation must not start.
func TestEvaluationNeedsEveryNestedFlow(t *testing.T) {
	f := newDesignerKnowledge(t)
	inner := f.publish(f.save(f.design(f.p1, f.ref)))
	outer := f.save(f.subflow("Outer", f.publish(f.save(f.subflow("Middle", inner)))))
	const cases = `{"cases":[{"id":"one","input":"When?"}]}`
	var failed atomic.Bool
	f.faults.fail(func(kind, id string) bool {
		return kind == agentVersionKind && id == inner && failed.CompareAndSwap(false, true)
	})
	refused := f.user("POST", outer+"/evaluations", cases)
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "graph_not_runnable") {
		t.Fatalf("evaluation with an unread flow: %d %s", refused.Code, refused.Body.String())
	}
	if stored := store.ListDocs[agentEvaluation](f.repo, agentEvaluationKind); len(stored) != 0 {
		t.Fatalf("stored: %+v", stored)
	}
	started := f.user("POST", outer+"/evaluations", cases)
	expectStatus(t, started, 202, "evaluate once the flow is readable")
	if item := f.finishEvaluation(decodeBody[agentEvaluation](t, started).ID); !slices.Equal(item.LocalKnowledge, []string{f.ref}) || !strings.Contains(item.Cases[0].Output, passage) {
		t.Fatalf("evaluation: %+v", item)
	}
}

// The reply of a case is stored together with the indexes its run could quote,
// whatever was known when the evaluation was created.
func TestEvaluationRecordsKnowledgeFoundByItsRuns(t *testing.T) {
	f := newDesignerKnowledge(t)
	path := f.save(f.design(f.p1, f.ref))
	design, err := store.GetDoc[agentDesign](f.repo, agentDesignKind, strings.TrimPrefix(path, "/api/v1/agent-designs/"))
	if err != nil {
		t.Fatal(err)
	}
	graph, revision, _ := designRevisionGraph(design, 0)
	evaluation := agentEvaluation{ID: "age-" + strings.Repeat("a", 24), DesignID: design.ID, ProjectID: f.p1, Status: "running",
		Cases: []evaluationCase{{fixtureCase: fixtureCase{ID: "one", Input: "When?"}, Status: "pending"}}}
	if _, err := store.UpdateDoc(f.repo, agentEvaluationKind, evaluation.ID, func(agentEvaluation, bool) (agentEvaluation, error) { return evaluation, nil }, "", "fixture"); err != nil {
		t.Fatal(err)
	}
	caller := runCaller{principal: auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Provisioned: true, Services: []string{"agents", "langflow"}, ProjectIDs: []string{f.p1}}, actor: f.userName}
	f.server.executeEvaluation(context.Background(), caller, design, graph, revision, evaluation)
	item := f.finishEvaluation(evaluation.ID)
	if !strings.Contains(item.Cases[0].Output, passage) || !slices.Equal(item.LocalKnowledge, []string{f.ref}) {
		t.Fatalf("evaluation: %+v", item)
	}
	f.revoke()
	expectStatus(t, f.user("GET", "/api/v1/agent-evaluations/"+evaluation.ID, ""), 404, "read a hidden evaluation")
}

// The runner trims an ID before it searches. A design saved with a padded ID
// must therefore not run, publish or deploy as if it used no local index.
func TestPaddedKnowledgeIDIsRefused(t *testing.T) {
	f := newDesignerKnowledge(t)
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "kionga-workspaces")
	t.Setenv("KIONGA_NATIVE_AGENT_IMAGE", "ghcr.io/kiongahq/agent-runtime:test")
	t.Setenv("AGENT_RUNTIME_URL", "")
	version := f.publish(f.save(f.design(f.p1, f.ref)))
	for name, ref := range map[string]string{"space before": " " + f.ref, "space after": f.ref + " ", "line break": f.ref + "\n", "wide space": f.ref + "\u00a0"} {
		t.Run(name, func(t *testing.T) {
			design := f.save(strings.Replace(f.design(f.p1, "REF"), `"REF"`, ragJSON(t, ref), 1))
			// A version published before the check existed.
			stored, _ := store.GetDoc[agentVersion](f.repo, agentVersionKind, version)
			stored.ID = "agv-" + strings.Repeat("b", 24)
			for i := range stored.Graph.Nodes {
				if stored.Graph.Nodes[i].Kind == "knowledge" {
					stored.Graph.Nodes[i].Config["knowledge_base"] = ref
				}
			}
			if _, err := store.UpdateDoc(f.repo, agentVersionKind, stored.ID, func(agentVersion, bool) (agentVersion, error) { return stored, nil }, "", "fixture"); err != nil {
				t.Fatal(err)
			}
			for path, body := range map[string]string{
				design + "/runs":                                  `{"input":"When?"}`,
				design + "/evaluations":                           `{"cases":[{"id":"one","input":"When?"}]}`,
				design + "/publish":                               `{"revision":1}`,
				"/api/v1/agent-versions/" + stored.ID + "/runs":   `{"input":"When?"}`,
				"/api/v1/agent-versions/" + stored.ID + "/deploy": `{}`,
				f.save(f.subflow("Outer", stored.ID)) + "/runs":   `{"input":"When?"}`,
			} {
				if got := f.user("POST", path, body); got.Code != 422 || !strings.Contains(got.Body.String(), "spaces around it") {
					t.Errorf("%s: %d %s", path, got.Code, got.Body.String())
				}
			}
			// The author can still open the design and is told what to change.
			if got := f.user("POST", design+"/validate", ""); !strings.Contains(got.Body.String(), `"node_id":"kb","field":"knowledge_base"`) {
				t.Errorf("validate: %d %s", got.Code, got.Body.String())
			}
			if refs := localRefs(stored.Graph, nil); !slices.Equal(refs, []string{f.ref}) {
				t.Errorf("classified as %q", refs)
			}
		})
	}
}

// Records are hidden by the indexes a run declared, so its credential must not
// open any other index, even one the person behind it may search.
func TestRunSearchesOnlyTheIndexesItRecorded(t *testing.T) {
	f := newDesignerKnowledge(t)
	search := func(refs []string) *httptest.ResponseRecorder {
		run := designRun{ID: "agr-" + strings.Repeat("a", 24), ProjectID: f.p1, Status: "running", LocalKnowledge: refs}
		if _, err := store.UpdateDoc(f.repo, designRunKind, run.ID, func(designRun, bool) (designRun, error) { return run, nil }, "", "fixture"); err != nil {
			t.Fatal(err)
		}
		request := newTestRequest("POST", "/api/v1/knowledge-bases/"+f.ref+"/search", strings.NewReader(`{"query":"orders","limit":5}`))
		ctx := context.WithValue(request.Context(), runIDKey{}, run.ID)
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request.WithContext(auth.WithPrincipal(ctx, auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}, Credential: designRunCredential, WorkspaceProjectID: f.p1})))
		return response
	}
	expectStatus(t, search([]string{f.ref}), 200, "a recorded index")
	if got := search(nil); got.Code != 403 || strings.Contains(got.Body.String(), "Monday") {
		t.Fatalf("an index the run did not record: %d %s", got.Code, got.Body.String())
	}
}

func TestLocalKnowledgeHidesDesignRuns(t *testing.T) {
	f := newDesignerKnowledge(t)
	design := f.save(f.design(f.p1, f.ref))
	version := decodeBody[agentVersion](t, f.user("POST", design+"/publish", `{"revision":1}`))
	outer := f.save(fmt.Sprintf(`{"project_id":%q,"name":"Outer","revision":0,"nodes":[{"id":"input","kind":"input","name":"In"},{"id":"flow","kind":"subflow","name":"Flow","config":{"subflow":%q}},{"id":"output","kind":"output","name":"Out"}],"edges":[{"from":"input","to":"flow"},{"from":"flow","to":"output"}]}`, f.p1, version.ID))
	keyed := func(path, input string) *httptest.ResponseRecorder {
		request := newTestRequest("POST", path+"/runs", strings.NewReader(`{"input":"`+input+`"}`))
		request.Header.Set("Idempotency-Key", "k")
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request.WithContext(auth.WithPrincipal(request.Context(), auth.Principal{Subject: f.userName, Roles: []string{auth.RoleUser}})))
		return response
	}
	direct, nested := f.finish(keyed(design, "approve")), f.finish(keyed(outer, "When?"))
	evaluation := decodeBody[agentEvaluation](t, f.user("POST", outer+"/evaluations", `{"cases":[{"id":"one","input":"When?","expected":{"contains":["monday"]}}]}`)).ID
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if item, _ := store.GetDoc[agentEvaluation](f.repo, agentEvaluationKind, evaluation); item.Status == "completed" && item.Passed {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("evaluation: %+v", item)
		}
	}
	approvals := store.ListDocs[agentApproval](f.repo, agentApprovalKind)
	if len(approvals) != 1 {
		t.Fatalf("approvals: %+v", approvals)
	}
	approval := "/api/v1/agent-approvals/" + approvals[0].ID
	lists := map[string]string{design + "/runs": direct.ID, outer + "/runs": nested.ID, outer + "/evaluations": evaluation, "/api/v1/agent-approvals": approvals[0].ID}
	items := []string{design + "/runs/" + direct.ID, design + "/runs/" + direct.ID + "/events", outer + "/runs/" + nested.ID, "/api/v1/agent-evaluations/" + evaluation, approval}
	for path, id := range lists {
		if got := f.user("GET", path, "").Body.String(); !strings.Contains(got, id) {
			t.Fatalf("%s hides a readable item: %s", path, got)
		}
	}
	for _, path := range items {
		if got := f.user("GET", path, ""); got.Code != 200 || !strings.Contains(got.Body.String(), "Monday") {
			t.Fatalf("%s: %d %s", path, got.Code, got.Body.String())
		}
	}
	// Another project member who may open designs but not query the index. The
	// approval stays hidden once retention has pruned its run.
	f.revoke()
	if err := f.repo.DeleteDocument(designRunKind, nested.ID, "", "fixture"); err != nil {
		t.Fatal(err)
	}
	expectStatus(t, f.user("GET", design, ""), 200, "the design itself")
	for path, id := range lists {
		if got := f.user("GET", path, ""); got.Code != 200 || strings.Contains(got.Body.String(), id) {
			t.Errorf("%s shows a hidden item: %d %s", path, got.Code, got.Body.String())
		}
	}
	for _, path := range items {
		if got := f.user("GET", path, ""); got.Code != 404 {
			t.Errorf("%s: %d %s", path, got.Code, got.Body.String())
		}
	}
	expectStatus(t, f.user("POST", approval+"/decision", `{"decision":"approve"}`), 404, "decide a hidden approval")
	expectStatus(t, f.user("POST", "/api/v1/agent-evaluations/"+evaluation+"/cases/one/review", `{"status":"accepted"}`), 404, "review a hidden case")
	for _, path := range []string{design + "/runs/" + direct.ID + "/cancel", "/api/v1/agent-evaluations/" + evaluation + "/cancel"} {
		if got := f.user("POST", path, "{}"); got.Code >= 300 || strings.Contains(got.Body.String(), "Monday") {
			t.Errorf("%s: %d %s", path, got.Code, got.Body.String())
		}
	}
	if got := f.admin("GET", design+"/runs/"+direct.ID, ""); got.Code != 200 {
		t.Fatalf("an administrator who may search lost the run: %d", got.Code)
	}
	// Replaying the key after the design dropped the index must not return the
	// earlier reply.
	expectStatus(t, f.user("PUT", design, strings.Replace(runnableDesign, `"prj-demo","name":"Support agent","revision":0`, fmt.Sprintf(`%q,"name":"RAG","revision":1`, f.p1), 1)), 200, "drop the index")
	expectStatus(t, keyed(design, "approve"), 404, "replay")
}

func TestLocalKnowledgeVersionIsNotDeployable(t *testing.T) {
	f := newDesignerKnowledge(t)
	t.Setenv("KIONGA_WORKSPACE_NAMESPACE", "kionga-workspaces")
	t.Setenv("KIONGA_NATIVE_AGENT_IMAGE", "ghcr.io/kiongahq/agent-runtime:test")
	t.Setenv("AGENT_RUNTIME_URL", "")
	version := decodeBody[agentVersion](t, f.user("POST", f.save(f.design(f.p1, f.ref))+"/publish", `{"revision":1}`))
	refused := f.user("POST", "/api/v1/agent-versions/"+version.ID+"/deploy", `{}`)
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "local_knowledge_not_deployable") {
		t.Fatalf("deploy: %d %s", refused.Code, refused.Body.String())
	}
}
