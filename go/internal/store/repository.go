package store

import (
	"context"
	"encoding/json"

	"github.com/kiongahq/platform/pkg/api"
)

type Repository interface {
	TeamRunTransactions
	DesignTransactions
	Documents
	GetDocumentContext(context.Context, string, string) (json.RawMessage, error)
	ContextDocumentUpdater
	SignInState
	HubAccount(string) (HubAccount, error)
	SaveHubAccount(string, HubAccount) error
	// The lists of profiles, requests and tokens return an error when they
	// could not be read. An empty list means there are none.
	UserAccess() ([]api.UserAccess, error)
	AccessFor(string) (api.UserAccess, error)
	// UpsertUserAccess and DeleteUserAccess run the checks and the write as
	// one step. The error of a check is returned as it is, and nothing is
	// written. Every request that may take access away has to pass a check.
	UpsertUserAccess(string, api.UpsertUserAccessRequest, string, ...AccessCheck) (api.UserAccess, error)
	DeleteUserAccess(string, string, ...AccessCheck) error
	// DeleteLocalPassword removes a subject's password login in the same way:
	// it runs one after the other with the changes to profiles. ErrNotFound
	// means that the checks passed and there is no password.
	DeleteLocalPassword(string, string, ...AccessCheck) error
	AccessRequests() ([]api.AccessRequest, error)
	AccessRequestsFor(string) ([]api.AccessRequest, error)
	CreateAccessRequest(string, string, api.CreateAccessRequest) (api.AccessRequest, error)
	ReviewAccessRequest(string, api.ReviewAccessRequest, string) (api.AccessRequest, error)
	APITokensFor(string) ([]api.APIToken, error)
	CreateAPIToken(string, api.CreateAPITokenRequest) (api.CreatedAPIToken, error)
	RevokeAPIToken(string, string) error
	// ResolveAPIToken returns ErrNotFound only for a key that is unknown,
	// revoked or expired.
	ResolveAPIToken(string) (api.APIToken, error)
	BlogPosts() []api.BlogPost
	BlogPost(string) (api.BlogPost, error)
	UpsertBlogPost(string, api.UpsertBlogPostRequest, string) (api.BlogPost, error)
	DeleteBlogPost(string, string) error
	Projects() []api.Project
	// ProjectOwners returns the owner of every project by project id, "" for
	// none, or ErrUnavailable. Unlike Projects it is never only a part of them.
	ProjectOwners(context.Context) (map[string]string, error)
	Project(string) (api.Project, error)
	SetProjectRepository(string, api.SetProjectRepositoryRequest, string) (api.Project, error)
	Runs() []api.PipelineRun
	// RunsContext is Runs, but returns ErrUnavailable when they cannot all be read.
	// Use it when a missing run would allow something.
	RunsContext(context.Context) ([]api.PipelineRun, error)
	PipelineDefinitions() []api.PipelineDefinition
	PipelineDefinition(string) (api.PipelineDefinition, error)
	UpsertPipelineDefinition(string, api.UpsertPipelineDefinitionRequest, string) (api.PipelineDefinition, error)
	SetPipelineTriggerState(string, int, TriggerState) (api.PipelineDefinition, error)
	Functions() []api.Function
	// FunctionsContext is Functions, but returns ErrUnavailable like RunsContext.
	FunctionsContext(context.Context) ([]api.Function, error)
	// Function returns one function, ErrNotFound, or the read error, so a
	// caller deciding access never mistakes a failed read for "none".
	Function(string) (api.Function, error)
	UpsertFunction(api.DeployFunctionRequest, string, string) (api.Function, error)
	DeleteFunction(string, string) error
	Models() []api.Model
	Agents() []api.Agent
	// AgentsContext is Agents, but returns ErrUnavailable like RunsContext.
	AgentsContext(context.Context) ([]api.Agent, error)
	Tools() []api.Tool
	ServiceHealth(context.Context, bool) ([]ServiceHealth, error)
	Connections() []api.Connection
	// ConnectionsContext is Connections with the read error. It fails once ctx
	// has ended; the file store can still wait for its lock longer than that.
	ConnectionsContext(context.Context) ([]api.Connection, error)
	Audit() []api.AuditEvent
	Run(string) (api.PipelineRun, error)
	// RunsByID returns the runs with these ids that exist, in no fixed order. A
	// run that could not be read is an error, never a missing run.
	RunsByID(context.Context, []string) ([]api.PipelineRun, error)
	// CancelRun(runID, by, actor): by names the canceller in the run's log
	// (a subject, never an email); actor is the audit actor.
	CancelRun(string, string, string) (api.PipelineRun, error)
	// RetryRun(runID, owner, actor): owner is the new run's owner subject;
	// actor is the audit actor.
	RetryRun(string, string, string) (api.PipelineRun, error)
	SetRunEngine(string, string) (api.PipelineRun, error)
	// UpdateRunStep returns ErrStaleReport with the unchanged run for a report
	// older than what the run records.
	UpdateRunStep(string, api.UpdateRunStepRequest, string) (api.PipelineRun, error)
	// UnfinishedEngineRuns returns the queued and running runs submitted to
	// the pipeline engine, ordered by id.
	UnfinishedEngineRuns(context.Context) ([]api.PipelineRun, error)
	// CloseEngineRun(ctx, runID, end, actor) ends a run its engine finished. The
	// bool is false when the run finished or changed since the caller read it;
	// nothing is written then, so of several replicas exactly one closes it.
	CloseEngineRun(context.Context, string, EngineClose, string) (api.PipelineRun, bool, error)
	CreateProject(api.CreateProjectRequest, ...string) (api.Project, error)
	SubmitPipeline(api.SubmitPipelineRequest, ...string) (api.PipelineRun, error)
	RegisterModel(api.RegisterModelRequest, string) (api.Model, error)
	PromoteModel(string, string, string) (api.Model, error)
	DeployModel(string, int, string) (api.Model, error)
	// SetModelEndpoint records endpoint, deployment status and message.
	SetModelEndpoint(string, string, string, string) (api.Model, error)
	RollbackModel(string, string) (api.Model, error)
	DeployAgent(api.DeployAgentRequest, string) (api.Agent, error)
	SetAgentTraffic(string, int, string) (api.Agent, error)
	RegisterTool(api.RegisterToolRequest, string) (api.Tool, error)
	CreateConnection(api.CreateConnectionRequest, string) (api.Connection, error)
	// UpdateConnection replaces a connection's name, service, address and
	// credential reference; the bool records a passing check of the new target.
	// A change to an active runtime is refused with ErrRunsActive while a
	// pipeline is queued or running, checked in the same step as the write.
	UpdateConnection(string, string, api.CreateConnectionRequest, bool, string) (api.Connection, error)
	// ActivateConnection activates the connection the caller verified, and
	// refuses when its target changed since (ErrConnectionChanged) or while a
	// pipeline is queued or running (ErrRunsActive).
	ActivateConnection(api.Connection, string) (api.Connection, error)
	UpdateConnectionStatus(string, string, string, string) (api.Connection, error)
	// RecordConnectionCheck stores a check result for the record that was
	// checked, and refuses when its target changed since (ErrConnectionChanged).
	RecordConnectionCheck(api.Connection, string, string, string) (api.Connection, error)
	// RemoveConnection removes the connection with this ID while it still has
	// this version (ConnectionVersion). It refuses the active runtime
	// (ErrConnectionActive) and any other version (ErrConnectionChanged),
	// checked in the same step as the removal.
	RemoveConnection(connectionID, version, actor string) error
	AgentSessions(string) []api.AgentSession
	AgentTraces(string) []api.AgentTrace
	RecordTrace(api.RecordTraceRequest) (api.AgentTrace, error)
	FeatureViews() []api.FeatureView
	ApplyFeatureView(api.ApplyFeatureViewRequest, string) (api.FeatureView, error)
	ReportMaterialization(string, int, string) (api.FeatureView, error)
}
