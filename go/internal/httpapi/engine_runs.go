package httpapi

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kiongahq/platform/internal/integrations"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/scheduler"
	"github.com/kiongahq/platform/internal/store"
	"github.com/kiongahq/platform/pkg/api"
)

// Pipelines report their own steps, and those reports drive a run. When the
// runner cannot report (no credential, crashed, lost), nothing would ever end
// the run in Kionga. The engine watch asks the engine about every unfinished run
// and closes the ones the engine has finished.
const (
	engineWatchActor = "system:engine-watch"
	engineLeaseID    = "engine-runs"
	engineCheckEvery = 15 * time.Second
	// The lease outlives the longest tick, so a live holder keeps it.
	engineLeaseTTL       = 60 * time.Second
	engineTickBudget     = 30 * time.Second
	engineRequestTimeout = 5 * time.Second
	engineRunsPerTick    = 50
	// After a failure only details can still arrive: step reports are applied
	// to a closed run too. After a completion the missing reports decide
	// between success and failure, and the runner resends undelivered ones
	// every minute, so wait longer than that.
	engineFailedGrace    = 30 * time.Second
	engineCompletedGrace = 2 * time.Minute
	// engineRemindEvery limits how often one lasting problem is logged.
	engineRemindEvery = 10 * time.Minute
	// engineMessageLimit bounds the engine's text in a run, in characters.
	engineMessageLimit = 500
	// engineMessageRead bounds how much of it is redacted, in bytes.
	engineMessageRead = 64 << 10
)

// engineEnd is the first time this replica saw an ended engine run while the
// Kionga run stood at updatedAt. It is kept in memory on purpose: after a gateway
// restart the wait starts again, which gives the runner time to resend what the
// gateway missed while it was down.
type engineEnd struct {
	state     string
	updatedAt time.Time
	since     time.Time
}

type engineWatch struct {
	s      *Server
	holder string
	now    func() time.Time
	after  string               // last run checked; the next tick continues behind it
	ended  map[string]engineEnd // by run id
	// Problems already logged: per run once, others again after engineRemindEvery.
	notedRuns map[string]string
	noted     map[string]time.Time
}

func newEngineWatch(s *Server, holder string) *engineWatch {
	return &engineWatch{s: s, holder: holder, now: func() time.Time { return time.Now().UTC() }, ended: map[string]engineEnd{}, notedRuns: map[string]string{}, noted: map[string]time.Time{}}
}

// StartEngineWatch keeps engine-run pipelines in step with the engine until ctx
// ends. Every gateway replica may call it; a lease keeps one active, and the
// store lets only one of them close a run. KIONGA_SCHEDULER=off disables it on a
// replica, as it does the other background loops.
func StartEngineWatch(ctx context.Context, data store.Repository) {
	if os.Getenv("KIONGA_SCHEDULER") == "off" {
		log.Printf("pipeline engine watch disabled by KIONGA_SCHEDULER=off")
		return
	}
	host, _ := os.Hostname()
	go newEngineWatch(&Server{store: data}, host+"-"+randomToken()[:8]).run(ctx, engineCheckEvery)
}

func (e *engineWatch) run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		e.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// tick checks a bounded number of unfinished runs once.
func (e *engineWatch) tick(ctx context.Context) {
	runs, err := e.s.store.UnfinishedEngineRuns()
	if err != nil {
		e.note("store", "pipeline engine watch: reading unfinished runs failed: %s", engineText(err.Error()))
		return
	}
	e.forget(runs)
	if len(runs) == 0 || !e.s.prefectConfigured() {
		return
	}
	if err := scheduler.AcquireLease(e.s.store, engineLeaseID, e.holder, e.now(), engineLeaseTTL); err != nil {
		if !errors.Is(err, scheduler.ErrNotLeader) {
			e.note("lease", "pipeline engine watch: taking the lease failed: %s", engineText(err.Error()))
		}
		return
	}
	ctx, cancel := context.WithTimeout(ctx, engineTickBudget)
	defer cancel()
	engine := e.s.prefectClient()
	for _, run := range e.batch(runs) {
		if ctx.Err() != nil {
			return
		}
		e.after = run.ID
		if !e.check(ctx, engine, run) {
			return
		}
	}
}

// batch returns the runs to check now. It continues after the last run checked,
// so runs that cannot be resolved never keep others from being looked at.
func (e *engineWatch) batch(runs []api.PipelineRun) []api.PipelineRun {
	start := 0
	for start < len(runs) && runs[start].ID <= e.after {
		start++
	}
	ordered := append(append([]api.PipelineRun{}, runs[start:]...), runs[:start]...)
	return ordered[:min(len(ordered), engineRunsPerTick)]
}

// forget drops what is remembered about runs that have finished.
func (e *engineWatch) forget(runs []api.PipelineRun) {
	live := map[string]bool{}
	for _, run := range runs {
		live[run.ID] = true
	}
	maps.DeleteFunc(e.ended, func(id string, _ engineEnd) bool { return !live[id] })
	maps.DeleteFunc(e.notedRuns, func(id, _ string) bool { return !live[id] })
}

// note logs a problem with the engine or the store, and repeats it only after
// engineRemindEvery while it lasts.
func (e *engineWatch) note(problem, format string, args ...any) {
	now := e.now()
	if last, ok := e.noted[problem]; ok && now.Sub(last) < engineRemindEvery {
		return
	}
	e.noted[problem] = now
	log.Printf(format, args...)
}

// noteRun logs a problem with one run once.
func (e *engineWatch) noteRun(runID, problem, format string, args ...any) {
	if e.notedRuns[runID] == problem {
		return
	}
	e.notedRuns[runID] = problem
	log.Printf(format, args...)
}

// check asks the engine about one run and closes it when the engine finished it
// and the wait is over. It returns false when asking about more runs is
// pointless this tick. No answer, or an unclear one, never changes a run.
func (e *engineWatch) check(ctx context.Context, engine integrations.Prefect, run api.PipelineRun) bool {
	request, cancel := context.WithTimeout(ctx, engineRequestTimeout)
	state, err := engine.FlowRunState(request, run.EngineRunID)
	cancel()
	if err != nil {
		switch status := integrations.HTTPStatus(err); {
		case errors.Is(ctx.Err(), context.Canceled): // shutting down
			return false
		case status == http.StatusNotFound:
			e.noteRun(run.ID, "404", "pipeline engine watch: the engine does not know run %s; its connection may have changed since. The run is left as it is.", run.ID)
			return true
		case status != 0:
			// The answer's body can hold anything, so only its status is logged.
			e.note(strconv.Itoa(status), "pipeline engine watch: the engine answered %d; runs are left as they are", status)
		default:
			e.note("unreachable", "pipeline engine watch: the engine could not be read; runs are left as they are: %s", engineText(err.Error()))
		}
		return false
	}
	status, reason, grace := engineOutcome(state, run)
	if status == "" {
		delete(e.ended, run.ID)
		return true
	}
	now := e.now()
	seen, known := e.ended[run.ID]
	if !known || seen.state != state.Type || !seen.updatedAt.Equal(run.UpdatedAt) {
		// First sight, or a report arrived since: the runner is still talking.
		e.ended[run.ID] = engineEnd{state: state.Type, updatedAt: run.UpdatedAt, since: now}
		return true
	}
	if now.Sub(seen.since) < grace {
		return true
	}
	e.close(run, state.Type, status, reason)
	return true
}

func (e *engineWatch) close(run api.PipelineRun, state, status, reason string) {
	closed, ok, err := e.s.store.CloseEngineRun(run.ID, store.EngineClose{EngineRunID: run.EngineRunID, SeenAt: run.UpdatedAt, Status: status, EngineState: state, Reason: reason}, engineWatchActor)
	if err != nil {
		e.noteRun(run.ID, "close", "pipeline engine watch: closing run %s failed: %s", run.ID, engineText(err.Error()))
	}
	if !ok {
		return
	}
	delete(e.ended, run.ID)
	log.Printf("pipeline engine watch: run %s closed as %s, engine state %s", run.ID, status, state)
	severity := "error"
	if status == "cancelled" {
		severity = "warn"
	}
	e.s.appendLogs([]api.LogEntry{{ProjectID: closed.ProjectID, PipelineID: closed.DefinitionID, RunID: closed.ID, Source: "platform", Severity: severity, Message: reason,
		Context: map[string]any{"status": status, "engine_state": state}}})
}

// engineOutcome decides how a run ends given the engine's state. An empty
// status means the run stays open.
func engineOutcome(state integrations.FlowRunState, run api.PipelineRun) (status, reason string, grace time.Duration) {
	reported, open := false, false
	for _, step := range run.Steps {
		if step.Status == "pending" {
			open = true
		} else {
			reported = true
			open = open || step.Status == "running"
		}
	}
	detail := ""
	if text := engineText(state.Message); text != "" {
		detail = " The engine's message: " + text
	}
	hint := ""
	if !reported {
		hint = " No step reported to Kionga. Check that the pipeline runner can sign in to the gateway (KIONGA_TOKEN)."
	}
	switch state.Type {
	case "FAILED":
		return "failed", "The pipeline engine reported that this run failed." + hint + detail, engineFailedGrace
	case "CRASHED":
		return "failed", "The pipeline engine reported that this run crashed." + hint + detail, engineFailedGrace
	case "CANCELLED":
		return "cancelled", "The run was cancelled in the pipeline engine." + detail, engineFailedGrace
	case "COMPLETED":
		if !open {
			return "", "", 0
		}
		return "failed", "The pipeline engine finished this run, but its results never reached Kionga, so the run is closed as failed. The pipeline runner must be able to sign in to the gateway (KIONGA_TOKEN).", engineCompletedGrace
	}
	return "", "", 0
}

// engineText makes the engine's text safe to store: secrets redacted first, so
// a cut can never hide the shape of one, then one line of printable characters
// of bounded length.
func engineText(text string) string {
	if len(text) > engineMessageRead {
		text = text[:engineMessageRead]
	}
	text = redact.String(strings.ToValidUTF8(text, " "))
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return ' '
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > engineMessageLimit {
		text = string(runes[:engineMessageLimit]) + " …[truncated]"
	}
	return text
}
