package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/auth"
	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/pipelinespec"
	"github.com/kiongahq/platform/internal/policy"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

func init() {
	registerRoutes(func(s *Server, mux *http.ServeMux) {
		mux.HandleFunc("POST /api/v1/pipelines/preflight", s.preflightRun)
	})
}

// digestImage requires an immutable reference: name@sha256:<64 hex>.
var digestImage = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*@sha256:[a-f0-9]{64}$`)

// PreflightCheck is one rule evaluated before a manual run starts.
type PreflightCheck struct {
	Name    string `json:"name"`
	Status  string `json:"status"` // pass | fail | warn
	Message string `json:"message"`
	Node    string `json:"node,omitempty"`
	Field   string `json:"field,omitempty"`
}

// FieldPolicy explains whether one field may change for a run and why.
type FieldPolicy struct {
	Field      string `json:"field"`
	Node       string `json:"node,omitempty"`
	Default    any    `json:"default"`
	Effective  any    `json:"effective"`
	Overridden bool   `json:"overridden"`
	Locked     bool   `json:"locked"`
	Reason     string `json:"reason,omitempty"`
}

// PreflightResult is returned by POST /pipelines/preflight and used by
// submit, so the console summary and the enforced rules cannot diverge.
type PreflightResult struct {
	Allowed        bool                    `json:"allowed"`
	Checks         []PreflightCheck        `json:"checks"`
	Fields         []FieldPolicy           `json:"fields"`
	Parameters     map[string]any          `json:"parameters"`
	Nodes          []api.PipelineJob       `json:"nodes"`
	ReusedNodes    []string                `json:"reused_nodes,omitempty"`
	PolicyDecision string                  `json:"policy_decision"`
	Definition     *api.PipelineDefinition `json:"definition,omitempty"`
	// unavailable is why a check failed that depends on records which could not
	// be read. The run may well be allowed, so a submission answers 503.
	unavailable error
}

// unread adds a failed check for records that could not be read.
func (r *PreflightResult) unread(name, message string, err error) {
	r.unavailable = err
	r.add(name, "fail", message+" Try again.")
}

func (r *PreflightResult) add(name, status, message string) {
	r.Checks = append(r.Checks, PreflightCheck{Name: name, Status: status, Message: message})
	if status == "fail" {
		r.Allowed = false
	}
}

func allowedRegistries() []string {
	return csvEnv("KIONGA_IMAGE_REGISTRIES")
}

func csvEnv(name string) []string {
	var out []string
	for _, value := range strings.Split(os.Getenv(name), ",") {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// managesConnections reports whether this person may set up platform services.
// Setup steps are shown only to them; others are sent to an administrator.
func managesConnections(value auth.Principal) bool {
	return auth.Allowed(value, http.MethodPost, "/api/v1/connections")
}

// missingEngine says that the runtime a run needs is not configured. Only
// people who may manage connections are told how to configure it.
func missingEngine(principal auth.Principal, runtime string) string {
	manages := managesConnections(principal)
	switch {
	case runtime == "openfaas" && manages:
		return "OpenFaaS is not configured (set OPENFAAS_URL or activate an OpenFaaS connection on the Platform page)."
	case runtime == "openfaas":
		return "OpenFaaS is not configured. Ask an administrator to connect it."
	case manages:
		return "No pipeline engine is configured (set PREFECT_API_URL or activate a Prefect connection on the Platform page)."
	default:
		return "No pipeline engine is configured. Ask an administrator to connect one."
	}
}

// preflight evaluates a submission against the definition's overridable
// fields, image rules, quotas and graph semantics. It never mutates state.
func (s *Server) preflight(a *authorizer, req api.SubmitPipelineRequest) PreflightResult {
	principal := a.principal
	result := PreflightResult{Allowed: true, Parameters: map[string]any{}, PolicyDecision: "role-baseline:" + strings.Join(principal.Roles, ",")}
	if req.ProjectID == "" {
		result.add("project", "fail", "Choose a project.")
		return result
	}
	allowed, err := reachableProjects(context.Background(), s.store, principal)
	if err != nil && !allowed[req.ProjectID] {
		result.unread("project access", "The platform could not read your projects.", err)
		return result
	} else if allowed != nil && !allowed[req.ProjectID] {
		result.add("project access", "fail", "This project is not assigned to you.")
		return result
	}
	// Administrators may open every project, also one that is not there.
	if _, err := s.store.Project(req.ProjectID); errors.Is(err, store.ErrNotFound) {
		result.add("project", "fail", "This project does not exist.")
		return result
	} else if err != nil {
		result.add("project", "fail", "The project could not be read. Try again.")
		return result
	}
	result.add("project access", "pass", "You can open this project.")
	if err := s.enforceRunQuota(principal); errors.Is(err, store.ErrUnavailable) {
		result.unread("concurrent runs", "The platform could not count your active runs.", err)
	} else if err != nil {
		result.add("concurrent runs", "fail", err.Error())
	} else {
		result.add("concurrent runs", "pass", "Within your concurrent run quota.")
	}
	_, engineReady, engineErr := s.activePrefect()
	engineReady = engineReady || (req.DefinitionID != "" && kubernetesExecutorEnabled())
	if req.DefinitionID == "" {
		if engineErr != nil {
			result.unread("engine", unreadEngine, engineErr)
		} else if engineReady {
			result.add("engine", "pass", "The pipeline engine is configured.")
		} else {
			result.add("engine", "fail", missingEngine(principal, "prefect"))
		}
		if req.Overrides != nil {
			result.add("overrides", "fail", "The built-in training pipeline does not accept overrides; define a flow to configure runs.")
		}
		result.add("training data", "warn", "The built-in training pipeline trains on sample data that it generates. It does not read your project's datasets. Define a flow to train on your own data.")
		if len(req.Parameters) > 0 {
			result.add("parameters", "warn", "The built-in training pipeline ignores run parameters. They are only recorded with the run.")
		}
		for key, value := range req.Parameters {
			result.Parameters[key] = value
		}
		return result
	}
	definition, err := s.store.PipelineDefinition(req.DefinitionID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		result.unread("definition", "The platform could not read the flow.", err)
		return result
	} else if err != nil || definition.ProjectID != req.ProjectID {
		result.add("definition", "fail", "The flow does not exist in this project.")
		return result
	}
	result.Definition = &definition
	overridable := api.Overridable{}
	if definition.Overridable != nil {
		overridable = *definition.Overridable
	}
	overrides := api.RunOverrides{}
	if req.Overrides != nil {
		overrides = *req.Overrides
	}

	// Parameters: defaults, then only declared-overridable run values.
	allowedParams := map[string]bool{}
	for _, name := range overridable.Parameters {
		allowedParams[name] = true
	}
	for key, value := range definition.Parameters {
		result.Parameters[key] = value
	}
	requested := map[string]any{}
	for key, value := range req.Parameters {
		requested[key] = value
	}
	for key, value := range overrides.Parameters {
		requested[key] = value
	}
	names := map[string]bool{}
	for key := range definition.Parameters {
		names[key] = true
	}
	for key := range requested {
		names[key] = true
	}
	// Flows that declare no parameters predate parameter contracts: their run
	// parameters pass through unchecked (and are reported as such).
	if len(definition.Parameters) == 0 {
		for key, value := range requested {
			result.Parameters[key] = value
		}
		if len(requested) > 0 {
			result.add("parameters", "warn", "This flow declares no parameters, so run parameters are passed through unchecked. Declare them in spec.parameters to validate and lock them.")
		}
		names = map[string]bool{}
	}
	for _, key := range sortedNames(names) {
		def, hasDefault := definition.Parameters[key]
		value, changed := requested[key]
		field := FieldPolicy{Field: "parameters." + key, Default: def, Effective: def, Locked: !allowedParams[key]}
		if field.Locked {
			field.Reason = "Not listed in spec.overridable.parameters for this flow."
		}
		if changed && fmt.Sprint(value) != fmt.Sprint(def) {
			switch {
			case !hasDefault:
				result.Checks = append(result.Checks, PreflightCheck{Name: "parameters", Status: "fail", Field: field.Field, Message: fmt.Sprintf("Parameter %q is not declared by this flow.", key)})
				result.Allowed = false
			case field.Locked:
				result.Checks = append(result.Checks, PreflightCheck{Name: "parameters", Status: "fail", Field: field.Field, Message: fmt.Sprintf("Parameter %q cannot be overridden for this flow.", key)})
				result.Allowed = false
			default:
				field.Effective, field.Overridden = value, true
				result.Parameters[key] = value
			}
		}
		result.Fields = append(result.Fields, field)
	}

	// Node overrides.
	byName := map[string]api.PipelineJob{}
	for _, job := range definition.Jobs {
		byName[job.Name] = job
	}
	fail := func(node, field, message string) {
		result.Checks = append(result.Checks, PreflightCheck{Name: "node overrides", Status: "fail", Node: node, Field: field, Message: message})
		result.Allowed = false
	}
	registries := allowedRegistries()
	for _, name := range sortedNodeNames(overrides.Nodes) {
		override := overrides.Nodes[name]
		job, ok := byName[name]
		if !ok {
			fail(name, "", fmt.Sprintf("Node %q does not exist in this flow.", name))
			continue
		}
		if override.Image != "" && override.Image != job.Image {
			switch {
			case !overridable.Image:
				fail(name, "image", "This flow does not allow image overrides.")
			case job.Kind != "container":
				fail(name, "image", "Only container nodes have images.")
			case !digestImage.MatchString(override.Image):
				fail(name, "image", "Override images must be pinned by digest (name@sha256:…), so the run is reproducible.")
			case len(registries) > 0 && !hasRegistryPrefix(override.Image, registries):
				fail(name, "image", "Image registry is not approved. Approved: "+strings.Join(registries, ", "))
			}
		}
		if override.Resources != nil && !overridable.Resources {
			fail(name, "resources", "This flow does not allow resource overrides.")
		}
		if (override.Retries != nil || override.TimeoutSeconds > 0) && !overridable.Retries && !overridable.Timeout {
			fail(name, "retries", "This flow does not allow retry or timeout overrides.")
		}
		if override.Retries != nil && (*override.Retries < 0 || *override.Retries > pipelinespec.MaxRetries) {
			fail(name, "retries", fmt.Sprintf("Retries must be between 0 and %d.", pipelinespec.MaxRetries))
		}
		if override.TimeoutSeconds > pipelinespec.MaxTimeoutSeconds {
			fail(name, "timeout_seconds", fmt.Sprintf("Timeout cannot exceed %d seconds.", pipelinespec.MaxTimeoutSeconds))
		}
		if len(override.Environment) > 0 {
			fail(name, "environment", "Environment overrides are not supported for manual runs; declare a parameter instead.")
		}
	}
	if overrides.MaxParallelism != 0 {
		switch {
		case !overridable.Parallelism:
			result.add("parallelism", "fail", "This flow does not allow parallelism overrides.")
		case overrides.MaxParallelism < 1 || overrides.MaxParallelism > 64:
			result.add("parallelism", "fail", "Parallelism must be between 1 and 64.")
		}
	}
	if overrides.Priority != "" {
		result.add("priority", "fail", "The configured executor does not support run priorities, so priority cannot be set.")
	}

	// Node selection and rerun-from-failure.
	if len(overrides.SelectedNodes) > 0 || overrides.RerunFromRunID != "" {
		if !overridable.Nodes {
			result.add("node selection", "fail", "This flow does not allow running a subset of nodes.")
		}
	}
	for _, name := range overrides.SelectedNodes {
		if _, ok := byName[name]; !ok {
			result.add("node selection", "fail", fmt.Sprintf("Selected node %q does not exist.", name))
		}
	}
	effective := ApplyNodeOverrides(definition.Jobs, &overrides)
	if overrides.RerunFromRunID != "" {
		// Access is decided for the flow and before the run is read, so that no
		// answer depends on whether a run that the caller may not read exists.
		access := a.check(policy.PipelineRead, definitionResource(definition))
		previous, err := api.PipelineRun{}, error(store.ErrNotFound)
		if access.Allowed {
			previous, err = s.store.Run(overrides.RerunFromRunID)
		}
		switch {
		case access.DecidedBy == decidedUnavailable:
			result.unread("rerun from failure", "The platform could not check your access to the previous run.", errAccessUnread)
		case err != nil && !errors.Is(err, store.ErrNotFound):
			result.unread("rerun from failure", "The platform could not read the previous run.", err)
		// The run can be of another flow, which the caller may not read.
		case err != nil || previous.ProjectID != req.ProjectID || !a.allowed(policy.PipelineRead, runResource(previous)):
			result.add("rerun from failure", "fail", "The previous run was not found in this project.")
		case previous.DefinitionID != definition.ID:
			result.add("rerun from failure", "fail", "The previous run used a different flow.")
		case previous.Status != "failed" && previous.Status != "cancelled":
			result.add("rerun from failure", "fail", "Only failed or cancelled runs can be resumed.")
		default:
			finished, changed, err := s.finishedSteps(previous, effective, result.Parameters)
			var refusal rerunRefusal
			if errors.As(err, &refusal) {
				result.add("rerun from failure", "fail", refusal.Error())
				break
			}
			if err != nil {
				result.unread("rerun from failure", "The platform could not read what the previous run left.", err)
				break
			}
			for name := range finished {
				result.ReusedNodes = append(result.ReusedNodes, name)
			}
			sort.Strings(result.ReusedNodes)
			message := fmt.Sprintf("%d succeeded node(s) are reused from %s; the rest run again.", len(result.ReusedNodes), previous.ID)
			if len(changed) > 0 {
				message += " Changed since that run, themselves or a step before them: " + strings.Join(changed, ", ") + "."
			}
			result.add("rerun from failure", "pass", message)
		}
	}

	result.Nodes = effective
	for _, job := range definition.Jobs {
		if override, ok := overrides.Nodes[job.Name]; ok {
			if override.Image != "" {
				result.Fields = append(result.Fields, FieldPolicy{Field: "image", Node: job.Name, Default: job.Image, Effective: override.Image, Overridden: true, Locked: !overridable.Image, Reason: lockReason(!overridable.Image, "image")})
			}
			if override.Resources != nil {
				result.Fields = append(result.Fields, FieldPolicy{Field: "resources", Node: job.Name, Default: job.Resources, Effective: *override.Resources, Overridden: true, Locked: !overridable.Resources, Reason: lockReason(!overridable.Resources, "resources")})
			}
		}
	}
	if err := enforcePipelineResources(s.store, principal, effective); errors.Is(err, store.ErrUnavailable) {
		result.unread("capacity", "The platform could not read your grant.", err)
	} else if err != nil {
		result.add("capacity", "fail", err.Error())
	} else {
		result.add("capacity", "pass", "The widest parallel stage fits your CPU, memory and GPU grant.")
	}
	var unpinned []string
	for _, job := range effective {
		if job.Kind == "container" && !strings.Contains(job.Image, "@sha256:") {
			unpinned = append(unpinned, job.Name)
		}
	}
	if len(unpinned) > 0 {
		result.add("image pinning", "warn", "Not pinned by digest: "+strings.Join(unpinned, ", ")+". The runner records the digest it actually pulled.")
	} else {
		result.add("image pinning", "pass", "Every container image is pinned by digest.")
	}
	if definition.ExecutionMode == "functions" {
		missing, err := s.unownedFunctions(definition.ProjectID, effective)
		switch {
		case err != nil:
			log.Printf("preflight: checking function owners for %s failed: %v", definition.ID, err)
			result.unread("functions", "The platform could not check which project owns each function.", err)
		case len(missing) > 0:
			result.add("functions", "fail", "Not deployed in this project: "+strings.Join(missing, ", ")+". Deploy them here or update the flow.")
		}
	}
	functions := definition.ExecutionMode == "functions"
	if functions {
		var runtime functionInvoker
		runtime, engineErr = s.functionRuntime(definition.ProjectID)
		engineReady = runtime != nil
	}
	switch {
	case engineErr != nil && !engineReady:
		result.unread("engine", unreadEngine, engineErr)
	case functions && !engineReady:
		result.add("engine", "fail", missingEngine(principal, "openfaas"))
	case !engineReady:
		result.add("engine", "fail", missingEngine(principal, "prefect"))
	default:
		result.add("engine", "pass", "An execution engine is configured for this flow.")
	}
	return result
}

const unreadEngine = "The platform could not read which engine runs this."

func lockReason(locked bool, field string) string {
	if !locked {
		return ""
	}
	return "This flow does not allow " + field + " overrides."
}

// errAccessUnread stands for a decision that a failed read left open. The
// failed read itself is in the log.
var errAccessUnread = errors.New("the caller's access could not be read")

func hasRegistryPrefix(image string, registries []string) bool {
	for _, registry := range registries {
		if strings.HasPrefix(image, strings.TrimSuffix(registry, "/")+"/") {
			return true
		}
	}
	return false
}

func sortedNames(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func sortedNodeNames(nodes map[string]api.NodeOverride) []string {
	out := make([]string, 0, len(nodes))
	for name := range nodes {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (s *Server) preflightRun(w http.ResponseWriter, r *http.Request) {
	var req api.SubmitPipelineRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	a := s.authorizerFor(r)
	result := s.preflight(a, req)
	// The engine is not the business of somebody whom a policy keeps from this run.
	refuse := func(name string, deny *policy.Decision) {
		result.Checks = slices.DeleteFunc(result.Checks, func(check PreflightCheck) bool { return check.Name == "engine" })
		result.add(name, "fail", deny.Reason)
	}
	if deny := a.deniedFunction(req.ProjectID, result.Nodes); deny != nil {
		refuse("function access", deny)
	}
	if result.Checks[0].Status == "fail" {
		// Without the project there is nothing to decide about.
	} else if deny := a.deniedRun(req); deny != nil {
		refuse("pipeline access", deny)
	} else if result.Allowed {
		s.checkRunner(r.Context(), req, &result)
	}
	if result.unavailable != nil {
		log.Printf("preflight failed: %q", result.unavailable.Error())
	}
	result.Definition = nil
	writeJSON(w, http.StatusOK, result)
}

// deniedRun is the first decision that keeps a person from submitting req.
// Submission makes the same checks.
func (a *authorizer) deniedRun(req api.SubmitPipelineRequest) *policy.Decision {
	resource := policy.PipelineResource(req.ProjectID, cmp.Or(req.DefinitionID, req.Name))
	for _, action := range append([]string{policy.PipelineRun}, overrideActions(req.Overrides)...) {
		if decision := a.check(action, resource); !decision.Allowed {
			return &decision
		}
	}
	return nil
}

// runnerCheckTimeout bounds the question to the engine, so a summary never hangs on it.
var runnerCheckTimeout = 3 * time.Second

// checkRunner asks the engine whether a runner is there to do the work. An engine
// that is only configured accepts a run and leaves it waiting. The answer can change
// at any moment, so it warns and never refuses: submission does not ask.
func (s *Server) checkRunner(ctx context.Context, req api.SubmitPipelineRequest, result *PreflightResult) {
	at := slices.IndexFunc(result.Checks, func(check PreflightCheck) bool { return check.Name == "engine" && check.Status == "pass" })
	functions := result.Definition != nil && result.Definition.ExecutionMode == "functions"
	if at < 0 || functions || (req.DefinitionID != "" && kubernetesExecutorEnabled()) || !s.prefectConfigured() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, runnerCheckTimeout)
	defer cancel()
	connected, known, err := s.prefectClient().RunnerConnected(ctx, prefectFlow(req.DefinitionID), "kionga")
	check := &result.Checks[at]
	var refused *integrations.StatusError
	switch {
	case errors.As(err, &refused) && refused.Status == http.StatusNotFound:
		check.Status, check.Message = "warn", "The pipeline engine does not know this kind of run, so the run would fail. Start the pipeline runner, which registers it."
	case err != nil:
		// The engine's error can carry its internal URL; keep it in the log.
		log.Printf("preflight: asking the engine for its runner failed: %v", err)
		check.Status, check.Message = "warn", "The pipeline engine did not answer, so the run may not start. Check the Platform page."
	case !known:
		check.Message = "The pipeline engine is configured. It does not say whether a runner is connected."
	case !connected:
		check.Status, check.Message = "warn", "No pipeline runner is asking for work, so the run would wait until one does. Start the pipeline runner."
	case req.DefinitionID != "":
		check.Message = "A pipeline runner is connected. Whether it can start containers shows only when the run starts."
	default:
		check.Message = "A pipeline runner is connected."
	}
}

// unownedFunctions lists the function jobs whose name the registry does not
// assign to project. Function names are global, so a name saved in a flow can
// later belong to another project or to no project at all. Pipelines only
// ever run functions their own project owns; the message never says who owns
// the name instead.
func (s *Server) unownedFunctions(project string, jobs []api.PipelineJob) ([]string, error) {
	var missing []string
	for _, job := range jobs {
		if job.Kind != "function" {
			continue
		}
		item, err := s.store.Function(job.Function)
		switch {
		case errors.Is(err, store.ErrNotFound):
			missing = append(missing, job.Function)
		case err != nil:
			// Unknown is not the same as unowned: let the caller retry.
			return nil, err
		case item.ProjectID != project:
			missing = append(missing, job.Function)
		}
	}
	return missing, nil
}
