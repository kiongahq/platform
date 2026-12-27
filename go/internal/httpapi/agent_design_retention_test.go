package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/agentgraph"
	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// pausedDocs calls a hook inside publishing or retention at the moment the
// other one can do harm, and reports every request for a transaction.
type pausedDocs struct {
	store.Repository
	asked          chan struct{}
	afterRead      func(kind string)
	beforePublish  func()
	withDesignHook func(context.Context) error
}

func (p *pausedDocs) AllDocuments(kind string) ([]json.RawMessage, error) {
	rows, err := p.Repository.AllDocuments(kind)
	p.read(kind)
	return rows, err
}

func (p *pausedDocs) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	p.write(kind)
	return p.Repository.UpdateDocument(kind, id, fn, action, actor)
}

func (p *pausedDocs) WithDesign(ctx context.Context, designID string, fn func(store.DesignTx) error) error {
	if p.withDesignHook != nil {
		return p.withDesignHook(ctx)
	}
	p.asked <- struct{}{}
	return p.Repository.WithDesign(ctx, designID, func(tx store.DesignTx) error { return fn(pausedTx{tx, p}) })
}

func (p *pausedDocs) read(kind string) {
	if hook := p.afterRead; hook != nil && kind == agentVersionKind {
		p.afterRead = nil
		hook(kind)
	}
}

func (p *pausedDocs) write(kind string) {
	if hook := p.beforePublish; hook != nil && kind == agentVersionKind {
		p.beforePublish = nil
		hook()
	}
}

type pausedTx struct {
	store.DesignTx
	docs *pausedDocs
}

func (t pausedTx) AllDocuments(kind string) ([]json.RawMessage, error) {
	rows, err := t.DesignTx.AllDocuments(kind)
	t.docs.read(kind)
	return rows, err
}

func (t pausedTx) UpdateDocument(kind, id string, fn func(json.RawMessage) (any, error), action, actor string) (json.RawMessage, error) {
	t.docs.write(kind)
	return t.DesignTx.UpdateDocument(kind, id, fn, action, actor)
}

// Publishing cites the oldest evaluation while retention wants to delete it.
// Whichever starts first, the other must see what it did: a version never
// cites an evaluation that is gone.
func TestPublishingAndRetentionNeverInterleave(t *testing.T) {
	for _, first := range []string{"retention", "publishing"} {
		t.Run(first+" first", func(t *testing.T) {
			forEachTeamStore(t, func(t *testing.T, repository store.Repository) {
				docs := &pausedDocs{Repository: repository, asked: make(chan struct{}, 8)}
				handler := New(docs, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
				do := func(path, body string) *httptest.ResponseRecorder {
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, designRequest(http.MethodPost, path, body, auth.RoleUser))
					return response
				}
				if _, err := repository.UpsertUserAccess("user-1", api.UpsertUserAccessRequest{Email: "user@example.com", Role: "user", Services: []string{"agents"}, ProjectIDs: []string{"prj-demo"}}, "admin"); err != nil {
					t.Fatal(err)
				}
				created := do("/api/v1/agent-designs", runnableDesign)
				if created.Code != 201 {
					t.Fatalf("create: %d %s", created.Code, created.Body.String())
				}
				design := decodeInto[agentDesign](t, created)
				graph, _, _ := designRevisionGraph(design, 0)
				graph.Name, graph.Description = design.Name, design.Description
				hash, err := agentgraph.Hash(graph)
				if err != nil {
					t.Fatal(err)
				}
				for index := 0; index < 21; index++ {
					item := agentEvaluation{ID: fmt.Sprintf("age-%024d", index), DesignID: design.ID, ProjectID: design.ProjectID, Status: "completed", Passed: true, ContentSHA256: hash,
						Cases: []evaluationCase{{Status: "completed", Passed: true}}, CreatedAt: time.Now().Add(time.Duration(index) * time.Minute)}
					if _, err := repository.UpdateDocument(agentEvaluationKind, item.ID, func(json.RawMessage) (any, error) { return item, nil }, "", "test"); err != nil {
						t.Fatal(err)
					}
				}
				oldest := fmt.Sprintf("age-%024d", 0)

				var published *httptest.ResponseRecorder
				publish := func() {
					published = do("/api/v1/agent-designs/"+design.ID+"/publish", fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, oldest))
				}
				prune := func() { (&Server{store: docs}).pruneEvaluations(context.Background(), design.ID, "test") }
				// The second one runs until it is done or waits for the first. On
				// the file store it can wait before it asks for the transaction.
				finished := make(chan struct{})
				interrupt := func(second func()) {
					select {
					case <-docs.asked:
					default:
					}
					go func() { defer close(finished); second() }()
					select {
					case <-docs.asked:
					case <-finished:
					case <-time.After(500 * time.Millisecond):
					}
				}
				if first == "retention" {
					docs.afterRead = func(string) { interrupt(publish) }
					prune()
				} else {
					docs.beforePublish = func() { interrupt(prune) }
					publish()
				}
				<-finished

				evaluations, versions := storedIDs(t, repository, agentEvaluationKind), storedIDs(t, repository, agentVersionKind)
				kept := evaluations[0] == oldest
				if len(versions) == 1 && !kept {
					t.Errorf("a version cites %s, which was deleted", oldest)
				}
				if first == "retention" && (kept || len(versions) != 0 || published.Code != 404) {
					t.Errorf("retention came first: evaluation kept=%v, %d versions, publish answered %d %s", kept, len(versions), published.Code, published.Body.String())
				}
				if first == "publishing" && (!kept || len(versions) != 1 || published.Code != 201) {
					t.Errorf("publishing came first: evaluation kept=%v, %d versions, publish answered %d %s", kept, len(versions), published.Code, published.Body.String())
				}
			})
		})
	}
}

// A publish that waits for the store ends with the caller, and in any case
// before the server stops writing the answer.
func TestPublishingDoesNotWaitForEver(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	waiting := make(chan context.Context, 1)
	docs := &pausedDocs{Repository: s.repo, withDesignHook: func(ctx context.Context) error {
		waiting <- ctx
		<-ctx.Done()
		return ctx.Err()
	}}
	s.api = New(docs, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	caller, leave := context.WithCancel(context.Background())
	defer leave()
	request := designRequest("POST", "/api/v1/agent-designs/"+design.ID+"/publish", `{"revision":1}`, auth.RoleUser)
	request = request.WithContext(auth.WithPrincipal(caller, principal(request)))
	response, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); s.api.ServeHTTP(response, request) }()
	select {
	case ctx := <-waiting:
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 15*time.Second {
			t.Errorf("the wait for the store has deadline %v (%v)", deadline, ok)
		}
	case <-done:
		t.Fatalf("publishing did not use a transaction that can be stopped: %d %s", response.Code, response.Body.String())
	}
	leave()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publishing still waits after its caller left")
	}
	if response.Code != 503 || !strings.Contains(response.Body.String(), "versions_unavailable") {
		t.Errorf("publish: %d %s", response.Code, response.Body.String())
	}

	for name, test := range map[string]struct {
		err  error
		code string
	}{
		"nothing was saved": {errors.New("password=hunter2"), "versions_unavailable"},
		"not known":         {errors.Join(store.ErrCommitUncertain, errors.New("password=hunter2")), "publish_unconfirmed"},
	} {
		docs.withDesignHook = func(context.Context) error { return test.err }
		failed := s.do("POST", "/api/v1/agent-designs/"+design.ID+"/publish", `{"revision":1}`)
		if failed.Code != 503 || !strings.Contains(failed.Body.String(), test.code) || strings.Contains(failed.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s", name, failed.Code, failed.Body.String())
		}
	}
}
