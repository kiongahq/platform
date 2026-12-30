package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// Logs checks append, filtering, cursors and retention for a LogStore.
func Logs(t *testing.T, logs store.LogStore, runID string) {
	t.Helper()
	base := time.Now().UTC().Add(-time.Hour)
	var entries []api.LogEntry
	for i := 0; i < 25; i++ {
		severity := "info"
		if i%5 == 0 {
			severity = "error"
		}
		entries = append(entries, api.LogEntry{Timestamp: base.Add(time.Duration(i) * time.Second), ProjectID: "prj-a", RunID: runID, Node: fmt.Sprintf("n%d", i%3), Source: "runner", Severity: severity, Message: fmt.Sprintf("line %02d epoch", i)})
	}
	entries = append(entries, api.LogEntry{Timestamp: base, ProjectID: "prj-b", RunID: runID + "-other", Source: "runner", Severity: "info", Message: "other project"})
	if err := logs.AppendLogs(entries); err != nil {
		t.Fatal(err)
	}
	page, err := logs.QueryLogs(api.LogFilter{RunID: runID, Limit: 10})
	if err != nil || len(page) != 10 {
		t.Fatalf("first page: %d %v", len(page), err)
	}
	next, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Limit: 10, After: page[len(page)-1].Sequence})
	if len(next) != 10 || next[0].Sequence <= page[9].Sequence || next[0].Message != "line 10 epoch" {
		t.Fatalf("cursor page: %+v", next[:1])
	}
	errors, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Severities: []string{"error"}, Limit: 100})
	if len(errors) != 5 {
		t.Fatalf("severity filter: %d", len(errors))
	}
	node, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Node: "n1", Query: "EPOCH", Limit: 100})
	if len(node) != 8 {
		t.Fatalf("node+search filter: %d", len(node))
	}
	scoped, _ := logs.QueryLogs(api.LogFilter{ProjectIDs: []string{"prj-b"}, Limit: 100})
	for _, entry := range scoped {
		if entry.ProjectID != "prj-b" {
			t.Fatalf("project filter leaked %+v", entry)
		}
	}
	latest, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Limit: 1, Descending: true})
	if len(latest) != 1 || latest[0].Message != "line 24 epoch" {
		t.Fatalf("descending: %+v", latest)
	}
	since := base.Add(20 * time.Second)
	recent, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Since: &since, Limit: 100})
	if len(recent) != 5 {
		t.Fatalf("since filter: %d", len(recent))
	}
	logOwners(t, logs, runID)
	// What a reader may not see is left out before the page is cut.
	saved := []api.LogEntry{
		{Timestamp: base, ProjectID: "prj-a", PipelineID: "pipe-hidden", RunID: runID + "-saved", Source: "runner", Severity: "info", Message: "needle one"},
		{Timestamp: base, ProjectID: "prj-b", PipelineID: "pipe-hidden", RunID: runID + "-saved", Source: "runner", Severity: "info", Message: "needle two"},
		{Timestamp: base, ProjectID: "prj-a", RunID: runID + "-hidden", Source: "runner", Severity: "info", Message: "needle three"},
		{Timestamp: base, ProjectID: "prj-a", PipelineID: "pipe-open", RunID: runID + "-hidden", Source: "runner", Severity: "info", Message: "needle four"},
	}
	if err := logs.AppendLogs(saved); err != nil {
		t.Fatal(err)
	}
	for _, descending := range []bool{false, true} {
		hidden, err := logs.QueryLogs(api.LogFilter{Query: "needle", Limit: 2, Descending: descending,
			Allowed: &api.LogAllowance{Owners: map[api.LogOwner]struct{}{
				{ProjectID: "prj-b", PipelineID: "pipe-hidden"}: {}, {ProjectID: "prj-a", PipelineID: "pipe-open"}: {}}}})
		if err != nil || len(hidden) != 2 {
			t.Fatalf("a page must fill up with readable entries: %+v %v", hidden, err)
		}
		for _, entry := range hidden {
			if entry.Message != "needle two" && entry.Message != "needle four" {
				t.Fatalf("hidden entry returned: %+v", entry)
			}
		}
	}
	if _, err := logs.PurgeLogs(time.Now().UTC().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if rest, _ := logs.QueryLogs(api.LogFilter{RunID: runID, Limit: 100}); len(rest) != 0 {
		t.Fatalf("retention left %d entries", len(rest))
	}
}

// RunsByID checks that the runs with some ids are returned, and no others.
func RunsByID(t *testing.T, repo store.Repository, projectID string) {
	t.Helper()
	var ids []string
	for range 3 {
		run, err := repo.SubmitPipeline(api.SubmitPipelineRequest{ProjectID: projectID, Name: "by-id"}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, run.ID)
	}
	for _, test := range []struct{ ask, want []string }{
		{nil, nil},
		{[]string{"absent", ""}, nil},
		{[]string{ids[2], "absent", ids[0], ids[0]}, []string{ids[0], ids[2]}},
	} {
		runs, err := repo.RunsByID(t.Context(), test.ask)
		var got []string
		for _, run := range runs {
			got = append(got, run.ID)
			if run.Name != "by-id" || run.ProjectID != projectID {
				t.Errorf("run %+v", run)
			}
		}
		slices.Sort(got)
		slices.Sort(test.want)
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("runs %v: %v (%v), want %v", test.ask, got, err, test.want)
		}
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := repo.RunsByID(ended, ids); !errors.Is(err, store.ErrUnavailable) || !errors.Is(err, context.Canceled) {
		t.Errorf("runs for a caller that left: %v", err)
	}
}

// logOwners checks what a reader's access is decided on: the newest sequence, the
// owners in a window, and the query limited to some of them.
func logOwners(t *testing.T, logs store.LogStore, runID string) {
	t.Helper()
	ctx := t.Context()
	before, err := logs.LastLog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Joined with a slash, these two pipelines would read the same.
	one, two := runID+"/x", runID
	entry := func(project, pipeline, run, message string) api.LogEntry {
		return api.LogEntry{Timestamp: time.Now().UTC(), ProjectID: project, PipelineID: pipeline, RunID: run, Node: "n", Source: "runner", Severity: "info", Message: message}
	}
	if err := logs.AppendLogs([]api.LogEntry{
		entry(one, "y", "r1", "a"), entry(two, "x/y", "r2", "b"), entry(two, "", "r3", "c"), entry(two, "x/y", "r4", "d"), entry(two, "", "", "e"),
	}); err != nil {
		t.Fatal(err)
	}
	projects := []string{one, two}
	all, err := logs.QueryLogs(api.LogFilter{ProjectIDs: projects})
	if err != nil || len(all) != 5 {
		t.Fatalf("owned entries: %+v %v", all, err)
	}
	if last, err := logs.LastLog(ctx); err != nil || last != all[4].Sequence || before >= all[0].Sequence {
		t.Fatalf("newest sequence %d, then %d (%v) around %+v", before, last, err, all)
	}
	pipeOne, pipeTwo := api.LogOwner{ProjectID: one, PipelineID: "y"}, api.LogOwner{ProjectID: two, PipelineID: "x/y"}
	run, none := api.LogOwner{ProjectID: two, RunID: "r3"}, api.LogOwner{ProjectID: two}
	later := time.Now().Add(time.Hour)
	for name, test := range map[string]struct {
		filter api.LogFilter
		owners []api.LogOwner
	}{
		"all":      {api.LogFilter{}, []api.LogOwner{pipeOne, pipeTwo, run, none}},
		"after":    {api.LogFilter{After: all[1].Sequence}, []api.LogOwner{pipeTwo, run, none}},
		"before":   {api.LogFilter{Before: all[3].Sequence}, []api.LogOwner{pipeOne, pipeTwo, run}},
		"project":  {api.LogFilter{ProjectIDs: []string{one}}, []api.LogOwner{pipeOne}},
		"pipeline": {api.LogFilter{PipelineID: "x/y"}, []api.LogOwner{pipeTwo}},
		"run":      {api.LogFilter{RunID: "r3"}, []api.LogOwner{run}},
		"nothing":  {api.LogFilter{RunID: "absent"}, nil},
		"a search": {api.LogFilter{Query: "absent", Node: "absent", Sources: []string{"k8s"}, Severities: []string{"error"}, Since: &later, Until: &later, Limit: 1, Descending: true},
			[]api.LogOwner{pipeOne, pipeTwo, run, none}},
	} {
		if test.filter.ProjectIDs == nil {
			test.filter.ProjectIDs = projects
		}
		owners, err := logs.LogOwners(ctx, test.filter)
		byName := func(a, b api.LogOwner) int { return strings.Compare(fmt.Sprintf("%q", a), fmt.Sprintf("%q", b)) }
		slices.SortFunc(owners, byName)
		slices.SortFunc(test.owners, byName)
		if err != nil || !slices.Equal(owners, test.owners) {
			t.Errorf("%s: owners %+v (%v), want %+v", name, owners, err, test.owners)
		}
	}
	only := func(owners ...api.LogOwner) *api.LogAllowance {
		allowed := &api.LogAllowance{Owners: map[api.LogOwner]struct{}{}}
		for _, owner := range owners {
			allowed.Owners[owner] = struct{}{}
		}
		return allowed
	}
	soon := time.Now().Add(-time.Hour)
	for name, test := range map[string]struct {
		filter api.LogFilter
		want   string
	}{
		"no restriction":     {api.LogFilter{}, "abcde"},
		"nothing allowed":    {api.LogFilter{Allowed: only()}, ""},
		"no owners at all":   {api.LogFilter{Allowed: &api.LogAllowance{}}, ""},
		"one pipeline":       {api.LogFilter{Allowed: only(pipeOne)}, "a"},
		"the other pipeline": {api.LogFilter{Allowed: only(pipeTwo)}, "bd"},
		"a run":              {api.LogFilter{Allowed: only(run)}, "c"},
		"no run":             {api.LogFilter{Allowed: only(none)}, "e"},
		"up to a sequence":   {api.LogFilter{Allowed: only(pipeTwo, run, none), Before: all[2].Sequence + 1}, "bc"},
		// What a search looks for and who may read must both hold.
		"text":             {api.LogFilter{Allowed: only(pipeTwo), Query: "B"}, "b"},
		"hidden text":      {api.LogFilter{Allowed: only(pipeTwo), Query: "a"}, ""},
		"node":             {api.LogFilter{Allowed: only(run), Node: "n"}, "c"},
		"another node":     {api.LogFilter{Allowed: only(run), Node: "m"}, ""},
		"source":           {api.LogFilter{Allowed: only(run), Sources: []string{"runner"}}, "c"},
		"another source":   {api.LogFilter{Allowed: only(run), Sources: []string{"k8s"}}, ""},
		"severity":         {api.LogFilter{Allowed: only(run), Severities: []string{"info"}}, "c"},
		"another severity": {api.LogFilter{Allowed: only(run), Severities: []string{"error"}}, ""},
		"time":             {api.LogFilter{Allowed: only(run), Since: &soon, Until: &later}, "c"},
		"another time":     {api.LogFilter{Allowed: only(run), Since: &later}, ""},
	} {
		test.filter.ProjectIDs = projects
		entries, err := logs.QueryLogsContext(ctx, test.filter)
		got := ""
		for _, entry := range entries {
			got += entry.Message
		}
		if err != nil || got != test.want {
			t.Errorf("%s: %q (%v), want %q", name, got, err, test.want)
		}
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := logs.QueryLogsContext(ended, api.LogFilter{}); !errors.Is(err, context.Canceled) {
		t.Errorf("query for a caller that left: %v", err)
	}
	if _, err := logs.LogOwners(ended, api.LogFilter{}); !errors.Is(err, context.Canceled) {
		t.Errorf("owners for a caller that left: %v", err)
	}
	if _, err := logs.LastLog(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("newest sequence for a caller that left: %v", err)
	}
}
