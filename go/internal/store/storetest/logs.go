package storetest

import (
	"context"
	"errors"
	"fmt"
	"math"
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
			Allowed: &api.LogAllowance{Last: math.MaxInt64, Owners: map[api.LogOwner]struct{}{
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

// logOwners checks what a reader's access is decided on: the owners in a window
// and the bound of the query that follows.
func logOwners(t *testing.T, logs store.LogStore, runID string) {
	t.Helper()
	ctx := t.Context()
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
	pipeOne, pipeTwo := api.LogOwner{ProjectID: one, PipelineID: "y"}, api.LogOwner{ProjectID: two, PipelineID: "x/y"}
	run, none := api.LogOwner{ProjectID: two, RunID: "r3"}, api.LogOwner{ProjectID: two}
	later := time.Now().Add(time.Hour)
	for name, test := range map[string]struct {
		filter api.LogFilter
		owners []api.LogOwner
		last   int64
	}{
		"all":      {api.LogFilter{}, []api.LogOwner{pipeOne, pipeTwo, run, none}, all[4].Sequence},
		"after":    {api.LogFilter{After: all[1].Sequence}, []api.LogOwner{pipeTwo, run, none}, all[4].Sequence},
		"before":   {api.LogFilter{Before: all[3].Sequence}, []api.LogOwner{pipeOne, pipeTwo, run}, all[2].Sequence},
		"project":  {api.LogFilter{ProjectIDs: []string{one}}, []api.LogOwner{pipeOne}, all[0].Sequence},
		"pipeline": {api.LogFilter{PipelineID: "x/y"}, []api.LogOwner{pipeTwo}, all[3].Sequence},
		"run":      {api.LogFilter{RunID: "r3"}, []api.LogOwner{run}, all[2].Sequence},
		"nothing":  {api.LogFilter{RunID: "absent"}, nil, 0},
		"a search": {api.LogFilter{Query: "absent", Node: "absent", Sources: []string{"k8s"}, Severities: []string{"error"}, Since: &later, Until: &later, Limit: 1, Descending: true},
			[]api.LogOwner{pipeOne, pipeTwo, run, none}, all[4].Sequence},
	} {
		if test.filter.ProjectIDs == nil {
			test.filter.ProjectIDs = projects
		}
		owners, last, err := logs.LogOwners(ctx, test.filter)
		byName := func(a, b api.LogOwner) int { return strings.Compare(fmt.Sprintf("%q", a), fmt.Sprintf("%q", b)) }
		slices.SortFunc(owners, byName)
		slices.SortFunc(test.owners, byName)
		if err != nil || last != test.last || !slices.Equal(owners, test.owners) {
			t.Errorf("%s: owners %+v up to %d (%v), want %+v up to %d", name, owners, last, err, test.owners, test.last)
		}
	}
	for name, test := range map[string]struct {
		allowed *api.LogAllowance
		want    string
	}{
		"no restriction":     {nil, "abcde"},
		"nothing allowed":    {&api.LogAllowance{Last: all[4].Sequence}, ""},
		"one pipeline":       {&api.LogAllowance{Last: all[4].Sequence, Owners: map[api.LogOwner]struct{}{pipeOne: {}}}, "a"},
		"the other pipeline": {&api.LogAllowance{Last: all[4].Sequence, Owners: map[api.LogOwner]struct{}{pipeTwo: {}}}, "bd"},
		"a run":              {&api.LogAllowance{Last: all[4].Sequence, Owners: map[api.LogOwner]struct{}{run: {}}}, "c"},
		"no run":             {&api.LogAllowance{Last: all[4].Sequence, Owners: map[api.LogOwner]struct{}{none: {}}}, "e"},
		"up to the bound":    {&api.LogAllowance{Last: all[2].Sequence, Owners: map[api.LogOwner]struct{}{pipeTwo: {}, run: {}, none: {}}}, "bc"},
		"no bound":           {&api.LogAllowance{Owners: map[api.LogOwner]struct{}{pipeTwo: {}}}, ""},
	} {
		entries, err := logs.QueryLogsContext(ctx, api.LogFilter{ProjectIDs: projects, Allowed: test.allowed})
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
	if _, _, err := logs.LogOwners(ended, api.LogFilter{}); !errors.Is(err, context.Canceled) {
		t.Errorf("owners for a caller that left: %v", err)
	}
}
