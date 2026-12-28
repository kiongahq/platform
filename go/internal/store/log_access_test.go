package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	for name, db := range map[string]cutQuery{
		"the query fails":     {err: errCut},
		"a row is damaged":    {rows: &cutRows{scan: errCut}},
		"the list ends early": {rows: &cutRows{end: errCut}},
	} {
		got, err := readJSON(t.Context(), db, "SELECT payload")
		if len(got) != 0 || !errors.Is(err, ErrUnavailable) || !errors.Is(err, errCut) {
			t.Errorf("%s: %d documents, %v; want ErrUnavailable", name, len(got), err)
		}
	}
}

func storedJSON(t *testing.T, kind, id string, payload any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"kind": kind, "id": id, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// What decides a caller's access is read by one statement, so it is all from one
// moment. When it fails, or holds a record that might deny something but cannot
// be understood, the answer is an error that names the record.
func TestPostgresPoliciesThatCannotBeRead(t *testing.T) {
	type object = map[string]any
	statement := func(changes object) object {
		out := object{"sid": "Hide", "effect": "deny", "actions": []string{"logs:Read"}, "resources": []string{"*"}}
		maps.Copy(out, changes)
		return object{"id": "hide", "statements": []object{out}}
	}
	hide := statement(nil)
	team := object{"id": "team", "members": []string{"eve"}}
	toEve := object{"policy_id": "hide", "principal_type": "user", "principal_id": "eve"}
	toTeam := object{"policy_id": "hide", "principal_type": "group", "principal_id": "team"}
	for name, test := range map[string]struct {
		group, attachment, policy any
		found                     int
		damaged                   string
	}{
		"to the person":                    {team, toEve, hide, 1, ""},
		"to the group":                     {team, toTeam, hide, 1, ""},
		"to somebody else":                 {team, object{"policy_id": "hide", "principal_type": "user", "principal_id": "bob"}, hide, 0, ""},
		"to another group":                 {team, object{"policy_id": "hide", "principal_type": "group", "principal_id": "eve"}, hide, 0, ""},
		"of a deleted policy":              {team, object{"policy_id": "gone", "principal_type": "user", "principal_id": "eve"}, hide, 0, ""},
		"a group with a damaged date":      {object{"members": []string{"eve"}, "updated_at": "yesterday"}, toTeam, hide, 1, ""},
		"an attachment with such a date":   {team, object{"policy_id": "hide", "principal_type": "user", "principal_id": "eve", "created_at": 7}, hide, 1, ""},
		"a policy damaged in its id":       {team, toEve, object{"id": 7}, 0, `policy "hide"`},
		"a damaged policy of nobody":       {team, object{"policy_id": "gone", "principal_type": "user", "principal_id": "eve"}, object{"id": 7}, 0, ""},
		"a group with damaged members":     {object{"id": "team", "members": "eve"}, toTeam, hide, 0, `group "team"`},
		"a group that is an empty object":  {object{}, toTeam, hide, 0, `group "team"`},
		"a group that is null":             {nil, toTeam, hide, 0, `group "team"`},
		"a group whose members are null":   {object{"members": nil}, toTeam, hide, 0, `group "team"`},
		"a group with a member of null":    {object{"members": []any{nil}}, toTeam, hide, 0, `group "team"`},
		"a group without members":          {object{"members": []string{}}, toTeam, hide, 0, ""},
		"a policy that is null":            {team, toEve, nil, 0, `policy "hide"`},
		"a policy without statements":      {team, toEve, object{"id": "hide"}, 0, `policy "hide"`},
		"a policy whose list is null":      {team, toEve, object{"id": "hide", "statements": nil}, 0, `policy "hide"`},
		"a policy whose list is empty":     {team, toTeam, object{"id": "hide", "statements": []object{}}, 0, `policy "hide"`},
		"a statement of null":              {team, toEve, object{"id": "hide", "statements": []any{nil}}, 0, `policy "hide"`},
		"a statement without an effect":    {team, toEve, statement(object{"effect": ""}), 0, `policy "hide"`},
		"a statement without actions":      {team, toEve, statement(object{"actions": nil}), 0, `policy "hide"`},
		"a statement with a broken action": {team, toEve, statement(object{"actions": []string{"logs:Rea"}}), 0, `policy "hide"`},
		"a statement without resources":    {team, toEve, statement(object{"resources": []string{}}), 0, `policy "hide"`},
		"a statement with a broken range":  {team, toEve, statement(object{"conditions": object{"ip_cidr": []string{"10.0.0"}}}), 0, `policy "hide"`},
		"a statement about no profile":     {team, toEve, statement(object{"conditions": object{"resource_profile": []string{"starte"}}}), 0, `policy "hide"`},
		"a statement about a profile":      {team, toEve, statement(object{"conditions": object{"resource_profile": []string{"starter"}}}), 1, ""},
		"a statement about a blank one":    {team, toEve, statement(object{"conditions": object{"resource_profile": []string{" "}}}), 0, `policy "hide"`},
		"a statement about a blank range":  {team, toEve, statement(object{"conditions": object{"ip_cidr": []any{nil}}}), 0, `policy "hide"`},
		"a statement without a sid":        {team, toEve, statement(object{"sid": ""}), 1, ""},
		"a statement with a broken sid":    {team, toEve, statement(object{"sid": "a b"}), 1, ""},
		"an empty policy of somebody else": {team, object{"policy_id": "hide", "principal_type": "user", "principal_id": "bob"}, object{}, 0, ""},
		"an attachment without a person":   {team, object{"policy_id": "hide", "principal_type": "user"}, hide, 0, `policy_attachment "a"`},
		"an attachment without a policy":   {team, object{"principal_type": "user", "principal_id": "eve"}, hide, 0, `policy_attachment "a"`},
		"an attachment to a robot":         {team, object{"policy_id": "hide", "principal_type": "robot", "principal_id": "eve"}, hide, 0, `policy_attachment "a"`},
		"an attachment with a wrong type":  {team, object{"policy_id": 7, "principal_type": "user", "principal_id": "eve"}, hide, 0, `policy_attachment "a"`},
	} {
		t.Run(name, func(t *testing.T) {
			failing := false
			db, server := newScriptedPostgres(t, func(string) ([]string, string) {
				if failing {
					return nil, "the database system is shutting down"
				}
				return []string{storedJSON(t, GroupKind, "team", test.group), storedJSON(t, PolicyAttachmentKind, "a", test.attachment), storedJSON(t, PolicyKind, "hide", test.policy)}, ""
			})
			_, bindings, err := AttachedBindings(db, "eve")
			if statements := server.taken(); len(statements) != 1 {
				t.Errorf("read by %d statements: %v", len(statements), statements)
			}
			if test.damaged != "" {
				if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), test.damaged) || len(bindings) != 0 {
					t.Errorf("%+v, %v; want ErrUnavailable that names %s", bindings, err, test.damaged)
				}
			} else if err != nil || len(bindings) != test.found {
				t.Errorf("%+v, %v; want %d", bindings, err, test.found)
			}
			failing = true
			if _, bindings, err := AttachedBindings(db, "eve"); !errors.Is(err, ErrUnavailable) || len(bindings) != 0 {
				t.Errorf("unreadable: %+v, %v; want ErrUnavailable", bindings, err)
			}
		})
	}
}

func TestPostgresProjectOwnersAreAllOrAnError(t *testing.T) {
	failure := ""
	db, _ := newScriptedPostgres(t, func(string) ([]string, string) {
		return []string{`{"id":"prj-a","owner":"eve"}`, `{"id":"prj-b","owner":""}`}, failure
	})
	if owners, err := db.ProjectOwners(t.Context()); err != nil || len(owners) != 2 || owners["prj-a"] != "eve" {
		t.Errorf("%v %v", owners, err)
	}
	failure = "the database system is shutting down"
	if owners, err := db.ProjectOwners(t.Context()); !errors.Is(err, ErrUnavailable) || len(owners) != 0 {
		t.Errorf("%v %v; want ErrUnavailable", owners, err)
	}
	for name, read := range map[string]func() error{
		"the last line": func() error { _, err := db.LastLog(t.Context()); return err },
		"the runs":      func() error { _, err := db.RunsContext(t.Context()); return err },
		"the functions": func() error { _, err := db.FunctionsContext(t.Context()); return err },
		"the agents":    func() error { _, err := db.AgentsContext(t.Context()); return err },
		"the owners":    func() error { _, err := db.LogOwners(t.Context(), api.LogFilter{}); return err },
		"the lines":     func() error { _, err := db.QueryLogsContext(t.Context(), api.LogFilter{}); return err },
	} {
		if err := read(); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v; want ErrUnavailable", name, err)
		}
	}
}

// A count without a damaged record would let somebody go over a quota.
func TestPostgresCountsEveryRecordOrNone(t *testing.T) {
	for name, test := range map[string]struct {
		good, bad string
		read      func(*Postgres) (int, error)
	}{
		`pipeline_run "run-2"`: {`{"id":"run-1","status":"running"}`, `{"id":"run-2","status":7}`, func(db *Postgres) (int, error) {
			runs, err := db.RunsContext(t.Context())
			return len(runs), err
		}},
		`function "score"`: {`{"name":"rank","owner_subject":"eve"}`, `{"name":"score","owner_subject":"eve","replicas":"two"}`, func(db *Postgres) (int, error) {
			functions, err := db.FunctionsContext(t.Context())
			return len(functions), err
		}},
		`agent "agt-2"`: {`{"id":"agt-1","replicas":1}`, `{"id":"agt-2","replicas":"two"}`, func(db *Postgres) (int, error) {
			agents, err := db.AgentsContext(t.Context())
			return len(agents), err
		}},
	} {
		rows := []string{test.good}
		db, _ := newScriptedPostgres(t, func(string) ([]string, string) { return rows, "" })
		if found, err := test.read(db); found != 1 || err != nil {
			t.Errorf("%s: %d, %v; want the one record", name, found, err)
		}
		rows = append(rows, test.bad)
		if found, err := test.read(db); found != 0 || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %d, %v; want ErrUnavailable that names it", name, found, err)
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
