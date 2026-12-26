package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kiongahq/platform/pkg/api"
)

func TestDocumentFailedPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	s := New(path)
	put := func(val string) error {
		_, err := UpdateDoc(s, "probe", "test", func(string, bool) (string, error) { return val, nil }, "saved", "owner")
		return err
	}
	if err := put("accepted"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp/block", []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if put("uncommitted") == nil {
		t.Fatal("expected failure")
	}
	verify := func() {
		t.Helper()
		for _, db := range []*Store{s, New(path)} {
			got, err := GetDoc[string](db, "probe", "test")
			if err != nil || got != "accepted" || len(db.Audit()) != 1 {
				t.Fatalf("got %q audit %d error %v", got, len(db.Audit()), err)
			}
		}
	}
	verify()
	if s.DeleteDocument("probe", "test", "removed", "owner") == nil {
		t.Fatal("expected delete failure")
	}
	verify()
}

func TestAtomicTeamStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	s := New(path)
	write := func(abort bool) error {
		return s.WithTeamRun(context.Background(), "r", "team_run.started", "owner", func(tx DocumentUpdater) error {
			for _, item := range [][2]string{{"team_run", "r"}, {"team_worker", "w"}, {"team_run_event_tail", "r"}, {"team_run_index", "active"}} {
				_, err := UpdateDoc(tx, item[0], item[1], func(n int, exists bool) (int, error) { return n + 1, nil }, "", "")
				if err != nil {
					return err
				}
			}
			if abort {
				return errors.New("stopped")
			}
			return nil
		})
	}
	check := func(want int) {
		t.Helper()
		for _, db := range []*Store{s, New(path)} {
			if len(db.Audit()) != want || len(db.ListDocuments(teamAuditOutbox)) != want {
				t.Fatal("audit or outbox diverged")
			}
			for _, kind := range []string{"team_run", "team_worker", "team_run_event_tail", "team_run_index"} {
				values := ListDocs[int](db, kind)
				if want == 0 && len(values) != 0 || want > 0 && (len(values) != 1 || values[0] != want) {
					t.Fatal(kind, values)
				}
			}
		}
	}
	if write(true) == nil {
		t.Fatal("expected abort")
	}
	check(0)
	if err := write(false); err != nil {
		t.Fatal(err)
	}
	check(1)
	original := syncFile
	t.Cleanup(func() { syncFile = original })
	syncFile = func(f *os.File) error {
		if f.Name() == path+".tmp" {
			return errors.New("sync failure")
		}
		return original(f)
	}
	if write(false) == nil {
		t.Fatal("expected fsync failure")
	}
	check(1)
	syncFile = func(f *os.File) error {
		if f.Name() == filepath.Dir(path) {
			return errors.New("directory sync failure")
		}
		return original(f)
	}
	if err := write(false); !errors.Is(err, ErrCommitUncertain) {
		t.Fatal("expected uncertain commit", err)
	}
	check(2)
}

func TestTeamTransactionRejectsInvalidOrderAndCancellation(t *testing.T) {
	for _, mode := range []string{"cancel", "run", "worker", "bucket", "order", "tail"} {
		t.Run(mode, func(t *testing.T) {
			s := New()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := s.WithTeamRun(ctx, "r", "team_run.started", "actor", func(tx DocumentUpdater) error {
				put := func(kind, id string) {
					_, _ = UpdateDoc(tx, kind, id, func(string, bool) (string, error) { return "value", nil }, "", "")
				}
				put("team_run", "r")
				switch mode {
				case "cancel":
					cancel()
				case "run":
					put("team_run", "other")
				case "worker":
					put("team_worker", "z")
					put("team_worker", "a")
				case "bucket":
					put("unknown", "r")
				case "order":
					put("team_run_index", "active")
					put("team_worker", "w")
				case "tail":
					put("team_run_event_tail", "other")
				}
				return nil
			})
			if err == nil || len(s.Audit()) != 0 || len(s.ListDocuments("team_run")) != 0 {
				t.Fatal("partial commit")
			}
		})
	}
}

func TestTeamCommitAcknowledgement(t *testing.T) {
	if classifyTeamCommit(nil) != nil || classifyTeamCommit(pgx.ErrTxCommitRollback) != pgx.ErrTxCommitRollback {
		t.Fatal("definite outcome classified as uncertain")
	}
	if err := classifyTeamCommit(context.DeadlineExceeded); !errors.Is(err, ErrCommitUncertain) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestTeamStopCapacity(t *testing.T) {
	if teamOutboxLimit("team_run.turn") >= teamOutboxLimit("team_run.failed") || teamOutboxLimit("team_run.stopped_usage") != maxTeamOutbox {
		t.Fatal("no shutdown reserve")
	}
	s := New()
	if s.data.Documents == nil {
		s.data.Documents = map[string]map[string]storedDocument{}
	}
	bucket := map[string]storedDocument{}
	s.data.Documents[teamAuditOutbox] = bucket
	for i := range maxTeamOutbox - teamStopReserve {
		bucket[strconv.Itoa(i)] = storedDocument{}
	}
	if !errors.Is(s.TeamWriteCapacity(), ErrTeamOutboxFull) {
		t.Fatal("normal capacity should be exhausted")
	}
	change := func(tx DocumentUpdater) error {
		_, err := UpdateDoc(tx, "team_run", "r", func(string, bool) (string, error) { return "failed", nil }, "", "")
		return err
	}
	if !errors.Is(s.WithTeamRun(context.Background(), "r", "team_run.turn", "test", change), ErrTeamOutboxFull) {
		t.Fatal("turn used reserve")
	}
	if err := s.WithTeamRun(context.Background(), "r", "team_run.failed", "test", change); err != nil {
		t.Fatal(err)
	}
	if len(s.Audit()) != 1 || len(s.data.Documents[teamAuditOutbox]) != len(bucket)+1 {
		t.Fatal("missing outbox")
	}
}

func TestTeamResourceOutbox(t *testing.T) {
	for _, kind := range []string{"agent_team", "agent_definition"} {
		path := filepath.Join(t.TempDir(), "state")
		s := New(path)
		put := func(v string) error {
			_, err := UpdateDoc(s, kind, "one", func(string, bool) (string, error) { return v, nil }, kind+".saved", "owner")
			return err
		}
		if put("created") != nil || put("updated") != nil {
			t.Fatal(kind)
		}
		if err := os.Mkdir(path+".tmp", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".tmp/block", []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
		if put("bad") == nil || s.DeleteDocument(kind, "one", kind+".deleted", "owner") == nil {
			t.Fatal("expected rollback")
		}
		for _, db := range []*Store{s, New(path)} {
			got, err := GetDoc[string](db, kind, "one")
			if err != nil || got != "updated" || len(db.data.Documents[teamAuditOutbox]) != 2 {
				t.Fatal(kind, err)
			}
			for _, event := range db.data.Audit[:2] {
				if db.data.Documents[teamAuditOutbox][event.ID].Payload == nil {
					t.Fatal("unpaired audit")
				}
			}
		}
		mem := New("")
		s = mem
		if put("created") != nil || mem.DeleteDocument(kind, "one", kind+".deleted", "owner") != nil || len(mem.data.Documents[teamAuditOutbox]) != 2 {
			t.Fatal("delete")
		}
	}
}

func TestTeamDocumentCommitClassification(t *testing.T) {
	for _, kind := range []string{"agent_team", "agent_definition"} {
		err := classifyDocumentCommit(kind, context.DeadlineExceeded)
		if !errors.Is(err, ErrCommitUncertain) || !errors.Is(err, context.DeadlineExceeded) || classifyDocumentCommit(kind, nil) != nil || classifyDocumentCommit(kind, pgx.ErrTxCommitRollback) != pgx.ErrTxCommitRollback {
			t.Fatal(kind, err)
		}
	}
	if classifyDocumentCommit("other", context.DeadlineExceeded) != context.DeadlineExceeded {
		t.Fatal("unrelated document")
	}
}

func TestVerificationReadConfirmsRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	db := New(path)
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	initial := read(path)
	original := syncFile
	t.Cleanup(func() { syncFile = original })
	syncFile = func(f *os.File) error {
		if f.Name() == filepath.Dir(path) {
			return errors.New("directory unavailable")
		}
		return original(f)
	}
	transition := func(write bool) error {
		return db.WithTeamRun(context.Background(), "r", "team_run.verification_receipt", "owner", func(tx DocumentUpdater) error {
			_, err := UpdateDoc(tx, "team_run", "r", func(old string, exists bool) (string, error) {
				if write {
					return "confirmed", nil
				}
				if !exists || old != "confirmed" {
					t.Fatal("missing visible receipt")
				}
				return old, ErrSkipWrite
			}, "", "")
			return err
		})
	}
	for _, write := range []bool{true, false} {
		if err := transition(write); !errors.Is(err, ErrCommitUncertain) {
			t.Fatal("premature confirmation", err)
		}
	}
	rewrites := 0
	syncFile = func(f *os.File) error {
		if f.Name() == path+".tmp" {
			rewrites++
			if rewrites == 1 {
				return errors.New("file unavailable")
			}
		}
		return original(f)
	}
	if err := transition(false); !errors.Is(err, ErrCommitUncertain) {
		t.Fatal("file failure ignored", err)
	}
	if err := transition(false); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := transition(false); err != nil || rewrites != 2 {
		t.Fatal("unnecessary rewrite", err, rewrites)
	}
	db = reopened
	if err := transition(false); err != nil || rewrites != 3 {
		t.Fatal("reopen failed to confirm", err, rewrites)
	}
	if len(reopened.Audit()) != 1 || len(reopened.ListDocuments(teamAuditOutbox)) != 1 {
		t.Fatal("receipt duplicated")
	}
	if read(path+".bak") != initial {
		t.Fatal("confirmation replaced previous backup")
	}
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := read(path) + "\n"
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if err := transition(false); !errors.Is(err, ErrCommitUncertain) || read(path) != changed || read(path+".bak") != initial {
		t.Fatal("confirmed or replaced changed state", err)
	}
	for _, action := range []string{"team_run.verification_worker_receipt", "team_run.verification_judge_receipt"} {
		if teamOutboxLimit(action) != maxTeamOutbox {
			t.Fatalf("%s cannot settle during shutdown", action)
		}
	}
	if teamOutboxLimit("team_run.verification_worker_intent") >= maxTeamOutbox || teamOutboxLimit("team_run.verification_finish_report") >= maxTeamOutbox {
		t.Fatal("report dispatch used stop reserve")
	}
	if teamOutboxLimit("team_run.verification_receipt") != maxTeamOutbox || teamOutboxLimit("team_run.verification_intent") >= maxTeamOutbox {
		t.Fatal("wrong reserve")
	}
}

func TestVerificationProfile(t *testing.T) {
	db := New()
	ctx := context.Background()
	if _, err := db.UpsertUserAccess("starter", api.UpsertUserAccessRequest{Role: "engineer", Services: []string{"agents"}}, "admin"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"team_run", "team_worker"} {
		if _, err := UpdateDoc(db, k, "id", func(string, bool) (string, error) { return "record", nil }, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := UpdateDoc(db, "agent_approval", "apr-later", func(string, bool) (string, error) { return "record", nil }, "", ""); err != nil {
		t.Fatal(err)
	}
	var held *teamUpdate
	check := func(tx DocumentUpdater) error {
		held = tx.(*teamUpdate)
		for _, kind := range []string{"team_run", "team_worker"} {
			if _, err := UpdateDoc(tx, kind, "id", func(s string, ok bool) (string, error) { return s, ErrSkipWrite }, "", ""); err != nil {
				return err
			}
		}
		p, err := held.VerificationProfile()
		if err == nil {
			if p.Subject != "starter" || len(p.Services) == 0 {
				t.Fatal("wrong actor")
			}
			p.Services[0] = "changed"
		}
		return nil // errors still poison the transaction
	}
	const action = "team_run.verification_receipt"
	if err := db.WithTeamRun(ctx, "id", action, "starter", check); err != nil {
		t.Fatal(err)
	}
	if _, err := held.VerificationProfile(); !errors.Is(err, errTeamTransaction) {
		t.Fatal("escaped reader", err)
	}
	if p, err := db.AccessFor("starter"); err != nil || p.Services[0] != "agents" {
		t.Fatal("aliased access")
	}
	if err := db.WithTeamRun(ctx, "id", action, "missing", check); !errors.Is(err, ErrNotFound) {
		t.Fatal("unknown profile", err)
	}
	if err := db.WithTeamRun(ctx, "id", "team_run.started", "starter", check); !errors.Is(err, errTeamTransaction) {
		t.Fatal("unrelated action", err)
	}
	for _, mode := range []string{"early", "missing worker", "after write", "after approval"} {
		err := db.WithTeamRun(ctx, "id", action, "starter", func(tx DocumentUpdater) error {
			if mode != "early" {
				for _, kind := range []string{"team_run", "team_worker"} {
					id := "id"
					if kind == "team_worker" && mode == "missing worker" {
						id = "absent"
					}
					_, err := UpdateDoc(tx, kind, id, func(s string, exists bool) (string, error) {
						if kind == "team_worker" && mode == "after write" {
							return "changed", nil
						}
						return s, ErrSkipWrite
					}, "", "")
					if err != nil && !errors.Is(err, ErrNotFound) {
						return err
					}
				}
			}
			if mode == "after approval" {
				_, err := UpdateDoc(tx, "agent_approval", "apr-later", func(s string, ok bool) (string, error) { return s, ErrSkipWrite }, "", "")
				if err != nil {
					return err
				}
			}
			_, _ = tx.(*teamUpdate).VerificationProfile()
			return nil
		})
		if !errors.Is(err, errTeamTransaction) {
			t.Fatal(mode, err)
		}
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	timeout, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if err := db.WithTeamRun(timeout, "id", action, "starter", check); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("ignored cancellation", err)
	}
}

func TestVerificationProfilePostgres(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tenant := id("verify")
	db, err := OpenPostgres(ctx, url, tenant)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other, err := OpenPostgres(ctx, url, tenant+"-other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, k := range []string{"team_run", "team_worker"} {
		if _, err := UpdateDoc(db, k, "id", func(string, bool) (string, error) { return "record", nil }, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := other.UpsertUserAccess("starter", api.UpsertUserAccessRequest{Role: "admin"}, "admin"); err != nil {
		t.Fatal(err)
	}
	// Probe the row locks needed for suspension and removal without modifying
	// either tenant. A different connection must fail immediately.
	lock := func(tenant string, exclusive bool) error {
		query := "SELECT id FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id='starter' FOR NO KEY UPDATE NOWAIT"
		if exclusive {
			query = "SELECT id FROM platform_resources WHERE tenant_id=$1 AND kind='user_access' AND id='starter' FOR UPDATE NOWAIT"
		}
		var got string
		return other.pool.QueryRow(ctx, query, tenant).Scan(&got)
	}
	read := func(tx DocumentUpdater) error {
		for _, kind := range []string{"team_run", "team_worker"} {
			if _, err := UpdateDoc(tx, kind, "id", func(s string, ok bool) (string, error) { return s, ErrSkipWrite }, "", ""); err != nil {
				return err
			}
		}
		p, err := tx.(*teamUpdate).VerificationProfile()
		if err != nil {
			return err
		}
		if !p.Disabled || p.Subject != "starter" {
			return errors.New("wrong tenant or suspension lost")
		}
		if err := lock(other.tenant, true); err != nil {
			return err
		}
		for _, exclusive := range []bool{false, true} {
			var pg *pgconn.PgError
			if err := lock(tenant, exclusive); !errors.As(err, &pg) || pg.Code != "55P03" {
				return errors.New("profile lock missing")
			}
		}
		return nil
	}
	const action = "team_run.verification_receipt"
	if err := db.WithTeamRun(ctx, "id", action, "starter", read); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-tenant lookup", err)
	}
	if _, err := db.UpsertUserAccess("starter", api.UpsertUserAccessRequest{Role: "engineer", Disabled: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.WithTeamRun(ctx, "id", action, "starter", read); err != nil {
		t.Fatal(err)
	}
	if err := lock(tenant, true); err != nil {
		t.Fatal("profile lock leaked", err)
	}
}
