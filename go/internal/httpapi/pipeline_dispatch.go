package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/kiongahq/platform/internal/execution"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

const defaultFunctionTimeout = 5 * time.Minute

// executionDefinition returns exactly what a run must execute: the
// definition revision pinned at submission, with the run's overrides
// applied. Falling back to the live definition only happens for legacy runs
// that predate revisions.
func (s *Server) executionDefinition(run api.PipelineRun) (api.PipelineDefinition, error) {
	definition, err := s.store.PipelineDefinition(run.DefinitionID)
	if err != nil {
		return definition, err
	}
	if run.Provenance != nil && run.Provenance.DefinitionRevision > 0 && run.Provenance.DefinitionRevision != definition.Revision {
		revision, err := store.PipelineRevision(s.store, definition.ID, run.Provenance.DefinitionRevision)
		if err != nil {
			return definition, fmt.Errorf("revision %d of %s is unavailable: %w", run.Provenance.DefinitionRevision, definition.ID, err)
		}
		definition.Jobs, definition.ExecutionMode = revision.Spec.Jobs, revision.Spec.ExecutionMode
		definition.Revision, definition.SHA256 = revision.Revision, revision.SHA256
	}
	if run.Provenance != nil && run.Provenance.Overrides != nil {
		definition.Jobs = ApplyNodeOverrides(definition.Jobs, run.Provenance.Overrides)
	}
	return definition, nil
}

// loadProblem says why the flow of a run could not be loaded. A run keeps its
// messages, so what the storage said stays in the gateway log.
func loadProblem(runID string, err error) string {
	if !errors.Is(err, store.ErrUnavailable) {
		return err.Error()
	}
	log.Printf("pipelines: run %s: reading its flow failed: %v", runID, err)
	return "The platform could not read the flow, so nothing started. Retry the run."
}

// ApplyNodeOverrides returns jobs with one run's node overrides applied and,
// when nodes were selected, only the selected nodes plus everything they
// depend on.
func ApplyNodeOverrides(jobs []api.PipelineJob, overrides *api.RunOverrides) []api.PipelineJob {
	out := make([]api.PipelineJob, 0, len(jobs))
	keep := selectedClosure(jobs, overrides.SelectedNodes)
	for _, job := range jobs {
		if keep != nil && !keep[job.Name] {
			continue
		}
		if override, ok := overrides.Nodes[job.Name]; ok {
			if override.Image != "" {
				job.Image = override.Image
			}
			if override.Resources != nil {
				job.Resources = *override.Resources
			}
			if override.Retries != nil {
				job.Retries = *override.Retries
			}
			if override.TimeoutSeconds > 0 {
				job.TimeoutSeconds = override.TimeoutSeconds
			}
			if len(override.Environment) > 0 {
				environment := map[string]string{}
				for key, value := range job.Environment {
					environment[key] = value
				}
				for key, value := range override.Environment {
					environment[key] = value
				}
				job.Environment = environment
			}
		}
		if keep != nil {
			deps := job.DependsOn[:0:0]
			for _, dependency := range job.DependsOn {
				if keep[dependency] {
					deps = append(deps, dependency)
				}
			}
			job.DependsOn = deps
		}
		out = append(out, job)
	}
	return out
}

// selectedClosure returns the selected nodes plus all their ancestors, or
// nil when no selection was made (run everything).
func selectedClosure(jobs []api.PipelineJob, selected []string) map[string]bool {
	if len(selected) == 0 {
		return nil
	}
	parents := map[string][]string{}
	for _, job := range jobs {
		parents[job.Name] = job.DependsOn
	}
	keep := map[string]bool{}
	var visit func(string)
	visit = func(name string) {
		if keep[name] {
			return
		}
		keep[name] = true
		for _, parent := range parents[name] {
			visit(parent)
		}
	}
	for _, name := range selected {
		if _, ok := parents[name]; ok {
			visit(name)
		}
	}
	return keep
}

// Everyone who may read a run reads the messages of its steps, so these name no
// gateway variables. The preflight and the Platform page tell people who can set
// up a runtime how to do it.
const (
	noFunctionRuntime = "Not run: no function runtime is set up. Ask an administrator to connect one."
	noPipelineEngine  = "Not run: no pipeline engine is set up. The run was only recorded. Ask an administrator to connect an engine."
)

// prefectFlow names the flow that the pipeline runner registers for a kind of run:
// one for every saved flow, and one for the built-in training pipeline.
func prefectFlow(definitionID string) string {
	if definitionID != "" {
		return "pipeline-definition"
	}
	return "training-pipeline"
}

// dispatchPipeline hands a recorded run to its execution engine. Container
// DAGs go to the pipeline runner (Prefect locally); function DAGs execute
// here against OpenFaaS. Engine rejections mark the run failed rather than
// leaving it queued; the engine's own error goes to the gateway log.
func (s *Server) dispatchPipeline(ctx context.Context, run api.PipelineRun) api.PipelineRun {
	if run.ExecutionMode == "functions" {
		definition, err := s.executionDefinition(run)
		if err != nil {
			failed, _ := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "load-definition", Status: "failed", Message: loadProblem(run.ID, err)}, "system")
			return failed
		}
		if runtime, err := s.functionRuntime(run.ProjectID); runtime == nil {
			return s.failWithoutFunctions(run, definition, err)
		}
		runCtx, done := s.startRunExecution(run.ID)
		go func() {
			defer done()
			s.executeFunctionPipeline(runCtx, run, definition)
		}()
		return run
	}
	if run.DefinitionID != "" && kubernetesExecutorEnabled() {
		return s.dispatchKubernetes(run)
	}
	engine, configured, err := s.activePrefect()
	if err != nil {
		log.Printf("pipelines: run %s: %v", run.ID, err)
		if failed, err := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "submit-to-engine", Status: "failed", Message: "The platform could not read which engine runs this, so nothing started. Retry the run."}, "system"); err == nil {
			return failed
		}
		return run
	}
	if !configured {
		failed, _ := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "submit-to-engine", Status: "failed", Message: noPipelineEngine}, "system")
		return failed
	}
	parameters := map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "parameters": run.Parameters}
	// A caller-provided run name is a label, never a deployment selector.
	flowName := prefectFlow(run.DefinitionID)
	if run.DefinitionID != "" {
		definition, err := s.executionDefinition(run)
		if err != nil {
			failed, _ := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "load-definition", Status: "failed", Message: loadProblem(run.ID, err)}, "system")
			return failed
		}
		payload := map[string]any{"id": definition.ID, "revision": definition.Revision, "sha256": definition.SHA256, "jobs": definition.Jobs}
		reuse, err := s.priorOutputs(run, definition.Jobs)
		if err != nil {
			return s.failWithoutPrevious(run, err)
		}
		if len(reuse) > 0 {
			payload["reuse"] = reuse
		}
		if run.Provenance != nil && run.Provenance.Overrides != nil && run.Provenance.Overrides.MaxParallelism > 0 {
			payload["max_parallelism"] = run.Provenance.Overrides.MaxParallelism
		}
		parameters["definition"] = payload
	}
	engineID, err := engine.CreateFlowRun(ctx, flowName, "kionga", run.Name, parameters)
	if err != nil {
		// The engine's address stays in the log, its answer goes nowhere: a
		// failure page can hold anything, secrets included.
		log.Printf("pipelines: run %s: submitting %s to the engine failed: %s", run.ID, flowName, engineProblem(err))
		failed, _ := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "submit-to-engine", Status: "failed", Message: "Could not submit the run to the pipeline engine. Check the gateway log."}, "system")
		return failed
	}
	if linked, err := s.store.SetRunEngine(run.ID, engineID); err == nil {
		return linked
	}
	return run
}

// failWithoutFunctions ends a run that has no function engine, so that it does
// not wait for one.
func (s *Server) failWithoutFunctions(run api.PipelineRun, definition api.PipelineDefinition, err error) api.PipelineRun {
	message := noFunctionRuntime
	if err != nil {
		log.Printf("pipelines: run %s: %v", run.ID, err)
		message = unreadEngine + " Nothing started. Retry the run."
	}
	for _, job := range definition.Jobs {
		if failed, err := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: message}, "system"); err == nil {
			run = failed
		}
	}
	return run
}

func (s *Server) executeFunctionPipeline(ctx context.Context, run api.PipelineRun, definition api.PipelineDefinition) {
	client, err := s.functionRuntime(run.ProjectID)
	if client == nil {
		s.failWithoutFunctions(run, definition, err)
		return
	}
	report := func(req api.UpdateRunStepRequest) {
		now := time.Now().UTC()
		req.At = &now
		_, _ = s.reportStep(run.ID, req, "system")
	}
	maxParallel := 0
	if run.Provenance != nil && run.Provenance.Overrides != nil {
		maxParallel = run.Provenance.Overrides.MaxParallelism
	}
	reuse, err := s.priorOutputs(run, definition.Jobs)
	if err != nil {
		s.failWithoutPrevious(run, err)
		return
	}
	start := func(ctx context.Context, job api.PipelineJob, dependencies map[string]any) (any, error) {
		if output, ok := reuse[job.Name]; ok {
			report(api.UpdateRunStepRequest{Step: job.Name, Status: "skipped", Message: reusedFrom(run)})
			return output, nil
		}
		payload, _ := json.Marshal(map[string]any{"run_id": run.ID, "project_id": run.ProjectID, "step": job.Name, "parameters": run.Parameters, "dependencies": dependencies})
		timeout := defaultFunctionTimeout
		if job.TimeoutSeconds > 0 {
			timeout = time.Duration(job.TimeoutSeconds) * time.Second
		}
		var raw []byte
		var err error
		attempts := job.Retries + 1
		cancelled := func(attempt int) (any, error) {
			report(api.UpdateRunStepRequest{Step: job.Name, Status: "skipped", Message: execution.CancelledMessage, Attempt: attempt, WorkloadKind: "openfaas-call", WorkloadID: job.Function})
			return nil, ctx.Err()
		}
		// timedOut and unchecked describe the last attempt only.
		var timedOut, unchecked bool
		for attempt := 1; attempt <= attempts; attempt++ {
			if ctx.Err() != nil {
				return cancelled(attempt)
			}
			// Recheck ownership before every attempt: pinned retries, reruns
			// and scheduled runs reuse a saved flow, and a name can change
			// hands between attempts while a retry waits out its backoff.
			function, checkErr := s.store.Function(job.Function)
			owned := checkErr == nil && function.ProjectID == run.ProjectID
			if errors.Is(checkErr, store.ErrNotFound) {
				checkErr = nil
			}
			timedOut, unchecked = false, checkErr != nil
			switch {
			case checkErr != nil:
				if ctx.Err() != nil {
					return cancelled(attempt)
				}
				// A store outage is not proof of lost ownership: count it as
				// a failed attempt so the step can retry.
				log.Printf("pipelines: run %s step %s: checking the owner of function %s failed: %v", run.ID, job.Name, job.Function, checkErr)
				err = checkErr
			case !owned:
				err := fmt.Errorf("function %s is not deployed in this project", job.Function)
				report(api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: err.Error(), Attempt: attempt, WorkloadKind: "openfaas-call", WorkloadID: job.Function})
				return nil, err
			default:
				report(api.UpdateRunStepRequest{Step: job.Name, Status: "running", Message: fmt.Sprintf("invoking function %s attempt %d/%d", job.Function, attempt, attempts), Attempt: attempt, WorkloadKind: "openfaas-call", WorkloadID: job.Function})
				invocation, cancel := context.WithTimeout(ctx, timeout)
				raw, err = client.Invoke(invocation, job.Function, payload)
				// Judge a timeout by the attempt's own deadline, never by
				// text a function could put in its error body.
				timedOut = invocation.Err() != nil && errors.Is(err, context.DeadlineExceeded)
				cancel()
				if err != nil && ctx.Err() != nil {
					return cancelled(attempt)
				}
				if err == nil {
					var output any
					if json.Unmarshal(raw, &output) != nil {
						output = string(raw)
					}
					s.keepOutput(run, job.Name, output, function.UpdatedAt)
					report(api.UpdateRunStepRequest{Step: job.Name, Status: "succeeded", Message: fmt.Sprintf("function %s completed (%d bytes)", job.Function, len(raw)), Attempt: attempt, WorkloadKind: "openfaas-call", WorkloadID: job.Function})
					return output, nil
				}
			}
			if attempt < attempts && job.RetryBackoffSeconds > 0 {
				select {
				case <-ctx.Done():
					return cancelled(attempt)
				case <-time.After(time.Duration(job.RetryBackoffSeconds) * time.Second):
				}
			}
		}
		var message string
		switch {
		case unchecked:
			message = fmt.Sprintf("could not check that function %s is deployed in this project; run the flow again", job.Function)
		case timedOut:
			message = fmt.Sprintf("function %s timed out after %s", job.Function, timeout)
		default:
			message = functionProviderMessage("invoke", err, true)
		}
		err = errors.New(message)
		report(api.UpdateRunStepRequest{Step: job.Name, Status: "failed", Message: message, Attempt: attempts, WorkloadKind: "openfaas-call", WorkloadID: job.Function})
		return nil, err
	}
	_, failures := execution.Run(ctx, definition.Jobs, run.Parameters, start, func(step, status, message string) {
		report(api.UpdateRunStepRequest{Step: step, Status: status, Message: message})
	}, maxParallel)
	if err, ok := failures["orchestrator"]; ok {
		report(api.UpdateRunStepRequest{Step: "orchestrator", Status: "failed", Message: err.Error()})
	}
	if len(failures) == 0 && ctx.Err() == nil {
		if err := s.store.DeleteDocument(functionOutputsKind, run.ID, "pipeline.outputs_deleted", "system"); err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Printf("pipelines: run %s: deleting the kept outputs failed: %v", run.ID, err)
		}
	}
}

// priorOutputs returns, for a rerun-from-failure, the recorded output of every
// node that succeeded in the previous run. With an error the run must not start:
// it would do finished work again, or do the rest with wrong data.
func (s *Server) priorOutputs(run api.PipelineRun, jobs []api.PipelineJob) (map[string]any, error) {
	if run.Provenance == nil || run.Provenance.Overrides == nil || run.Provenance.Overrides.RerunFromRunID == "" {
		return nil, nil
	}
	previous, err := s.store.Run(run.Provenance.Overrides.RerunFromRunID)
	if err != nil {
		return nil, err
	}
	out, _, err := s.finishedSteps(previous, jobs, run.Parameters)
	return out, err
}

// finishedStep is the result of a step of an earlier run.
type finishedStep struct {
	output any
	// unkept says that the step succeeded and that nobody kept its output.
	unkept bool
	// earlier says that the previous run had it from a run before that one.
	earlier bool
}

// finishedSteps returns the outputs that a rerun of previous takes over, and the
// names of the finished steps that would do other work now: the step, or one before
// it, has changed since. A rerunRefusal says why the rest cannot run.
func (s *Server) finishedSteps(previous api.PipelineRun, jobs []api.PipelineJob, parameters map[string]any) (map[string]any, []string, error) {
	finished, again, err := s.stepsOfRun(previous, jobs, parameters)
	if err != nil {
		return nil, nil, err
	}
	out, lost := map[string]any{}, map[string]bool{}
	for name, step := range finished {
		out[name] = step.output
	}
	for _, job := range jobs {
		if _, done := finished[job.Name]; done || !execution.ConditionMet(job, parameters) {
			continue // it needs no input
		}
		for _, name := range job.DependsOn {
			if finished[name].unkept {
				lost[name] = true
			}
		}
	}
	if len(lost) > 0 {
		return nil, nil, rerunRefusal("The output of " + strings.Join(sortedNames(lost), ", ") + " was not kept, and a later step needs it. Run the whole flow instead.")
	}
	return out, sortedNames(again), nil
}

// stepsOfRun finds what previous finished and jobs would do in the same way, also
// where previous had it from the run that it continued itself. A container step has
// the JSON it printed last (or its text) in its message. A function step has only a
// note there, and its output in functionOutputs.
func (s *Server) stepsOfRun(previous api.PipelineRun, jobs []api.PipelineJob, parameters map[string]any) (map[string]finishedStep, map[string]bool, error) {
	flow, err := s.executionDefinition(previous)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	if err != nil || previous.Provenance == nil || previous.Provenance.DefinitionRevision != flow.Revision {
		return nil, nil, rerunRefusal("Nobody recorded the flow as the previous run used it. Run the whole flow instead.")
	}
	if !sameJSON(parameters, previous.Parameters) && len(parameters)+len(previous.Parameters) > 0 {
		return nil, nil, rerunRefusal("The previous run used other parameters. Use the same ones, or run the whole flow instead.")
	}
	changed := changedSteps(flow.Jobs, jobs, nil)
	var kept functionOutputs
	functions := previous.ExecutionMode == "functions"
	if functions {
		if kept, err = store.GetDoc[functionOutputs](s.store, functionOutputsKind, previous.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		redeployed, err := s.redeployedSteps(previous, jobs, changed, kept)
		if err != nil {
			return nil, nil, err
		}
		changed = changedSteps(flow.Jobs, jobs, redeployed)
	}
	finished, again := map[string]finishedStep{}, map[string]bool{}
	for _, step := range previous.Steps {
		redo, exists := changed[step.Name]
		if step.Status != "succeeded" || !exists {
			continue
		}
		if redo {
			again[step.Name] = true
			continue
		}
		if functions {
			output, ok := kept.Steps[step.Name]
			finished[step.Name] = finishedStep{output: output, unkept: !ok}
			continue
		}
		var value any
		if json.Unmarshal([]byte(step.Message), &value) != nil {
			lines := strings.Split(strings.TrimSpace(step.Message), "\n")
			if json.Unmarshal([]byte(lines[len(lines)-1]), &value) != nil {
				value = step.Message
			}
		}
		finished[step.Name] = finishedStep{output: value}
	}
	if err := s.addEarlierSteps(previous, jobs, parameters, finished, again); err != nil {
		return nil, nil, err
	}
	dropUnfounded(jobs, parameters, finished, again)
	return finished, again, nil
}

// addEarlierSteps adds the steps that previous did not do itself, from the run that
// it continued. What cannot be used from there simply runs again.
func (s *Server) addEarlierSteps(previous api.PipelineRun, jobs []api.PipelineJob, parameters map[string]any, finished map[string]finishedStep, again map[string]bool) error {
	if previous.Provenance.Overrides == nil || previous.Provenance.Overrides.RerunFromRunID == "" {
		return nil
	}
	before, err := s.store.Run(previous.Provenance.Overrides.RerunFromRunID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	earlier, changed, err := s.stepsOfRun(before, jobs, parameters)
	var refusal rerunRefusal
	if errors.As(err, &refusal) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, step := range previous.Steps {
		if step.Status != "skipped" {
			continue
		}
		if result, ok := earlier[step.Name]; ok {
			result.earlier = true
			finished[step.Name] = result
		} else if changed[step.Name] {
			again[step.Name] = true
		}
	}
	return nil
}

// dropUnfounded leaves out each result that came from other input than the rerun
// has: a step before it runs again, or did so after the result was there. A step
// whose condition is not met has no result, and those after it do not wait for one.
func dropUnfounded(jobs []api.PipelineJob, parameters map[string]any, finished map[string]finishedStep, again map[string]bool) {
	idle := map[string]bool{}
	for _, job := range jobs {
		idle[job.Name] = !execution.ConditionMet(job, parameters)
	}
	for range jobs { // the list need not be in the order of the work
		for _, job := range jobs {
			for _, name := range job.DependsOn {
				step, done := finished[job.Name]
				input, there := finished[name]
				if !done || idle[name] || there && (input.earlier || !step.earlier) {
					continue
				}
				delete(finished, job.Name)
				if there || again[name] {
					again[job.Name] = true
				}
			}
		}
	}
}

// redeployedSteps names the steps that succeeded and look unchanged, but whose
// function was deployed again since: the same name can now do other work.
func (s *Server) redeployedSteps(previous api.PipelineRun, jobs []api.PipelineJob, changed map[string]bool, kept functionOutputs) (map[string]bool, error) {
	succeeded, redeployed := map[string]bool{}, map[string]bool{}
	for _, step := range previous.Steps {
		succeeded[step.Name] = step.Status == "succeeded"
	}
	for _, job := range jobs {
		if !succeeded[job.Name] || changed[job.Name] {
			continue
		}
		deployed, known := kept.Deployed[job.Name]
		if !known {
			return nil, rerunRefusal("Nobody recorded which deployment of function " + job.Function + " the previous run used. Run the whole flow instead.")
		}
		function, err := s.store.Function(job.Function)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if err != nil || !function.UpdatedAt.Equal(deployed) {
			redeployed[job.Name] = true
			continue
		}
		last, err := store.GetDoc[functionDeployment](s.store, functionDeploymentKind, job.Function)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		redeployed[job.Name] = last.Started.After(deployed)
	}
	return redeployed, nil
}

// functionDeployment says when the last deployment of a function began. The record
// of the function changes only when all of it worked, and by then the function can
// already do other work.
type functionDeployment struct {
	ProjectID string    `json:"project_id"`
	Started   time.Time `json:"started"`
}

const functionDeploymentKind = "function_deployment"

// beginDeployment must succeed before anything about a function changes. From then
// on no rerun uses what the function returned before.
func (s *Server) beginDeployment(w http.ResponseWriter, req api.DeployFunctionRequest) bool {
	_, err := store.UpdateDoc(s.store, functionDeploymentKind, req.Name, func(functionDeployment, bool) (functionDeployment, error) {
		// PostgreSQL keeps microseconds, and this must not be after the record that follows.
		return functionDeployment{ProjectID: req.ProjectID, Started: time.Now().UTC().Truncate(time.Microsecond)}, nil
	}, "", "system")
	if err != nil {
		writeUnavailable(w, "recording that a deployment begins", err)
	}
	return err == nil
}

// changedSteps tells for each of jobs whether it, or one it depends on, is one of
// redeployed or does other work than the step of that name in before.
func changedSteps(before, jobs []api.PipelineJob, redeployed map[string]bool) map[string]bool {
	old := map[string]api.PipelineJob{}
	for _, job := range before {
		old[job.Name] = work(job)
	}
	own := map[string]bool{}
	for _, job := range jobs {
		own[job.Name] = redeployed[job.Name] || !sameJSON(old[job.Name], work(job))
	}
	// A result was made from the one of a step that now does other work, or that no
	// longer runs because its condition changed. dropUnfounded follows this further.
	changed := maps.Clone(own)
	for _, job := range jobs {
		for _, name := range job.DependsOn {
			changed[job.Name] = changed[job.Name] || own[name]
		}
	}
	return changed
}

// work is job without what only says how much it may use, how often it is tried
// and what people read about it.
func work(job api.PipelineJob) api.PipelineJob {
	job.Resources, job.ResourceProfile, job.Description = api.JobResources{}, "", ""
	job.Retries, job.TimeoutSeconds, job.RetryBackoffSeconds = 0, 0, 0
	return job
}

func sameJSON(a, b any) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}

// functionOutputs are what the functions of an unfinished run returned, so that a
// rerun can continue with them. They are deleted once every step has succeeded.
type functionOutputs struct {
	ProjectID string         `json:"project_id"`
	Steps     map[string]any `json:"steps"`
	// Deployed says when the function that did a step had been deployed.
	Deployed map[string]time.Time `json:"deployed"`
}

const (
	functionOutputsKind    = "function_outputs"
	maxFunctionOutputBytes = 1 << 20 // of one run
)

// keepOutput stores what a step returned, and which deployment of its function
// returned it. When that fails the run goes on, and a rerun that needs one of them
// says that it is missing.
func (s *Server) keepOutput(run api.PipelineRun, step string, output any, deployed time.Time) {
	large := false
	_, err := store.UpdateDoc(s.store, functionOutputsKind, run.ID, func(kept functionOutputs, _ bool) (functionOutputs, error) {
		if kept.Deployed == nil {
			kept = functionOutputs{ProjectID: run.ProjectID, Steps: map[string]any{}, Deployed: map[string]time.Time{}}
		}
		kept.Steps[step], kept.Deployed[step] = output, deployed
		text, err := json.Marshal(kept)
		if large = err == nil && len(text) > maxFunctionOutputBytes; large {
			delete(kept.Steps, step)
		}
		return kept, err
	}, "", "system")
	if err != nil {
		log.Printf("pipelines: run %s: the output of step %s was not kept: %v", run.ID, step, err)
	} else if large {
		log.Printf("pipelines: run %s: the output of step %s was not kept: the outputs of the run are larger than 1 MiB", run.ID, step)
	}
}

// rerunRefusal says why a rerun cannot continue the run it names.
type rerunRefusal string

func (r rerunRefusal) Error() string { return string(r) }

func reusedFrom(run api.PipelineRun) string {
	return "Reused the output of run " + run.Provenance.Overrides.RerunFromRunID
}

// failWithoutPrevious ends a rerun that cannot tell which steps have succeeded.
func (s *Server) failWithoutPrevious(run api.PipelineRun, err error) api.PipelineRun {
	log.Printf("pipelines: run %s: reading the run that it continues failed: %v", run.ID, err)
	message := "The platform could not read the run that this one continues, so nothing started. Retry the run."
	if errors.Is(err, store.ErrNotFound) {
		message = "The run that this one continues no longer exists, so nothing started. Run the whole flow instead."
	}
	var refusal rerunRefusal
	if errors.As(err, &refusal) {
		message = refusal.Error()
	}
	failed, _ := s.reportStep(run.ID, api.UpdateRunStepRequest{Step: "load-definition", Status: "failed", Message: message}, "system")
	return failed
}
