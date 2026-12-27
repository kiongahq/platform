package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kiongahq/platform/internal/store"
)

// unreadableDocs fails like PostgreSQL while it is broken: ListDocuments
// returns only the rows read before the failure, without saying so, and
// AllDocuments returns the error.
type unreadableDocs struct {
	*store.Store
	kind   string
	read   int
	broken atomic.Bool
}

func (u *unreadableDocs) ListDocuments(kind string) []json.RawMessage {
	rows := u.Store.ListDocuments(kind)
	if u.broken.Load() && kind == u.kind {
		return rows[:min(u.read, len(rows))]
	}
	return rows
}

func (u *unreadableDocs) AllDocuments(kind string) ([]json.RawMessage, error) {
	if u.broken.Load() && kind == u.kind {
		return nil, errors.New("connection reset while reading")
	}
	return u.Store.ListDocuments(kind), nil
}

func (u *unreadableDocs) WithDesign(ctx context.Context, designID string, fn func(store.DesignTx) error) error {
	return u.Store.WithDesign(ctx, designID, func(tx store.DesignTx) error { return fn(unreadableTx{tx, u}) })
}

type unreadableTx struct {
	store.DesignTx
	docs *unreadableDocs
}

func (u unreadableTx) AllDocuments(kind string) ([]json.RawMessage, error) {
	if u.docs.broken.Load() && kind == u.docs.kind {
		return nil, errors.New("connection reset while reading")
	}
	return u.DesignTx.AllDocuments(kind)
}

// unreadable serves the studio's stored data through a store that can fail
// to list one kind.
func (s *studio) unreadable(kind string, read int) *unreadableDocs {
	docs := &unreadableDocs{Store: s.repo, kind: kind, read: read}
	s.api = New(docs, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("ok")}})
	return docs
}

func (s *studio) put(kind, id string, value any) {
	s.t.Helper()
	if _, err := s.repo.UpdateDocument(kind, id, func(json.RawMessage) (any, error) { return value, nil }, "", "test"); err != nil {
		s.t.Fatal(err)
	}
}

func TestPublishingStopsWhenPublishedVersionsCannotBeRead(t *testing.T) {
	for name, read := range map[string]int{"the lookup fails": 0, "the lookup ends after the newest version": 1} {
		t.Run(name, func(t *testing.T) {
			s := newStudio(t)
			design := s.create(runnableDesign)
			path := "/api/v1/agent-designs/" + design.ID

			// Versions published before IDs came from the version number have
			// random IDs, so a second v1 would not collide with this one.
			legacy := decodeInto[agentVersion](t, s.do("POST", path+"/publish", `{"revision":1}`))
			if err := s.repo.DeleteDocument(agentVersionKind, legacy.ID, "", "test"); err != nil {
				t.Fatal(err)
			}
			legacy.ID = "agv-" + strings.Repeat("a", 24)
			s.put(agentVersionKind, legacy.ID, legacy)
			later := legacy
			later.ID, later.Version, later.ContentSHA256 = "agv-"+strings.Repeat("b", 24), 2, strings.Repeat("0", 64)
			s.put(agentVersionKind, later.ID, later)

			docs := s.unreadable(agentVersionKind, read)
			docs.broken.Store(true)
			refused := s.do("POST", path+"/publish", `{"revision":1}`)
			if stored := len(s.repo.ListDocuments(agentVersionKind)); stored != 2 {
				t.Errorf("%d versions are stored, want the 2 that existed", stored)
			}
			if refused.Code != 503 || !strings.Contains(refused.Body.String(), "versions_unavailable") {
				t.Errorf("publish: %d %s", refused.Code, refused.Body.String())
			}
			if strings.Contains(refused.Body.String(), "connection reset") {
				t.Errorf("the response discloses the storage error: %s", refused.Body.String())
			}
			if list := s.do("GET", path+"/versions", ""); list.Code != 503 {
				t.Errorf("a failed read was shown as a list of versions: %d %s", list.Code, list.Body.String())
			}

			docs.broken.Store(false)
			retried := s.do("POST", path+"/publish", `{"revision":1}`)
			if got := decodeInto[agentVersion](t, retried); retried.Code != 200 || got.ID != legacy.ID {
				t.Fatalf("the retry did not find the existing version: %d %s", retried.Code, retried.Body.String())
			}
		})
	}
}

func TestPublishingStopsAtAVersionItCannotDecode(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	path := "/api/v1/agent-designs/" + design.ID + "/publish"
	damaged := "agv-" + strings.Repeat("d", 24)

	s.put(agentVersionKind, damaged, map[string]any{"id": damaged, "design_id": "agd-other", "version": "one"})
	if other := s.do("POST", path, `{"revision":1}`); other.Code != 201 {
		t.Fatalf("another design's damaged version blocked this one: %d %s", other.Code, other.Body.String())
	}
	s.put(agentVersionKind, damaged, map[string]any{"id": damaged, "design_id": design.ID, "version": "two"})
	if refused := s.do("POST", path, `{"revision":1}`); refused.Code != 503 {
		t.Fatalf("published past a version that could not be read: %d %s", refused.Code, refused.Body.String())
	}
}

func TestEvaluationListReportsAFailedRead(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	s.unreadable(agentEvaluationKind, 0).broken.Store(true)
	if list := s.do("GET", "/api/v1/agent-designs/"+design.ID+"/evaluations", ""); list.Code != 503 {
		t.Fatalf("a failed read was shown as no evaluations: %d %s", list.Code, list.Body.String())
	}
}

func storedIDs(t *testing.T, docs store.Documents, kind string) []string {
	t.Helper()
	rows, err := docs.AllDocuments(kind)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, raw := range rows {
		var item struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	return ids
}

// Retention deletes what no version cites, so it must know every version.
func TestEvaluationRetentionDeletesNothingWhenAReadFails(t *testing.T) {
	for _, kind := range []string{agentVersionKind, agentEvaluationKind, designRunKind} {
		t.Run(kind, func(t *testing.T) {
			s := newStudio(t)
			for index := 0; index < 23; index++ {
				id := fmt.Sprintf("age-%024d", index)
				s.put(agentEvaluationKind, id, agentEvaluation{ID: id, DesignID: "agd-1", Status: "completed", CreatedAt: time.Now().Add(time.Duration(index) * time.Minute)})
				run := fmt.Sprintf("agr-%024d", index)
				s.put(designRunKind, run, designRun{ID: run, DesignID: "agd-1", EvaluationID: id, Mode: "evaluation", Status: "completed"})
			}
			s.put(designRunKind, "agr-playground", designRun{ID: "agr-playground", DesignID: "agd-1", Mode: "playground", Status: "completed"})
			s.put(agentVersionKind, "agv-1", agentVersion{ID: "agv-1", DesignID: "agd-1", Version: 1, Evaluation: &versionEvaluation{ID: fmt.Sprintf("age-%024d", 0), Passed: true}})
			docs := &unreadableDocs{Store: s.repo, kind: kind, read: 22}
			if kind != agentEvaluationKind {
				docs.read = 0
			}
			docs.broken.Store(true)
			server := &Server{store: docs}
			server.pruneEvaluations(t.Context(), "agd-1", "test")
			if evaluations, runs := storedIDs(t, s.repo, agentEvaluationKind), storedIDs(t, s.repo, designRunKind); len(evaluations) != 23 || len(runs) != 24 {
				t.Fatalf("%d of 23 evaluations and %d of 24 runs are left after a failed read", len(evaluations), len(runs))
			}
			docs.broken.Store(false)
			server.pruneEvaluations(t.Context(), "agd-1", "test")
			// Number 0 is the oldest and is cited; 1 and 2 are the next oldest.
			evaluations, runs := []string{fmt.Sprintf("age-%024d", 0)}, []string{fmt.Sprintf("agr-%024d", 0)}
			for index := 3; index < 23; index++ {
				evaluations, runs = append(evaluations, fmt.Sprintf("age-%024d", index)), append(runs, fmt.Sprintf("agr-%024d", index))
			}
			runs = append(runs, "agr-playground")
			if left := storedIDs(t, s.repo, agentEvaluationKind); !slices.Equal(left, evaluations) {
				t.Errorf("evaluations left: %v, want the cited one and the newest 20", left)
			}
			if left := storedIDs(t, s.repo, designRunKind); !slices.Equal(left, runs) {
				t.Errorf("runs left: %v, want those of the evaluations left and the playground run", left)
			}
		})
	}
}

func TestRetriedRunDoesNotStartTwiceWhenRunsCannotBeRead(t *testing.T) {
	s := newStudio(t)
	design := s.create(runnableDesign)
	docs := s.unreadable(designRunKind, 0)
	start := func() *httptest.ResponseRecorder {
		return s.do("POST", "/api/v1/agent-designs/"+design.ID+"/runs", `{"input":"hello"}`, "Idempotency-Key", "once")
	}
	first := decodeInto[designRun](t, start())
	s.waitRun(design.ID, first.ID)
	docs.broken.Store(true)
	refused := start()
	if stored := len(s.repo.ListDocuments(designRunKind)); stored != 1 {
		t.Errorf("%d runs are stored, want 1", stored)
	}
	if refused.Code != 503 || !strings.Contains(refused.Body.String(), "runs_unavailable") {
		t.Errorf("retry: %d %s", refused.Code, refused.Body.String())
	}
	docs.broken.Store(false)
	if again := start(); again.Code != 200 || decodeInto[designRun](t, again).ID != first.ID {
		t.Fatalf("the retry did not find its run: %d %s", again.Code, again.Body.String())
	}
}

func TestRepeatedPublishReturnsTheVersionItFirstReturned(t *testing.T) {
	s := newStudio(t)
	publish := func(design agentDesign, evaluation string) (int, int) {
		t.Helper()
		response := s.do("POST", "/api/v1/agent-designs/"+design.ID+"/publish", fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, evaluation))
		return response.Code, decodeInto[agentVersion](t, response).Version
	}
	expect := func(design agentDesign, evaluation string, code, version int) {
		t.Helper()
		if gotCode, gotVersion := publish(design, evaluation); gotCode != code || gotVersion != version {
			t.Fatalf("publish with evaluation %q: %d v%d, want %d v%d", evaluation, gotCode, gotVersion, code, version)
		}
	}
	cases := `{"cases":[{"id":"greets","input":"hello","expected":{}}]}`

	unevaluatedFirst := s.create(runnableDesign)
	expect(unevaluatedFirst, "", 201, 1)
	evaluation := s.evaluate(unevaluatedFirst.ID, cases).ID
	expect(unevaluatedFirst, evaluation, 201, 2)
	expect(unevaluatedFirst, "", 200, 1)
	expect(unevaluatedFirst, evaluation, 200, 2)

	evaluatedFirst := s.create(runnableDesign)
	one, two := s.evaluate(evaluatedFirst.ID, cases).ID, s.evaluate(evaluatedFirst.ID, cases).ID
	expect(evaluatedFirst, one, 201, 1)
	expect(evaluatedFirst, "", 200, 1)
	expect(evaluatedFirst, two, 201, 2)
	expect(evaluatedFirst, "", 200, 1)
	expect(evaluatedFirst, one, 200, 1)
}

func TestAGateOfZeroStillNeedsAReplyInTheRequiredFormat(t *testing.T) {
	s := newStudio(t)
	plain := `{"id":"plain","input":"reply:Amina","expected":{}}`
	wrong := `{"id":"wrong","input":"reply:{\"name\":\"Amina\",\"action\":\"refund\"}","expected":{"contains":["cancel"]}}`

	ruled := s.create(withRule(extractionRule, 0))
	path := "/api/v1/agent-designs/" + ruled.ID + "/publish"
	none := s.evaluate(ruled.ID, `{"gate":0,"cases":[`+plain+`]}`)
	if none.Passed || none.Gate != 0 || !strings.Contains(none.Error, "required reply format") {
		t.Errorf("no reply had the required format, but passed=%v error=%q", none.Passed, none.Error)
	}
	refused := s.do("POST", path, fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, none.ID))
	if refused.Code != 422 || !strings.Contains(refused.Body.String(), "required reply format") {
		t.Errorf("publish: %d %s", refused.Code, refused.Body.String())
	}

	// A result stored as passed before this check stays readable, and does not
	// vouch for a new version.
	none.ID, none.Passed, none.Error = "age-"+strings.Repeat("e", 24), true, ""
	s.put(agentEvaluationKind, none.ID, none)
	if saved := decodeInto[agentEvaluation](t, s.do("GET", "/api/v1/agent-evaluations/"+none.ID, "")); !saved.Passed || saved.Gate != 0 {
		t.Errorf("the saved result changed: %+v", saved)
	}
	if refused := s.do("POST", path, fmt.Sprintf(`{"revision":1,"evaluation_id":%q}`, none.ID)); refused.Code != 422 {
		t.Errorf("publish with the saved result: %d %s", refused.Code, refused.Body.String())
	}

	// One reply in the format is enough for the format; the gate judges the rest.
	if some := s.evaluate(ruled.ID, `{"gate":0,"cases":[`+plain+`,`+wrong+`]}`); !some.Passed || some.PassRate != 0 || some.Error != "" {
		t.Errorf("one reply had the format: %+v", some)
	}
	free := s.create(runnableDesign)
	if measured := s.evaluate(free.ID, `{"gate":0,"cases":[{"id":"fails","input":"fail","expected":{}}]}`); !measured.Passed || measured.Error != "" {
		t.Errorf("a gate of zero without a required format changed: %+v", measured)
	}
}
