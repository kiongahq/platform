package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/pkg/api"
)

var errCut = errors.New("connection reset")

// cutRows returns one row, which may be damaged. Losing the connection after it
// shows only in Err, once Next said that there are no more rows.
type cutRows struct {
	pgx.Rows
	read bool
	scan error
	end  error
}

func (r *cutRows) Next() bool {
	first := !r.read
	r.read = true
	return first
}

func (r *cutRows) Scan(dest ...any) error {
	*(dest[0].(*[]byte)) = []byte(`{}`)
	return r.scan
}

func (r *cutRows) Err() error                    { return r.end }
func (r *cutRows) Close()                        {}
func (r *cutRows) CommandTag() pgconn.CommandTag { return pgconn.CommandTag{} }

type cutQuery struct {
	rows *cutRows
	err  error
}

func (q cutQuery) Query(context.Context, string, ...any) (pgx.Rows, error) { return q.rows, q.err }

// A list that ends early is not a shorter list: what is missing may be a denial.
func TestPostgresPartOfAListIsAnError(t *testing.T) {
	p := &Postgres{tenant: "acme"}
	for name, db := range map[string]cutQuery{
		"the query fails":     {err: errCut},
		"a row is damaged":    {rows: &cutRows{scan: errCut}},
		"the list ends early": {rows: &cutRows{end: errCut}},
	} {
		got, err := p.readDocuments(t.Context(), db, PolicyAttachmentKind)
		if len(got) != 0 || !errors.Is(err, ErrUnavailable) || !errors.Is(err, errCut) {
			t.Errorf("%s: %d documents, %v; want ErrUnavailable", name, len(got), err)
		}
	}
}

// Each of the three reads behind a caller's policies can fail on its own.
func TestPostgresPoliciesThatCannotBeRead(t *testing.T) {
	document := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, principal := range []string{PrincipalUser, PrincipalGroup} {
		id := map[string]string{PrincipalUser: "eve", PrincipalGroup: "team"}[principal]
		failing := ""
		db, _ := newScriptedPostgres(t, func(sql string) ([]string, string) {
			if failing != "" && strings.Contains(sql, failing) {
				return nil, "the database system is shutting down"
			}
			switch {
			case strings.Contains(sql, "'group'"):
				return []string{document(Group{ID: "team", Members: []string{"eve"}})}, ""
			case strings.Contains(sql, "'policy_attachment'"):
				return []string{document(PolicyAttachment{ID: "a", PolicyID: "hide", PrincipalType: principal, PrincipalID: id})}, ""
			case strings.Contains(sql, "'policy'"):
				return []string{document(policy.Policy{ID: "hide"})}, ""
			}
			return nil, ""
		})
		if _, bindings, err := AttachedBindings(db, "eve"); err != nil || len(bindings) != 1 || bindings[0].Source != principal+":"+id {
			t.Fatalf("%s: %+v %v", principal, bindings, err)
		}
		for _, failing = range []string{"'group'", "'policy_attachment'", "'policy'"} {
			if _, bindings, err := AttachedBindings(db, "eve"); err == nil || errors.Is(err, ErrNotFound) || len(bindings) != 0 {
				t.Errorf("%s policy, %s unreadable: %+v, %v; want an error", principal, failing, bindings, err)
			}
		}
	}
}

func TestPostgresRunsThatCannotBeRead(t *testing.T) {
	for name, answer := range map[string]func(string) ([]string, string){
		"a failed query": func(string) ([]string, string) { return nil, "the database system is shutting down" },
		"a damaged run":  func(string) ([]string, string) { return []string{`{"id":"run-1"}`, `{"id":2}`}, "" },
	} {
		db, _ := newScriptedPostgres(t, answer)
		if runs, err := db.RunsByID(t.Context(), []string{"run-1", "run-2"}); len(runs) != 0 || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %+v, %v; want ErrUnavailable", name, runs, err)
		}
	}
}

// Whatever a search looks for is tried only on entries the caller may read.
// PostgreSQL may reorder conditions joined by AND, but not the parts of a CASE,
// so every such condition must stand behind THEN and none outside.
func TestPostgresSearchesOnlyAllowedLogEntries(t *testing.T) {
	db, server := newScriptedPostgres(t, nil)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	filter := api.LogFilter{ProjectIDs: []string{"prj"}, After: 1, Before: 9, Node: "n", Sources: []string{"runner"}, Severities: []string{"info"}, Since: &at, Until: &at, Query: "needle",
		Allowed: &api.LogAllowance{Owners: map[api.LogOwner]struct{}{{ProjectID: "prj", PipelineID: "open"}: {}}}}
	searches := []string{"node =", "source =", "severity =", "ts >=", "ts <=", "message ILIKE"}
	where := func() string {
		t.Helper()
		server.taken()
		if _, err := db.QueryLogsContext(t.Context(), filter); err != nil {
			t.Fatal(err)
		}
		for _, statement := range server.taken() {
			if _, rest, ok := strings.Cut(statement, " WHERE "); ok {
				return rest
			}
		}
		t.Fatal("no query")
		return ""
	}
	guarded := where()
	window, rest, _ := strings.Cut(guarded, "CASE WHEN (project_id, pipeline_id, "+logOwnerRun+") IN (SELECT * FROM unnest(")
	owners, rest, _ := strings.Cut(rest, ")) THEN ")
	then, after, found := strings.Cut(rest, " ELSE false END ORDER BY sequence ASC")
	if !found {
		t.Fatalf("no owner check around the search: %s", guarded)
	}
	for _, search := range searches {
		if !strings.Contains(then, search) || strings.Contains(window+owners+after, search) {
			t.Errorf("%q is not only behind the owner check: %s", search, guarded)
		}
	}
	for _, bound := range []string{"tenant_id =", "sequence >", "sequence <", "project_id = ANY"} {
		if !strings.Contains(window, bound) {
			t.Errorf("%q cannot use an index: %s", bound, guarded)
		}
	}
	// Without a search the owners still count, and without owners to check a
	// search stays open to every index.
	filter = api.LogFilter{Allowed: filter.Allowed}
	if plain := where(); !strings.Contains(plain, ")) THEN true ELSE false END") {
		t.Errorf("owners without a search: %s", plain)
	}
	filter = api.LogFilter{Query: "needle"}
	if plain := where(); strings.Contains(plain, "CASE") || !strings.Contains(plain, "message ILIKE") {
		t.Errorf("a search without owners: %s", plain)
	}
}
