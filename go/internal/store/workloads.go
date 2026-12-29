package store

import (
	"context"
	"errors"
	"github.com/kiongahq/platform/internal/pipelinespec"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kiongahq/platform/pkg/api"
	kvalidation "k8s.io/apimachinery/pkg/util/validation"
)

var (
	resourceQuantity = regexp.MustCompile(`^[1-9][0-9]*(m|Mi|Gi)?$`)
	functionName     = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	agentGraphModule = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*:[A-Za-z_][A-Za-z0-9_]*$`)
	// A name of labels with dots between them. A label has up to 63 characters
	// and no hyphen at its ends. Names in every script are allowed, and the
	// underscores of container names.
	gitHostName  = regexp.MustCompile(`^` + gitHostLabel + `(?:\.` + gitHostLabel + `)*$`)
	gitHostZone  = regexp.MustCompile(`^[A-Za-z0-9._-]*$`)
	agentVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
)

const gitHostLabel = `[\p{L}\p{N}_](?:[\p{L}\p{M}\p{N}_-]{0,61}[\p{L}\p{M}\p{N}_])?`

// AgentLLMBackends is the one list of model backends an agent may use. The
// validation below reads it, and a test compares it with the options the console
// deploy form offers (frontend/features/agents/agentBackends.ts).
var AgentLLMBackends = []string{"mock", "openai", "anthropic", "openai-compatible", "self-hosted"}

// agentLLMBackendList renders the list for the validation error, e.g.
// "mock, openai, anthropic, openai-compatible, or self-hosted".
func agentLLMBackendList() string {
	last := len(AgentLLMBackends) - 1
	return strings.Join(AgentLLMBackends[:last], ", ") + ", or " + AgentLLMBackends[last]
}

// ValidateFunctionRequest applies the portable subset of the OpenFaaS and
// Kubernetes function contracts before anything is sent to the runtime.
func ValidateFunctionRequest(req api.DeployFunctionRequest) error {
	if req.ProjectID == "" || strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Image) == "" {
		return errors.New("project_id, name and image are required")
	}
	if !functionName.MatchString(req.Name) {
		return errors.New("function name must be a lowercase DNS label")
	}
	if req.CPU != "" && !resourceQuantity.MatchString(req.CPU) {
		return errors.New("CPU must be a quantity such as 500m or 2")
	}
	if req.Memory != "" && !resourceQuantity.MatchString(req.Memory) {
		return errors.New("memory must be a quantity such as 512Mi or 2Gi")
	}
	if req.Replicas != nil {
		if req.Replicas.Min < 0 || req.Replicas.Max < 1 || req.Replicas.Max > api.MaxWorkloadReplicas || req.Replicas.Max < req.Replicas.Min {
			return errors.New("replicas must satisfy 0 <= min <= max <= 100 and max >= 1")
		}
	}
	if req.Scaling != nil {
		scaling := *req.Scaling
		if err := api.NormalizeScaling(&scaling); err != nil {
			return err
		}
		if scaling.Metric == "cpu" && (req.Replicas == nil || req.Replicas.Min == 0) {
			return errors.New("cpu scaling keeps at least one replica: set replicas.min to 1 or more")
		}
	}
	if req.Visibility != "" && !api.ValidVisibility(req.Visibility) {
		return errors.New("visibility must be internal, sso or public")
	}
	if err := api.ValidateRunAsUser(req.RunAsUser); err != nil {
		return errors.New("run_as_user " + err.Error())
	}
	mode := req.Annotations["io.kionga.invocation"]
	if mode != "" && mode != "sync" && mode != "async" {
		return errors.New("io.kionga.invocation must be sync or async")
	}
	if schedule := strings.TrimSpace(req.Annotations["schedule"]); schedule != "" {
		if !strings.Contains(req.Annotations["topic"], "cron-function") {
			return errors.New("scheduled functions must subscribe to the cron-function topic")
		}
		for _, expression := range strings.Split(schedule, ";") {
			if len(strings.Fields(expression)) != 5 {
				return errors.New("schedule must contain five-field cron expressions")
			}
		}
	}
	return nil
}

// NormalizeAgentRequest applies safe workload defaults shared by the file and
// PostgreSQL stores. Replicas remains a compatibility input; autoscaling is
// the canonical contract returned to clients and reconciled on Kubernetes.
func NormalizeAgentRequest(req *api.DeployAgentRequest) error {
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Name = strings.TrimSpace(req.Name)
	req.Version = strings.TrimSpace(req.Version)
	req.Image = strings.TrimSpace(req.Image)
	req.GraphModule = strings.TrimSpace(req.GraphModule)
	req.LLMBackend = strings.TrimSpace(req.LLMBackend)
	if req.ProjectID == "" || req.Name == "" || req.Version == "" || req.Image == "" || req.GraphModule == "" {
		return errors.New("project_id, name, version, image and graph_module are required")
	}
	if !functionName.MatchString(req.Name) {
		return errors.New("agent name must be a lowercase DNS label")
	}
	if !agentVersion.MatchString(req.Version) {
		return errors.New("agent version must contain only letters, numbers, dot, underscore, plus, or hyphen")
	}
	if len(req.Image) > 512 || strings.IndexFunc(req.Image, func(char rune) bool { return unicode.IsSpace(char) || unicode.IsControl(char) }) >= 0 {
		return errors.New("agent image must be a non-whitespace OCI image reference")
	}
	if !agentGraphModule.MatchString(req.GraphModule) {
		return errors.New("agent graph_module must use package.module:attribute")
	}
	if req.Replicas < 1 {
		req.Replicas = 1
	}
	if req.Autoscaling.MinReplicas < 1 {
		req.Autoscaling.MinReplicas = req.Replicas
	}
	if req.Autoscaling.MaxReplicas < 1 {
		req.Autoscaling.MaxReplicas = req.Autoscaling.MinReplicas
	}
	if req.Autoscaling.MaxReplicas < req.Autoscaling.MinReplicas || req.Autoscaling.MaxReplicas > 100 {
		return errors.New("agent max_replicas must be between min_replicas and 100")
	}
	req.Replicas = req.Autoscaling.MinReplicas
	req.Resources.CPU = strings.TrimSpace(req.Resources.CPU)
	req.Resources.Memory = strings.TrimSpace(req.Resources.Memory)
	if req.Resources.CPU == "" {
		req.Resources.CPU = "500m"
	}
	if req.Resources.Memory == "" {
		req.Resources.Memory = "1Gi"
	}
	if !resourceQuantity.MatchString(req.Resources.CPU) {
		return errors.New("agent CPU must be a quantity such as 500m or 2")
	}
	if !resourceQuantity.MatchString(req.Resources.Memory) {
		return errors.New("agent memory must be a quantity such as 512Mi or 2Gi")
	}
	if req.Resources.GPU < 0 {
		return errors.New("agent GPU count cannot be negative")
	}
	if req.Resources.GPU > 0 && strings.TrimSpace(req.Resources.GPUType) == "" {
		req.Resources.GPUType = "nvidia.com/gpu"
	}
	req.Resources.GPUType = strings.TrimSpace(req.Resources.GPUType)
	if req.Resources.GPU > 0 {
		if err := validateAgentGPUType(req.Resources.GPUType); err != nil {
			return err
		}
	}
	if req.Resources.GPU == 0 {
		req.Resources.GPUType = ""
	}
	if err := api.NormalizeScaling(&req.Scaling); err != nil {
		return errors.New("agent scaling: " + err.Error())
	}
	if req.LLMBackend == "" {
		req.LLMBackend = "mock"
	}
	if !slices.Contains(AgentLLMBackends, req.LLMBackend) {
		return errors.New("agent llm_backend must be " + agentLLMBackendList())
	}
	seenTools := make(map[string]bool, len(req.Tools))
	tools := make([]string, 0, len(req.Tools))
	for _, value := range req.Tools {
		name := strings.TrimSpace(value)
		if name == "" {
			return errors.New("agent tool names must not be empty")
		}
		if seenTools[name] {
			return errors.New("agent tool names must be unique")
		}
		seenTools[name] = true
		tools = append(tools, name)
	}
	req.Tools = tools
	return nil
}

func validateAgentGPUType(value string) error {
	switch value {
	case "cpu", "memory", "ephemeral-storage", "storage":
		return errors.New("agent gpu_type must not collide with a native Kubernetes resource")
	}
	prefix, _, qualified := strings.Cut(value, "/")
	if !qualified || prefix == "" || len(kvalidation.IsQualifiedName(value)) > 0 {
		return errors.New("agent gpu_type must be a domain-qualified Kubernetes extended resource name")
	}
	if prefix == "kubernetes.io" || strings.HasSuffix(prefix, ".kubernetes.io") ||
		prefix == "k8s.io" || strings.HasSuffix(prefix, ".k8s.io") {
		return errors.New("agent gpu_type must not use a Kubernetes-reserved domain")
	}
	return nil
}

// NormalizeAgentRecord upgrades records written before autoscaling and
// per-replica resources became part of the public agent contract. Corrupt
// legacy resource values are replaced with conservative, deployable defaults
// so a subsequent update cannot turn cpu or memory into a GPU resource key.
func NormalizeAgentRecord(agent *api.Agent) {
	if agent.Replicas < 1 {
		agent.Replicas = 1
	}
	if agent.Replicas > 100 {
		agent.Replicas = 100
	}
	if agent.Autoscaling.MinReplicas < 1 {
		agent.Autoscaling.MinReplicas = agent.Replicas
	}
	if agent.Autoscaling.MinReplicas > 100 {
		agent.Autoscaling.MinReplicas = 100
	}
	if agent.Autoscaling.MaxReplicas < agent.Autoscaling.MinReplicas {
		agent.Autoscaling.MaxReplicas = agent.Autoscaling.MinReplicas
	}
	if agent.Autoscaling.MaxReplicas > 100 {
		agent.Autoscaling.MaxReplicas = 100
	}
	agent.Replicas = agent.Autoscaling.MinReplicas

	agent.Resources.CPU = strings.TrimSpace(agent.Resources.CPU)
	if !resourceQuantity.MatchString(agent.Resources.CPU) {
		agent.Resources.CPU = "500m"
	}
	agent.Resources.Memory = strings.TrimSpace(agent.Resources.Memory)
	if !resourceQuantity.MatchString(agent.Resources.Memory) {
		agent.Resources.Memory = "1Gi"
	}
	if agent.Resources.GPU < 0 {
		agent.Resources.GPU = 0
	}
	if agent.Resources.GPU == 0 {
		agent.Resources.GPUType = ""
	} else {
		agent.Resources.GPUType = strings.TrimSpace(agent.Resources.GPUType)
		if validateAgentGPUType(agent.Resources.GPUType) != nil {
			agent.Resources.GPUType = "nvidia.com/gpu"
		}
	}
	if strings.TrimSpace(agent.LLMBackend) == "" {
		agent.LLMBackend = "mock"
	}
	if agent.Tools == nil {
		agent.Tools = []string{}
	}
}

// gitHosts are the public hosts whose address layout is known. A repository
// there has at least two path parts, its owner and its name. Only GitLab allows
// more, for groups inside groups.
var gitHosts = map[string]struct {
	provider string
	nested   bool
}{
	"github.com":        {provider: "github"},
	"www.github.com":    {provider: "github"},
	"bitbucket.org":     {provider: "bitbucket"},
	"www.bitbucket.org": {provider: "bitbucket"},
	"gitlab.com":        {provider: "gitlab", nested: true},
	"www.gitlab.com":    {provider: "gitlab", nested: true},
}

const gitAddressExample = "such as https://github.com/owner/name"

// gitHost returns the host as gitHosts spells it, without the dot that may end
// a full DNS name, or "" when it is neither a host name nor an IP address.
// Only an IPv6 address stands in brackets, and it always does.
func gitHost(host string, inBrackets bool) string {
	if inBrackets {
		address, err := netip.ParseAddr(host)
		// ParseAddr takes any text for the zone, as in fe80::1%eth0.
		if err != nil || !address.Is6() || !gitHostZone.MatchString(address.Zone()) {
			return ""
		}
		return strings.ToLower(host)
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || !gitHostName.MatchString(host) {
		return ""
	}
	// Only A to Z: strings.ToLower makes a plain i of "İ" and a plain k of the
	// Kelvin sign, and then another host has the name of a known one.
	return strings.Map(func(letter rune) rune {
		if letter >= 'A' && letter <= 'Z' {
			return letter + 'a' - 'A'
		}
		return letter
	}, host)
}

// gitBranchName follows the rules of "git check-ref-format --branch", but for the
// control characters U+0080 to U+009F. Git allows those and nobody can see them.
func gitBranchName(name string) bool {
	if name == "HEAD" || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") || strings.Contains(name, "..") || strings.Contains(name, "@{") ||
		strings.ContainsAny(name, " ~^:?*[\\") || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// validateGitRepository checks the form of the address only. It contacts no
// host, so a repository that does not exist, or is private, is accepted. The
// result says that it was saved now.
func validateGitRepository(req api.SetProjectRepositoryRequest) (api.GitRepository, error) {
	raw := strings.TrimRight(strings.TrimSpace(req.URL), "/")
	if raw == "" {
		return api.GitRepository{}, errors.New("repository URL is required")
	}
	if strings.Contains(raw, "\\") || strings.ContainsFunc(raw, unicode.IsSpace) || strings.ContainsFunc(raw, unicode.IsControl) {
		return api.GitRepository{}, errors.New("repository URL must not contain spaces, backslashes or control characters")
	}
	var host, path string
	address, ssh := strings.CutPrefix(raw, "git@")
	if ssh {
		address, inBrackets := strings.CutPrefix(address, "[")
		if inBrackets {
			host, path, _ = strings.Cut(address, "]:")
		} else {
			host, path, _ = strings.Cut(address, ":")
		}
		if host = gitHost(host, inBrackets); host == "" || path == "" || strings.ContainsAny(path, "?#") {
			return api.GitRepository{}, errors.New("invalid SSH repository URL, use a form such as git@github.com:owner/name.git")
		}
	} else {
		parsed, err := url.Parse(raw)
		if err == nil {
			host = gitHost(parsed.Hostname(), strings.HasPrefix(parsed.Host, "["))
			// url.Parse accepts any digits as a port, and none after a colon.
			port := parsed.Port()
			if number, bad := strconv.ParseUint(port, 10, 16); port != "" && (bad != nil || number == 0) || strings.HasSuffix(parsed.Host, ":") {
				host = ""
			}
		}
		if err != nil || parsed.Scheme != "https" || host == "" {
			return api.GitRepository{}, errors.New("repository URL must be a full HTTPS address, " + gitAddressExample + ", or the git@host:path SSH form")
		}
		if parsed.User != nil {
			return api.GitRepository{}, errors.New("repository credentials must not be embedded in the URL")
		}
		if parsed.RawQuery != "" || parsed.ForceQuery || strings.Contains(raw, "#") {
			return api.GitRepository{}, errors.New("repository URL must not contain ? or #, use the address of the repository itself, " + gitAddressExample)
		}
		// An escaped space can be part of a name. An escaped control character cannot.
		if path = parsed.Path; strings.ContainsFunc(path, unicode.IsControl) {
			return api.GitRepository{}, errors.New("repository URL must not contain control characters")
		}
	}
	if _, known := gitHosts[host]; ssh && !known {
		// On a server of one's own, git@host:./name.git is a path from the home folder.
		path = strings.TrimPrefix(path, "./")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		// On a server of one's own, team/name/.git is the repository in a working copy.
		if _, known := gitHosts[host]; !known && i > 0 && i == len(parts)-1 && part == ".git" {
			continue
		}
		if name := strings.TrimSuffix(part, ".git"); name == "" || name == "." || name == ".." {
			return api.GitRepository{}, errors.New("repository URL does not name a repository, use an address " + gitAddressExample)
		}
	}
	provider := "git"
	if known, ok := gitHosts[host]; ok {
		provider = known.provider
		if len(parts) < 2 {
			return api.GitRepository{}, errors.New("repository URL must name the owner and the repository, " + gitAddressExample)
		}
		// A page inside a repository, such as /owner/name/tree/main, cannot be cloned.
		if len(parts) > 2 && (!known.nested || slices.Contains(parts, "-")) {
			return api.GitRepository{}, errors.New("repository URL points to a page inside a repository, use the address of the repository itself, " + gitAddressExample)
		}
	}
	branch := strings.TrimSpace(req.DefaultBranch)
	if branch == "" {
		branch = "main"
	}
	if !gitBranchName(branch) {
		return api.GitRepository{}, errors.New("invalid default branch")
	}
	now := time.Now().UTC()
	return api.GitRepository{URL: raw, Provider: provider, DefaultBranch: branch, LastCommit: strings.TrimSpace(req.LastCommit), SyncedAt: &now}, nil
}

func (s *Store) Project(projectID string) (api.Project, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, project := range s.data.Projects {
		if project.ID == projectID {
			return project, nil
		}
	}
	return api.Project{}, ErrNotFound
}

func (s *Store) SetProjectRepository(projectID string, req api.SetProjectRepositoryRequest, actor string) (api.Project, error) {
	repository, err := validateGitRepository(req)
	if err != nil {
		return api.Project{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Projects {
		if s.data.Projects[i].ID == projectID {
			s.data.Projects[i].Repository = &repository
			s.record("project.repository_updated", "project", projectID, actor, map[string]any{"provider": repository.Provider})
			return s.data.Projects[i], s.persist()
		}
	}
	return api.Project{}, ErrNotFound
}

func (s *Store) PipelineDefinition(definitionID string) (api.PipelineDefinition, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return pipelineDefinitionFrom(s.data.Definitions, definitionID)
}

func pipelineDefinitionFrom(values []api.PipelineDefinition, definitionID string) (api.PipelineDefinition, error) {
	for _, definition := range values {
		if definition.ID == definitionID {
			return cloneDefinition(definition), nil
		}
	}
	return api.PipelineDefinition{}, ErrNotFound
}

// ValidatePipelineDefinition normalizes and validates the portable pipeline
// contract before persistence or resource-authorization checks. The error is
// a pipelinespec.Issues listing every problem.
func ValidatePipelineDefinition(req api.UpsertPipelineDefinitionRequest) (api.UpsertPipelineDefinitionRequest, error) {
	normalized, issues := pipelinespec.Validate(req)
	if len(issues) > 0 {
		return normalized, issues
	}
	return normalized, nil
}

func (s *Store) UpsertPipelineDefinition(definitionID string, req api.UpsertPipelineDefinitionRequest, actor string) (api.PipelineDefinition, error) {
	req, err := ValidatePipelineDefinition(req)
	if err != nil {
		return api.PipelineDefinition{}, err
	}
	definition, yamlText, changed, err := s.upsertPipelineDefinition(definitionID, req, actor)
	if err != nil || !changed {
		return definition, err
	}
	return definition, recordRevision(s, definition, yamlText, req, actor)
}

func (s *Store) upsertPipelineDefinition(definitionID string, req api.UpsertPipelineDefinitionRequest, actor string) (api.PipelineDefinition, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !hasProject(s.data.Projects, req.ProjectID) {
		return api.PipelineDefinition{}, "", false, ErrNotFound
	}
	now := time.Now().UTC()
	for i := range s.data.Definitions {
		if s.data.Definitions[i].ID == definitionID || (definitionID == "" && s.data.Definitions[i].ProjectID == req.ProjectID && s.data.Definitions[i].Name == req.Name && s.data.Definitions[i].Version == req.Version) {
			definition := &s.data.Definitions[i]
			yamlText, changed, err := applyDefinitionRequest(definition, req, now)
			if err != nil {
				return api.PipelineDefinition{}, "", false, err
			}
			s.record("pipeline_definition.updated", "pipeline_definition", definition.ID, actor, nil)
			return cloneDefinition(*definition), yamlText, changed, s.persist()
		}
	}
	if definitionID != "" {
		return api.PipelineDefinition{}, "", false, ErrNotFound
	}
	definition := api.PipelineDefinition{ID: id("pipe"), OwnerSubject: actor, CreatedAt: now}
	yamlText, _, err := applyDefinitionRequest(&definition, req, now)
	if err != nil {
		return api.PipelineDefinition{}, "", false, err
	}
	s.data.Definitions = append([]api.PipelineDefinition{definition}, s.data.Definitions...)
	s.record("pipeline_definition.created", "pipeline_definition", definition.ID, actor, nil)
	return definition, yamlText, true, s.persist()
}

func stepsFromDefinition(definition api.PipelineDefinition) []api.PipelineStep {
	steps := make([]api.PipelineStep, 0, len(definition.Jobs))
	for _, job := range definition.Jobs {
		image := job.Image
		if job.Kind == "function" {
			image = "function://" + job.Function
		}
		steps = append(steps, api.PipelineStep{Name: job.Name, Status: "pending", Image: image, DependsOn: job.DependsOn})
	}
	return steps
}

// dispatchSteps are steps the gateway adds to a run that could not be handed to
// its engine. No engine ever reports them.
var dispatchSteps = map[string]bool{"submit-to-engine": true, "load-definition": true, "orchestrator": true}

// resetSteps keeps what a step is and drops how it went, so a retry does not
// show the previous run's messages and times. Dispatch steps are left out: a
// retry holding one could never finish.
func resetSteps(previous []api.PipelineStep) []api.PipelineStep {
	steps := make([]api.PipelineStep, 0, len(previous))
	for _, step := range previous {
		if dispatchSteps[step.Name] && step.Image == "" {
			continue
		}
		steps = append(steps, api.PipelineStep{Name: step.Name, Status: "pending", Image: step.Image, DependsOn: append([]string(nil), step.DependsOn...), Kind: step.Kind, Attempts: step.Attempts})
	}
	return steps
}

func (s *Store) UpsertFunction(req api.DeployFunctionRequest, owner, actor string) (api.Function, error) {
	if err := ValidateFunctionRequest(req); err != nil {
		return api.Function{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !hasProject(s.data.Projects, req.ProjectID) {
		return api.Function{}, ErrNotFound
	}
	now := time.Now().UTC()
	for i := range s.data.Functions {
		if s.data.Functions[i].Name == req.Name {
			fn := &s.data.Functions[i]
			if fn.ProjectID != req.ProjectID {
				return api.Function{}, ErrConflict
			}
			fn.Image, fn.EnvVars, fn.Labels, fn.Annotations, fn.CPU, fn.Memory, fn.Status, fn.UpdatedAt, fn.ReplicaRange, fn.Scaling, fn.Visibility, fn.RunAsUser = req.Image, req.EnvVars, req.Labels, req.Annotations, req.CPU, req.Memory, "deployed", now, req.Replicas, req.Scaling, req.Visibility, req.RunAsUser
			s.record("function.updated", "function", fn.Name, actor, nil)
			return *fn, s.persist()
		}
	}
	fn := api.Function{Name: req.Name, ProjectID: req.ProjectID, Image: req.Image, EnvVars: req.EnvVars, Labels: req.Labels, Annotations: req.Annotations, CPU: req.CPU, Memory: req.Memory, ReplicaRange: req.Replicas, Scaling: req.Scaling, Visibility: req.Visibility, RunAsUser: req.RunAsUser, OwnerSubject: owner, Status: "deployed", CreatedAt: now, UpdatedAt: now}
	s.data.Functions = append([]api.Function{fn}, s.data.Functions...)
	s.record("function.deployed", "function", fn.Name, actor, nil)
	return fn, s.persist()
}

func (s *Store) Function(name string) (api.Function, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, fn := range s.data.Functions {
		if fn.Name == name {
			return clone([]api.Function{fn})[0], nil
		}
	}
	return api.Function{}, ErrNotFound
}

func (p *Postgres) Function(name string) (api.Function, error) {
	return get[api.Function](p, "function", name)
}

func (s *Store) DeleteFunction(name, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Functions {
		if s.data.Functions[i].Name == name {
			s.data.Functions = append(s.data.Functions[:i], s.data.Functions[i+1:]...)
			s.record("function.deleted", "function", name, actor, nil)
			return s.persist()
		}
	}
	return ErrNotFound
}

func (p *Postgres) Project(projectID string) (api.Project, error) {
	return get[api.Project](p, "project", projectID)
}
func (p *Postgres) SetProjectRepository(projectID string, req api.SetProjectRepositoryRequest, actor string) (api.Project, error) {
	project, err := p.Project(projectID)
	if err != nil {
		return project, err
	}
	repository, err := validateGitRepository(req)
	if err != nil {
		return project, err
	}
	project.Repository = &repository
	return project, p.write("project", project.ID, project, "project.repository_updated", actor, map[string]any{"provider": repository.Provider})
}
func (p *Postgres) PipelineDefinition(definitionID string) (api.PipelineDefinition, error) {
	return get[api.PipelineDefinition](p, "pipeline_definition", definitionID)
}
func (p *Postgres) UpsertPipelineDefinition(definitionID string, req api.UpsertPipelineDefinitionRequest, actor string) (api.PipelineDefinition, error) {
	req, err := ValidatePipelineDefinition(req)
	if err != nil {
		return api.PipelineDefinition{}, err
	}
	if err := p.mustExist("project", req.ProjectID); err != nil {
		return api.PipelineDefinition{}, err
	}
	if definitionID == "" {
		for _, existing := range p.PipelineDefinitions() {
			if existing.ProjectID == req.ProjectID && existing.Name == req.Name && existing.Version == req.Version {
				definitionID = existing.ID
				break
			}
		}
	}
	now := time.Now().UTC()
	var yamlText string
	var changed bool
	action := "pipeline_definition.updated"
	if definitionID == "" {
		definitionID, action = id("pipe"), "pipeline_definition.created"
	}
	// UpdateDoc locks the row so concurrent saves cannot both claim the same
	// next revision number.
	definition, err := UpdateDoc(p, "pipeline_definition", definitionID, func(current api.PipelineDefinition, exists bool) (api.PipelineDefinition, error) {
		if !exists {
			if action == "pipeline_definition.updated" {
				return current, ErrNotFound
			}
			current = api.PipelineDefinition{ID: definitionID, OwnerSubject: actor, CreatedAt: now}
		}
		var applyErr error
		yamlText, changed, applyErr = applyDefinitionRequest(&current, req, now)
		return current, applyErr
	}, action, actor)
	if err != nil || !changed {
		return definition, err
	}
	return definition, recordRevision(p, definition, yamlText, req, actor)
}

func (p *Postgres) UpsertFunction(req api.DeployFunctionRequest, owner, actor string) (api.Function, error) {
	if err := ValidateFunctionRequest(req); err != nil {
		return api.Function{}, err
	}
	if err := p.mustExist("project", req.ProjectID); err != nil {
		return api.Function{}, err
	}
	now := time.Now().UTC()
	for _, fn := range p.Functions() {
		if fn.Name == req.Name {
			if fn.ProjectID != req.ProjectID {
				return api.Function{}, ErrConflict
			}
			fn.Image, fn.EnvVars, fn.Labels, fn.Annotations, fn.CPU, fn.Memory, fn.Status, fn.UpdatedAt, fn.ReplicaRange, fn.Scaling, fn.Visibility, fn.RunAsUser = req.Image, req.EnvVars, req.Labels, req.Annotations, req.CPU, req.Memory, "deployed", now, req.Replicas, req.Scaling, req.Visibility, req.RunAsUser
			return fn, p.write("function", fn.Name, fn, "function.updated", actor, nil)
		}
	}
	fn := api.Function{Name: req.Name, ProjectID: req.ProjectID, Image: req.Image, EnvVars: req.EnvVars, Labels: req.Labels, Annotations: req.Annotations, CPU: req.CPU, Memory: req.Memory, ReplicaRange: req.Replicas, Scaling: req.Scaling, Visibility: req.Visibility, RunAsUser: req.RunAsUser, OwnerSubject: owner, Status: "deployed", CreatedAt: now, UpdatedAt: now}
	return fn, p.write("function", fn.Name, fn, "function.deployed", actor, nil)
}
func (p *Postgres) DeleteFunction(name, actor string) error {
	tag, err := p.pool.Exec(context.Background(), `DELETE FROM platform_resources WHERE tenant_id=$1 AND kind='function' AND id=$2`, p.tenant, name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	event := api.AuditEvent{ID: id("evt"), Action: "function.deleted", Resource: "function", ResourceID: name, Actor: actorOrAnonymous(actor), CreatedAt: time.Now().UTC()}
	_, err = p.pool.Exec(context.Background(), `INSERT INTO audit_events (tenant_id,id,action,resource,resource_id,actor,metadata,created_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		p.tenant, event.ID, event.Action, event.Resource, event.ResourceID, event.Actor, event.Metadata, event.CreatedAt)
	return err
}
