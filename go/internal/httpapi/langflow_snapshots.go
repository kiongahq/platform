package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const langflowSnapshotKind = "langflow_snapshot"
const langflowRouteKind = "langflow_active_deployment"
const maxLangflowFlowBytes = 1 << 20

var langflowFlowID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}$`)
var langflowSnapshotID = regexp.MustCompile(`^lfs-[a-f0-9]{24}$`)

type flowRevision struct {
	Revision int             `json:"revision"`
	Flow     json.RawMessage `json:"flow"`
	SavedAt  time.Time       `json:"saved_at"`
}
type langflowSnapshotRecord struct {
	ID           string          `json:"id"`
	ProjectID    string          `json:"project_id"`
	OwnerSubject string          `json:"owner_subject"`
	WorkspaceID  string          `json:"workspace_id"`
	FlowID       string          `json:"flow_id"`
	Name         string          `json:"name"`
	Revision     int             `json:"revision"`
	Flow         json.RawMessage `json:"flow"`
	History      []flowRevision  `json:"history,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}
type flowSummary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	VersionToken string `json:"version_token,omitempty"`
}
type langflowActiveDeployment struct {
	SnapshotID  string    `json:"snapshot_id"`
	AgentID     string    `json:"agent_id"`
	Revision    int       `json:"revision"`
	ActivatedAt time.Time `json:"activated_at"`
}

func (s *Server) langflowSnapshotSource(r *http.Request) (*workspaceDestination, string, error) {
	id := r.PathValue("id")
	if id == "local" && langflowLocalMode() {
		target, err := workspaceTarget("langflow", r)
		return target, "", err
	}
	_, item, err := s.ownedLangflowWorkspace(r)
	if err != nil {
		return nil, "", err
	}
	disabled, _, _ := unstructured.NestedBool(item.Object, "spec", "disabled")
	if disabled {
		return nil, "", fmt.Errorf("workspace is stopped")
	}
	project, _, _ := unstructured.NestedString(item.Object, "spec", "projectID")
	client, namespace, err := langflowClient()
	if err != nil {
		return nil, "", err
	}
	target, err := discoverWorkspaceNamed(r.Context(), client, namespace, principal(r).Subject, "langflow", item.GetName())
	return target, project, err
}
func langflowLocalMode() bool {
	return strings.TrimSpace(os.Getenv("KIONGA_WORKSPACE_NAMESPACE")) == ""
}
func readLangflowFlow(r *http.Request, target *workspaceDestination, path string) (json.RawMessage, error) {
	ctx := r.Context()
	upstream := strings.TrimRight(target.String(), "/") + path
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil) // #nosec G704 -- target comes from validated operator configuration or KiongaWorkspace discovery; path is fixed or a validated flow ID
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request) // #nosec G704 -- the validated workspace target is internal and redirects are disabled
	if err != nil {
		return nil, fmt.Errorf("Langflow is unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("Langflow returned %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxLangflowFlowBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxLangflowFlowBytes {
		return nil, fmt.Errorf("flow exceeds 1 MiB export limit")
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("Langflow returned invalid JSON")
	}
	return raw, nil
}
func (s *Server) langflowFlows(w http.ResponseWriter, r *http.Request) {
	target, _, err := s.langflowSnapshotSource(r)
	if err != nil {
		writeError(w, 503, "workspace_unavailable", err.Error())
		return
	}
	raw, err := readLangflowFlow(r, target, "/api/v1/flows/?size=100")
	if err != nil {
		writeError(w, 502, "langflow_unavailable", err.Error())
		return
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeError(w, 502, "langflow_unavailable", "Could not decode flow list")
		return
	}
	list := []any{}
	switch value := payload.(type) {
	case []any:
		list = value
	case map[string]any:
		if items, ok := value["items"].([]any); ok {
			list = items
		}
		if items, ok := value["flows"].([]any); ok {
			list = items
		}
	}
	result := []flowSummary{}
	for _, rawItem := range list {
		item, ok := rawItem.(map[string]any)
		if !ok {
			continue
		}
		id, _ := item["id"].(string)
		name, _ := item["name"].(string)
		if !langflowFlowID.MatchString(id) {
			continue
		}
		description, _ := item["description"].(string)
		token, _ := item["version_token"].(string)
		result = append(result, flowSummary{ID: id, Name: name, Description: description, VersionToken: token})
	}
	writeJSON(w, 200, map[string]any{"items": result})
}
func validateLangflowExport(raw json.RawMessage) (string, error) {
	var item map[string]any
	if err := json.Unmarshal(raw, &item); err != nil {
		return "", err
	}
	name, _ := item["name"].(string)
	data, ok := item["data"].(map[string]any)
	if !ok {
		return "", errors.New("flow has no graph data")
	}
	nodes, ok := data["nodes"].([]any)
	if !ok || len(nodes) == 0 || len(nodes) > 200 {
		return "", errors.New("flow must have 1–200 nodes")
	}
	edges, ok := data["edges"].([]any)
	if !ok || len(edges) > 500 {
		return "", errors.New("flow has too many edges")
	}
	if hasEmbeddedSecret(item) {
		return "", errors.New("flow export contains an embedded credential; use managed connections or variables")
	}
	if len(name) > 100 {
		return "", errors.New("flow name is too long")
	}
	return name, nil
}
func hasEmbeddedSecret(value any) bool {
	switch data := value.(type) {
	case map[string]any:
		for key, item := range data {
			normalized := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
			if strings.Contains(normalized, "password") || strings.Contains(normalized, "secret") || strings.Contains(normalized, "api_key") || strings.Contains(normalized, "apikey") || strings.Contains(normalized, "access_token") || strings.Contains(normalized, "refresh_token") || strings.Contains(normalized, "private_key") || strings.Contains(normalized, "authorization") || strings.Contains(normalized, "credential") || normalized == "token" {
				if embeddedSecretValue(item) {
					return true
				}
			}
			if hasEmbeddedSecret(item) {
				return true
			}
		}
	case []any:
		for _, item := range data {
			if hasEmbeddedSecret(item) {
				return true
			}
		}
	}
	return false
}

func embeddedSecretValue(value any) bool {
	switch item := value.(type) {
	case string:
		return item != "" && item != "********" && !strings.HasPrefix(item, "${")
	case map[string]any:
		if nested, exists := item["value"]; exists {
			return embeddedSecretValue(nested)
		}
	}
	return false
}
func snapshotSummary(item langflowSnapshotRecord) map[string]any {
	revisions := []map[string]any{}
	for _, old := range item.History {
		revisions = append(revisions, map[string]any{"revision": old.Revision, "saved_at": old.SavedAt})
	}
	return map[string]any{"id": item.ID, "project_id": item.ProjectID, "workspace_id": item.WorkspaceID, "flow_id": item.FlowID, "owner_subject": item.OwnerSubject, "name": item.Name, "revision": item.Revision, "created_at": item.CreatedAt, "updated_at": item.UpdatedAt, "history": revisions}
}
func (s *Server) routedSnapshotSummary(item langflowSnapshotRecord) map[string]any {
	summary := snapshotSummary(item)
	if active, err := store.GetDoc[langflowActiveDeployment](s.store, langflowRouteKind, item.ID); err == nil {
		summary["active_agent_id"] = active.AgentID
		summary["active_revision"] = active.Revision
		summary["invoke_path"] = "/api/v1/langflow-snapshots/" + item.ID + "/invoke"
	}
	return summary
}
func (s *Server) langflowSnapshots(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	for _, item := range store.ListDocs[langflowSnapshotRecord](s.store, langflowSnapshotKind) {
		if projectAllowed(s.store, principal(r), item.ProjectID) {
			items = append(items, s.routedSnapshotSummary(item))
		}
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (s *Server) langflowSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !langflowSnapshotID.MatchString(id) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	item, err := store.GetDoc[langflowSnapshotRecord](s.store, langflowSnapshotKind, id)
	if err != nil || !projectAllowed(s.store, principal(r), item.ProjectID) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	writeJSON(w, 200, s.routedSnapshotSummary(item))
}

func (s *Server) activateLangflowDeployment(w http.ResponseWriter, r *http.Request) {
	snapshot, err := store.GetDoc[langflowSnapshotRecord](s.store, langflowSnapshotKind, r.PathValue("id"))
	if err != nil || snapshot.OwnerSubject != principal(r).Subject || !projectAllowed(s.store, principal(r), snapshot.ProjectID) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	if !auth.Allowed(principal(r), http.MethodPost, "/api/v1/agents") {
		writeError(w, 403, "access_denied", "Agent deployment service is not assigned")
		return
	}
	var req struct {
		AgentID string `json:"agent_id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	var selected *api.Agent
	for _, item := range s.store.Agents() {
		if item.ID == req.AgentID && item.SnapshotID == snapshot.ID && item.ProjectID == snapshot.ProjectID && item.OwnerSubject == snapshot.OwnerSubject {
			copy := item
			selected = &copy
			break
		}
	}
	if selected == nil {
		writeError(w, 404, "not_found", "snapshot deployment not found")
		return
	}
	if !s.requireResource(w, r, policy.AgentTraffic, policy.AgentResource(selected.ProjectID, selected.ID)) {
		return
	}
	if err := agentRuntimeReady(r.Context(), agentRuntimeEndpoint(r.Context(), selected.ID), selected, 3*time.Second); err != nil {
		writeError(w, 503, "agent_not_ready", "Wait for this deployment to pass its runtime health check")
		return
	}
	route := langflowActiveDeployment{SnapshotID: snapshot.ID, AgentID: selected.ID, Revision: selected.SnapshotRev, ActivatedAt: time.Now().UTC()}
	saved, err := store.UpdateDoc(s.store, langflowRouteKind, snapshot.ID, func(_ langflowActiveDeployment, _ bool) (langflowActiveDeployment, error) {
		return route, nil
	}, "langflow_deployment.activated", actor(r))
	writeMutation(w, saved, err, 200)
}

func (s *Server) invokeActiveLangflowDeployment(w http.ResponseWriter, r *http.Request) {
	snapshot, err := store.GetDoc[langflowSnapshotRecord](s.store, langflowSnapshotKind, r.PathValue("id"))
	if err != nil || !projectAllowed(s.store, principal(r), snapshot.ProjectID) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	if !auth.Allowed(principal(r), http.MethodPost, "/api/v1/agents/example/invoke") {
		writeError(w, 403, "access_denied", "Agent invocation service is not assigned")
		return
	}
	route, err := store.GetDoc[langflowActiveDeployment](s.store, langflowRouteKind, snapshot.ID)
	if err != nil {
		writeError(w, 503, "deployment_inactive", "Activate a ready deployment before invoking this flow")
		return
	}
	r.SetPathValue("id", route.AgentID)
	s.invokeAgent(w, r)
}
func (s *Server) captureLangflowSnapshot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FlowID     string `json:"flow_id"`
		ProjectID  string `json:"project_id"`
		SnapshotID string `json:"snapshot_id"`
		Revision   int    `json:"revision"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	if !langflowFlowID.MatchString(req.FlowID) {
		writeError(w, 422, "validation_error", "Invalid flow ID")
		return
	}
	target, project, err := s.langflowSnapshotSource(r)
	if err != nil {
		writeError(w, 503, "workspace_unavailable", err.Error())
		return
	}
	if project == "" {
		project = req.ProjectID
	}
	if project == "" || !projectAllowed(s.store, principal(r), project) {
		writeError(w, 403, "access_denied", "Project is not assigned to this user")
		return
	}
	if _, err := s.store.Project(project); err != nil {
		writeError(w, 404, "not_found", "Project not found")
		return
	}
	raw, err := readLangflowFlow(r, target, "/api/v1/flows/"+req.FlowID)
	if err != nil {
		writeError(w, 502, "langflow_unavailable", err.Error())
		return
	}
	name, err := validateLangflowExport(raw)
	if err != nil {
		writeError(w, 422, "validation_error", err.Error())
		return
	}
	if req.SnapshotID != "" && !langflowSnapshotID.MatchString(req.SnapshotID) {
		writeError(w, 422, "validation_error", "Invalid snapshot ID")
		return
	}
	id := req.SnapshotID
	if id == "" {
		random := make([]byte, 12)
		if _, err := rand.Read(random); err != nil {
			writeError(w, 500, "internal_error", "Could not create snapshot ID")
			return
		}
		id = "lfs-" + hex.EncodeToString(random)
	}
	now := time.Now().UTC()
	item, err := store.UpdateDoc(s.store, langflowSnapshotKind, id, func(current langflowSnapshotRecord, exists bool) (langflowSnapshotRecord, error) {
		if !exists {
			if req.SnapshotID != "" {
				return current, store.ErrNotFound
			}
			return langflowSnapshotRecord{ID: id, ProjectID: project, WorkspaceID: r.PathValue("id"), OwnerSubject: principal(r).Subject, FlowID: req.FlowID, Name: name, Revision: 1, Flow: raw, CreatedAt: now, UpdatedAt: now}, nil
		}
		if current.ProjectID != project || current.FlowID != req.FlowID || current.WorkspaceID != r.PathValue("id") || current.OwnerSubject != principal(r).Subject || !projectAllowed(s.store, principal(r), current.ProjectID) {
			return current, store.ErrNotFound
		}
		if current.Revision != req.Revision {
			return current, store.ErrConflict
		}
		current.History = append(current.History, flowRevision{Revision: current.Revision, Flow: current.Flow, SavedAt: current.UpdatedAt})
		if len(current.History) > 20 {
			current.History = current.History[len(current.History)-20:]
		}
		current.Flow = raw
		current.Name = name
		current.Revision++
		current.UpdatedAt = now
		return current, nil
	}, "langflow.snapshot_saved", actor(r))
	if errors.Is(err, store.ErrConflict) {
		writeError(w, 409, "revision_conflict", "Snapshot changed elsewhere; reload before saving")
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, 404, "not_found", "Snapshot not found")
		return
	}
	if err != nil {
		writeError(w, 500, "save_failed", "Could not save flow snapshot")
		return
	}
	status := 200
	if req.SnapshotID == "" {
		status = 201
	}
	writeJSON(w, status, snapshotSummary(item))
}

func (s *Server) publishLangflowSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !langflowSnapshotID.MatchString(id) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	snapshot, err := store.GetDoc[langflowSnapshotRecord](s.store, langflowSnapshotKind, id)
	if err != nil || snapshot.OwnerSubject != principal(r).Subject || !projectAllowed(s.store, principal(r), snapshot.ProjectID) {
		writeError(w, 404, "not_found", "snapshot not found")
		return
	}
	if !auth.Allowed(principal(r), http.MethodPost, "/api/v1/agents") {
		writeError(w, 403, "access_denied", "Agent deployment service is not assigned to this user")
		return
	}
	if langflowLocalMode() || os.Getenv("AGENT_RUNTIME_URL") != "" {
		writeError(w, 503, "managed_runtime_unavailable", "Publishing Langflow flows requires a Kubernetes managed agent runtime")
		return
	}
	image := strings.TrimSpace(os.Getenv("KIONGA_LANGFLOW_AGENT_IMAGE"))
	if image == "" {
		writeError(w, 503, "managed_runtime_unavailable", "KIONGA_LANGFLOW_AGENT_IMAGE is not configured")
		return
	}
	var req struct {
		Revision    int                  `json:"revision"`
		Autoscaling api.AgentAutoscaling `json:"autoscaling"`
		Resources   api.AgentResources   `json:"resources"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := decode(r, &req); err != nil {
		writeDecodeError(w, err)
		return
	}
	flow, revision := snapshot.Flow, snapshot.Revision
	if req.Revision != 0 && req.Revision != snapshot.Revision {
		flow = nil
		for _, old := range snapshot.History {
			if old.Revision == req.Revision {
				flow, revision = old.Flow, old.Revision
				break
			}
		}
	}
	if len(flow) == 0 {
		writeError(w, 404, "not_found", "snapshot revision not found")
		return
	}
	if len(flow) > 512*1024 {
		writeError(w, 422, "validation_error", "flow exceeds the 512 KiB managed deployment limit")
		return
	}
	if _, err := validateLangflowExport(flow); err != nil {
		writeError(w, 422, "validation_error", err.Error())
		return
	}
	name := "langflow-" + strings.TrimPrefix(id, "lfs-")
	request := api.DeployAgentRequest{
		ProjectID: snapshot.ProjectID, OwnerSubject: principal(r).Subject,
		Name: name, Version: fmt.Sprintf("r%d", revision), Image: image,
		GraphModule: "agents.langflow_adapter:build_langflow", FlowJSON: string(flow),
		SnapshotID: id, SnapshotRev: revision, Autoscaling: req.Autoscaling, Resources: req.Resources,
	}
	if err := store.NormalizeAgentRequest(&request); err != nil {
		writeError(w, 422, "validation_error", err.Error())
		return
	}
	if err := enforceAgentResources(s.store, principal(r), request); err != nil {
		writeError(w, 403, "resource_not_provisioned", err.Error())
		return
	}
	if !s.requireResource(w, r, policy.AgentDeploy, policy.AgentResource(request.ProjectID, "*")) {
		return
	}
	agent, err := s.store.DeployAgent(request, actor(r))
	if err != nil {
		writeMutation(w, agent, err, 202)
		return
	}
	agent.FlowJSON = ""
	writeJSON(w, 202, agent)
}
