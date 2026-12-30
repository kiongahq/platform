package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/pipelinespec"
	"github.com/kiongahq/platform/internal/platform"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/storage"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type Server struct {
	store  store.Repository
	static fs.FS

	realtimeMu     sync.RWMutex
	functionWrites sync.Map // name -> struct{} while deploying or deleting
	realtime       map[string]map[string]any

	executions runExecutions

	// Agent Teams dependencies. Nil means the HTTP clients configured from the
	// environment; tests set fakes.
	teamDrain         <-chan struct{}
	teamRunnerClient  teamRunner
	teamSandboxClient teamSandbox
	teamHealth        sandboxHealthCache

	// canary splits model invocations between stable and canary versions.
	canary canarySplitter
}

func New(data store.Repository, static fs.FS) http.Handler {
	return NewWithTeamDrain(data, static, nil)
}

// NewWithTeamDrain lets long-lived team event streams leave during
// shutdown. Ordinary requests keep their own HTTP request lifetimes.
func NewWithTeamDrain(data store.Repository, static fs.FS, drain <-chan struct{}) http.Handler {
	if blogAuthoringEnabled() {
		ensureSeedBlog(data)
	}
	server := &Server{store: data, static: static, teamDrain: drain, realtime: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", server.health)
	mux.HandleFunc("GET /api/v1/ready", server.ready)
	mux.HandleFunc("GET /api/v1/me", server.me)
	mux.HandleFunc("GET /api/v1/settings/github", server.githubAccount)
	mux.HandleFunc("PUT /api/v1/settings/github", server.githubAccount)
	mux.HandleFunc("DELETE /api/v1/settings/github", server.githubAccount)
	mux.HandleFunc("GET /api/v1/settings/github/connect", server.githubConnect)
	mux.HandleFunc("GET /api/v1/settings/github/callback", server.githubCallback)
	mux.HandleFunc("GET /api/v1/settings/github/installations", server.listGitHubInstallations)
	mux.HandleFunc("GET /api/v1/settings/github/repositories", server.githubRepositories)
	mux.HandleFunc("GET /api/v1/settings/huggingface", server.huggingFaceAccount)
	mux.HandleFunc("PUT /api/v1/settings/huggingface", server.huggingFaceAccount)
	mux.HandleFunc("DELETE /api/v1/settings/huggingface", server.huggingFaceAccount)
	mux.HandleFunc("GET /api/v1/models/huggingface", server.huggingFaceModels)
	mux.HandleFunc("POST /api/v1/models/huggingface/import", server.importHuggingFaceModel)
	mux.HandleFunc("GET /api/v1/project-options", server.projectOptions)
	mux.HandleFunc("GET /api/v1/workspaces", server.workspaces)
	mux.HandleFunc("POST /api/v1/workspaces/{kind}/launch", server.launchWorkspace)
	mux.HandleFunc("POST /api/v1/workspaces/{kind}/start", server.startWorkspace)
	mux.HandleFunc("POST /api/v1/workspaces/{kind}/stop", server.stopWorkspace)
	mux.HandleFunc("GET /api/v1/langflow-workspaces", server.langflowWorkspaces)
	mux.HandleFunc("POST /api/v1/langflow-workspaces", server.createLangflowWorkspace)
	mux.HandleFunc("POST /api/v1/langflow-workspaces/{id}/launch", server.launchLangflowWorkspace)
	mux.HandleFunc("POST /api/v1/langflow-workspaces/{id}/start", server.startLangflowWorkspace)
	mux.HandleFunc("POST /api/v1/langflow-workspaces/{id}/stop", server.stopLangflowWorkspace)
	mux.HandleFunc("POST /api/v1/langflow-workspaces/{id}/restart", server.restartLangflowWorkspace)
	mux.HandleFunc("DELETE /api/v1/langflow-workspaces/{id}", server.deleteLangflowWorkspace)
	mux.HandleFunc("GET /api/v1/langflow-workspaces/{id}/flows", server.langflowFlows)
	mux.HandleFunc("POST /api/v1/langflow-workspaces/{id}/snapshots", server.captureLangflowSnapshot)
	mux.HandleFunc("GET /api/v1/langflow-snapshots", server.langflowSnapshots)
	mux.HandleFunc("GET /api/v1/langflow-snapshots/{id}", server.langflowSnapshot)
	mux.HandleFunc("POST /api/v1/langflow-snapshots/{id}/publish", server.publishLangflowSnapshot)
	mux.HandleFunc("POST /api/v1/langflow-snapshots/{id}/activate", server.activateLangflowDeployment)
	mux.HandleFunc("POST /api/v1/langflow-snapshots/{id}/invoke", server.invokeActiveLangflowDeployment)
	mux.HandleFunc("/workspaces/{kind}/{path...}", server.workspaceProxy)
	mux.HandleFunc("GET /api/v1/admin/users", server.userAccess)
	mux.HandleFunc("GET /api/v1/admin/resource-profiles", server.resourceProfiles)
	mux.HandleFunc("PUT /api/v1/admin/users/{subject}", server.upsertUserAccess)
	mux.HandleFunc("DELETE /api/v1/admin/users/{subject}", server.deleteUserAccess)
	mux.HandleFunc("GET /api/v1/access-requests", server.myAccessRequests)
	mux.HandleFunc("POST /api/v1/access-requests", server.createAccessRequest)
	mux.HandleFunc("GET /api/v1/admin/access-requests", server.accessRequests)
	mux.HandleFunc("PATCH /api/v1/admin/access-requests/{id}", server.reviewAccessRequest)
	mux.HandleFunc("GET /api/v1/settings/tokens", server.apiTokens)
	mux.HandleFunc("POST /api/v1/settings/tokens", server.createAPIToken)
	mux.HandleFunc("DELETE /api/v1/settings/tokens/{id}", server.revokeAPIToken)
	mux.HandleFunc("GET /api/v1/dashboard", server.dashboard)
	mux.HandleFunc("GET /api/v1/onboarding/readiness", server.readiness)
	mux.HandleFunc("GET /api/v1/project-templates", server.projectTemplates)
	mux.HandleFunc("GET /api/v1/project-templates/{id}", server.projectTemplate)
	mux.HandleFunc("GET /api/v1/projects", server.projects)
	mux.HandleFunc("POST /api/v1/projects", server.createProject)
	mux.HandleFunc("GET /api/v1/projects/{id}", server.project)
	mux.HandleFunc("PUT /api/v1/projects/{id}/repository", server.setProjectRepository)
	mux.HandleFunc("GET /api/v1/pipelines/definitions", server.pipelineDefinitions)
	mux.HandleFunc("POST /api/v1/pipelines/definitions", server.upsertPipelineDefinition)
	mux.HandleFunc("GET /api/v1/pipelines/definitions/{id}", server.pipelineDefinition)
	mux.HandleFunc("PUT /api/v1/pipelines/definitions/{id}", server.upsertPipelineDefinition)
	mux.HandleFunc("GET /api/v1/pipelines/runs", server.runs)
	mux.HandleFunc("POST /api/v1/pipelines/submit", server.submitPipeline)
	mux.HandleFunc("GET /api/v1/pipelines/runs/{id}", server.run)
	mux.HandleFunc("POST /api/v1/pipelines/runs/{id}/cancel", server.cancelRun)
	mux.HandleFunc("POST /api/v1/pipelines/runs/{id}/retry", server.retryRun)
	mux.HandleFunc("POST /api/v1/pipelines/runs/{id}/steps", server.updateRunStep)
	mux.HandleFunc("GET /api/v1/components", server.components)
	mux.HandleFunc("GET /api/v1/components/health", server.serviceHealth)
	mux.HandleFunc("GET /api/v1/catalog", server.catalog)
	mux.HandleFunc("GET /api/v1/features", server.features)
	mux.HandleFunc("POST /api/v1/features", server.applyFeatureView)
	mux.HandleFunc("POST /api/v1/features/{name}/materialized", server.reportMaterialization)
	mux.HandleFunc("GET /api/v1/storage/buckets", server.storageProxy("/buckets"))
	mux.HandleFunc("GET /api/v1/storage/objects", server.storageProxy("/objects"))
	mux.HandleFunc("GET /api/v1/storage/object", server.storageProxy("/object"))
	mux.HandleFunc("GET /api/v1/prompts", server.prompts)
	mux.HandleFunc("GET /api/v1/events", server.events)
	mux.HandleFunc("GET /api/v1/realtime", server.realtimeStats)
	mux.HandleFunc("POST /api/v1/realtime/{demo}", server.reportRealtime)
	mux.HandleFunc("GET /api/v1/functions", server.functions)
	mux.HandleFunc("POST /api/v1/functions", server.deployFunction)
	mux.HandleFunc("DELETE /api/v1/functions/{name}", server.deleteFunction)
	mux.HandleFunc("POST /api/v1/functions/{name}/invoke", server.invokeFunction)
	mux.HandleFunc("POST /api/v1/functions/{name}/invoke-async", server.invokeFunctionAsync)
	mux.HandleFunc("GET /api/v1/models", server.models)
	mux.HandleFunc("POST /api/v1/models", server.registerModel)
	mux.HandleFunc("POST /api/v1/models/{id}/promote", server.promoteModel)
	mux.HandleFunc("POST /api/v1/models/{id}/deploy", server.deployModel)
	mux.HandleFunc("POST /api/v1/models/{id}/rollback", server.rollbackModel)
	mux.HandleFunc("POST /api/v1/models/{id}/predict", server.predictModel)
	mux.HandleFunc("GET /api/v1/agents", server.agents)
	mux.HandleFunc("POST /api/v1/agents", server.deployAgent)
	mux.HandleFunc("GET /api/v1/agent-designs", server.agentDesigns)
	mux.HandleFunc("POST /api/v1/agent-designs", server.createAgentDesign)
	mux.HandleFunc("GET /api/v1/agent-designs/{id}", server.agentDesign)
	mux.HandleFunc("PUT /api/v1/agent-designs/{id}", server.saveAgentDesign)
	mux.HandleFunc("PUT /api/v1/agents/{id}/traffic", server.agentTraffic)
	mux.HandleFunc("POST /api/v1/agents/{id}/invoke", server.invokeAgent)
	mux.HandleFunc("GET /api/v1/agents/{id}/sessions", server.agentSessions)
	mux.HandleFunc("GET /api/v1/agents/{id}/traces", server.agentTraces)
	mux.HandleFunc("GET /api/v1/agents/{id}/usage", server.agentUsage)
	mux.HandleFunc("POST /api/v1/traces", server.recordTrace)
	mux.HandleFunc("GET /api/v1/tools", server.tools)
	mux.HandleFunc("POST /api/v1/tools", server.registerTool)
	mux.HandleFunc("GET /api/v1/connections", server.connections)
	mux.HandleFunc("POST /api/v1/connections", server.createConnection)
	mux.HandleFunc("PUT /api/v1/connections/{id}", server.updateConnection)
	mux.HandleFunc("DELETE /api/v1/connections/{id}", server.removeConnection)
	mux.HandleFunc("POST /api/v1/connections/{id}/test", server.testConnection)
	mux.HandleFunc("POST /api/v1/connections/{id}/activate", server.activateConnection)
	mux.HandleFunc("GET /api/v1/audit", server.audit)
	mux.HandleFunc("GET /api/openapi.json", server.openapi)
	for _, register := range routeRegistrars {
		register(server, mux)
	}
	mux.Handle("/", frontendHandler(static))
	resolver := func(value auth.Principal) (roles, services, projectIDs []string, disabled bool, ok bool, err error) {
		access, err := data.AccessFor(value.Subject)
		if errors.Is(err, store.ErrNotFound) {
			// Removing a profile revokes its owner's tokens in the same change,
			// so a token that is still active never had an owner profile to lose.
			// One that is not was read just before the removal.
			if value.Credential == "api_token" {
				active, err := server.tokenActive(value)
				if err != nil {
					return nil, nil, nil, false, false, err
				}
				if !active {
					return nil, nil, nil, false, false, auth.ErrTokenWithdrawn
				}
			}
			return nil, nil, nil, false, false, nil
		}
		if err != nil {
			return nil, nil, nil, false, false, err
		}
		return []string{access.Role}, access.Services, access.ProjectIDs, access.Disabled, true, nil
	}
	return logging(securityHeaders(blogGate(cors(crossOriginGuard(auth.RBACWithResolver(mux, resolver))))))
}

// me reports the caller's identity and effective permissions so the console
// renders exactly what the API will allow.
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "no principal resolved")
		return
	}
	// mode is how this caller signed in; local_accounts whether local
	// accounts exist at all (both are on next to single sign-on).
	mode := "local"
	switch principal.Credential {
	case auth.CredentialSSOSession, auth.CredentialOIDCToken:
		mode = "oidc"
	case auth.CredentialLocalSession:
	default:
		if os.Getenv("OIDC_ISSUER") != "" {
			mode = "oidc"
		}
	}
	localAccounts := localAccountsEnabled()
	// The latest access request lets the console tell someone who signed up
	// that their account is waiting for approval (or was declined).
	var accessRequest any
	requests, err := s.store.AccessRequestsFor(principal.Subject)
	if err != nil {
		writeUnavailable(w, "reading the caller's access requests", err)
		return
	}
	if len(requests) > 0 && principal.Subject != "" {
		latest := requests[0]
		for _, request := range requests[1:] {
			if request.CreatedAt.After(latest.CreatedAt) {
				latest = request
			}
		}
		accessRequest = map[string]any{"status": latest.Status, "created_at": latest.CreatedAt}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"subject":        principal.Subject,
		"email":          principal.Email,
		"roles":          principal.Roles,
		"mode":           mode,
		"local_accounts": localAccounts,
		"connector":      principal.Connector,
		"access_request": accessRequest,
		"permissions":    auth.Permissions(principal),
		"services":       principal.Services,
		"project_ids":    principal.ProjectIDs,
		"provisioned":    principal.Provisioned,
		"entitlements":   accessFor(s.store, principal),
		// defaults are deployment-configured values the console prefills.
		// agent_image is the runtime image the gateway deploys native agents
		// with; empty when none is configured.
		"defaults": map[string]string{"agent_image": nativeAgentImage()},
	})
}

func (s *Server) userAccess(w http.ResponseWriter, r *http.Request) {
	profiles, err := s.store.UserAccess()
	if err != nil {
		writeUnavailable(w, "listing access profiles", err)
		return
	}
	withoutPassword, err := s.withoutPassword(principal(r))
	if err != nil {
		writeUnavailable(w, "reading local accounts", err)
		return
	}
	type entry struct {
		api.UserAccess
		SignIn string `json:"sign_in,omitempty"`
	}
	items := make([]entry, 0, len(profiles))
	for _, profile := range profiles {
		item := entry{UserAccess: profile}
		if withoutPassword(profile.Subject) {
			item.SignIn = "no_password"
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) resourceProfiles(w http.ResponseWriter, _ *http.Request) {
	profiles := store.ResourceProfiles()
	writeJSON(w, http.StatusOK, map[string]any{"items": profiles, "total": len(profiles), "default_services": DefaultSignupServices})
}

// pathSubject is the person an administration route is about, spelled as the
// store does, so that every rule decides on the person who is changed.
func pathSubject(r *http.Request) string { return store.CanonicalSubject(r.PathValue("subject")) }

func (s *Server) upsertUserAccess(w http.ResponseWriter, r *http.Request) {
	var req api.UpsertUserAccessRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	subject, removes := pathSubject(r), req.Role != auth.RoleAdmin || req.Disabled
	if decision := s.authorize(r, policy.UserManage, policy.UserResource(subject)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if subject == principal(r).Subject && removes {
		writeError(w, http.StatusBadRequest, "invalid_request", "administrators cannot demote or suspend themselves")
		return
	}
	access, err := s.store.UpsertUserAccess(subject, req, actor(r), administratorCheck(profileChange{caller: principal(r), target: subject, removes: removes}))
	if err != nil {
		writeAccessError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, access)
}

func (s *Server) deleteUserAccess(w http.ResponseWriter, r *http.Request) {
	subject := pathSubject(r)
	if decision := s.authorize(r, policy.UserManage, policy.UserResource(subject)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if subject == principal(r).Subject {
		writeError(w, http.StatusBadRequest, "invalid_request", "administrators cannot remove their own access")
		return
	}
	if err := s.store.DeleteUserAccess(subject, actor(r), administratorCheck(profileChange{caller: principal(r), target: subject, removes: true})); err != nil {
		writeAccessError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) myAccessRequests(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.AccessRequestsFor(principal(r).Subject)
	if err != nil {
		writeUnavailable(w, "listing the caller's access requests", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) createAccessRequest(w http.ResponseWriter, r *http.Request) {
	var req api.CreateAccessRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	value := principal(r)
	request, err := s.store.CreateAccessRequest(value.Subject, value.Email, req)
	writeMutation(w, request, err, http.StatusCreated)
}

func (s *Server) accessRequests(w http.ResponseWriter, _ *http.Request) {
	items, err := s.store.AccessRequests()
	if err != nil {
		writeUnavailable(w, "listing access requests", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) reviewAccessRequest(w http.ResponseWriter, r *http.Request) {
	var req api.ReviewAccessRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// An unread list would skip the check below.
	requests, err := s.store.AccessRequests()
	if err != nil {
		writeUnavailable(w, "listing access requests", err)
		return
	}
	for _, pending := range requests {
		if pending.ID == r.PathValue("id") {
			if decision := s.authorize(r, policy.UserManage, policy.UserResource(pending.Subject)); !decision.Allowed {
				writeDenied(w, decision)
				return
			}
		}
	}
	request, err := s.store.ReviewAccessRequest(r.PathValue("id"), req, actor(r))
	writeMutation(w, request, err, http.StatusOK)
}

func (s *Server) apiTokens(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.APITokensFor(principal(r).Subject)
	if err != nil {
		writeUnavailable(w, "listing API tokens", err)
		return
	}
	for i := range items {
		items[i].SecretHash = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) createAPIToken(w http.ResponseWriter, r *http.Request) {
	var req api.CreateAPITokenRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	value := principal(r)
	if !tokenScopesAllowed(s.store, value, req.Services, req.ProjectIDs) {
		writeError(w, http.StatusForbidden, "invalid_scope", "token scope exceeds your effective access")
		return
	}
	req.OwnerHasProfile = value.Provisioned
	created, err := s.store.CreateAPIToken(value.Subject, req)
	if errors.Is(err, store.ErrAccessWithdrawn) {
		writeError(w, http.StatusForbidden, "access_withdrawn", err.Error())
		return
	}
	created.Token.SecretHash = ""
	writeMutation(w, created, err, http.StatusCreated)
}

func (s *Server) revokeAPIToken(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RevokeAPIToken(principal(r).Subject, r.PathValue("id")); err != nil {
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// tokenActive looks the verified token up by its record. Resolving the secret
// again would write its last use on every check. An error means the tokens
// could not be read, which says nothing about this one.
func (s *Server) tokenActive(p auth.Principal) (bool, error) {
	tokens, err := s.store.APITokensFor(p.Subject)
	if err != nil {
		return false, err
	}
	for _, token := range tokens {
		if token.ID == p.TokenID {
			return token.RevokedAt == nil && time.Now().Before(token.ExpiresAt), nil
		}
	}
	return false, nil
}

func tokenScopesAllowed(repository store.Repository, value auth.Principal, services, projectIDs []string) bool {
	if privileged(value) {
		return true
	}
	for _, requested := range services {
		if !slices.Contains(value.Services, requested) {
			return false
		}
	}
	for _, requested := range projectIDs {
		if !projectAllowed(repository, value, requested) {
			return false
		}
	}
	return true
}

// Blog reading and writing live in editorial.go (public /api/v1/blogs and
// the /api/v1/editorial workspace API).

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "kionga-gateway", "version": "0.1.0"})
}

// dashboardRuns is how many runs the overview shows.
const dashboardRuns = 5

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	// The dashboard summarises other endpoints, so it applies their rules on
	// top of the assignment and workspace scope it always had (the policy
	// authorizer does not know a workspace token's project): projects need
	// project:Read, runs follow the run list (pipeline:Read, logs removed
	// without logs:Read), and component health is shown only to callers who
	// may read /api/v1/components.
	value := principal(r)
	a := s.authorizerFor(r)
	projects := a.visibleProjects(filterProjects(s.store.Projects(), value))
	runs := a.visibleRuns(filterRuns(s.store.Runs(), allowedProjectIDs(s.store, value)))
	if projectID := r.URL.Query().Get("project_id"); projectID != "" {
		if !projectAllowed(s.store, value, projectID) || !a.allowed(policy.ProjectRead, policy.ProjectResource(projectID)) {
			writeError(w, 403, "forbidden", "Project is not assigned to you")
			return
		}
		projects = slices.DeleteFunc(projects, func(p api.Project) bool { return p.ID != projectID })
		runs = filterRuns(runs, map[string]bool{projectID: true})
	}
	var components []api.Component
	if auth.Allowed(value, http.MethodGet, "/api/v1/components") {
		components = s.platformComponents()
	}
	var missing []string
	active, healthy := 0, 0
	for _, run := range runs {
		if run.Status == "running" || run.Status == "queued" {
			active++
		}
	}
	pipelineStatus := ""
	for _, component := range components {
		if component.Name == pipelineEngine {
			pipelineStatus = component.Status
		}
		if component.Status == "not_configured" {
			missing = append(missing, component.Name)
		}
		if component.Status == "healthy" {
			healthy++
		}
	}
	runs = s.ownerLabelsFor(r).present(runs[:min(len(runs), dashboardRuns)])
	writeJSON(w, http.StatusOK, api.Dashboard{
		PipelineStatus: pipelineStatus, MissingConnections: missing, Projects: len(projects), ActiveRuns: active, Healthy: healthy, Total: len(components),
		RecentRuns: runs, OnboardingPct: readinessFor(s.store).Percent,
	})
}

func (s *Server) readiness(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, readinessFor(s.store))
}

func readinessFor(repository store.Repository) api.Readiness {
	connections := repository.Connections()
	// Four different situations: nothing connected (pending), connected but
	// never checked (untested), checked and failing (unhealthy), and ready.
	// Once a connection describes the engine in use, only that one counts:
	// another Prefect that answers does not make it ready.
	if engine := prefectEngine(connections); engine != nil {
		connections = slices.DeleteFunc(slices.Clone(connections), func(c api.Connection) bool {
			return c.Type == "prefect" && c.ID != engine.ID
		})
	}
	status := func(types ...string) string {
		found := "pending"
		for _, connection := range connections {
			switch {
			case !slices.Contains(types, connection.Type):
			case connection.Status == "healthy":
				return "ready"
			case connection.Status == "pending":
				found = choose(found == "unhealthy", found, "untested")
			default:
				found = "unhealthy"
			}
		}
		return found
	}
	engine := api.ReadinessItem{Key: "prefect", Label: "Connect Prefect", Status: status("prefect"), Description: "The built-in training flow needs Prefect and a pipeline runner. A healthy connection alone does not verify training.", Action: "platform"}
	if kubernetesMode() {
		engine = api.ReadinessItem{Key: "kubernetes", Label: "Connect Kubernetes", Status: status("kubernetes"), Description: "Use Kubernetes for workload scheduling and model serving. The built-in training flow still requires Prefect.", Action: "platform"}
	}
	items := []api.ReadinessItem{
		{Key: "workspace", Label: "Create a workspace", Status: choose(len(repository.Projects()) > 0, "ready", "pending"), Description: "A project namespace and defaults are available.", Action: "projects"},
		engine,
		{Key: "tracking", Label: "Connect MLflow", Status: status("mlflow"), Description: "Tracks experiments, artifacts and model versions.", Action: "platform"},
		{Key: "storage", Label: "Connect object storage", Status: status("s3", "rustfs"), Description: "Stores datasets, models and pipeline artifacts.", Action: "platform"},
		{Key: "events", Label: "Connect Kafka", Status: status("kafka"), Description: "Carries durable lifecycle and audit events.", Action: "platform"},
	}
	ready := 0
	for _, item := range items {
		if item.Status == "ready" {
			ready++
		}
	}
	percent := ready * 100 / len(items)
	return api.Readiness{Percent: percent, Ready: ready == len(items), Items: items, Runtime: choose(kubernetesMode(), "kubernetes", "compose")}
}
func choose(condition bool, yes, no string) string {
	if condition {
		return yes
	}
	return no
}

func (s *Server) projects(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.authorizerFor(r).visibleProjects(s.store.Projects()))
}

func (s *Server) project(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.Project(r.PathValue("id"))
	if err == nil && !s.authorizerFor(r).allowed(policy.ProjectRead, policy.ProjectResource(item.ID)) {
		err = store.ErrNotFound
	}
	writeMutation(w, item, err, http.StatusOK)
}

func (s *Server) setProjectRepository(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !projectAllowed(s.store, principal(r), projectID) {
		writeError(w, http.StatusNotFound, "not_found", "project not found")
		return
	}
	var req api.SetProjectRepositoryRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.store.SetProjectRepository(projectID, req, actor(r))
	writeMutation(w, item, err, http.StatusOK)
}

func (s *Server) pipelineDefinitions(w http.ResponseWriter, r *http.Request) {
	items := s.authorizerFor(r).visibleDefinitions(s.store.PipelineDefinitions())
	writeJSON(w, http.StatusOK, api.Page[api.PipelineDefinition]{Items: items, Total: len(items)})
}

func (s *Server) projectTemplates(w http.ResponseWriter, _ *http.Request) {
	items := api.ProjectTemplates()
	writeJSON(w, http.StatusOK, api.Page[api.ProjectTemplate]{Items: items, Total: len(items)})
}

func (s *Server) projectTemplate(w http.ResponseWriter, r *http.Request) {
	item, err := api.ResolveProjectTemplateVersion(r.PathValue("id"), r.URL.Query().Get("version"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "project template not found")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) pipelineDefinition(w http.ResponseWriter, r *http.Request) {
	item, err := s.store.PipelineDefinition(r.PathValue("id"))
	if err == nil && !s.authorizerFor(r).allowed(policy.PipelineRead, definitionResource(item)) {
		err = store.ErrNotFound
	}
	writeMutation(w, item, err, http.StatusOK)
}

func (s *Server) upsertPipelineDefinition(w http.ResponseWriter, r *http.Request) {
	var req api.UpsertPipelineDefinitionRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	normalized, issues := pipelinespec.Validate(req)
	if len(issues) > 0 {
		writeIssues(w, issues)
		return
	}
	s.saveDefinition(w, r, normalized)
}

func (s *Server) createProject(w http.ResponseWriter, r *http.Request) {
	if err := enforceProjectQuota(s.store, principal(r)); err != nil {
		writeOverGrant(w, "quota_exceeded", err)
		return
	}
	var req api.CreateProjectRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if _, err := api.NormalizeProjectRequest(&req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	if decision := s.authorize(r, policy.ProjectCreate, policy.ProjectResource("*"), withProfile(req.RequestedProfile)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if req.RepositoryURL != "" && !auth.Allowed(principal(r), http.MethodPut, "/api/v1/projects/new/repository") {
		writeError(w, http.StatusForbidden, "access_denied", "Git service access is required to connect a repository")
		return
	}
	if err := enforceProjectTemplateAccess(s.store, principal(r), &req); err != nil {
		writeError(w, http.StatusForbidden, "resource_not_provisioned", err.Error())
		return
	}
	req.OwnerSubject = principal(r).Subject
	project, err := s.store.CreateProject(req, actor(r))
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, project)
}

func (s *Server) runs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ownerLabelsFor(r).runs(s.authorizerFor(r).visibleRuns(s.store.Runs())))
}
func (s *Server) run(w http.ResponseWriter, r *http.Request) {
	item, err := s.namedRun(r.PathValue("id"))
	if err == nil {
		var visible bool
		if item, visible = s.authorizerFor(r).visibleRun(item); !visible {
			err = store.ErrNotFound
		}
	}
	writeMutation(w, s.ownerLabelsFor(r).run(item), err, http.StatusOK)
}

// namedRun reads a run that a person names. Which flow a damaged record belongs
// to is unknown, and so is who may know of it. It is missing for everybody, and
// the log names it for the operator who can repair it.
func (s *Server) namedRun(id string) (api.PipelineRun, error) {
	run, err := s.store.Run(id)
	if errors.Is(err, store.ErrDamaged) {
		log.Printf("a run was answered as missing: %q", err.Error())
		return api.PipelineRun{}, store.ErrNotFound
	}
	return run, err
}

// runFor loads a run the caller may read and checks action on it. It writes
// 404 when the run is missing or unreadable (existence is not disclosed) and
// 403 with the decision when it is readable but action is denied.
func (s *Server) runFor(w http.ResponseWriter, r *http.Request, action string) (api.PipelineRun, bool) {
	a := s.authorizerFor(r)
	run, err := s.namedRun(r.PathValue("id"))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeUnavailable(w, "reading a run", err)
		return run, false
	}
	if err != nil || !a.allowed(policy.PipelineRead, runResource(run)) {
		writeError(w, http.StatusNotFound, "not_found", "run not found")
		return run, false
	}
	if decision := a.gate(r, action, runResource(run)); !decision.Allowed {
		writeDenied(w, decision)
		return run, false
	}
	return run, true
}

// writeRun answers a change to a run with the run as the caller may read it:
// without logs when logs:Read is denied, and with nothing but its identity and
// status when pipeline:Read is denied.
func (s *Server) writeRun(w http.ResponseWriter, r *http.Request, run api.PipelineRun, err error, success int) {
	if err == nil {
		visible, ok := s.authorizerFor(r).visibleRun(run)
		if !ok {
			visible = api.PipelineRun{ID: run.ID, ProjectID: run.ProjectID, Name: run.Name, Status: run.Status, CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt, Steps: []api.PipelineStep{}}
		}
		run = visible
	}
	writeMutation(w, s.ownerLabelsFor(r).run(run), err, success)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.runFor(w, r, policy.PipelineRun); !ok {
		return
	}
	item, err := s.store.CancelRun(r.PathValue("id"), runOwnerSubject(r), actor(r))
	if err == nil && s.stopRunExecution(item.ID) {
		log.Printf("run %s cancelled: stopping its in-process workloads", item.ID)
	}
	if err == nil && item.EngineRunID != "" && s.prefectConfigured() {
		// Best effort: the control-plane cancellation is authoritative; the
		// engine cancellation stops the actual execution.
		prefect := s.prefectClient()
		if cancelErr := prefect.CancelFlowRun(r.Context(), item.EngineRunID); cancelErr != nil {
			log.Printf("prefect cancel failed for run %s (%s): %s", item.ID, item.EngineRunID, engineProblem(cancelErr))
		}
	}
	s.writeRun(w, r, item, err, http.StatusOK)
}

// updateRunStep receives step transitions from the executing pipeline itself
// (the SDK step reporter inside each flow).
func (s *Server) updateRunStep(w http.ResponseWriter, r *http.Request) {
	var req api.UpdateRunStepRequest
	if err := decodeOpen(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// Executing pipelines report as the service identity. Anyone else must
	// be able to read the run and hold pipeline:Write on its pipeline.
	if !slices.Contains(principal(r).Roles, auth.RoleService) {
		if _, ok := s.runFor(w, r, policy.PipelineWrite); !ok {
			return
		}
	}
	item, err := s.reportStep(r.PathValue("id"), req, actor(r))
	s.writeRun(w, r, item, err, http.StatusOK)
}
func (s *Server) retryRun(w http.ResponseWriter, r *http.Request) {
	previous, ok := s.runFor(w, r, policy.PipelineRun)
	if !ok {
		return
	}
	if previous.ExecutionMode == "functions" {
		def, err := s.executionDefinition(previous)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeUnavailable(w, "reading the flow of a run", err)
			return
		}
		if err != nil {
			writeError(w, 409, "definition_unavailable", "Cannot check the functions in this revision.")
			return
		}
		if deny := s.authorizerFor(r).deniedFunction(previous.ProjectID, def.Jobs); deny != nil {
			writeDenied(w, *deny)
			return
		}
	}
	if err := s.enforceRunQuota(principal(r)); err != nil {
		writeOverGrant(w, "quota_exceeded", err)
		return
	}
	item, err := s.store.RetryRun(r.PathValue("id"), runOwnerSubject(r), actor(r))
	if err == nil {
		item = s.dispatchPipeline(r.Context(), item)
	}
	s.writeRun(w, r, item, err, http.StatusAccepted)
}

func (s *Server) submitPipeline(w http.ResponseWriter, r *http.Request) {
	var req api.SubmitPipelineRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// Without a project there is nothing to decide about.
	if req.ProjectID == "" {
		check := s.preflight(s.authorizerFor(r), req)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "preflight_failed", "message": firstFailure(check), "details": check.Checks})
		return
	}
	// Policy first (who may run this pipeline, and which overrides), then
	// the preflight the console shows (what the flow and quotas allow).
	pipelineID := req.DefinitionID
	if pipelineID == "" {
		pipelineID = req.Name
	}
	a := s.authorizerFor(r)
	resource := policy.PipelineResource(req.ProjectID, pipelineID)
	var decidedBy []string
	for _, action := range append([]string{policy.PipelineRun}, overrideActions(req.Overrides)...) {
		decision := a.gate(r, action, resource)
		if !decision.Allowed {
			writeDenied(w, decision)
			return
		}
		decidedBy = append(decidedBy, action+"="+decision.DecidedBy)
	}
	check := s.preflight(a, req)
	if deny := a.deniedFunction(req.ProjectID, check.Nodes); deny != nil {
		writeDenied(w, *deny)
		return
	}
	if check.unavailable != nil {
		writeUnavailable(w, "checking a run before it starts", check.unavailable)
		return
	}
	if !check.Allowed {
		status := http.StatusUnprocessableEntity
		for _, item := range check.Checks {
			if item.Status == "fail" && (item.Name == "project access" || item.Name == "concurrent runs" || item.Name == "capacity") {
				status = http.StatusForbidden
			}
		}
		writeJSON(w, status, map[string]any{"error": "preflight_failed", "message": firstFailure(check), "details": check.Checks})
		return
	}
	check.PolicyDecision = strings.Join(decidedBy, "; ")
	req.Parameters, req.PolicyDecision = check.Parameters, check.PolicyDecision
	// The trigger is derived from how the request arrived, never trusted.
	req.Trigger = "manual"
	if principal(r).Credential == "api_token" {
		req.Trigger = "api"
	}
	req.OwnerSubject = runOwnerSubject(r)
	run, err := s.store.SubmitPipeline(req, actor(r))
	if errors.Is(err, store.ErrUnavailable) {
		writeUnavailable(w, "recording a run", err)
		return
	}
	if err != nil {
		status := http.StatusUnprocessableEntity
		if err == store.ErrNotFound {
			status = http.StatusNotFound
		}
		writeError(w, status, "pipeline_submission_failed", err.Error())
		return
	}
	run = s.dispatchPipeline(r.Context(), run)
	s.writeRun(w, r, run, nil, http.StatusAccepted)
}

func firstFailure(result PreflightResult) string {
	for _, check := range result.Checks {
		if check.Status == "fail" {
			return check.Message
		}
	}
	return "The run did not pass preflight checks."
}

// The runner is operator-configured. Probe only its unauthenticated health
// route. Never follow redirects, forward credentials or expose the endpoint.
func runnerHealth(ctx context.Context, base string) store.ServiceHealth {
	now := time.Now().UTC()
	row := store.ServiceHealth{Name: "Agent runner", Type: "Designer and agent turns", Status: "unavailable", CheckedAt: &now}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probe, http.MethodGet, base+"/healthz", nil)
	if err != nil || req.URL.User != nil || req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return row
	}
	res, err := runner.client.Do(req) // #nosec G704 -- operator configured address, no redirects
	if err != nil {
		return row
	}
	defer res.Body.Close()
	var result struct {
		Status string `json:"status"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4097))
	if res.StatusCode == 200 && err == nil && len(raw) <= 4096 && json.Unmarshal(raw, &result) == nil && result.Status == "ok" {
		row.Status = "healthy"
	}
	return row
}

func (s *Server) serviceHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	p := principal(r)
	if !auth.Allowed(p, http.MethodGet, "/api/v1/connections") {
		writeError(w, 403, "access_denied", "Platform access required.")
		return
	}
	admin := auth.Allowed(p, http.MethodGet, "/api/v1/admin/storage-connections") && auth.Allowed(p, http.MethodGet, "/api/v1/admin/feature-stores")
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.store.ServiceHealth(ctx, admin)
	if err != nil {
		writeError(w, 503, "health_unavailable", "Could not read service health.")
		return
	}
	if admin && os.Getenv("KIONGA_FEATURE_GATEWAY_URL") != "" {
		var health api.ConnectionHealth
		raw, readErr := s.store.GetDocumentContext(ctx, featureStoreHealthKind, builtinStoreID)
		switch {
		case errors.Is(readErr, store.ErrNotFound):
			health.State = "configured"
		case readErr != nil || json.Unmarshal(raw, &health) != nil:
			writeError(w, 503, "health_unavailable", "Could not read service health.")
			return
		}
		rows = append(rows, store.ServiceHealth{Name: "kionga-internal", Type: "feature store", Status: health.State, CheckedAt: health.CheckedAt})
	}
	now := time.Now().UTC()
	if base := runnerURL(); base != "" && auth.Allowed(p, http.MethodGet, "/api/v1/agent-designs") {
		rows = append(rows, runnerHealth(ctx, base))
	}
	rows = append(rows, store.ServiceHealth{Name: "API Gateway", Type: "control plane", Status: "healthy", CheckedAt: &now})
	for i, c := range rows {
		switch c.Status {
		case "healthy":
			if c.CheckedAt == nil || c.CheckedAt.IsZero() {
				rows[i].Status = "unknown"
			}
		case "degraded", "unhealthy", "unavailable", "pending", "configured":
		default:
			rows[i].Status = "unknown"
		}
	}
	slices.SortFunc(rows, func(a, b store.ServiceHealth) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, 200, rows)
}

func (s *Server) components(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.platformComponents())
}

// pipelineEngine is the component that starts training runs.
const pipelineEngine = "Pipeline Engine"

// platformComponents is the component grid with the pipeline engine reported
// as runs find it. Any healthy connection makes another component healthy, but
// runs use one engine only.
func (s *Server) platformComponents() []api.Component {
	components := platform.Components(s.store.Connections())
	for i := range components {
		if components[i].Name == pipelineEngine {
			status, description := s.pipelineEngineState()
			components[i].Status = status
			if description != "" {
				components[i].Description = description
			}
		}
	}
	return components
}

// pipelineEngineState describes the engines that new runs use, not another
// connection that happens to answer. Built-in training always runs on Prefect.
// Container flows run as Kubernetes Jobs where that executor is on, otherwise
// on Prefect too. Each engine is one of:
//
//   - "healthy" or "unhealthy": the last check of the Prefect in use. The
//     executor is "unhealthy" when the gateway has no working cluster client.
//   - "configured": in use, but nothing has checked it. No connection checks
//     the executor: one of type kubernetes may point at any service.
//
// With two engines the status is the worse one, and the description names both.
// With none it is "inactive" when a Prefect connection passed its check but was
// never activated, "unhealthy" when one failed its check, and otherwise
// "not_configured", also with a connection that nobody has tested.
func (s *Server) pipelineEngineState() (status, description string) {
	connections := s.store.Connections()
	training, flows := "", ""
	if s.prefectConfigured() {
		training = "configured"
		if c := prefectEngine(connections); c != nil && c.CheckedAt != nil {
			training = choose(c.Status == "healthy", "healthy", "unhealthy")
		}
	}
	if kubernetesExecutorEnabled() {
		_, err := s.kubernetesExecutor()
		flows = choose(err == nil, "configured", "unhealthy")
	}
	switch {
	case training != "" && flows != "":
		status = "healthy"
		for _, state := range []string{"configured", "unhealthy"} {
			if training == state || flows == state {
				status = state
			}
		}
		said := map[string]string{"healthy": "healthy", "unhealthy": "unhealthy", "configured": "not checked"}
		return status, fmt.Sprintf("Built-in training runs on Prefect (%s). Container flows run as Kubernetes Jobs (%s).", said[training], said[flows])
	case training != "":
		return training, ""
	case flows != "":
		return flows, "Container flows run as Kubernetes Jobs. Built-in training needs Prefect, and none is in use."
	}
	status = "not_configured"
	for _, c := range connections {
		switch {
		case c.Type != "prefect":
		case c.Status == "healthy":
			return "inactive", ""
		case c.CheckedAt != nil:
			status = "unhealthy"
		}
	}
	return status, ""
}

// catalogItems is the catalog within a person's projects, before catalog:Read.
func (s *Server) catalogItems(a *authorizer) []api.CatalogItem {
	return append(platform.Catalog(scopeCatalog(s.store, s.store, a)), s.datasetCatalog(a)...)
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	a := s.authorizerFor(r)
	items, kind := s.catalogItems(a), r.URL.Query().Get("kind")
	items = slices.DeleteFunc(items, func(item api.CatalogItem) bool {
		return !a.allowed(policy.CatalogRead, policy.CatalogResource(item.Kind, item.Name))
	})
	if kind == "" {
		writeJSON(w, http.StatusOK, items)
		return
	}
	filtered := make([]api.CatalogItem, 0)
	for _, item := range items {
		if item.Kind == kind {
			filtered = append(filtered, item)
		}
	}
	writeJSON(w, http.StatusOK, filtered)
}

func (s *Server) features(w http.ResponseWriter, r *http.Request) {
	a := s.authorizerFor(r)
	items := slices.DeleteFunc(s.store.FeatureViews(), func(item api.FeatureView) bool {
		return !a.allowed(policy.FeatureRead, policy.FeatureResource(item.Name))
	})
	writeJSON(w, http.StatusOK, api.Page[api.FeatureView]{Items: items, Total: len(items)})
}

func (s *Server) applyFeatureView(w http.ResponseWriter, r *http.Request) {
	var req api.ApplyFeatureViewRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if decision := s.authorize(r, policy.FeatureWrite, policy.FeatureResource(req.Name)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	item, err := s.store.ApplyFeatureView(req, actor(r))
	if err == nil {
		err = s.recordFeatureApply(item, actor(r))
	}
	writeMutation(w, item, err, http.StatusCreated)
}

func (s *Server) reportMaterialization(w http.ResponseWriter, r *http.Request) {
	var req api.MaterializationReport
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if decision := s.authorize(r, policy.FeatureWrite, policy.FeatureResource(r.PathValue("name"))); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	item, err := s.store.ReportMaterialization(r.PathValue("name"), req.EntityCount, actor(r))
	writeMutation(w, item, err, http.StatusOK)
}

// storageSetupSteps tell an administrator how to give the console a store.
var storageSetupSteps = []string{
	"Start the storage proxy and the object store it reads. The Kionga Compose stack and the Helm chart both include them.",
	"If the storage proxy runs at another address, set STORAGE_PROXY_URL on the gateway to that address and restart the gateway.",
}

// writeStorageUnreachable separates storage that was never set up from
// storage that was set up and does not answer.
func writeStorageUnreachable(w http.ResponseWriter, r *http.Request) {
	switch {
	case os.Getenv("STORAGE_PROXY_URL") == "":
		writeNotConfigured(w, r, "No storage address is set, and nothing answers at the default one.", "", storageSetupSteps)
	case managesConnections(principal(r)):
		writeError(w, http.StatusBadGateway, "storage_unreachable", "Storage Explorer cannot reach the storage proxy. Check that storage-proxy is running and STORAGE_PROXY_URL is reachable from the gateway.")
	default:
		writeError(w, http.StatusBadGateway, "storage_unreachable", "Storage does not answer. Try again, or ask an administrator to check it.")
	}
}

// storageGet asks the storage proxy, which holds the object-store credentials.
// The caller has already checked that the bucket is allowed.
func storageGet(ctx context.Context, path, query string) (*http.Response, error) {
	return storageSend(ctx, http.MethodGet, path, query, nil)
}

func storageSend(ctx context.Context, method, path, query string, content []byte) (*http.Response, error) {
	base := os.Getenv("STORAGE_PROXY_URL")
	if base == "" {
		base = "http://localhost:8084"
	}
	target := strings.TrimRight(base, "/") + path
	if query != "" {
		target += "?" + query
	}
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(content)) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL); paths are fixed
	if err != nil {
		return nil, err
	}
	if token := os.Getenv("KIONGA_INTERNAL_TOKEN"); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	timeout := 20 * time.Second
	if method == http.MethodPut {
		timeout = 50 * time.Second // The storage proxy answers a write within 45.
		request.Header.Set("Content-Type", "text/csv")
	}
	client := &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client.Do(request) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL); paths are fixed
}

// storageProxy forwards Storage Explorer reads to the storage proxy, which is
// the sole holder of object-store credentials.
func (s *Server) storageProxy(path string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !storageAllowed(s.store, principal(r), r.URL.Query().Get("bucket")) {
			writeError(w, http.StatusForbidden, "access_denied", "storage bucket is not assigned to this user")
			return
		}
		a := s.authorizerFor(r)
		if path != "/buckets" {
			action := policy.StorageList
			if path == "/object" {
				action = policy.StorageRead
			}
			buckets := r.URL.Query()["bucket"]
			if len(buckets) != 1 || !storage.ValidBucket(buckets[0]) {
				writeError(w, http.StatusBadRequest, "invalid_request", "provide one valid bucket name")
				return
			}
			if decision := a.gate(r, action, policy.BucketResource(buckets[0])); !decision.Allowed {
				writeDenied(w, decision)
				return
			}
		}
		response, err := storageGet(r.Context(), path, r.URL.RawQuery)
		if err != nil {
			writeStorageUnreachable(w, r)
			return
		}
		defer func() { _ = response.Body.Close() }()
		const readFailure = "Storage Explorer could not read from the storage proxy. Check proxy logs and object-store access."
		if response.StatusCode != http.StatusOK {
			writeError(w, http.StatusBadGateway, "storage_unreachable", readFailure)
			return
		}
		if path == "/buckets" {
			var payload struct {
				Buckets []map[string]any `json:"buckets"`
			}
			if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
				writeError(w, http.StatusBadGateway, "storage_unreachable", readFailure)
				return
			}
			restricted := slices.Contains(principal(r).Roles, auth.RoleUser)
			var assigned []string
			if restricted {
				access, err := s.store.AccessFor(principal(r).Subject)
				if err != nil && !errors.Is(err, store.ErrNotFound) {
					writeUnavailable(w, "reading the caller's access profile", err)
					return
				}
				assigned = access.Storage.Buckets
			}
			filtered := make([]map[string]any, 0)
			for _, bucket := range payload.Buckets {
				name, _ := bucket["name"].(string)
				if (!restricted || slices.Contains(assigned, name)) && a.allowed(policy.StorageList, policy.BucketResource(name)) {
					filtered = append(filtered, bucket)
				}
			}
			writeJSON(w, response.StatusCode, map[string]any{"buckets": filtered})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}
}

// prompts proxies Langfuse prompt management for the console's Prompt
// Library. Reports configured=false honestly instead of inventing data.
func (s *Server) prompts(w http.ResponseWriter, r *http.Request) {
	base := os.Getenv("LANGFUSE_URL")
	public := os.Getenv("LANGFUSE_PUBLIC_KEY")
	secret := os.Getenv("LANGFUSE_SECRET_KEY")
	if base == "" || public == "" || secret == "" {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "items": []any{}})
		return
	}
	request, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimRight(base, "/")+"/api/public/v2/prompts", nil) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
	if err != nil {
		writeError(w, http.StatusBadGateway, "langfuse_unreachable", err.Error())
		return
	}
	request.SetBasicAuth(public, secret)
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
	if err != nil {
		writeError(w, http.StatusBadGateway, "langfuse_unreachable", err.Error())
		return
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, "langfuse_error", response.Status)
		return
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		writeError(w, http.StatusBadGateway, "langfuse_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "items": payload.Data})
}

// digestInterval is how often an open activity stream sends. Tests shorten it.
var digestInterval = 3 * time.Second

// events streams a live state digest as Server-Sent Events so the console
// updates without polling storms. The digest carries enough for the client to
// know *what* changed; panels re-fetch their own data when it does.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, http.StatusInternalServerError, "streaming_unsupported", "response writer cannot stream")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	write := streamSender(w)
	ticker := time.NewTicker(digestInterval)
	defer ticker.Stop()
	send := func() bool {
		// Rebuilt every tick so policy and access changes apply to open streams.
		live, ok := s.liveRequest(r)
		if !ok {
			return false
		}
		digest := s.digestFor(s.authorizerFor(live))
		raw, err := json.Marshal(digest)
		if err != nil {
			return false
		}
		return write(fmt.Sprintf("data: %s\n\n", raw))
	}
	if !send() {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !send() {
				return
			}
		}
	}
}

// digestFor summarizes the mutable state the caller may read; identical
// digests mean no refresh. Counts and timestamps cover only projects,
// agents and features the caller can see, so the stream never reveals
// activity elsewhere. Without the pipelines service, runs cover only what the
// overview's dashboard shows. Agents and models need their own services.
func (s *Server) digestFor(a *authorizer) map[string]any {
	value := a.principal
	allowed := allowedProjectIDs(s.store, value)
	runs := a.visibleRuns(filterRuns(s.store.Runs(), allowed))
	active := 0
	for _, run := range runs {
		if run.Status == "running" || run.Status == "queued" {
			active++
		}
	}
	if !auth.Allowed(value, http.MethodGet, "/api/v1/pipelines/runs") {
		runs = runs[:min(len(runs), dashboardRuns)]
	}
	latestRun := latestTime(runs, func(run api.PipelineRun) time.Time { return run.UpdatedAt })
	var agents []api.Agent
	if auth.Allowed(value, http.MethodGet, "/api/v1/agents") {
		agents = a.visibleAgents(filterAgents(s.store.Agents(), allowed))
	}
	models := 0
	if auth.Allowed(value, http.MethodGet, "/api/v1/models") {
		models = len(a.visibleModels(filterModels(s.store.Models(), allowed)))
	}
	visibleAgents := map[string]bool{}
	for _, agent := range agents {
		visibleAgents[agent.ID] = true
	}
	sessions := slices.DeleteFunc(s.store.AgentSessions(""), func(session api.AgentSession) bool { return !visibleAgents[session.AgentID] })
	latestSession := latestTime(sessions, func(session api.AgentSession) time.Time { return session.UpdatedAt })
	realtimeEvents := 0.0
	if auth.Allowed(value, http.MethodGet, "/api/v1/realtime") {
		s.realtimeMu.RLock()
		for _, stats := range s.realtime {
			if events, ok := stats["events"].(float64); ok {
				realtimeEvents += events
			}
		}
		s.realtimeMu.RUnlock()
	}
	connections, features := 0, 0
	if auth.Allowed(value, http.MethodGet, "/api/v1/connections") {
		connections = len(s.store.Connections())
	}
	if auth.Allowed(value, http.MethodGet, "/api/v1/features") {
		for _, item := range s.store.FeatureViews() {
			if a.allowed(policy.FeatureRead, policy.FeatureResource(item.Name)) {
				features++
			}
		}
	}
	return map[string]any{
		"runs":            len(runs),
		"active_runs":     active,
		"latest_run":      latestRun,
		"sessions":        len(sessions),
		"latest_session":  latestSession,
		"models":          models,
		"agents":          len(agents),
		"connections":     connections,
		"features":        features,
		"realtime_events": realtimeEvents,
	}
}

// latestTime formats the newest time, or returns "" for no items. Compare the
// times themselves: as text, "…:05.6Z" sorts after the later "…:05.61Z".
func latestTime[T any](items []T, at func(T) time.Time) string {
	if len(items) == 0 {
		return ""
	}
	return at(slices.MaxFunc(items, func(a, b T) int { return at(a).Compare(at(b)) })).Format(time.RFC3339Nano)
}

// realtimeStats exposes the live stream-processing statistics reported by the
// realtime consumer service. In-memory by design: these are live gauges, not
// durable state.
func (s *Server) realtimeStats(w http.ResponseWriter, _ *http.Request) {
	s.realtimeMu.RLock()
	defer s.realtimeMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"demos": s.realtime})
}

func (s *Server) reportRealtime(w http.ResponseWriter, r *http.Request) {
	demo := r.PathValue("demo")
	var payload map[string]any
	if err := decode(r, &payload); err != nil {
		writeDecodeError(w, err)
		return
	}
	payload["updated_at"] = time.Now().UTC().Format(time.RFC3339)
	s.realtimeMu.Lock()
	s.realtime[demo] = payload
	s.realtimeMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// openfaas builds the serverless client; nil when the integration is not
// configured. With an error nobody can tell whether it is.
func (s *Server) openfaas() (*integrations.OpenFaaS, error) {
	base := os.Getenv("OPENFAAS_URL")
	password := os.Getenv("OPENFAAS_PASSWORD")
	connection, err := s.activeConnection("openfaas")
	if err != nil {
		return nil, err
	}
	if connection != nil {
		base = connection.Endpoint
		password, err = connectionToken(*connection)
		if err != nil {
			return nil, nil
		}
	}
	if base == "" {
		return nil, nil
	}
	user := os.Getenv("OPENFAAS_USER")
	if user == "" {
		user = "admin"
	}
	client := integrations.NewOpenFaaS(base, user, password)
	return &client, nil
}

// writeNoFunctions answers a request that needs a function engine there is none
// for. A connection that cannot be read is not a missing one.
func writeNoFunctions(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		writeUnavailable(w, "reading the function engine", err)
		return
	}
	writeFunctionsNotConfigured(w, r)
}

func (s *Server) functions(w http.ResponseWriter, r *http.Request) {
	a := s.authorizerFor(r)
	all := s.store.Functions()
	managed := map[string]bool{}
	for _, fn := range all {
		managed[fn.Name] = true
	}
	persisted := slices.DeleteFunc(filterFunctions(all, allowedProjectIDs(s.store, principal(r))), func(item api.Function) bool {
		return !a.allowed(policy.FunctionRead, policy.FunctionResource(item.ProjectID, item.Name))
	})
	if kubernetesMode() {
		s.listKubernetesFunctions(w, r, persisted)
		return
	}
	client, err := s.openfaas()
	if err != nil {
		writeNoFunctions(w, r, err)
		return
	}
	if client == nil {
		writeJSON(w, http.StatusOK, map[string]any{"configured": false, "triggers": functionTriggers(), "items": persisted, "total": len(persisted)})
		return
	}
	live, err := client.ListFunctions(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "openfaas_unreachable", functionProviderMessage("listing functions", err, false))
		return
	}
	byName := make(map[string]integrations.Function, len(live))
	for _, item := range live {
		byName[item.Name] = item
	}
	for i := range persisted {
		if item, ok := byName[persisted[i].Name]; ok {
			persisted[i].Replicas, persisted[i].Status = item.Replicas, "deployed"
			delete(byName, persisted[i].Name)
		} else {
			persisted[i].Status = "missing"
		}
	}
	if privileged(principal(r)) {
		for _, item := range byName {
			if managed[item.Name] || !a.allowed(policy.FunctionRead, policy.FunctionResource("unmanaged", item.Name)) {
				continue
			}
			persisted = append(persisted, api.Function{Name: item.Name, Image: item.Image, Replicas: item.Replicas, Status: "unmanaged"})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "triggers": functionTriggers(), "items": persisted, "total": len(persisted)})
}

// functionSetupSteps tell an administrator how to make functions run.
var functionSetupSteps = []string{
	"On the Platform page, add an OpenFaaS connection and select Test.",
	"Select Use for new operations on it. Setting OPENFAAS_URL on the gateway works as well.",
}

func writeFunctionsNotConfigured(w http.ResponseWriter, r *http.Request) {
	writeNotConfigured(w, r, "Functions need OpenFaaS, and this install has no OpenFaaS connection in use.", "OPENFAAS_URL is not set either.", functionSetupSteps)
}

func (s *Server) deployFunction(w http.ResponseWriter, r *http.Request) {
	var req api.DeployFunctionRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if req.ProjectID == "" && privileged(principal(r)) {
		req.ProjectID = "prj-demo"
	}
	if !projectAllowed(s.store, principal(r), req.ProjectID) {
		writeError(w, http.StatusForbidden, "access_denied", "project is not assigned to this user")
		return
	}
	// Check the project before any workload exists: a failed registry write
	// after the provider call would leave an unregistered workload behind.
	if _, err := s.store.Project(req.ProjectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "project not found")
		} else {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "could not check the project")
		}
		return
	}
	if err := store.ValidateFunctionRequest(req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.requireResource(w, r, policy.FunctionDeploy, policy.FunctionResource(req.ProjectID, req.Name)) {
		return
	}
	client, err := s.openfaas()
	if client == nil && !kubernetesMode() {
		writeNoFunctions(w, r, err)
		return
	}
	if err := enforceFunctionResources(s.store, principal(r), req); err != nil {
		writeOverGrant(w, "resource_not_provisioned", err)
		return
	}
	// Refuse another project's name before taking the write lock, so a
	// caller cannot hold the lock to disrupt the owner. Quota comes first,
	// as below, so a caller at quota cannot tell whether a name is taken.
	if owner, err := s.store.Function(req.Name); err == nil && owner.ProjectID != req.ProjectID {
		if err := enforceFunctionQuota(s.store, principal(r)); err != nil {
			writeOverGrant(w, "quota_exceeded", err)
			return
		}
		writeNameTaken(w, errNameTaken, req.Name)
		return
	}
	// Serialize same-name mutations within the single-operator gateway.
	// Ownership is checked again under the lock.
	if _, busy := s.functionWrites.LoadOrStore(req.Name, struct{}{}); busy {
		writeNameTaken(w, errNameTaken, req.Name)
		return
	}
	defer s.functionWrites.Delete(req.Name)
	existing, err := s.store.Function(req.Name)
	isNew := errors.Is(err, store.ErrNotFound)
	if err != nil && !isNew {
		writeNameTaken(w, err, req.Name)
		return
	}
	if isNew || existing.ProjectID != req.ProjectID {
		if err := enforceFunctionQuota(s.store, principal(r)); err != nil {
			writeOverGrant(w, "quota_exceeded", err)
			return
		}
	}
	if !isNew && existing.ProjectID != req.ProjectID {
		writeNameTaken(w, errNameTaken, req.Name)
		return
	}
	if kubernetesMode() {
		s.deployKubernetesFunction(w, r, req, isNew)
		return
	}
	// OpenFaaS PUT can also replace a function outside the registry. Only
	// operators with a grant on both resources may adopt such a function.
	if isNew {
		live, err := client.ListFunctions(r.Context())
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "could not check workload names")
			return
		}
		for _, fn := range live {
			if fn.Name != req.Name {
				continue
			}
			if !privileged(principal(r)) {
				writeNameTaken(w, errNameTaken, req.Name)
				return
			}
			if !s.requireResource(w, r, policy.FunctionDeploy, policy.FunctionResource("unmanaged", req.Name)) {
				return
			}
			break
		}
	}
	limits, requests := map[string]string{}, map[string]string{}
	if req.CPU != "" {
		limits["cpu"], requests["cpu"] = req.CPU, req.CPU
	}
	if req.Memory != "" {
		limits["memory"], requests["memory"] = req.Memory, req.Memory
	}
	deployment := integrations.Function{Name: req.Name, Image: req.Image, EnvVars: req.EnvVars, Labels: req.Labels, Annotations: req.Annotations, Limits: limits, Requests: requests}
	if !s.beginDeployment(w, req) {
		return
	}
	if err := client.DeployFunction(r.Context(), deployment); err != nil {
		writeError(w, http.StatusBadGateway, "deploy_failed", functionProviderMessage("deploy", err, false))
		return
	}
	item, err := s.store.UpsertFunction(req, principal(r).Subject, actor(r))
	writeMutation(w, item, err, http.StatusAccepted)
}

func (s *Server) deleteFunction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	// Authorize before taking the write lock, so only callers who may delete
	// this function can contend for it, then recheck under the lock.
	if _, ok := s.requireFunction(w, r, policy.FunctionDelete); !ok {
		return
	}
	if _, busy := s.functionWrites.LoadOrStore(name, struct{}{}); busy {
		writeNameTaken(w, errNameTaken, name)
		return
	}
	defer s.functionWrites.Delete(name)
	project, ok := s.requireFunction(w, r, policy.FunctionDelete)
	if !ok {
		return
	}
	if kubernetesMode() {
		if !s.deleteKubernetesFunction(w, r, name, project) {
			return
		}
	} else {
		client, err := s.openfaas()
		if client == nil {
			writeNoFunctions(w, r, err)
			return
		}
		if err := client.DeleteFunction(r.Context(), name); err != nil {
			writeError(w, http.StatusBadGateway, "delete_failed", functionProviderMessage("delete", err, false))
			return
		}
	}
	if err := s.store.DeleteFunction(name, actor(r)); err != nil {
		writeMutation(w, struct{}{}, err, http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) invokeFunction(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireFunction(w, r, policy.FunctionInvoke)
	if !ok {
		return
	}
	client, err := s.functionRuntime(project)
	if client == nil {
		writeNoFunctions(w, r, err)
		return
	}

	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	result, err := client.Invoke(r.Context(), r.PathValue("name"), payload)
	if err != nil {
		writeError(w, http.StatusBadGateway, "invoke_failed", functionProviderMessage("invoke", err, true))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(result) // #nosec G705 -- served as application/json with nosniff
}

func (s *Server) invokeFunctionAsync(w http.ResponseWriter, r *http.Request) {
	project, ok := s.requireFunction(w, r, policy.FunctionInvoke)
	if !ok {
		return
	}
	runtime, err := s.functionRuntime(project)
	if runtime == nil {
		writeNoFunctions(w, r, err)
		return
	}

	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	client, ok := runtime.(*integrations.OpenFaaS)
	if !ok {
		s.invokeKubernetesFunctionAsync(w, runtime, r.PathValue("name"), payload)
		return
	}
	callID, err := client.InvokeAsync(r.Context(), r.PathValue("name"), payload)
	if err != nil {
		writeError(w, http.StatusBadGateway, "invoke_failed", functionProviderMessage("invoke", err, true))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "call_id": callID})
}

func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	items := filterModels(s.store.Models(), allowedProjectIDs(s.store, principal(r)))
	a := s.authorizerFor(r)
	items = slices.DeleteFunc(items, func(item api.Model) bool {
		return !a.allowed(policy.ModelRead, policy.ModelResource(item.ProjectID, item.ID))
	})
	if refreshed, err := s.refreshModelDeployments(r.Context(), items); err != nil {
		// The registry stays readable; the deployment column keeps the last
		// recorded status.
		log.Printf("refresh model deployment status: %v", err)
	} else {
		items = refreshed
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": len(items), "canary_split": kubernetesMode(),
	})
}

func (s *Server) registerModel(w http.ResponseWriter, r *http.Request) {
	var req api.RegisterModelRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if !projectAllowed(s.store, principal(r), req.ProjectID) {
		writeError(w, http.StatusForbidden, "access_denied", "project is not assigned to this user")
		return
	}
	if !s.requireResource(w, r, policy.ModelRegister, policy.ModelResource(strings.TrimSpace(req.ProjectID), "*")) {
		return
	}
	item, err := s.store.RegisterModel(req, actor(r))
	writeMutation(w, item, err, http.StatusCreated)
}

func (s *Server) promoteModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireModel(w, r, policy.ModelPromote) {
		return
	}
	var req api.PromoteModelRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.store.PromoteModel(r.PathValue("id"), req.Stage, actor(r))
	writeMutation(w, item, err, http.StatusOK)
}
func (s *Server) deployModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireModel(w, r, policy.ModelDeploy) {
		return
	}
	var req api.DeployModelRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	// On Kubernetes the deployment is a KiongaModelDeployment and stays
	// pending until the operator reports the InferenceService Ready.
	if kubernetesMode() {
		s.deployKubernetesModel(w, r, r.PathValue("id"), req.CanaryWeight)
		return
	}
	// On Compose a serving manager must start the model server. Without one
	// nothing would run, so fail closed before recording anything.
	managerURL := os.Getenv("SERVING_MANAGER_URL")
	if managerURL == "" {
		writeNotConfigured(w, r, "Model serving is not configured, so Deploy cannot start a model server.", "SERVING_MANAGER_URL is not set.", modelServingSteps)
		return
	}
	item, err := s.store.DeployModel(r.PathValue("id"), req.CanaryWeight, actor(r))
	if err != nil {
		writeMutation(w, item, err, http.StatusAccepted)
		return
	}
	// The serving manager answers once the model server is ready, which
	// can take longer than the listener's 30s write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(servingRequestTimeout() + 10*time.Second))
	endpoint, deployErr := s.requestServing(r, managerURL, item)
	if deployErr != nil {
		_, _ = s.store.SetModelEndpoint(item.ID, "", "failed", deployErr.Error())
		writeError(w, http.StatusBadGateway, "serving_failed", deployErr.Error())
		return
	}
	if endpoint == "" {
		_, _ = s.store.SetModelEndpoint(item.ID, "", "failed", "the serving manager returned no endpoint")
		writeError(w, http.StatusBadGateway, "serving_failed", "the serving manager returned no endpoint")
		return
	}
	// Keep existing API clients' recorded weights, but make the replacement
	// explicit on both the deployment response and subsequent status reads.
	message := ""
	if item.CanaryWeight > 0 && item.CanaryWeight < 100 {
		message = "Canary weight recorded only. Bundled serving replaces the server for this model name and does not split traffic."
	}
	item, err = s.store.SetModelEndpoint(item.ID, endpoint, "serving", message)
	writeMutation(w, item, err, http.StatusAccepted)
}

// defaultServingRequestTimeout stays above the serving manager's own
// readiness wait (SERVE_READY_TIMEOUT_SECONDS, default 80), so the manager,
// not the gateway, reports a model server that never became ready.
const defaultServingRequestTimeout = 90 * time.Second

// servingRequestTimeout is KIONGA_SERVING_REQUEST_TIMEOUT_SECONDS, the
// gateway's wait for the serving manager. Keep it above the manager's
// SERVE_READY_TIMEOUT_SECONDS; invalid values fall back to 90s.
func servingRequestTimeout() time.Duration {
	raw := strings.TrimSpace(os.Getenv("KIONGA_SERVING_REQUEST_TIMEOUT_SECONDS"))
	if raw == "" {
		return defaultServingRequestTimeout
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 1 || seconds > 3600 {
		log.Printf("KIONGA_SERVING_REQUEST_TIMEOUT_SECONDS=%q is not 1-3600 seconds; using %s", raw, defaultServingRequestTimeout)
		return defaultServingRequestTimeout
	}
	return time.Duration(seconds) * time.Second
}

func (s *Server) requestServing(r *http.Request, managerURL string, model api.Model) (string, error) {
	body, _ := json.Marshal(struct {
		Name         string `json:"name"`
		ArtifactURI  string `json:"artifact_uri"`
		ServingImage string `json:"serving_image,omitempty"`
	}{Name: model.Name, ArtifactURI: model.ArtifactURI, ServingImage: model.ServingImage})
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(managerURL, "/")+"/deployments", bytes.NewReader(body)) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	if token := os.Getenv("KIONGA_INTERNAL_TOKEN"); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: servingRequestTimeout()}
	response, err := client.Do(request) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
		return "", errors.New("serving manager: " + strings.TrimSpace(string(raw)))
	}
	var payload struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		return "", err
	}
	return payload.Endpoint, nil
}

func (s *Server) rollbackModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireModel(w, r, policy.ModelDeploy) {
		return
	}
	if kubernetesMode() {
		model, _ := findModel(s.store.Models(), r.PathValue("id"))
		if model.PreviousStage == "" {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "no previous stage is available")
			return
		}
		if status, message := s.rollbackKubernetesModel(r.Context(), model); status != 0 {
			writeError(w, status, "rollback_failed", message)
			return
		}
		item, err := s.store.RollbackModel(model.ID, actor(r))
		if err == nil {
			item, err = s.store.SetModelEndpoint(item.ID, "", "rolled_back", "")
		}
		writeMutation(w, item, err, http.StatusOK)
		return
	}
	item, err := s.store.RollbackModel(r.PathValue("id"), actor(r))
	if err == nil && os.Getenv("SERVING_MANAGER_URL") != "" {
		// Best effort: remove the serving container for the rolled-back model.
		managerURL := strings.TrimRight(os.Getenv("SERVING_MANAGER_URL"), "/")
		request, buildErr := http.NewRequestWithContext(r.Context(), http.MethodDelete, managerURL+"/deployments/"+url.PathEscape(item.Name), nil) // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
		if buildErr == nil {
			if token := os.Getenv("KIONGA_INTERNAL_TOKEN"); token != "" {
				request.Header.Set("Authorization", "Bearer "+token)
			}
			client := &http.Client{Timeout: 30 * time.Second}
			if response, doErr := client.Do(request); doErr == nil { // #nosec G704 -- host is operator config (STORAGE_PROXY_URL, LANGFUSE_URL, SERVING_MANAGER_URL); paths are fixed or escaped
				_ = response.Body.Close()
			} else {
				log.Printf("serving rollback undeploy failed for %s: %v", item.Name, doErr)
			}
		}
	}
	writeMutation(w, item, err, http.StatusOK)
}

// predictModel proxies a console test request to the model's live serving
// endpoint (mlflow serve /invocations contract).
func (s *Server) predictModel(w http.ResponseWriter, r *http.Request) {
	if !s.requireModel(w, r, policy.ModelPredict) {
		return
	}
	var model *api.Model
	for _, item := range s.store.Models() {
		if item.ID == r.PathValue("id") {
			value := item
			model = &value
			break
		}
	}
	if model == nil {
		writeError(w, http.StatusNotFound, "not_found", "model not found")
		return
	}
	endpoint, version, err := s.modelTarget(r.Context(), r, *model)
	if err != nil {
		writeError(w, http.StatusBadGateway, "kubernetes_unavailable", err.Error())
		return
	}
	if endpoint == "" || !strings.HasPrefix(endpoint, "http") {
		writeError(w, http.StatusConflict, "not_serving", "model has no live serving endpoint")
		return
	}
	if version != model.Version {
		// The router can select the other version of a Kubernetes deployment.
		var selected string
		for _, item := range s.store.Models() {
			if item.ProjectID == model.ProjectID && item.Name == model.Name && item.Version == version {
				selected = item.ID
				break
			}
		}
		if selected == "" {
			writeError(w, 409, "unknown_version", "The routed model version is absent from the registry.")
			return
		}
		if !s.requireResource(w, r, policy.ModelPredict, policy.ModelResource(model.ProjectID, selected)) {
			return
		}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	proxyPrediction(w, r, endpoint, version, body)
}

func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	items := filterAgents(s.store.Agents(), allowedProjectIDs(s.store, principal(r)))
	a := s.authorizerFor(r)
	items = slices.DeleteFunc(items, func(item api.Agent) bool {
		return !a.allowed(policy.AgentRead, policy.AgentResource(item.ProjectID, item.ID))
	})
	enrichAgentRuntimeReadiness(r.Context(), items)
	writeJSON(w, http.StatusOK, struct {
		api.Page[api.Agent]
		Deployment agentDeployment `json:"deployment"`
	}{api.Page[api.Agent]{Items: items, Total: len(items)}, agentDeployments(r)})
}

func (s *Server) deployAgent(w http.ResponseWriter, r *http.Request) {
	var req api.DeployAgentRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if !projectAllowed(s.store, principal(r), req.ProjectID) {
		writeError(w, http.StatusForbidden, "access_denied", "project is not assigned to this user")
		return
	}
	if !s.requireResource(w, r, policy.AgentDeploy, policy.AgentResource(strings.TrimSpace(req.ProjectID), "*")) {
		return
	}
	// Without a runtime the record would stay pending for good.
	if agentDeploymentMode() == agentsNotDeployable {
		writeNotConfigured(w, r, agentsNotSetUp, "", agentDeploymentSteps)
		return
	}
	if err := store.NormalizeAgentRequest(&req); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", err.Error())
		return
	}
	availableTools := make(map[string]bool, len(s.store.Tools()))
	for _, tool := range s.store.Tools() {
		availableTools[tool.Name] = true
	}
	for _, tool := range req.Tools {
		if !availableTools[tool] {
			writeError(w, http.StatusUnprocessableEntity, "validation_error", "agent references an unregistered tool: "+tool)
			return
		}
	}
	req.OwnerSubject = principal(r).Subject
	if err := enforceAgentResources(s.store, principal(r), req); err != nil {
		writeOverGrant(w, "resource_not_provisioned", err)
		return
	}
	item, err := s.store.DeployAgent(req, actor(r))
	writeMutation(w, item, err, http.StatusAccepted)
}

func (s *Server) agentTraffic(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgent(w, r, policy.AgentTraffic) {
		return
	}
	var req api.TrafficRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.store.SetAgentTraffic(r.PathValue("id"), req.CanaryWeight, actor(r))
	item.FlowJSON = ""
	writeMutation(w, item, err, http.StatusOK)
}

// agentRuntimeEndpoint keeps Compose's shared runtime override. On
// Kubernetes it is the agent's status.url, which the operator points at the
// KEDA HTTP interceptor (through an ExternalName Service) when the agent
// scales on requests: calling the agent's own Service would bypass the
// interceptor and the agent would never scale on load. Before the operator
// has published status.url it falls back to the ID-derived Service.
func agentRuntimeEndpoint(ctx context.Context, agentID string) string {
	return agentRuntimeEndpoints(ctx, []string{agentID})[agentID]
}

// agentRuntimeEndpoints resolves several agents with one list call.
func agentRuntimeEndpoints(ctx context.Context, agentIDs []string) map[string]string {
	endpoints := make(map[string]string, len(agentIDs))
	if override := strings.TrimSpace(os.Getenv("AGENT_RUNTIME_URL")); override != "" {
		for _, id := range agentIDs {
			endpoints[id] = strings.TrimRight(override, "/")
		}
		return endpoints
	}
	namespace := agentNamespace()
	for _, id := range agentIDs {
		endpoints[id] = fmt.Sprintf("http://%s.%s.svc", api.AgentDNSName(id), namespace)
	}
	if !kubernetesMode() || len(agentIDs) == 0 {
		return endpoints
	}
	access, err := kubeAccessFactory()
	if err != nil {
		return endpoints
	}
	resources := access.dynamic.Resource(agentIdentityResource).Namespace(namespace)
	published := map[string]string{}
	if len(agentIDs) == 1 {
		if object, getErr := resources.Get(ctx, api.AgentDNSName(agentIDs[0]), metav1.GetOptions{}); getErr == nil {
			published[object.GetName()], _, _ = unstructured.NestedString(object.Object, "status", "url")
		}
	} else if list, listErr := resources.List(ctx, metav1.ListOptions{}); listErr == nil {
		for i := range list.Items {
			published[list.Items[i].GetName()], _, _ = unstructured.NestedString(list.Items[i].Object, "status", "url")
		}
	}
	for _, id := range agentIDs {
		if value := published[api.AgentDNSName(id)]; value != "" {
			if parsed, parseErr := url.Parse(value); parseErr == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil {
				endpoints[id] = strings.TrimRight(parsed.String(), "/")
			}
		}
	}
	return endpoints
}

func agentNamespace() string {
	if namespace := strings.TrimSpace(os.Getenv("KIONGA_AGENT_NAMESPACE")); namespace != "" {
		return namespace
	}
	return "default"
}

func setAgentRuntimeHeaders(request *http.Request, agent *api.Agent) {
	request.Header.Set("X-Kionga-Graph-Module", agent.GraphModule)
	request.Header.Set("X-Kionga-Agent-ID", agent.ID)
	request.Header.Set("X-Kionga-Agent-Name", agent.Name)
}

func agentRuntimeReady(ctx context.Context, runtime string, agent *api.Agent, timeout time.Duration) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, runtime+"/healthz", nil)
	if err != nil {
		return err
	}
	setAgentRuntimeHeaders(request, agent)
	client := &http.Client{Timeout: timeout}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("health probe returned %d", response.StatusCode)
	}
	return nil
}

// enrichAgentRuntimeReadiness turns persisted deployment intent into a live
// list view. A small worker pool prevents large tenants from spawning an
// unbounded number of sockets, while a request-wide deadline caps list
// latency even when several runtimes are unavailable.
func enrichAgentRuntimeReadiness(parent context.Context, agents []api.Agent) {
	if len(agents) == 0 {
		return
	}
	ids := make([]string, len(agents))
	for index := range agents {
		ids[index] = agents[index].ID
	}
	endpoints := agentRuntimeEndpoints(parent, ids)
	for index := range agents {
		agents[index].EndpointURL = endpoints[agents[index].ID]
		agents[index].Status = "pending"
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	workerCount := min(len(agents), 8)
	jobs := make(chan int)
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for index := range jobs {
				if agentRuntimeReady(ctx, agents[index].EndpointURL, &agents[index], 1500*time.Millisecond) == nil {
					agents[index].Status = "ready"
				}
			}
		}()
	}
	for index := range agents {
		jobs <- index
	}
	close(jobs)
	workers.Wait()
}

// invokeAgent proxies a test-console or SDK turn to the selected runtime,
// after a bounded health probe prevents traffic from reaching unavailable pods.
func (s *Server) invokeAgent(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgent(w, r, policy.AgentInvoke) {
		return
	}
	agentID := r.PathValue("id")
	var agent *api.Agent
	for _, item := range s.store.Agents() {
		if item.ID == agentID {
			value := item
			agent = &value
			break
		}
	}
	if agent == nil {
		writeError(w, http.StatusNotFound, "not_found", "agent not found")
		return
	}
	var req api.InvokeAgentRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		writeError(w, http.StatusUnprocessableEntity, "validation_error", "message is required")
		return
	}
	runtime := agentRuntimeEndpoint(r.Context(), agent.ID)
	if err := agentRuntimeReady(r.Context(), runtime, agent, 3*time.Second); err != nil {
		writeError(w, http.StatusServiceUnavailable, "agent_not_ready", "agent runtime is not ready")
		return
	}
	body, _ := json.Marshal(req)
	request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, runtime+"/invoke", bytes.NewReader(body))
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime_unreachable", err.Error())
		return
	}
	request.Header.Set("Content-Type", "application/json")
	setAgentRuntimeHeaders(request, agent)
	token, err := agentRuntimeToken(r.Context(), agent.ID)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_auth_unavailable", "agent runtime credential is unavailable")
		return
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("X-Kionga-User-ID", principal(r).Subject)
	client := &http.Client{Timeout: 120 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime_unreachable", err.Error())
		return
	}
	defer func() { _ = response.Body.Close() }()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

func (s *Server) agentSessions(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgent(w, r, policy.AgentRead) {
		return
	}
	items := s.store.AgentSessions(r.PathValue("id"))
	writeJSON(w, http.StatusOK, api.Page[api.AgentSession]{Items: items, Total: len(items)})
}
func (s *Server) agentTraces(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgent(w, r, policy.AgentRead) {
		return
	}
	items := s.store.AgentTraces(r.PathValue("id"))
	writeJSON(w, http.StatusOK, api.Page[api.AgentTrace]{Items: items, Total: len(items)})
}
func (s *Server) agentUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgent(w, r, policy.AgentRead) {
		return
	}
	sessions := s.store.AgentSessions(r.PathValue("id"))
	usage := api.AgentUsage{Sessions: len(sessions)}
	for _, session := range sessions {
		if session.Status == "running" {
			usage.Active++
		}
		usage.InputTokens += session.InputTokens
		usage.OutputTokens += session.OutputTokens
		usage.CostUSD += session.CostUSD
	}
	writeJSON(w, http.StatusOK, usage)
}
func (s *Server) recordTrace(w http.ResponseWriter, r *http.Request) {
	var req api.RecordTraceRequest
	if err := decodeOpen(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.store.RecordTrace(req)
	writeMutation(w, item, err, http.StatusCreated)
}

func (s *Server) tools(w http.ResponseWriter, _ *http.Request) {
	items := s.store.Tools()
	writeJSON(w, http.StatusOK, api.Page[api.Tool]{Items: items, Total: len(items)})
}

func (s *Server) registerTool(w http.ResponseWriter, r *http.Request) {
	var req api.RegisterToolRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.store.RegisterTool(req, actor(r))
	writeMutation(w, item, err, http.StatusCreated)
}

func (s *Server) connections(w http.ResponseWriter, _ *http.Request) {
	items := []connectionView{}
	for _, item := range s.store.Connections() {
		items = append(items, viewConnection(item))
	}
	writeJSON(w, http.StatusOK, api.Page[connectionView]{Items: items, Total: len(items)})
}

func (s *Server) createConnection(w http.ResponseWriter, r *http.Request) {
	var req api.CreateConnectionRequest
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if decision := s.authorize(r, policy.InfraProvision, policy.ConnectionResource("*")); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	if message := connectionSecretIssue(req); message != "" {
		writeError(w, http.StatusUnprocessableEntity, "invalid_request", message)
		return
	}
	item, err := s.store.CreateConnection(req, actor(r))
	writeMutation(w, viewConnection(item), err, http.StatusCreated)
}
func (s *Server) testConnection(w http.ResponseWriter, r *http.Request) {
	var connection *api.Connection
	for _, item := range s.store.Connections() {
		if item.ID == r.PathValue("id") {
			value := item
			connection = &value
			break
		}
	}
	if connection == nil {
		writeError(w, http.StatusNotFound, "not_found", "connection not found")
		return
	}
	if decision := s.authorize(r, policy.InfraProvision, policy.ConnectionResource(connection.ID)); !decision.Allowed {
		writeDenied(w, decision)
		return
	}
	status, message := "healthy", "Connection succeeded"
	if checkErr := checkConnection(r, *connection); checkErr != nil {
		status, message = "unhealthy", checkErr.Error()
	}
	// The result describes the target that was checked: the store refuses to
	// record it for a connection that was edited meanwhile.
	item, updateErr := s.store.RecordConnectionCheck(*connection, status, message, actor(r))
	if errors.Is(updateErr, store.ErrConnectionChanged) {
		writeError(w, http.StatusConflict, "connection_changed", updateErr.Error())
		return
	}
	writeMutation(w, viewConnection(item), updateErr, http.StatusOK)
}

func (s *Server) audit(w http.ResponseWriter, r *http.Request) {
	items := s.ownerLabelsFor(r).audit(s.store.Audit())
	writeJSON(w, http.StatusOK, api.Page[api.AuditEvent]{Items: items, Total: len(items)})
}

func writeMutation[T any](w http.ResponseWriter, value T, err error, success int) {
	if err == nil {
		writeJSON(w, success, value)
		return
	}
	if errors.Is(err, store.ErrUnavailable) {
		writeUnavailable(w, "changing a record", err)
		return
	}
	status, code := http.StatusUnprocessableEntity, "validation_error"
	if errors.Is(err, store.ErrNotFound) {
		status, code = http.StatusNotFound, "not_found"
	}
	if errors.Is(err, store.ErrConflict) {
		status, code = http.StatusConflict, "conflict"
	}
	writeError(w, status, code, err.Error())
}

func actor(r *http.Request) string {
	if principal, ok := auth.PrincipalFrom(r.Context()); ok {
		if principal.Email != "" {
			return principal.Email
		}
		return principal.Subject
	}
	if value := strings.TrimSpace(r.Header.Get("X-Kionga-Actor")); value != "" {
		return value
	}
	return "anonymous"
}

func decode(r *http.Request, target any) error {
	if err := requireJSON(r); err != nil {
		return err
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// decodeOpen is decode for the open ingest contracts (contracts
// ingest/step-report.v1 and ingest/trace.v1, see contracts docs/compatibility.md):
// unknown fields are ignored so a newer producer can talk to an older gateway,
// and known fields stay typed. Use decode for everything a user or the console
// authors.
func decodeOpen(r *http.Request, target any) error {
	if err := requireJSON(r); err != nil {
		return err
	}
	return json.NewDecoder(r.Body).Decode(target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, api.APIError{Error: code, Message: message})
}

// writeUnavailable answers a request that failed because the platform's own
// records could not be read or written, so the caller may try again. The cause
// can name hosts and tables: it goes to the log, never to the caller.
func writeUnavailable(w http.ResponseWriter, what string, err error) {
	log.Printf("%s failed: %q", what, err.Error())
	w.Header().Set("Cache-Control", "no-store")
	writeError(w, http.StatusServiceUnavailable, "unavailable", "The platform could not read or save its records. Try again.")
}

// securityHeaders applies the browser hardening every response needs:
// no MIME sniffing (function output and logs are served as JSON), no
// cross-origin framing of the console, and no full URLs in Referer. Proxied
// workspaces set their own frame-ancestors policy, so they are left alone.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		if !strings.HasPrefix(r.URL.Path, "/workspaces/") {
			header.Set("X-Frame-Options", "SAMEORIGIN")
		}
		next.ServeHTTP(w, r)
	})
}

// cors reflects the configured origin. KIONGA_ALLOWED_ORIGIN pins the
// console origin in public deployments; unset means local development where
// any origin is fine.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := os.Getenv("KIONGA_ALLOWED_ORIGIN")
		if origin == "" {
			origin = "*"
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		if origin != "*" {
			w.Header().Set("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		category := requestCategory(r.URL.Path)
		requestCount.WithLabelValues(r.Method, category).Inc()
		requestDuration.WithLabelValues(category).Observe(time.Since(start).Seconds())
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// %q keeps a decoded %0a in the path from forging a log line.
			log.Printf("method=%s path=%q duration=%s", r.Method, r.URL.Path, time.Since(start))
		}
	})
}
