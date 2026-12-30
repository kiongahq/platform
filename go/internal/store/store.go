package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/kiongahq/platform/pkg/api"
)

var ErrNotFound = errors.New("resource not found")
var ErrConflict = errors.New("resource already exists")

// ErrAccessWithdrawn refuses an API token whose owner was removed or suspended
// after the request for it was checked.
var ErrAccessWithdrawn = errors.New("your access was removed or suspended")

// ErrUnavailable reports that stored records could not be read or written. It
// says nothing about whether a record exists. The wrapped cause is for logs.
var ErrUnavailable = errors.New("storage is unavailable")

// ErrDamaged reports, together with ErrUnavailable, that a stored record was read
// but makes no sense. Unlike an outage it tells that the record exists.
var ErrDamaged = errors.New("damaged")

// unavailable marks a storage failure. A missing record and a refused change
// are answers, not failures, and keep their own error.
func unavailable(err error) error {
	var refused refusal
	if errors.As(err, &refused) {
		return refused.error
	}
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrAccessWithdrawn) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

type state struct {
	HubAccounts    map[string]HubAccount    `json:"hub_accounts,omitempty"`
	UserAccess     []api.UserAccess         `json:"user_access"`
	AccessRequests []api.AccessRequest      `json:"access_requests"`
	APITokens      []api.APIToken           `json:"api_tokens"`
	BlogPosts      []api.BlogPost           `json:"blog_posts"`
	Projects       []api.Project            `json:"projects"`
	Runs           []api.PipelineRun        `json:"runs"`
	Definitions    []api.PipelineDefinition `json:"pipeline_definitions"`
	Functions      []api.Function           `json:"functions"`
	Models         []api.Model              `json:"models"`
	Agents         []api.Agent              `json:"agents"`
	Tools          []api.Tool               `json:"tools"`
	Connections    []api.Connection         `json:"connections"`
	Audit          []api.AuditEvent         `json:"audit"`
	Sessions       []api.AgentSession       `json:"sessions"`
	Traces         []api.AgentTrace         `json:"traces"`
	Features       []api.FeatureView        `json:"features"`
	// Documents holds generic resources by kind then id (see documents.go).
	Documents map[string]map[string]storedDocument `json:"documents,omitempty"`
}

func (s *Store) UserAccess() ([]api.UserAccess, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.UserAccess), nil
}

func (s *Store) AccessFor(subject string) (api.UserAccess, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, access := range s.data.UserAccess {
		if access.Subject == subject {
			return access, nil
		}
	}
	return api.UserAccess{}, ErrNotFound
}

func (s *Store) UpsertUserAccess(subject string, req api.UpsertUserAccessRequest, actor string, checks ...AccessCheck) (api.UserAccess, error) {
	access, err := validateAccess(subject, req)
	if err != nil {
		return api.UserAccess{}, err
	}
	subject = access.Subject
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := runAccessChecks(s.storedProfiles(), checks); err != nil {
		return api.UserAccess{}, unavailable(err)
	}
	now := time.Now().UTC()
	access.UpdatedAt = now
	for i := range s.data.UserAccess {
		if s.data.UserAccess[i].Subject == subject {
			access.CreatedAt = s.data.UserAccess[i].CreatedAt
			s.data.UserAccess[i] = access
			s.record("access.updated", "user_access", subject, actor, nil)
			if access.Disabled {
				s.revokeSubjectTokens(subject, actor, "owner_suspended")
			}
			return access, s.persist()
		}
	}
	access.CreatedAt = now
	s.data.UserAccess = append([]api.UserAccess{access}, s.data.UserAccess...)
	s.record("access.created", "user_access", subject, actor, nil)
	if access.Disabled {
		s.revokeSubjectTokens(subject, actor, "owner_suspended")
	}
	return access, s.persist()
}

func (s *Store) DeleteUserAccess(subject, actor string, checks ...AccessCheck) error {
	subject = CanonicalSubject(subject)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.UserAccess {
		if s.data.UserAccess[i].Subject == subject {
			if err := runAccessChecks(s.storedProfiles(), checks); err != nil {
				return unavailable(err)
			}
			s.data.UserAccess = append(s.data.UserAccess[:i], s.data.UserAccess[i+1:]...)
			s.record("access.deleted", "user_access", subject, actor, nil)
			s.revokeSubjectTokens(subject, actor, "owner_removed")
			return s.persist()
		}
	}
	return ErrNotFound
}

// storedProfiles requires s.mu.
func (s *Store) storedProfiles() StoredProfiles {
	profiles := StoredProfiles{Access: clone(s.data.UserAccess)}
	for subject, account := range s.data.Documents[LocalAccountKind] {
		if acceptsPassword(account.Payload) {
			profiles.Passwords = append(profiles.Passwords, subject)
		}
	}
	return profiles
}

type Store struct {
	// Set after opening existing state or a rename without confirmed
	// directory sync. Protected by mu. Never trust a different file.
	unconfirmed *[sha256.Size]byte
	mu          sync.RWMutex
	path        string
	data        state
	// mayReplace, when set, can still refuse to put new contents in place.
	// Only the private copy that a stoppable transaction saves has it.
	mayReplace func() error
	// logBuffer holds operational logs in memory (bounded); see logs.go.
	logBuffer memoryLogs
	// signIn holds redeemed single-use tokens and local sessions in memory
	// (bounded by expiry); see sign_in_state.go.
	signIn signInMemory
}

// sampleRunID is the run a new file store starts with. No engine executed it.
const sampleRunID = "run-demo"

// New returns a store. With no path (or "") it is in-memory and seeded with
// the demo project. With a path it behaves like Open and panics when the
// data file exists but cannot be read, so a test or tool can never replace a
// user's data with the seed. The gateway uses Open and fails startup instead.
func New(path ...string) *Store {
	file := ""
	if len(path) > 0 {
		file = path[0]
	}
	s, err := Open(file)
	if err != nil {
		panic(err)
	}
	return s
}

// Open loads the file store at path. A missing file starts a new store with
// the demo project. Any other read or parse failure is returned and the file
// is left untouched: the store never seeds over data it could not load.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	seed := true
	if s.path != "" {
		existed, err := s.load()
		if err != nil {
			return nil, fmt.Errorf("load file store %s: %w (the file was left unchanged; restore it or its .bak copy, or move it aside to start empty)", s.path, err)
		}
		seed = !existed
	}
	if seed {
		now := time.Now().UTC()
		s.data.Projects = []api.Project{{ID: "prj-demo", Name: "Fraud detection starter", Description: "A guided tabular ML project", Template: "tabular-classification", Namespace: "team-demo", Status: "ready", CreatedAt: now}}
		s.data.Runs = []api.PipelineRun{{ID: sampleRunID, ProjectID: "prj-demo", Name: "training-pipeline", Trigger: api.TriggerSample, Status: "succeeded", Progress: 100, CreatedAt: now, UpdatedAt: now, Steps: defaultSteps("succeeded")}}
		if err := s.persist(); err != nil {
			return nil, fmt.Errorf("initialise file store %s: %w", s.path, err)
		}
	}
	return s, nil
}

func (s *Store) Projects() []api.Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.Projects)
}
func (s *Store) ProjectOwners(context.Context) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	owners := make(map[string]string, len(s.data.Projects))
	for _, project := range s.data.Projects {
		owners[project.ID] = project.OwnerSubject
	}
	return owners, nil
}
func (s *Store) PipelineDefinitions() []api.PipelineDefinition {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]api.PipelineDefinition, len(s.data.Definitions))
	for i, definition := range s.data.Definitions {
		out[i] = cloneDefinition(definition)
	}
	return out
}

// cloneDefinition deep-copies a definition. Callers (the scheduler, HTTP
// encoders) must never alias slices the store mutates under its lock.
func cloneDefinition(definition api.PipelineDefinition) api.PipelineDefinition {
	raw, err := json.Marshal(definition)
	if err != nil {
		return definition
	}
	var copied api.PipelineDefinition
	if json.Unmarshal(raw, &copied) != nil {
		return definition
	}
	return copied
}
func (s *Store) Functions() []api.Function {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.Functions)
}
func (s *Store) Runs() []api.PipelineRun {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePipelineRuns(s.data.Runs)
}
func (s *Store) Models() []api.Model { s.mu.RLock(); defer s.mu.RUnlock(); return clone(s.data.Models) }
func (s *Store) Agents() []api.Agent { s.mu.RLock(); defer s.mu.RUnlock(); return clone(s.data.Agents) }
func (s *Store) Tools() []api.Tool   { s.mu.RLock(); defer s.mu.RUnlock(); return clone(s.data.Tools) }
func (s *Store) Connections() []api.Connection {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.Connections)
}

func (s *Store) RunsContext(ctx context.Context) ([]api.PipelineRun, error) {
	return s.Runs(), unavailable(ctx.Err())
}

func (s *Store) FunctionsContext(ctx context.Context) ([]api.Function, error) {
	return s.Functions(), unavailable(ctx.Err())
}

func (s *Store) AgentsContext(ctx context.Context) ([]api.Agent, error) {
	return s.Agents(), unavailable(ctx.Err())
}

func (s *Store) ConnectionsContext(ctx context.Context) ([]api.Connection, error) {
	return s.Connections(), ctx.Err()
}
func (s *Store) Audit() []api.AuditEvent {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.Audit)
}

func (s *Store) CreateProject(req api.CreateProjectRequest, actor ...string) (api.Project, error) {
	name := strings.TrimSpace(req.Name)
	if len(name) < 3 {
		return api.Project{}, errors.New("name must contain at least 3 characters")
	}
	template, err := api.NormalizeProjectRequest(&req)
	if err != nil {
		return api.Project{}, err
	}
	namespace := slug(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.data.Projects {
		if strings.EqualFold(v.Name, name) || v.Namespace == namespace {
			return api.Project{}, ErrConflict
		}
	}
	p := api.Project{
		ID: id("prj"), Name: name, Description: strings.TrimSpace(req.Description),
		Template: template.ID, TemplateVersion: template.Version, Framework: req.Framework,
		Accelerator: req.Accelerator, RequestedProfile: req.RequestedProfile,
		Capabilities:    append([]string(nil), template.Capabilities...),
		ScaffoldCommand: scaffoldCommand(namespace, template, req),
		Namespace:       namespace, Status: "ready", CreatedAt: time.Now().UTC(), OwnerSubject: req.OwnerSubject,
	}
	if strings.TrimSpace(req.RepositoryURL) != "" {
		repository, err := validateGitRepository(api.SetProjectRepositoryRequest{URL: req.RepositoryURL, DefaultBranch: req.DefaultBranch})
		if err != nil {
			return api.Project{}, err
		}
		p.Repository = &repository
	}
	s.data.Projects = append([]api.Project{p}, s.data.Projects...)
	s.record("project.created", "project", p.ID, first(actor), nil)
	return p, s.persist()
}

func scaffoldCommand(namespace string, template api.ProjectTemplate, req api.CreateProjectRequest) string {
	if template.ID == "none" {
		return ""
	}
	return fmt.Sprintf(
		"kionga scaffold %s --template %s --template-version %s --framework %s --accelerator %s --profile %s",
		namespace, template.ID, template.Version, req.Framework, req.Accelerator, req.RequestedProfile,
	)
}

func (s *Store) SubmitPipeline(req api.SubmitPipelineRequest, actor ...string) (api.PipelineRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !hasProject(s.data.Projects, req.ProjectID) {
		return api.PipelineRun{}, ErrNotFound
	}
	steps, mode := defaultSteps("pending"), "prefect"
	var definition *api.PipelineDefinition
	if req.DefinitionID != "" {
		found, err := pipelineDefinitionFrom(s.data.Definitions, req.DefinitionID)
		if err != nil || found.ProjectID != req.ProjectID {
			return api.PipelineRun{}, ErrNotFound
		}
		definition = &found
		steps, mode = stepsFromDefinition(found), found.ExecutionMode
		if strings.TrimSpace(req.Name) == "" {
			req.Name = found.Name
		}
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = "training-pipeline"
	}
	now := time.Now().UTC()
	run := api.PipelineRun{ID: id("run"), ProjectID: req.ProjectID, Name: strings.TrimSpace(req.Name), Status: "queued", Progress: 0, CreatedAt: now, UpdatedAt: now, DefinitionID: req.DefinitionID, ExecutionMode: mode, Parameters: req.Parameters, Steps: steps, Logs: []api.RunLog{{Timestamp: now, Level: "info", Message: "Run accepted by control plane"}}}
	applyRunProvenance(&run, definition, req, first(actor))
	s.data.Runs = append([]api.PipelineRun{run}, s.data.Runs...)
	s.record("pipeline.submitted", "pipeline_run", run.ID, first(actor), nil)
	err := s.persist()
	return clonePipelineRun(run), err
}

func (s *Store) Run(runID string) (api.PipelineRun, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, run := range s.data.Runs {
		if run.ID == runID {
			return clonePipelineRun(run), nil
		}
	}
	return api.PipelineRun{}, ErrNotFound
}

func (s *Store) RunsByID(ctx context.Context, ids []string) ([]api.PipelineRun, error) {
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, unavailable(err)
	}
	var runs []api.PipelineRun
	for _, run := range s.data.Runs {
		if wanted[run.ID] {
			runs = append(runs, clonePipelineRun(run))
		}
	}
	return runs, nil
}

// cancelRun ends a run on a person's request. A run that already ended, also
// when its engine cancelled it, keeps its outcome and reason.
func cancelRun(run *api.PipelineRun, by string, now time.Time) error {
	switch run.Status {
	case "succeeded", "failed", "cancelled":
		return errors.New("completed runs cannot be cancelled")
	}
	run.Status, run.UpdatedAt, run.EndReason = "cancelled", now, "The run was cancelled in Kionga."
	markEnded(run, now)
	run.Logs = appendBoundedLog(run.Logs, api.RunLog{Timestamp: now, Level: "warning", Message: "Run cancelled by " + by})
	return nil
}

func (s *Store) CancelRun(runID, by, actor string) (api.PipelineRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Runs {
		if s.data.Runs[i].ID == runID {
			if err := cancelRun(&s.data.Runs[i], by, time.Now().UTC()); err != nil {
				return api.PipelineRun{}, err
			}
			s.record("pipeline.cancelled", "pipeline_run", runID, actor, nil)
			err := s.persist()
			return clonePipelineRun(s.data.Runs[i]), err
		}
	}
	return api.PipelineRun{}, ErrNotFound
}

func (s *Store) RetryRun(runID, owner, actor string) (api.PipelineRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, previous := range s.data.Runs {
		if previous.ID == runID {
			now := time.Now().UTC()
			steps := resetSteps(previous.Steps)
			run := api.PipelineRun{ID: id("run"), ProjectID: previous.ProjectID, Name: previous.Name, ParentRunID: previous.ID, Status: "queued", CreatedAt: now, UpdatedAt: now, DefinitionID: previous.DefinitionID, ExecutionMode: previous.ExecutionMode, Parameters: cloneJSONMap(previous.Parameters), Steps: steps, Logs: []api.RunLog{{Timestamp: now, Level: "info", Message: "Retry created from " + previous.ID}}}
			run.Trigger, run.Provenance, run.OwnerSubject = "retry", cloneProvenance(previous.Provenance), owner
			s.data.Runs = append([]api.PipelineRun{run}, s.data.Runs...)
			s.record("pipeline.retried", "pipeline_run", run.ID, actor, map[string]any{"parent_run_id": previous.ID})
			err := s.persist()
			return clonePipelineRun(run), err
		}
	}
	return api.PipelineRun{}, ErrNotFound
}

// SetRunEngine links a control-plane run to its execution engine run id.
func (s *Store) SetRunEngine(runID, engineRunID string) (api.PipelineRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Runs {
		if s.data.Runs[i].ID == runID {
			s.data.Runs[i].EngineRunID = engineRunID
			s.data.Runs[i].UpdatedAt = time.Now().UTC()
			err := s.persist()
			return clonePipelineRun(s.data.Runs[i]), err
		}
	}
	return api.PipelineRun{}, ErrNotFound
}

// UpdateRunStep applies a step transition reported by the executing pipeline
// and recomputes run status and progress deterministically. A report older than
// what the run records changes nothing and returns ErrStaleReport.
func (s *Store) UpdateRunStep(runID string, req api.UpdateRunStepRequest, actor string) (api.PipelineRun, error) {
	if req.Step == "" || req.Status == "" {
		return api.PipelineRun{}, errors.New("step and status are required")
	}
	if !validStepStatus(req.Status) {
		return api.PipelineRun{}, fmt.Errorf("invalid step status %q", req.Status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Runs {
		if s.data.Runs[i].ID != runID {
			continue
		}
		run := &s.data.Runs[i]
		if !recordStepReport(run, req, time.Now().UTC()) {
			return clonePipelineRun(*run), ErrStaleReport
		}
		s.record("pipeline.step_reported", "pipeline_run", runID, actor, map[string]any{"step": req.Step, "status": req.Status})
		err := s.persist()
		return clonePipelineRun(*run), err
	}
	return api.PipelineRun{}, ErrNotFound
}

// recordStepReport logs a step report and applies it. Step-level facts are
// always recorded, even after the run turned terminal, so siblings of a
// failed node still show how they ended; the run's own status is sticky once
// cancelled, failed or succeeded. It returns false, and changes nothing, when
// the report is stale.
func recordStepReport(run *api.PipelineRun, req api.UpdateRunStepRequest, now time.Time) bool {
	for _, step := range run.Steps {
		if step.Name == req.Step && staleReport(step, req) {
			return false
		}
	}
	level := "info"
	if req.Status == "failed" {
		level = "error"
	}
	message := stepMessage(req)
	if run.Status == "cancelled" {
		// Workloads wind down after a cancel; their reports are kept for the
		// record but never move the run out of cancelled.
		level, message = "warning", "post-cancel report: "+message
	}
	run.Logs = appendBoundedLog(run.Logs, api.RunLog{Timestamp: now, Step: req.Step, Level: level, Message: message})
	applyStepTransition(run, req, now)
	run.UpdatedAt = now
	return true
}

// maxStepMessage bounds the message kept on a step.
const maxStepMessage = 2000

// maxRunLogs bounds the inline run log; full node logs live in the log store.
const maxRunLogs = 500

func appendBoundedLog(logs []api.RunLog, entry api.RunLog) []api.RunLog {
	logs = append(logs, entry)
	if len(logs) > maxRunLogs {
		trimmed := append([]api.RunLog{{Timestamp: entry.Timestamp, Level: "warning", Message: fmt.Sprintf("earlier log lines truncated; showing the last %d", maxRunLogs-1)}}, logs[len(logs)-(maxRunLogs-1):]...)
		return trimmed
	}
	return logs
}

func validStepStatus(status string) bool {
	switch status {
	case "pending", "running", "succeeded", "failed", "skipped":
		return true
	}
	return false
}

func stepMessage(req api.UpdateRunStepRequest) string {
	if req.Message != "" {
		return req.Message
	}
	return "step " + req.Step + " " + req.Status
}

// applyStepTransition upserts the step and recomputes run status/progress:
// any failed step fails the run, any running step keeps it running, and the
// run succeeds only when every step has finished.
func applyStepTransition(run *api.PipelineRun, req api.UpdateRunStepRequest, now time.Time) {
	at := now
	if req.At != nil {
		at = req.At.UTC()
	}
	index := -1
	for i := range run.Steps {
		if run.Steps[i].Name == req.Step {
			index = i
			break
		}
	}
	if index < 0 {
		run.Steps = append(run.Steps, api.PipelineStep{Name: req.Step})
		index = len(run.Steps) - 1
	}
	step := &run.Steps[index]
	if step.Unreported {
		// The first real report replaces the end the gateway made up.
		step.Unreported, step.Message, step.EndedAt = false, "", nil
	}
	markReported(step, req)
	step.Status = req.Status
	if req.Message != "" {
		step.Message = truncate(req.Message, maxStepMessage)
	}
	if req.Attempt > 0 {
		step.Attempt = req.Attempt
	}
	if req.ExitCode != nil {
		code := *req.ExitCode
		step.ExitCode = &code
	}
	if req.WorkloadKind != "" {
		step.WorkloadKind, step.WorkloadID = req.WorkloadKind, req.WorkloadID
	}
	if req.ImageDigest != "" {
		step.ImageDigest = req.ImageDigest
		if run.Provenance == nil {
			run.Provenance = &api.RunProvenance{}
		}
		if run.Provenance.ImageDigests == nil {
			run.Provenance.ImageDigests = map[string]string{}
		}
		run.Provenance.ImageDigests[req.Step] = req.ImageDigest
	}
	switch req.Status {
	case "running":
		if step.StartedAt == nil {
			step.StartedAt = &at
		}
		step.EndedAt = nil
	case "succeeded", "failed", "skipped":
		if step.StartedAt == nil && req.Status != "skipped" {
			step.StartedAt = &at
		}
		step.EndedAt = &at
	}
	if req.Status == "succeeded" || req.Status == "skipped" {
		step.Progress = 100
	}
	completed, failed, running := 0, 0, 0
	for _, step := range run.Steps {
		switch step.Status {
		case "succeeded":
			completed++
		case "skipped":
			// A step closed without a result (CloseEngineRun) must not count
			// as done when a late report recomputes the run's progress.
			if !step.Unreported {
				completed++
			}
		case "failed":
			failed++
		case "running":
			running++
		}
	}
	if len(run.Steps) > 0 {
		run.Progress = completed * 100 / len(run.Steps)
	}
	if run.Status == "cancelled" || run.Status == "failed" || run.Status == "succeeded" {
		return
	}
	switch {
	case failed > 0:
		run.Status = "failed"
		markEnded(run, now)
	case completed == len(run.Steps):
		run.Status, run.Progress = "succeeded", 100
		markEnded(run, now)
	case running > 0 || completed > 0:
		run.Status = "running"
	}
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[len(value)-limit:]
}

func (s *Store) RegisterModel(req api.RegisterModelRequest, actor string) (api.Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	req.ProjectID = strings.TrimSpace(req.ProjectID)
	req.Name = strings.TrimSpace(req.Name)
	req.Version = strings.TrimSpace(req.Version)
	req.ArtifactURI = strings.TrimSpace(req.ArtifactURI)
	servingImage, err := normalizeServingImage(req.ServingImage)
	if err != nil {
		return api.Model{}, err
	}
	if !hasProject(s.data.Projects, req.ProjectID) {
		return api.Model{}, ErrNotFound
	}
	if req.Name == "" || req.Version == "" || req.ArtifactURI == "" {
		return api.Model{}, errors.New("name, version and artifact_uri are required")
	}
	for _, v := range s.data.Models {
		if v.ProjectID == req.ProjectID && v.Name == req.Name && v.Version == req.Version {
			return api.Model{}, ErrConflict
		}
	}
	gate := "passed"
	if strings.HasPrefix(req.ArtifactURI, "hf://") {
		gate = "needs_evaluation"
	}
	if accuracy, ok := req.Metrics["accuracy"]; ok && accuracy < .8 {
		gate = "failed"
	}
	m := api.Model{ID: id("mdl"), ProjectID: req.ProjectID, Name: req.Name, Version: req.Version, Stage: "candidate", ArtifactURI: req.ArtifactURI, ServingImage: servingImage, Metrics: req.Metrics, GateStatus: gate, DeploymentStatus: "not_deployed", CreatedAt: time.Now().UTC()}
	m.Source = req.Source
	s.data.Models = append([]api.Model{m}, s.data.Models...)
	s.record("model.registered", "model", m.ID, actor, nil)
	return m, s.persist()
}

func normalizeServingImage(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", errors.New("serving_image must not contain control characters")
	}
	image := strings.TrimSpace(value)
	if image == "" {
		return "", errors.New("serving_image must not be whitespace-only")
	}
	if strings.IndexFunc(image, unicode.IsSpace) >= 0 {
		return "", errors.New("serving_image must not contain whitespace")
	}
	return image, nil
}

func (s *Store) PromoteModel(modelID, stage, actor string) (api.Model, error) {
	allowed := map[string]bool{"staging": true, "production": true, "archived": true}
	if !allowed[stage] {
		return api.Model{}, errors.New("stage must be staging, production or archived")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Models {
		if s.data.Models[i].ID == modelID {
			if stage == "production" && s.data.Models[i].GateStatus != "passed" {
				return api.Model{}, errors.New("model evaluation gates have not passed")
			}
			s.data.Models[i].PreviousStage = s.data.Models[i].Stage
			s.data.Models[i].Stage = stage
			s.record("model.promoted", "model", modelID, actor, map[string]any{"stage": stage})
			return s.data.Models[i], s.persist()
		}
	}
	return api.Model{}, ErrNotFound
}

func (s *Store) DeployModel(modelID string, weight int, actor string) (api.Model, error) {
	if weight < 0 || weight > 100 {
		return api.Model{}, errors.New("canary_weight must be between 0 and 100")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Models {
		if s.data.Models[i].ID == modelID {
			if s.data.Models[i].GateStatus != "passed" {
				return api.Model{}, errors.New("model evaluation gates have not passed")
			}
			// Pending until a runtime reports the workload ready; never a
			// placeholder endpoint that suggests something is serving.
			s.data.Models[i].DeploymentStatus, s.data.Models[i].CanaryWeight = "pending", weight
			s.data.Models[i].EndpointURL, s.data.Models[i].DeploymentMessage = "", ""
			s.record("model.deployed", "model", modelID, actor, map[string]any{"canary_weight": weight})
			return s.data.Models[i], s.persist()
		}
	}
	return api.Model{}, ErrNotFound
}

// SetModelEndpoint records the live serving endpoint after the serving
// manager (or KServe on Kubernetes) has actually started the model server.
func (s *Store) SetModelEndpoint(modelID, endpoint, status, message string) (api.Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Models {
		if s.data.Models[i].ID == modelID {
			s.data.Models[i].EndpointURL = endpoint
			s.data.Models[i].DeploymentStatus = status
			s.data.Models[i].DeploymentMessage = message
			return s.data.Models[i], s.persist()
		}
	}
	return api.Model{}, ErrNotFound
}

func (s *Store) RollbackModel(modelID, actor string) (api.Model, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Models {
		if s.data.Models[i].ID == modelID {
			if s.data.Models[i].PreviousStage == "" {
				return api.Model{}, errors.New("no previous stage is available")
			}
			s.data.Models[i].Stage, s.data.Models[i].PreviousStage = s.data.Models[i].PreviousStage, s.data.Models[i].Stage
			s.data.Models[i].DeploymentStatus, s.data.Models[i].CanaryWeight = "rolled_back", 0
			s.record("model.rolled_back", "model", modelID, actor, nil)
			return s.data.Models[i], s.persist()
		}
	}
	return api.Model{}, ErrNotFound
}

func (s *Store) DeployAgent(req api.DeployAgentRequest, actor string) (api.Agent, error) {
	if err := NormalizeAgentRequest(&req); err != nil {
		return api.Agent{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !hasProject(s.data.Projects, req.ProjectID) {
		return api.Agent{}, ErrNotFound
	}
	a := api.Agent{ID: id("agt"), ProjectID: req.ProjectID, OwnerSubject: req.OwnerSubject, Name: req.Name, Version: req.Version, Image: req.Image, GraphModule: req.GraphModule, FlowJSON: req.FlowJSON, SnapshotID: req.SnapshotID, SnapshotRev: req.SnapshotRev, LLMBackend: req.LLMBackend, Replicas: req.Replicas, Autoscaling: req.Autoscaling, Scaling: req.Scaling, Resources: req.Resources, Tools: req.Tools, Status: "pending", CreatedAt: time.Now().UTC()}
	s.data.Agents = append([]api.Agent{a}, s.data.Agents...)
	s.record("agent.deployed", "agent", a.ID, actor, nil)
	return a, s.persist()
}

func (s *Store) UpdateConnectionStatus(connectionID, status, message, actor string) (api.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Connections {
		if s.data.Connections[i].ID == connectionID {
			now := time.Now().UTC()
			s.data.Connections[i].Status, s.data.Connections[i].Message, s.data.Connections[i].CheckedAt = status, message, &now
			s.record("connection.checked", "connection", connectionID, actor, map[string]any{"status": status})
			return s.data.Connections[i], s.persist()
		}
	}
	return api.Connection{}, ErrNotFound
}

func (s *Store) AgentSessions(agentID string) []api.AgentSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := []api.AgentSession{}
	for _, session := range s.data.Sessions {
		if session.AgentID == agentID || agentID == "" {
			result = append(result, session)
		}
	}
	return result
}
func (s *Store) AgentTraces(agentID string) []api.AgentTrace {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := []api.AgentTrace{}
	for _, trace := range s.data.Traces {
		if trace.AgentID == agentID || agentID == "" {
			result = append(result, trace)
		}
	}
	return result
}
func (s *Store) RecordTrace(req api.RecordTraceRequest) (api.AgentTrace, error) {
	if req.AgentID == "" || req.SessionID == "" {
		return api.AgentTrace{}, errors.New("agent_id and session_id are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	trace := api.AgentTrace{ID: id("trace"), AgentID: req.AgentID, SessionID: req.SessionID, Name: req.Name, Status: req.Status, DurationMS: req.DurationMS, Tokens: req.InputTokens + req.OutputTokens, InputTokens: req.InputTokens, OutputTokens: req.OutputTokens, CostUSD: req.CostUSD, Metadata: req.Metadata, CreatedAt: now}
	s.data.Traces = append([]api.AgentTrace{trace}, s.data.Traces...)
	found := false
	// Sessions are scoped per agent: the same session id under two agents is
	// two sessions.
	for i := range s.data.Sessions {
		if s.data.Sessions[i].ID == req.SessionID && s.data.Sessions[i].AgentID == req.AgentID {
			s.data.Sessions[i].CurrentNode, s.data.Sessions[i].Status, s.data.Sessions[i].UpdatedAt = req.CurrentNode, req.Status, now
			s.data.Sessions[i].UsageAvailable = mergedUsageAvailability(s.data.Sessions[i].UsageAvailable, req.Metadata)
			s.data.Sessions[i].Turns++
			s.data.Sessions[i].InputTokens += req.InputTokens
			s.data.Sessions[i].OutputTokens += req.OutputTokens
			s.data.Sessions[i].CostUSD += req.CostUSD
			found = true
		}
	}
	if !found {
		s.data.Sessions = append([]api.AgentSession{{ID: req.SessionID, AgentID: req.AgentID, UserID: req.UserID, Status: req.Status, CurrentNode: req.CurrentNode, Turns: 1, InputTokens: req.InputTokens, OutputTokens: req.OutputTokens, CostUSD: req.CostUSD, UsageAvailable: mergedUsageAvailability(nil, req.Metadata), StartedAt: now, UpdatedAt: now}}, s.data.Sessions...)
	}
	return trace, s.persist()
}

func (s *Store) FeatureViews() []api.FeatureView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clone(s.data.Features)
}

// ApplyFeatureView upserts by name, mirroring `feast apply` semantics: the
// definition is declarative and re-applying replaces fields while keeping
// identity and materialization history.
func (s *Store) ApplyFeatureView(req api.ApplyFeatureViewRequest, actor string) (api.FeatureView, error) {
	if req.Name == "" || req.Entity == "" || len(req.Fields) == 0 {
		return api.FeatureView{}, errors.New("name, entity and at least one field are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Features {
		if s.data.Features[i].Name == req.Name {
			s.data.Features[i].Entity = req.Entity
			s.data.Features[i].Fields = req.Fields
			s.data.Features[i].Tags = req.Tags
			s.data.Features[i].Source = req.Source
			s.data.Features[i].TTLSeconds = req.TTLSeconds
			s.record("feature_view.applied", "feature_view", s.data.Features[i].ID, actor, nil)
			return s.data.Features[i], s.persist()
		}
	}
	view := api.FeatureView{ID: id("fv"), Name: req.Name, Entity: req.Entity, Fields: req.Fields, Tags: req.Tags, Source: req.Source, TTLSeconds: req.TTLSeconds, Status: "registered", CreatedAt: time.Now().UTC()}
	s.data.Features = append([]api.FeatureView{view}, s.data.Features...)
	s.record("feature_view.applied", "feature_view", view.ID, actor, nil)
	return view, s.persist()
}

func (s *Store) ReportMaterialization(name string, entityCount int, actor string) (api.FeatureView, error) {
	if entityCount < 0 {
		return api.FeatureView{}, errors.New("entity_count cannot be negative")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Features {
		if s.data.Features[i].Name == name {
			now := time.Now().UTC()
			s.data.Features[i].Status = "materialized"
			s.data.Features[i].OnlineEntityCount = entityCount
			s.data.Features[i].MaterializedAt = &now
			s.record("feature_view.materialized", "feature_view", s.data.Features[i].ID, actor, map[string]any{"entity_count": entityCount})
			return s.data.Features[i], s.persist()
		}
	}
	return api.FeatureView{}, ErrNotFound
}

func (s *Store) SetAgentTraffic(agentID string, weight int, actor string) (api.Agent, error) {
	if weight < 0 || weight > 100 {
		return api.Agent{}, errors.New("canary_weight must be between 0 and 100")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Agents {
		if s.data.Agents[i].ID == agentID {
			s.data.Agents[i].CanaryWeight = weight
			s.record("agent.traffic_updated", "agent", agentID, actor, map[string]any{"canary_weight": weight})
			return s.data.Agents[i], s.persist()
		}
	}
	return api.Agent{}, ErrNotFound
}

func (s *Store) RegisterTool(req api.RegisterToolRequest, actor string) (api.Tool, error) {
	if req.Name == "" || req.Version == "" || len(req.InputSchema) == 0 {
		return api.Tool{}, errors.New("name, version and input_schema are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.data.Tools {
		if v.Name == req.Name && v.Version == req.Version {
			return api.Tool{}, ErrConflict
		}
	}
	t := api.Tool{ID: id("tool"), Name: req.Name, Version: req.Version, Description: req.Description, Tags: req.Tags, InputSchema: req.InputSchema, Status: "ready", CreatedAt: time.Now().UTC()}
	s.data.Tools = append([]api.Tool{t}, s.data.Tools...)
	s.record("tool.registered", "tool", t.ID, actor, nil)
	return t, s.persist()
}

func (s *Store) CreateConnection(req api.CreateConnectionRequest, actor string) (api.Connection, error) {
	if err := ValidateConnectionRequest(req); err != nil {
		return api.Connection{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if connectionNameTaken(s.data.Connections, req.Name, "") {
		return api.Connection{}, ErrConflict
	}
	c := api.Connection{ID: id("conn"), Name: req.Name, Type: req.Type, Endpoint: req.Endpoint, SecretRef: req.SecretRef, Status: "pending", CreatedAt: time.Now().UTC()}
	s.data.Connections = append([]api.Connection{c}, s.data.Connections...)
	s.record("connection.created", "connection", c.ID, actor, nil)
	return c, s.persist()
}

// load reads the data file. existed is false only when the file does not
// exist; every other failure (permissions, truncation, corrupt JSON) is an
// error so the caller never mistakes an unreadable store for an empty one.
func (s *Store) load() (existed bool, err error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	var data state
	if err := json.Unmarshal(raw, &data); err != nil {
		return true, err
	}
	s.data = data
	digest := sha256.Sum256(raw)
	s.unconfirmed = &digest
	for i := range s.data.Agents {
		NormalizeAgentRecord(&s.data.Agents[i])
	}
	// Stores seeded by an earlier version did not mark their sample run.
	for i := range s.data.Runs {
		if s.data.Runs[i].ID == sampleRunID {
			s.data.Runs[i].Trigger = api.TriggerSample
		}
	}
	return true, nil
}

// syncFile flushes a file to stable storage; tests replace it to assert that
// persist syncs before it renames.
var syncFile = func(file *os.File) error { return file.Sync() }

// persist replaces the data file atomically and durably: the new contents are
// written and fsynced to a temp file, the previous version is kept as
// <path>.bak, the temp file is renamed over the data file, and the directory
// is fsynced so the rename survives power loss. A crash at any point leaves
// either the old or the new complete file, never a truncated one.
func (s *Store) persist() error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	return s.replaceState(raw, true)
}

// Re-establish the exact bytes seen at load or publication, preserving
// both the previous backup and unknown fields. A second directory sync
// alone cannot exclude a prior writeback error.
func (s *Store) confirmVerification() error {
	if s.unconfirmed == nil {
		return nil
	}
	raw, err := os.ReadFile(s.path) // #nosec G304 -- operator-configured store path
	if err != nil {
		return err
	}
	if sha256.Sum256(raw) != *s.unconfirmed {
		return errors.New("unconfirmed store changed")
	}
	return s.replaceState(raw, false)
}

func (s *Store) replaceState(raw []byte, backup bool) error {
	dir := filepath.Dir(s.path)
	tmp := s.path + ".tmp"
	err := writeSynced(tmp, raw)
	if err == nil {
		err = s.refused() // also here, so that the last backup survives
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if backup {
		if err := keepBackup(s.path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := s.refused(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		digest := sha256.Sum256(raw)
		s.unconfirmed = &digest
		return fmt.Errorf("%w: %w", ErrCommitUncertain, err)
	}
	s.unconfirmed = nil
	return nil
}

func (s *Store) refused() error {
	if s.mayReplace == nil {
		return nil
	}
	return s.mayReplace()
}

func writeSynced(path string, raw []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) // #nosec G304 -- the operator-configured data path
	if err != nil {
		return err
	}
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		return err
	}
	if err := syncFile(file); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// keepBackup hard-links the current data file to <path>.bak so the previous
// version survives the rename. Where hard links are unsupported it copies.
func keepBackup(path string) error {
	backup := path + ".bak"
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Link(path, backup); err == nil {
		return nil
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- the operator-configured data path
	if err != nil {
		return err
	}
	return writeSynced(backup, raw)
}

func syncDir(dir string) error {
	handle, err := os.Open(dir) // #nosec G304 -- the directory of the operator-configured data path
	if err != nil {
		return err
	}
	defer handle.Close()
	if err := syncFile(handle); err != nil && !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}

func (s *Store) record(action, resource, resourceID, actor string, metadata map[string]any) {
	if actor == "" {
		actor = "anonymous"
	}
	event := api.AuditEvent{ID: id("evt"), Action: action, Resource: resource, ResourceID: resourceID, Actor: actor, Metadata: metadata, CreatedAt: time.Now().UTC()}
	s.data.Audit = append([]api.AuditEvent{event}, s.data.Audit...)
}

// clone always returns a non-nil slice so list endpoints serialize as [] —
// never null — regardless of state.
func clone[T any](values []T) []T { return append([]T{}, values...) }

// Pipeline runs are updated asynchronously by execution engines. A shallow
// struct copy still aliases Steps, DependsOn, Logs, and Parameters, which lets a
// background step transition race with an HTTP encoder (or lets a caller mutate
// persisted state after the store lock is released). Always detach those fields
// at the repository boundary.
func clonePipelineRun(value api.PipelineRun) api.PipelineRun {
	value.Parameters = cloneJSONMap(value.Parameters)
	value.Steps = append([]api.PipelineStep{}, value.Steps...)
	for i := range value.Steps {
		value.Steps[i].DependsOn = append([]string{}, value.Steps[i].DependsOn...)
	}
	value.Logs = append([]api.RunLog{}, value.Logs...)
	value.Provenance = cloneProvenance(value.Provenance)
	return value
}

// cloneProvenance detaches every field: step reports write image digests into a
// run's provenance, and one run's record must never change with another's.
func cloneProvenance(value *api.RunProvenance) *api.RunProvenance {
	if value == nil {
		return nil
	}
	out := *value
	out.ImageDigests = maps.Clone(value.ImageDigests)
	if value.Overrides != nil {
		overrides := *value.Overrides
		overrides.Parameters = cloneJSONMap(overrides.Parameters)
		overrides.SelectedNodes = slices.Clone(overrides.SelectedNodes)
		overrides.Nodes = maps.Clone(overrides.Nodes)
		for name, node := range overrides.Nodes {
			if node.Resources != nil {
				resources := *node.Resources
				node.Resources = &resources
			}
			if node.Retries != nil {
				retries := *node.Retries
				node.Retries = &retries
			}
			node.Environment = maps.Clone(node.Environment)
			overrides.Nodes[name] = node
		}
		out.Overrides = &overrides
	}
	return &out
}

func clonePipelineRuns(values []api.PipelineRun) []api.PipelineRun {
	result := make([]api.PipelineRun, len(values))
	for i := range values {
		result[i] = clonePipelineRun(values[i])
	}
	return result
}

func cloneJSONMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	result := make(map[string]any, len(value))
	for key, item := range value {
		result[key] = cloneJSONValue(item)
	}
	return result
}

func cloneJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneJSONMap(typed)
	case []any:
		result := make([]any, len(typed))
		for i := range typed {
			result[i] = cloneJSONValue(typed[i])
		}
		return result
	case []string:
		return append([]string{}, typed...)
	default:
		return value
	}
}
func hasProject(values []api.Project, id string) bool {
	for _, v := range values {
		if v.ID == id {
			return true
		}
	}
	return false
}
func first(values []string) string {
	if len(values) > 0 {
		return values[0]
	}
	return ""
}

// lastID makes id strictly increasing. Wall clocks with microsecond
// resolution (macOS) otherwise give two records created in the same
// microsecond the same ID, and the second silently replaces the first.
var lastID atomic.Int64

// id returns prefix-<n>: n is the wall clock in nanoseconds, bumped past the
// previous ID so IDs stay unique and creation-ordered within a process.
func id(prefix string) string {
	for {
		last := lastID.Load()
		next := max(time.Now().UnixNano(), last+1)
		if lastID.CompareAndSwap(last, next) {
			return fmt.Sprintf("%s-%d", prefix, next)
		}
	}
}
func slug(value string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func defaultSteps(status string) []api.PipelineStep {
	// Must mirror the steps pipeline-runner/pipelines/training.py reports: the run only
	// completes when every templated step has reported, so a partial template
	// would mark the run succeeded while later steps are still executing.
	steps := []api.PipelineStep{{Name: "validate-data", Status: status, Image: "kionga/pipeline-runner:latest", Progress: 0}, {Name: "train-model", Status: status, Image: "kionga/pipeline-runner:latest", DependsOn: []string{"validate-data"}, Progress: 0}, {Name: "evaluate", Status: status, Image: "kionga/pipeline-runner:latest", DependsOn: []string{"train-model"}, Progress: 0}, {Name: "register-model", Status: status, Image: "kionga/pipeline-runner:latest", DependsOn: []string{"evaluate"}, Progress: 0}}
	if status == "succeeded" {
		for i := range steps {
			steps[i].Progress = 100
		}
	}
	return steps
}
