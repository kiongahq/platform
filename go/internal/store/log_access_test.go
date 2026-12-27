package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/kiongahq/platform/internal/policy"
)

var errCut = errors.New("connection reset")

// cutRows returns one row and then loses the connection. pgx reports that only
// through Err, after Next said that there are no more rows.
type cutRows struct {
	pgx.Rows
	read bool
	scan error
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

func (r *cutRows) Err() error                    { return errCut }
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
		"the list ends early": {rows: &cutRows{}},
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
