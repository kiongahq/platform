package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// logPage returns one page of the log entries that the caller of r may read:
// pipeline:Read and logs:Read on the entry's pipeline, as on the run page. next
// is where a reader in ascending order continues.
//
// The order is what keeps a denied line in: first the newest sequence there is,
// then the policies, then the entries up to that sequence. An entry on the page
// was therefore written before the policies were loaded. A denial that applied
// when a line was written applies to it here, whenever it was attached, and a
// reader never moves past a line that was judged by policies older than the line.
//
// Nothing is remembered between pages, so every page follows the policies of its
// moment. When they cannot be read, the page is an error and next stays where it
// was: a missing policy may be one that denies. What the caller may not read is
// left out by the store before it cuts the page. The work is the same whatever a
// search matches, because neither the number of store calls nor the decisions
// depend on what is searched for.
//
// A caller with only a role has the same access to every pipeline of a project,
// so the owners of the entries do not matter. The page also holds entries that
// name neither a pipeline nor a run that still exists: whichever pipeline of the
// project they came from, this caller may read it. With a policy attached that
// cannot be known, because the policy may deny just that pipeline, so those
// entries stay hidden. Neither case filters a page afterwards: a page shorter than
// its limit tells the client that no more follow.
func (s *Server) logPage(r *http.Request, logs store.LogStore, filter api.LogFilter) (entries []api.LogEntry, next int64, err error) {
	next = filter.After
	last, err := logs.LastLog(r.Context())
	if err != nil {
		return nil, next, err
	}
	if filter.Before <= 0 || filter.Before > last+1 {
		filter.Before = last + 1
	}
	a, some := s.authorizerFor(r), true
	if hasAttachedPolicy(a) {
		owners, err := logs.LogOwners(r.Context(), filter)
		if err != nil {
			return nil, next, err
		}
		readable, err := s.readableOwners(r.Context(), a, owners)
		if err != nil {
			return nil, next, err
		}
		filter.Allowed = &api.LogAllowance{Owners: readable}
	} else {
		filter.ProjectIDs, some = a.projectsWithLogs(filter.ProjectIDs)
	}
	// Ask after the decisions, because they read project tags.
	if a.unavailable {
		return nil, next, fmt.Errorf("%w: the caller's access", store.ErrUnavailable)
	}
	if !some {
		return []api.LogEntry{}, next, nil
	}
	if entries, err = logs.QueryLogsContext(r.Context(), filter); err != nil {
		return nil, next, err
	}
	if len(entries) > 0 {
		next = entries[len(entries)-1].Sequence
	}
	if len(entries) < filter.Limit {
		// Everything up to last was decided and searched.
		next = max(next, last)
	}
	return entries, next, nil
}

// readableOwners returns the owners whose entries a may read. No lock and no
// database connection is held here: the store has already answered.
func (s *Server) readableOwners(ctx context.Context, a *authorizer, owners []api.LogOwner) (map[api.LogOwner]struct{}, error) {
	var unnamed []string // runs whose entries name no pipeline
	for _, owner := range owners {
		if owner.PipelineID == "" {
			unnamed = append(unnamed, owner.RunID)
		}
	}
	resources := map[string]string{} // by run id
	if len(unnamed) > 0 {
		runs, err := s.store.RunsByID(ctx, unnamed)
		if err != nil {
			// Hiding the entries would let a stream move past them.
			return nil, err
		}
		for _, run := range runs {
			resources[run.ID] = runResource(run)
		}
	}
	readable := map[api.LogOwner]struct{}{}
	for _, owner := range owners {
		resource, known := policy.PipelineResource(owner.ProjectID, owner.PipelineID), true
		if owner.PipelineID == "" {
			// A run without a saved pipeline is protected under its own name,
			// which its entries do not carry.
			resource, known = resources[owner.RunID]
		}
		if known && a.readsLogsOf(resource) {
			readable[owner] = struct{}{}
		}
	}
	return readable, nil
}

func (a *authorizer) readsLogsOf(resource string) bool {
	return a.allowed(policy.PipelineRead, resource) && a.allowed(policy.LogsRead, resource)
}

// projectsWithLogs narrows ids to the projects whose logs a role opens. No ids
// means every project. ok is false when nothing is left. It is only for a caller
// without attached policies: any pipeline of a project then stands for all.
func (a *authorizer) projectsWithLogs(ids []string) (allowed []string, ok bool) {
	if len(ids) == 0 {
		return nil, a.readsLogsOf(policy.PipelineResource("any", "any"))
	}
	for _, id := range ids {
		if a.readsLogsOf(policy.PipelineResource(id, "any")) {
			allowed = append(allowed, id)
		}
	}
	return allowed, len(allowed) > 0
}

func hasAttachedPolicy(a *authorizer) bool {
	for _, binding := range a.bindings {
		if !strings.HasPrefix(binding.Source, "role:") {
			return true
		}
	}
	return false
}
