package httpapi

import (
	"errors"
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
// Nothing is remembered between pages, so every page follows the policies of its
// moment. What the caller may not read is left out by the store before it cuts
// the page. The work is the same whatever a search matches, because neither the
// number of store calls nor the decisions depend on what is searched for.
//
// A caller with only a role has the same access to every pipeline of a project,
// so one query is enough. It also returns entries that name neither a pipeline nor
// a run that still exists: whichever pipeline of the project they came from, this
// caller may read it. With a policy attached that cannot be known, because the
// policy may deny just that pipeline, so those entries stay hidden. Neither case
// filters a page afterwards: a page shorter than its limit tells the client that
// no more follow.
func (s *Server) logPage(r *http.Request, logs store.LogStore, filter api.LogFilter) (entries []api.LogEntry, next int64, err error) {
	next = filter.After
	if a := s.authorizerFor(r); hasAttachedPolicy(a) {
		owners, last, err := logs.LogOwners(r.Context(), filter)
		if err != nil {
			return nil, next, err
		}
		// Load the policies again, after the owners. Otherwise a line written
		// just after a permission was restored could be judged by the older
		// policies, and the reader would move past it.
		readable, err := s.readableOwners(s.authorizerFor(r), owners)
		if err != nil {
			return nil, next, err
		}
		filter.Allowed = &api.LogAllowance{Owners: readable, Last: last}
	} else {
		var some bool
		if filter.ProjectIDs, some = a.projectsWithLogs(filter.ProjectIDs); !some {
			return []api.LogEntry{}, next, nil
		}
	}
	if entries, err = logs.QueryLogsContext(r.Context(), filter); err != nil {
		return nil, next, err
	}
	if len(entries) > 0 {
		next = entries[len(entries)-1].Sequence
	}
	if filter.Allowed != nil && len(entries) < filter.Limit {
		// Everything up to Last was decided and searched.
		next = max(next, filter.Allowed.Last)
	}
	return entries, next, nil
}

// listRunsAbove is the number of runs from which reading all runs at once is
// cheaper than reading them one by one.
const listRunsAbove = 50

// readableOwners returns the owners whose entries a may read. No lock and no
// database connection is held here: the store has already answered.
func (s *Server) readableOwners(a *authorizer, owners []api.LogOwner) (map[api.LogOwner]struct{}, error) {
	readable := map[api.LogOwner]struct{}{}
	resources := map[string]string{} // by run id
	unnamed := 0
	for _, owner := range owners {
		if owner.PipelineID == "" {
			unnamed++
		}
	}
	if unnamed > listRunsAbove {
		for _, run := range s.store.Runs() {
			resources[run.ID] = runResource(run)
		}
	}
	for _, owner := range owners {
		resource := policy.PipelineResource(owner.ProjectID, owner.PipelineID)
		if owner.PipelineID == "" {
			// A run without a saved pipeline is protected under its own name,
			// which its entries do not carry.
			var known bool
			if resource, known = resources[owner.RunID]; !known {
				run, err := s.store.Run(owner.RunID)
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					// Hiding the entries would let a stream move past them.
					return nil, err
				}
				resource = runResource(run)
			}
		}
		if a.readsLogsOf(resource) {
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
