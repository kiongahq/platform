package httpapi

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/platform"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// A policy decision is not the whole answer to "may this person do that?".
// The routes also apply limits that no policy can lift: the role and the
// assigned services, assigned projects, granted buckets and quotas. The
// access simulator reports them next to the decision. Each limit below calls
// the function the route itself calls, so the two answers cannot drift apart.

// accessLimit is one rule outside the policies, for one person on one route.
type accessLimit struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason"`
}

// accessRoute is one place where an action is used. Allowed is the answer of
// the policies and all limits together.
type accessRoute struct {
	Name    string        `json:"name"`
	Route   string        `json:"route"`
	Allowed bool          `json:"allowed"`
	Limits  []accessLimit `json:"limits"`
	// Resource is what the route asks the policies about, when that is not
	// the resource of the question.
	Resource string `json:"resource,omitempty"`
	// OnRequest names what depends on the content of the request, which the
	// simulator does not have.
	OnRequest string `json:"on_request,omitempty"`
	// IgnoresPolicies marks a route that asks only for its limits.
	IgnoresPolicies bool `json:"ignores_policies,omitempty"`
}

// The outcomes of a simulation.
const (
	outcomeAllowed     = "allowed"      // on every route
	outcomeDenied      = "denied"       // by the policies
	outcomeLimited     = "limited"      // allowed by the policies, refused by a limit on every route
	outcomePartly      = "partly"       // allowed on some routes only
	outcomeNotEnforced = "not_enforced" // no route asks the policies about this action
)

type accessAnswer struct {
	Outcome string        `json:"outcome"`
	Summary string        `json:"summary"`
	Routes  []accessRoute `json:"routes"`
	Note    string        `json:"note,omitempty"`
}

// accessQuestion collects the routes for one person, action and resource.
type accessQuestion struct {
	s        *Server
	caller   *authorizer // who asks, with the address and time of their request
	a        *authorizer // the person asked about
	action   string
	resource string
	decision policy.Decision
	counted  func() countedFor // what the quotas count in an answer to caller, read when one is asked for
}

// countedFor is the store without what is in projects that caller cannot open.
// A quota that counted those would tell that the person owns such a project, or
// that something runs in it.
type countedFor struct {
	store.Repository
	opens  func(project string) bool
	partly bool // caller is not somebody who opens every project, whether or not one is left out now
}

func newCountedFor(repository store.Repository, caller *authorizer) countedFor {
	if caller.opensEveryProject() {
		// Asking for each project could fail for one, and leave it out unsaid.
		return countedFor{Repository: repository, opens: func(string) bool { return true }}
	}
	// With the tags that caller has read already, an answer about a hidden project
	// would take one read less than one about a project that does not exist.
	counting := *caller
	counting.tags = map[string]map[string]string{}
	known := map[string]bool{}
	return countedFor{Repository: repository, partly: true, opens: func(project string) bool {
		opens, ok := known[project]
		if !ok {
			opens = counting.opensProject(project)
			known[project] = opens
		}
		return opens
	}}
}

// opensEveryProject reports whether a is sure to open every project there will
// ever be. It never looks at the projects: that somebody opens all but one of
// them now would tell that this one exists.
func (a *authorizer) opensEveryProject() bool {
	attached := slices.ContainsFunc(a.bindings, func(b policy.Binding) bool { return !strings.HasPrefix(b.Source, "role:") })
	return privileged(a.principal) && a.principal.WorkspaceProjectID == "" && !attached &&
		!a.unavailable && auth.Allowed(a.principal, http.MethodGet, "/api/v1/projects/any")
}

func within[T any](items []T, opens func(string) bool, project func(T) string) []T {
	kept := make([]T, 0, len(items))
	for _, item := range items {
		if opens(project(item)) {
			kept = append(kept, item)
		}
	}
	return kept
}

// The reads that decide about a quota. Each leaves out the same projects as the
// list for display below it, and says when it could not read them all.

func (c countedFor) ProjectOwners(ctx context.Context) (map[string]string, error) {
	owners, err := c.Repository.ProjectOwners(ctx)
	kept := make(map[string]string, len(owners))
	for id, owner := range owners {
		if c.opens(id) {
			kept[id] = owner
		}
	}
	return kept, err
}

func (c countedFor) RunsContext(ctx context.Context) ([]api.PipelineRun, error) {
	runs, err := c.Repository.RunsContext(ctx)
	return within(runs, c.opens, func(item api.PipelineRun) string { return item.ProjectID }), err
}

func (c countedFor) FunctionsContext(ctx context.Context) ([]api.Function, error) {
	functions, err := c.Repository.FunctionsContext(ctx)
	return within(functions, c.opens, func(item api.Function) string { return item.ProjectID }), err
}

func (c countedFor) AgentsContext(ctx context.Context) ([]api.Agent, error) {
	agents, err := c.Repository.AgentsContext(ctx)
	return within(agents, c.opens, func(item api.Agent) string { return item.ProjectID }), err
}

func (c countedFor) Projects() []api.Project {
	return within(c.Repository.Projects(), c.opens, func(item api.Project) string { return item.ID })
}

func (c countedFor) Runs() []api.PipelineRun {
	return within(c.Repository.Runs(), c.opens, func(item api.PipelineRun) string { return item.ProjectID })
}

func (c countedFor) Functions() []api.Function {
	return within(c.Repository.Functions(), c.opens, func(item api.Function) string { return item.ProjectID })
}

func (c countedFor) Agents() []api.Agent {
	return within(c.Repository.Agents(), c.opens, func(item api.Agent) string { return item.ProjectID })
}

// answerAccess combines the policy decision with the limits of every route
// that uses the action. caller is who asks, as they really are now: the
// answer does not tell them that something exists which they cannot see
// themselves. a is the person asked about under the simulated conditions. It
// must not decide that, also when both are the same person.
func (s *Server) answerAccess(caller, a *authorizer, action, resource string, decision policy.Decision) accessAnswer {
	q := accessQuestion{s: s, caller: caller, a: a, action: action, resource: resource, decision: decision,
		counted: sync.OnceValue(func() countedFor { return newCountedFor(s.store, caller) })}
	// The routes look things up by the names in the resource. Those are names
	// of the right kind only when the resource has the shape of the action.
	if !policy.AsksAbout(action, resource) {
		return accessAnswer{Outcome: outcomeNotEnforced, Routes: []accessRoute{}, Summary: "No route asks the policies about " + action + " on a resource of this kind. Its resource is " + documentedResource(action) + "."}
	}
	answer := accessAnswer{Routes: q.routes()}
	switch action {
	case policy.BlogWrite, policy.BlogPublish:
		answer.Outcome, answer.Summary = outcomeNotEnforced, "Not decided by these policies. Membership of the editorial workspace decides who writes and publishes articles."
		return answer
	case policy.SecretRead:
		answer.Outcome, answer.Summary = outcomeNotEnforced, "No route uses this action. The gateway never returns connection secrets."
		return answer
	case policy.StorageList, policy.StorageRead:
		if !listsEveryStore(caller) {
			answer.Note = "Registered stores that you cannot open yourself are not listed here."
		}
	}
	var open, closed, reasons []string
	refused := "The policies allow it, but a limit outside them does not. "
	for _, route := range answer.Routes {
		if route.Resource != "" {
			answer.Note = route.Name + " is decided on " + route.Resource + ", whichever resource is asked about."
			refused = "The policies allow it on " + resource + ", but the route needs more. "
		}
		if route.Allowed {
			open = append(open, route.Name)
			continue
		}
		closed = append(closed, route.Name)
		for _, limit := range route.Limits {
			if !limit.Passed && !slices.Contains(reasons, limit.Reason) {
				reasons = append(reasons, limit.Reason)
			}
		}
	}
	switch {
	case len(open) > 0 && len(closed) > 0:
		answer.Outcome = outcomePartly
		answer.Summary = "It depends on where. Allowed: " + strings.Join(open, ", ") + ". Refused: " + strings.Join(closed, ", ") + ". " + strings.Join(reasons, " ")
	case len(open) > 0:
		answer.Outcome, answer.Summary = outcomeAllowed, "Allowed. No limit outside the policies refuses it."
	case decision.Allowed:
		answer.Outcome, answer.Summary = outcomeLimited, "Refused. "+refused+strings.Join(reasons, " ")
	default:
		answer.Outcome, answer.Summary = outcomeDenied, decision.Reason
	}
	answer.Summary = strings.TrimSpace(answer.Summary)
	return answer
}

func documentedResource(action string) string {
	for _, info := range policy.Catalog() {
		if info.Action == action {
			return info.Resource
		}
	}
	return ""
}

// route starts with the gate that every request passes first.
func (q accessQuestion) route(name, method, path string, limits ...accessLimit) accessRoute {
	route := accessRoute{Name: name, Route: method + " " + path, Limits: append([]accessLimit{q.gate(method, path)}, limits...)}
	route.Allowed = q.decision.Allowed && passed(route.Limits)
	return route
}

// on asks the same question about another resource, with the answer of the
// policies as a limit. A route that always asks about "any model of the
// project" does not care what they say about one model.
func (q accessQuestion) on(resource string) (accessQuestion, accessLimit) {
	q.resource, q.decision = resource, q.a.check(q.action, resource)
	return q, accessLimit{Name: "Policies for " + resource, Passed: q.decision.Allowed, Reason: q.decision.Reason}
}

// routeOn is route for one that is decided on resource, whatever was asked.
func (q accessQuestion) routeOn(resource, name, method, path string, limits ...accessLimit) accessRoute {
	if resource == q.resource {
		return q.route(name, method, path, limits...)
	}
	q, limit := q.on(resource)
	route := q.route(name, method, path, append([]accessLimit{limit}, limits...)...)
	route.Resource = resource
	return route
}

func (r accessRoute) onRequest(text string) accessRoute {
	r.OnRequest = text
	return r
}

func passed(limits []accessLimit) bool {
	return !slices.ContainsFunc(limits, func(limit accessLimit) bool { return !limit.Passed })
}

func (q accessQuestion) gate(method, path string) accessLimit {
	p := q.a.principal
	limit := accessLimit{Name: "Role and assigned services", Passed: auth.Allowed(p, method, path)}
	service := auth.ServiceForPath(path)
	user := slices.Contains(p.Roles, auth.RoleUser)
	switch {
	case limit.Passed:
		limit.Reason = "The role and the assigned services open this route."
	case p.Disabled:
		limit.Reason = "The account is suspended."
	case user && !p.Provisioned:
		limit.Reason = "This person has no access profile, so no service is assigned."
	case user && service != "" && !slices.Contains(p.Services, service):
		limit.Reason = "The " + service + " service is not assigned."
	default:
		limit.Reason = "The role " + strings.Join(p.Roles, ", ") + " does not open this route."
	}
	return limit
}

// project returns the project a resource belongs to, "" when it names none.
func (q accessQuestion) project() string {
	rest, ok := strings.CutPrefix(q.resource, policy.ResourcePrefix+"project/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return unescaped(id)
}

// name returns the last part of the resource: a bucket, function or kind.
// Of which kind it is depends on the shape, so whatever is looked up by it
// must still be compared with the whole resource.
func (q accessQuestion) name() string {
	return unescaped(q.resource[strings.LastIndex(q.resource, "/")+1:])
}

// routeResource spells a resource the way the routes do. They decode the name
// in the path, read a subject as the store does, and escape it again. With
// another spelling the policies would be asked about somebody else.
func routeResource(resource string) string {
	if subject, ok := strings.CutPrefix(resource, policy.ResourcePrefix+"user/"); ok && !strings.Contains(subject, "/") {
		return policy.UserResource(store.CanonicalSubject(unescaped(subject)))
	}
	return policy.CanonicalResource(resource)
}

// unescaped undoes the escaping of a resource segment.
func unescaped(segment string) string {
	if value, err := url.PathUnescape(segment); err == nil {
		return value
	}
	return segment
}

func (q accessQuestion) projectLimit() accessLimit {
	project := q.project()
	limit := accessLimit{Name: "Assigned projects", Passed: projectAllowed(q.s.store, q.a.principal, project)}
	switch {
	case limit.Passed:
		limit.Reason = "The project is within reach."
	case project == "":
		limit.Reason = "This route needs a resource in an assigned project."
	default:
		limit.Reason = "Project " + project + " is neither assigned to nor owned by this person."
	}
	return limit
}

// quotaLimit is the answer of a quota that was counted on q.counted.
func (q accessQuestion) quotaLimit(name string, err error) accessLimit {
	limit := accessLimit{Name: name, Passed: err == nil, Reason: "Within the quota."}
	if errors.Is(err, store.ErrUnavailable) {
		// The route refuses such a request too, and asks to try again.
		log.Printf("simulator: counting for %q failed: %q", name, err.Error())
		limit.Reason = "What this person uses could not be read, so the quota was not checked. Try again."
		return limit
	}
	if err != nil {
		limit.Reason = "Quota: " + err.Error() + "."
	}
	if q.counted().partly {
		limit.Reason += " This counts only the projects that you can open, so the real answer can differ."
	}
	return limit
}

// also reports the other actions a route needs on the same resource.
func (q accessQuestion) also(actions ...string) []accessLimit {
	return q.alsoOn(q.resource, actions...)
}

func (q accessQuestion) alsoOn(resource string, actions ...string) []accessLimit {
	limits := []accessLimit{}
	for _, action := range actions {
		limit := accessLimit{Name: "Also needs " + action, Passed: q.a.allowed(action, resource)}
		limit.Reason = "The policies allow " + action + " too."
		if !limit.Passed {
			limit.Reason = "The policies do not allow " + action + ", which this route also needs."
		}
		limits = append(limits, limit)
	}
	return limits
}

func (q accessQuestion) bucketLimit() accessLimit {
	p, bucket := q.a.principal, q.name()
	limit := accessLimit{Name: "Granted buckets", Passed: storageAllowed(q.s.store, p, bucket)}
	if limit.Passed {
		limit.Reason = "The bucket is within the storage grant."
		return limit
	}
	access, err := q.s.store.AccessFor(p.Subject)
	switch {
	case err != nil && !errors.Is(err, store.ErrNotFound):
		limit.Reason = "The storage grant could not be read. Try again."
	case err != nil || access.Storage.SizeGB == 0:
		limit.Reason = "No storage is granted to this person."
	default:
		limit.Reason = "Bucket " + bucket + " is not in this person's granted buckets."
	}
	return limit
}

// listsEveryStore reports whether caller can open the administrators' list of
// registered stores now. No policy limits that list.
func listsEveryStore(caller *authorizer) bool {
	return auth.Allowed(caller.principal, http.MethodGet, "/api/v1/admin/storage-connections")
}

// storageRoutes: the Storage page goes by the granted buckets, a registered
// store by the projects it is open to.
func (q accessQuestion) storageRoutes(page, registered string) []accessRoute {
	caller := q.caller
	routes := []accessRoute{q.route("Storage page", http.MethodGet, page, q.bucketLimit())}
	// Read before the stores, whether or not there is one for this bucket.
	reads := caller.allowed(policy.StorageList, q.resource)
	reachable, assigned := allowedProjectIDs(q.s.store, caller.principal), allowedProjectIDs(q.s.store, q.a.principal)
	for _, item := range store.ListDocs[api.StorageConnection](q.s.store, store.StorageConnectionKind) {
		if policy.BucketResource(item.Bucket) != q.resource {
			continue
		}
		path := "/api/v1/registered-storage/" + item.ID + registered
		visible := reads && auth.Allowed(caller.principal, http.MethodGet, path) && storeOpenTo(reachable, item)
		if !listsEveryStore(caller) && !visible {
			continue
		}
		limit := accessLimit{Name: "Projects of the store", Passed: storeOpenTo(assigned, item), Reason: "The store is open to one of this person's projects."}
		if !limit.Passed {
			limit.Reason = "The store is not open to any of this person's projects."
		}
		routes = append(routes, q.route("Registered store "+item.Name, http.MethodGet, path, limit))
	}
	return routes
}

func (q accessQuestion) workspaceRoutes() []accessRoute {
	kinds := []string{q.name()}
	// Every workspace is asked about on its own: policies usually name them
	// one by one, so the answer for all of them together says little.
	each := kinds[0] == "*"
	if each {
		kinds = []string{"workbench", "ide", "langflow"}
	}
	routes := []accessRoute{}
	for _, kind := range kinds {
		q, limits := q, []accessLimit{}
		if each {
			var limit accessLimit
			q, limit = q.on(policy.WorkspaceResource(q.project(), kind))
			limits = append(limits, limit)
		}
		switch {
		case kind != "langflow":
			routes = append(routes, q.route("Open "+kind, http.MethodPost, "/api/v1/workspaces/"+kind+"/launch", limits...))
		case os.Getenv("KIONGA_WORKSPACE_NAMESPACE") == "":
			// The one shared Langflow of a local installation is opened on
			// the assigned service alone.
			route := q.route("Open langflow", http.MethodPost, "/api/v1/langflow-workspaces/local/launch")
			route.IgnoresPolicies, route.Allowed = true, passed(route.Limits)
			routes = append(routes, route)
		default:
			routes = append(routes, q.route("Open langflow", http.MethodPost, "/api/v1/langflow-workspaces/{id}/launch", append(limits, q.projectLimit())...).
				onRequest("Only the owner of a Langflow workspace can open it."))
		}
	}
	return routes
}

// functionQuota mirrors deployFunction: replacing a function of the same
// project takes no new capacity. Whether a function exists is said only where
// the person may deploy it, and to someone who can look up the stored function
// now.
func (q accessQuestion) functionQuota() accessLimit {
	// Everything is read whether or not there is such a function, so that a
	// hidden one does not take longer than a missing one.
	reads := q.callerReads("/api/v1/functions", policy.FunctionRead, q.resource)
	reachable := projectAllowed(q.s.store, q.caller.principal, q.project())
	assigned := projectAllowed(q.s.store, q.a.principal, q.project())
	quota := q.quotaLimit("Function quota", enforceFunctionQuota(q.counted(), q.a.principal))
	existing, err := q.s.store.Function(q.name())
	if err == nil && policy.FunctionResource(existing.ProjectID, existing.Name) == q.resource && q.decision.Allowed && assigned && reads && reachable {
		return accessLimit{Name: "Function quota", Passed: true, Reason: "Replacing a function takes no new capacity."}
	}
	return quota
}

// agentCapacity asks for the smallest agent there is: when that is refused,
// every agent is. The route names a stored agent that it cannot count. That is
// left out here, because the person asking may not be able to see that agent.
func (q accessQuestion) agentCapacity() accessLimit {
	smallest := api.DeployAgentRequest{ProjectID: q.project(), Replicas: 1, Resources: api.AgentResources{CPU: "1m", Memory: "1Mi"}}
	err := enforceAgentResources(q.counted(), q.a.principal, smallest)
	if errors.As(err, &storedAgentError{}) {
		err = errors.New("the resources of an agent that counts for this person cannot be read")
	}
	return q.quotaLimit("Agent capacity", err)
}

// tagsNote says that tags were left out where a policy goes by them. It is the
// same for a project that does not exist.
func (a *authorizer) tagsNote() string {
	conditional := func(statement policy.Statement) bool {
		return statement.Conditions != nil && len(statement.Conditions.ResourceTags) > 0
	}
	if !a.tagsLeftOut || !slices.ContainsFunc(a.bindings, func(binding policy.Binding) bool {
		return slices.ContainsFunc(binding.Policy.Statements, conditional)
	}) {
		return ""
	}
	return "You cannot open a project that this answer depends on now, or there is none with this ID, so conditions on its tags count as not met. The real answer can differ."
}

// callerReads reports whether the caller can read the resource on the route at
// path right now. It is the only ground for telling them that it exists.
func (q accessQuestion) callerReads(path, action, resource string) bool {
	return auth.Allowed(q.caller.principal, http.MethodGet, path) && q.caller.allowed(action, resource)
}

// catalogLimits looks the item up in the catalog as this person gets it. The
// catalog leaves out what catalog:Read refuses, so for such an item nothing
// is looked up and nothing is said: the answer would tell whether it exists.
func (q accessQuestion) catalogLimits() []accessLimit {
	if !q.decision.Allowed {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(q.resource, policy.ResourcePrefix), "/")
	limit := accessLimit{Name: "Catalog scope", Passed: true, Reason: "The item is in the catalog this person gets."}
	if slices.Contains(parts, "*") {
		limit.Reason = "The catalog leaves out models and agents of projects that are not assigned."
		return []accessLimit{limit}
	}
	contains := func(source platform.CatalogSource) bool {
		return slices.ContainsFunc(platform.Catalog(source), func(item api.CatalogItem) bool {
			return policy.CatalogResource(item.Kind, item.Name) == q.resource
		})
	}
	// The person's catalog is made from what the caller sees: an item of the
	// same name in a project that the caller cannot see is not mentioned.
	seen := scopeCatalog(q.s.store, q.s.store, q.caller)
	if !q.callerReads("/api/v1/catalog", policy.CatalogRead, q.resource) || !contains(seen) {
		return []accessLimit{{Name: limit.Name, Reason: "The item is not in the catalog you can see now, so the simulator does not say whether it exists."}}
	}
	if limit.Passed = contains(scopeCatalog(q.s.store, seen, q.a)); !limit.Passed {
		limit.Reason = "This person's catalog leaves the item out: its project is not assigned, or they may not read what it stands for."
	}
	return []accessLimit{limit}
}

const (
	computeOnRequest = "The CPU, memory and GPUs in the request must fit the compute grant."
	policyOnRequest  = "The person must already hold every action the policy grants."
)

// routes lists where an action is used, with the limits of each place.
func (q accessQuestion) routes() []accessRoute {
	const get, post, put, del = http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete
	project := q.projectLimit()
	runs := func() accessLimit {
		return q.quotaLimit("Concurrent runs", q.s.runQuota(q.counted(), q.a.principal))
	}
	// A question that names no project has no "any model of the project".
	anyInProject := func(resource func(project, id string) string) string {
		if q.project() == "" {
			return q.resource
		}
		return resource(q.project(), "*")
	}
	with := func(first []accessLimit, more ...accessLimit) []accessLimit { return append(first, more...) }
	switch q.action {
	case policy.ProjectRead:
		return []accessRoute{q.route("Project", get, "/api/v1/projects/{id}")}
	case policy.ProjectCreate:
		return []accessRoute{q.routeOn(policy.ProjectResource("*"), "New project", post, "/api/v1/projects", q.quotaLimit("Project quota", enforceProjectQuota(q.counted(), q.a.principal))).
			onRequest("The template's services and resource profile must be within the grant.")}
	case policy.PipelineRead:
		return []accessRoute{q.route("Pipeline", get, "/api/v1/pipelines/definitions/{id}")}
	case policy.PipelineWrite:
		return []accessRoute{q.route("Save a pipeline", put, "/api/v1/pipelines/definitions/{id}", q.also(policy.PipelineRead)...).onRequest(computeOnRequest)}
	case policy.PipelineRun:
		return []accessRoute{
			q.route("Start a run", post, "/api/v1/pipelines/submit", project, runs()).onRequest(computeOnRequest),
			q.route("Retry a run", post, "/api/v1/pipelines/runs/{id}/retry", with(q.also(policy.PipelineRead), runs())...),
			q.route("Cancel a run", post, "/api/v1/pipelines/runs/{id}/cancel", q.also(policy.PipelineRead)...),
		}
	case policy.PipelineOverrideParameters, policy.PipelineOverrideResources, policy.PipelineOverrideImage:
		return []accessRoute{q.route("Start a run with overrides", post, "/api/v1/pipelines/submit", with(q.also(policy.PipelineRun), project, runs())...).
			onRequest("The pipeline must allow the override. " + computeOnRequest)}
	case policy.LogsRead:
		return []accessRoute{
			q.route("Run details", get, "/api/v1/pipelines/runs/{id}", q.also(policy.PipelineRead)...),
			q.route("Log search", get, "/api/v1/logs", with(q.also(policy.PipelineRead), project)...),
		}
	case policy.ModelRead:
		return []accessRoute{q.route("Models", get, "/api/v1/models", project)}
	case policy.ModelRegister:
		return []accessRoute{q.routeOn(anyInProject(policy.ModelResource), "Register a model", post, "/api/v1/models", project)}
	case policy.ModelPromote:
		return []accessRoute{q.route("Promote a model", post, "/api/v1/models/{id}/promote", project)}
	case policy.ModelDeploy:
		return []accessRoute{q.route("Deploy a model", post, "/api/v1/models/{id}/deploy", project)}
	case policy.ModelPredict:
		return []accessRoute{q.route("Model inference", post, "/api/v1/models/{id}/predict", project)}
	case policy.AgentRead:
		return []accessRoute{q.route("Agents", get, "/api/v1/agents", project)}
	case policy.AgentDeploy:
		return []accessRoute{q.routeOn(anyInProject(policy.AgentResource), "Deploy an agent", post, "/api/v1/agents", project, q.agentCapacity()).onRequest(computeOnRequest)}
	case policy.AgentTraffic:
		return []accessRoute{q.route("Agent traffic", put, "/api/v1/agents/{id}/traffic", project)}
	case policy.AgentInvoke:
		return []accessRoute{q.route("Invoke an agent", post, "/api/v1/agents/{id}/invoke", project)}
	case policy.FunctionRead:
		return []accessRoute{q.route("Functions", get, "/api/v1/functions", project)}
	case policy.FunctionDeploy:
		return []accessRoute{q.route("Deploy a function", post, "/api/v1/functions", project, q.functionQuota()).onRequest(computeOnRequest)}
	case policy.FunctionDelete:
		return []accessRoute{q.route("Delete a function", del, "/api/v1/functions/{name}", project)}
	case policy.FunctionInvoke:
		return []accessRoute{q.route("Invoke a function", post, "/api/v1/functions/{name}/invoke", project)}
	case policy.RAGRead:
		return []accessRoute{q.route("RAG", get, "/api/v1/rags/{id}", project)}
	case policy.RAGWrite:
		return []accessRoute{q.route("Change a RAG", put, "/api/v1/rags/{id}", with(q.also(policy.RAGRead), project)...)}
	case policy.RAGQuery:
		return []accessRoute{q.route("Preview evidence", post, "/api/v1/rags/{id}/preview", with(q.also(policy.RAGRead), project)...)}
	case policy.RAGGenerate:
		return []accessRoute{q.route("Answer with a model", post, "/api/v1/rags/{id}/query", with(q.also(policy.RAGRead, policy.RAGQuery), project)...)}
	case policy.RAGUseKnowledge:
		return []accessRoute{q.route("Use a base in a RAG", post, "/api/v1/rags", with(q.alsoOn(policy.RAGResource(q.project(), "*"), policy.RAGWrite, policy.RAGRead), project)...)}
	case policy.StorageList:
		return q.storageRoutes("/api/v1/storage/objects", "/objects")
	case policy.StorageRead:
		return q.storageRoutes("/api/v1/storage/object", "/object")
	case policy.DatasetImport:
		return []accessRoute{q.route("Add files to a dataset", post, "/api/v1/datasets/{id}/files", with(q.alsoOn(policy.BucketResource(q.name()), policy.StorageList), project, q.bucketLimit())...)}
	case policy.CatalogRead:
		return []accessRoute{q.route("Catalog", get, "/api/v1/catalog", q.catalogLimits()...)}
	case policy.WorkspaceOpen:
		return q.workspaceRoutes()
	case policy.FeatureRead:
		return []accessRoute{q.route("Features", get, "/api/v1/features")}
	case policy.FeatureWrite:
		return []accessRoute{q.route("Apply a feature view", post, "/api/v1/features")}
	case policy.InfraProvision:
		return []accessRoute{q.route("Change a connection", post, "/api/v1/connections/{id}/test")}
	case policy.PolicyRead:
		const name = "Access administration"
		switch {
		case strings.HasPrefix(q.resource, policy.ResourcePrefix+"user/"):
			return []accessRoute{q.route("Explain another person's access", get, "/api/v1/iam/explain")}
		case q.resource == policy.GroupResource("*"):
			return []accessRoute{q.route(name, get, "/api/v1/admin/iam/groups")}
		case strings.HasPrefix(q.resource, policy.ResourcePrefix+"group/"):
			return []accessRoute{q.route(name, get, "/api/v1/admin/iam/groups/{id}")}
		case strings.HasPrefix(q.resource, policy.ResourcePrefix+"policy/") && q.resource != policy.PolicyResource("*"):
			return []accessRoute{q.route(name, get, "/api/v1/admin/iam/policies/{id}")}
		}
		return []accessRoute{q.routeOn(policy.PolicyResource("*"), name, get, "/api/v1/admin/iam/policies")}
	case policy.PolicyWrite:
		if strings.HasPrefix(q.resource, policy.ResourcePrefix+"group/") {
			return []accessRoute{q.route("Access administration", post, "/api/v1/admin/iam/groups").onRequest(policyOnRequest)}
		}
		return []accessRoute{q.route("Access administration", post, "/api/v1/admin/iam/policies").onRequest(policyOnRequest)}
	case policy.PolicyAttach:
		return []accessRoute{q.route("Access administration", post, "/api/v1/admin/iam/attachments").onRequest(policyOnRequest)}
	case policy.UserManage:
		return []accessRoute{q.route("Access administration", put, "/api/v1/admin/users/{subject}").
			onRequest("Nobody can suspend, demote or remove themselves or the last administrator.")}
	}
	return []accessRoute{}
}
