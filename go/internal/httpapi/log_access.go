package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// logAccessFor is how long a stream keeps what it knows about hidden pipelines
// before it looks again. Every entry is still checked before it is sent.
const logAccessFor = time.Minute

// logReader reads pages of log entries the caller may read: pipeline:Read and
// logs:Read on the entry's pipeline, as on the run page. Hidden pipelines are
// excluded inside the store's query. Filtering a page afterwards would tell the
// caller, through its size and cursor, whether a search matched a hidden line.
type logReader struct {
	s    *Server
	r    *http.Request
	logs store.LogStore

	since     time.Time
	looked    bool              // every run was checked, not only those met in a page
	decided   map[string]bool   // by resource, for one page
	resources map[string]string // by run id, "" when there is no such run
	pipelines map[string]bool   // hidden, see api.LogFilter
	runs      map[string]bool
}

func (s *Server) logReaderFor(r *http.Request, logs store.LogStore) *logReader {
	return &logReader{s: s, r: r, logs: logs}
}

// page returns one page. The number of store queries depends on how many
// pipelines are hidden, never on how many hidden lines there are: each repeated
// query leaves out at least one more pipeline or run.
func (l *logReader) page(filter api.LogFilter) ([]api.LogEntry, error) {
	a := l.s.authorizerFor(l.r)
	l.decided = map[string]bool{}
	if time.Since(l.since) > logAccessFor {
		l.since, l.looked = time.Now(), false
		l.resources, l.pipelines, l.runs = map[string]string{}, map[string]bool{}, map[string]bool{}
		if filter.RunID == "" && hasAttachedPolicy(a) {
			// Look up front, whatever the search would match. A role alone
			// gives the same access to every pipeline of a project.
			l.look(a)
		}
	}
	if filter.RunID != "" && !l.readable(a, l.resource(filter.RunID)) {
		return []api.LogEntry{}, nil
	}
	limit := filter.Limit
	filter.HiddenPipelines, filter.HiddenRuns = l.pipelines, l.runs
	for {
		entries, err := l.logs.QueryLogs(filter)
		if err != nil {
			return nil, err
		}
		hidden := false
		for _, entry := range entries {
			hidden = l.hide(a, entry) || hidden
		}
		if !hidden {
			return entries[:min(len(entries), limit)], nil
		}
		// Usually a run or a policy that appeared since the look above.
		if !l.looked && filter.RunID == "" {
			l.look(a)
		}
		if err := l.r.Context().Err(); err != nil {
			return nil, err
		}
		filter.Limit = max(limit, store.DefaultLogQuery)
	}
}

// look excludes every pipeline and run the caller may not read.
func (l *logReader) look(a *authorizer) {
	l.looked = true
	for _, run := range l.s.store.Runs() {
		resource := runResource(run)
		l.resources[run.ID] = resource
		if l.readable(a, resource) {
			continue
		}
		l.runs[run.ID] = true
		if run.DefinitionID != "" {
			l.pipelines[run.ProjectID+"/"+run.DefinitionID] = true
		}
	}
}

// hide reports whether the caller may not read entry, and if so excludes its
// pipeline from the queries that follow.
func (l *logReader) hide(a *authorizer, entry api.LogEntry) bool {
	if entry.PipelineID != "" {
		if l.readable(a, policy.PipelineResource(entry.ProjectID, entry.PipelineID)) {
			return false
		}
		l.pipelines[entry.ProjectID+"/"+entry.PipelineID] = true
		return true
	}
	// A run without a definition is protected under its own name, which its
	// entries do not carry. Without a run the run page would show nothing.
	if l.readable(a, l.resource(entry.RunID)) {
		return false
	}
	l.runs[entry.RunID] = true
	return true
}

func (l *logReader) resource(runID string) string {
	resource, known := l.resources[runID]
	if !known {
		if run, err := l.s.store.Run(runID); err == nil {
			resource = runResource(run)
		}
		l.resources[runID] = resource
	}
	return resource
}

func (l *logReader) readable(a *authorizer, resource string) bool {
	readable, known := l.decided[resource]
	if !known {
		readable = resource != "" && a.allowed(policy.PipelineRead, resource) && a.allowed(policy.LogsRead, resource)
		l.decided[resource] = readable
	}
	return readable
}

func hasAttachedPolicy(a *authorizer) bool {
	for _, binding := range a.bindings {
		if !strings.HasPrefix(binding.Source, "role:") {
			return true
		}
	}
	return false
}
