package httpapi

import (
	"errors"
	"net/http"
	"slices"

	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// requireResource supplements the handler's existing scope checks. Policies
// cannot grant a service, project, bucket or ownership right on these routes.
func (s *Server) requireResource(w http.ResponseWriter, r *http.Request, action, resource string) bool {
	if decision := s.authorize(r, action, resource); !decision.Allowed {
		writeDenied(w, decision)
		return false
	}
	return true
}

// Resolve the project from the persisted resource. Keep the same 404 for
// missing and out-of-scope objects before disclosing any policy decision.
func (s *Server) requireModel(w http.ResponseWriter, r *http.Request, action string) bool {
	m, ok := findModel(s.store.Models(), r.PathValue("id"))
	if !ok || !projectAllowed(s.store, principal(r), m.ProjectID) {
		writeError(w, http.StatusNotFound, "not_found", "model not found")
		return false
	}
	return s.requireResource(w, r, action, policy.ModelResource(m.ProjectID, m.ID))
}

func (s *Server) requireAgent(w http.ResponseWriter, r *http.Request, action string) bool {
	for _, item := range s.store.Agents() {
		if item.ID == r.PathValue("id") && projectAllowed(s.store, principal(r), item.ProjectID) {
			return s.requireResource(w, r, action, policy.AgentResource(item.ProjectID, item.ID))
		}
	}
	writeError(w, http.StatusNotFound, "not_found", "agent not found")
	return false
}

func (s *Server) requireFunction(w http.ResponseWriter, r *http.Request, action string) (string, bool) {
	name := r.PathValue("name")
	item, err := s.store.Function(name)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "could not check function access")
		return "", false
	}
	if err == nil {
		if !projectAllowed(s.store, principal(r), item.ProjectID) {
			writeError(w, http.StatusNotFound, "not_found", "function not found")
			return "", false
		}
		return item.ProjectID, s.requireResource(w, r, action, policy.FunctionResource(item.ProjectID, name))
	}
	// Only privileged operators may target unmanaged OpenFaaS functions.
	if kubernetesMode() || !privileged(principal(r)) {
		writeError(w, http.StatusNotFound, "not_found", "function not found")
		return "", false
	}
	return "unmanaged", s.requireResource(w, r, action, policy.FunctionResource("unmanaged", name))
}

// Only for paths with an independent grant, such as catalog summaries
// or a signed-in function host. An explicit denial still applies there.
// Direct API routes must always use requireResource or allowed.
func (a *authorizer) permitsDelegatedUse(action, resource string) bool {
	d := a.check(action, resource)
	return d.Allowed || d.DecidedBy == policy.DefaultDeny
}

func (a *authorizer) visibleModels(items []api.Model) []api.Model {
	return slices.DeleteFunc(items, func(item api.Model) bool {
		return !a.permitsDelegatedUse(policy.ModelRead, policy.ModelResource(item.ProjectID, item.ID))
	})
}

func (a *authorizer) visibleAgents(items []api.Agent) []api.Agent {
	return slices.DeleteFunc(items, func(item api.Agent) bool {
		return !a.permitsDelegatedUse(policy.AgentRead, policy.AgentResource(item.ProjectID, item.ID))
	})
}

// Function pipelines already have a distinct pipeline:Run gate. Keep the
// existing pipeline grant, but never dispatch through an explicit deny on
// a named function. Apply this to the actual jobs, including pinned retries.
func (a *authorizer) deniedFunction(project string, jobs []api.PipelineJob) *policy.Decision {
	for _, job := range jobs {
		if job.Kind != "function" {
			continue
		}
		d := a.check(policy.FunctionInvoke, policy.FunctionResource(project, job.Function))
		if !d.Allowed && d.DecidedBy != policy.DefaultDeny {
			return &d
		}
	}
	return nil
}
