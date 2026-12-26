package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/kiongahq/platform/internal/agentteam"
	"github.com/kiongahq/platform/internal/redact"
	"github.com/kiongahq/platform/internal/store"
)

// The scheduler runs on every gateway replica. Exactly one replica runs a worker
// at a time because a worker runs only under a lease: a random token written with
// compare-and-set through store.UpdateDoc. Every later write checks the token, so
// a gateway that stalled past its lease loses the right to write, and therefore
// the right to start a tool, the moment another replica takes over.
const (
	teamSlotKind        = "team_run_slots"
	teamLeaseTTL        = 60 * time.Second
	teamLeaseRenew      = 20 * time.Second
	teamScanEvery       = 5 * time.Second
	teamWatchEvery      = 2 * time.Second
	teamPoolDefault     = 32
	teamSandboxRetain   = 24 * time.Hour
	teamSchedulerSystem = "system:team-scheduler"
)

// teamSlots enforces max_concurrent_workers across replicas. Entries expire with
// the lease that holds them, so a dead gateway's slot frees itself.
type teamSlots struct {
	Held   map[string]time.Time `json:"held"`
	Tokens map[string]string    `json:"tokens,omitempty"`
}

var teamKick = make(chan struct{}, 1)

// kickTeamScheduler asks for a scan now rather than at the next tick.
func kickTeamScheduler() {
	select {
	case teamKick <- struct{}{}:
	default:
	}
}

type teamEngine struct {
	verification *verificationSchedule
	checks       checkCapacity
	s            *Server
	owner        string
	now          func() time.Time
	jitter       func() float64
	leaseTTL     time.Duration
	renewEvery   time.Duration
	scanEvery    time.Duration
	watchEvery   time.Duration
	retain       time.Duration
	compactAt    int

	mu     sync.Mutex
	active map[string]bool
	sem    chan struct{}
	wg     sync.WaitGroup
}

func randomToken() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw)
}

func secureJitter() float64 {
	value, err := rand.Int(rand.Reader, big.NewInt(1000))
	if err != nil {
		return 0
	}
	return float64(value.Int64()) / 1000
}

func newTeamEngine(s *Server, owner string) *teamEngine {
	pool := teamPoolDefault
	if value, err := strconv.Atoi(os.Getenv("KIONGA_TEAM_WORKER_POOL")); err == nil && value > 0 && value <= 512 {
		pool = value
	}
	retain := teamSandboxRetain
	if value, err := strconv.Atoi(os.Getenv("KIONGA_TEAM_SANDBOX_RETENTION_SECONDS")); err == nil && value >= 0 {
		retain = time.Duration(value) * time.Second
	}
	compactAt := agentteam.DefaultCompactThreshold
	if value, err := strconv.Atoi(os.Getenv("KIONGA_TEAM_COMPACT_THRESHOLD_TOKENS")); err == nil && value > 0 {
		compactAt = value
	}
	return &teamEngine{s: s, owner: owner, compactAt: compactAt, now: func() time.Time { return time.Now().UTC() }, jitter: secureJitter,
		leaseTTL: teamLeaseTTL, renewEvery: teamLeaseRenew, scanEvery: teamScanEvery, watchEvery: teamWatchEvery, retain: retain,
		active: map[string]bool{}, sem: make(chan struct{}, pool)}
}

// StartTeamRuns runs the Agent Teams scheduler until ctx ends. Every replica may
// call it. Set KIONGA_TEAM_SCHEDULER=off to disable it on a replica.
// The returned channel closes after all leased workers finish draining.
func StartTeamRuns(ctx context.Context, data store.Repository) <-chan struct{} {
	if os.Getenv("KIONGA_TEAM_SCHEDULER") == "off" {
		log.Printf("team scheduler disabled by KIONGA_TEAM_SCHEDULER=off")
		done := make(chan struct{})
		close(done)
		return done
	}
	host, _ := os.Hostname()
	engine := newTeamEngine(&Server{store: data}, host+"-"+randomToken()[:8])
	log.Printf("team scheduler started (owner %s)", engine.owner)
	return engine.start(ctx)
}

type drainContextKey struct{}

func (e *teamEngine) start(ctx context.Context) <-chan struct{} {
	// Stop new steps and tools immediately. Keep a short, separately
	// cancellable window for the usage receipt of an in-flight model call.
	grace, stop := context.WithCancel(context.WithoutCancel(ctx))
	ctx = context.WithValue(ctx, drainContextKey{}, grace)

	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			select {
			case <-time.After(4 * time.Second):
			case <-done:
			}
		case <-done:
		}
		stop()
	}()
	go func() { defer close(done); e.run(ctx) }()
	return done
}

func (e *teamEngine) run(ctx context.Context) {
	ticker := time.NewTicker(e.scanEvery)
	defer ticker.Stop()
	for {
		e.scan(ctx)
		select {
		case <-ctx.Done():
			e.wg.Wait()
			return
		case <-ticker.C:
		case <-teamKick:
		}
	}
}

func (e *teamEngine) docs() store.Documents { return e.s.store }

// scan looks at every active run once.
func (e *teamEngine) scan(ctx context.Context) {
	index, err := store.GetDoc[teamIndex](e.docs(), teamIndexKind, teamIndexID)
	if err != nil {
		return
	}
	// Keep the cleanup deadline separate from live worker contexts.
	cleanup, cancel := context.WithTimeout(ctx, e.scanEvery)
	defer cancel()
	for id := range index.Runs {
		if ctx.Err() != nil {
			return
		}
		e.processRun(ctx, cleanup, id)
	}
}

func (e *teamEngine) processRun(ctx, cleanup context.Context, runID string) {
	run, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, runID)
	if errors.Is(err, store.ErrNotFound) {
		_ = teamIndexSet(e.docs(), runID, false)
		return
	}
	if err != nil {
		return
	}
	workers := teamWorkers(e.docs(), run)
	if run.Status == agentteam.RunRunning {
		for _, worker := range workers {
			if run.Verification == nil && worker.NotifyPending {
				e.notifyCoordinator(run, worker)
			}
		}
		if e.driveRun(ctx, run, workers) {
			return
		}
		run, err = store.GetDoc[agentteam.Run](e.docs(), teamRunKind, runID)
		if err != nil {
			return
		}
		workers = teamWorkers(e.docs(), run)
	}
	if run.Status != agentteam.RunRunning {
		e.settleRun(cleanup, run, workers)
	}
}

// A swarm hands back to the coordinator only after every report or failure
// reaches its inbox. LiveWorkers includes terminal workers with a pending hand-back.
func swarmPending(run agentteam.Run, workers []agentteam.Worker) bool {
	if run.Snapshot.Team.Orchestration != agentteam.OrchestrationSwarm {
		return false
	}
	// A replica can scan between requeuing the coordinator and requeuing
	// a cancelled specialist. That specialist has not handed back yet.
	for _, worker := range workers {
		if worker.Role == agentteam.RoleWorker && worker.Status == agentteam.WorkerCancelled {
			return true
		}
	}
	return len(workers) != len(run.WorkerIDs) || agentteam.LiveWorkers(workers) > 0
}

// driveRun enforces run-wide rules and schedules eligible workers. It reports
// true when the run stays running. These checks also cover a run with no active
// worker, which has no turn that could notice a suspended starter or a deadline.
func (e *teamEngine) driveRun(ctx context.Context, run agentteam.Run, workers []agentteam.Worker) bool {
	starter, lost, accessErr := e.s.starterAccess(run)
	if accessErr == nil && lost {
		e.failRun(run.ID, agentteam.ErrOwnerAccessLost, "The person who started this run lost access.")
		return false
	}
	if reason := agentteam.TeamBudget(run.Snapshot, sumUsage(workers), run.CreatedAt, e.now()); reason != "" {
		e.failRun(run.ID, agentteam.ErrBudgetExceeded, reason)
		return false
	}
	if run.ReportPlan != "" && run.Verification == nil {
		e.failRun(run.ID, "verification_failed", "Missing sealed report plan.")
		return false
	}
	if run.Verification != nil {
		if accessErr != nil || (e.verification == nil && run.ReportPlan == "") {
			return true
		}
		if !verificationStarter(starter, run) {
			e.failRun(run.ID, agentteam.ErrOwnerAccessLost, "Verification requires a current starter profile and project access.")
			return false
		}
		if run.ReportPlan != "" {
			e.scheduleReports(ctx, run, workers, starter)
			return true
		}
		e.scheduleChecks(ctx, run, workers)
		return true
	}
	for _, worker := range workers {
		if worker.ID != run.CoordinatorID {
			continue
		}
		switch worker.Status {
		case agentteam.WorkerCompleted:
			e.finishRun(run.ID, worker.Report)
			return false
		case agentteam.WorkerFailed:
			e.failRun(run.ID, worker.LastError, worker.LastErrorMessage)
			return false
		}
	}
	waitForSwarm := swarmPending(run, workers)
	now := e.now()
	for _, worker := range workers {
		if waitForSwarm && worker.ID == run.CoordinatorID {
			continue
		}
		decided := false
		if worker.Status == agentteam.WorkerWaitingApproval {
			decided = e.approvalDecided(worker)
		}
		if agentteam.Eligible(worker, decided, now) {
			e.launch(ctx, run.ID, worker.ID, decided)
		}
	}
	return true
}

func (e *teamEngine) approvalDecided(worker agentteam.Worker) bool {
	call, ok := agentteam.PendingCall(worker)
	if !ok || call.ApprovalID == "" {
		return true
	}
	approval, err := store.GetDoc[agentApproval](e.docs(), agentApprovalKind, call.ApprovalID)
	return err != nil || approval.view().Status != "pending"
}

// launch starts a worker unless this gateway already runs it or its pool is full.
func (e *teamEngine) launch(ctx context.Context, runID, workerID string, decided bool) {
	e.launchWhen(ctx, runID, workerID, decided, 0, nil)
}

// Run any blocking admission check only after obtaining local pool capacity.
func (e *teamEngine) launchWhen(ctx context.Context, runID, workerID string, decided bool, limit int, ready func() bool) {
	e.mu.Lock()
	if e.active[workerID] || (ready != nil && !e.checks.available(runID, limit, cap(e.sem))) {
		e.mu.Unlock()
		return
	}
	select {
	case e.sem <- struct{}{}:
	default:
		e.mu.Unlock()
		return
	}
	if ready != nil {
		e.checks.take(runID)
	}
	e.active[workerID] = true
	e.wg.Add(1)
	e.mu.Unlock()
	go func() {
		defer func() {
			e.mu.Lock()
			if ready != nil {
				e.checks.release(runID)
			}
			delete(e.active, workerID)
			e.mu.Unlock()
			<-e.sem
			e.wg.Done()
		}()
		if ready == nil || ready() {
			e.runWorker(ctx, runID, workerID, decided)
		}
	}()
}

func (e *teamEngine) acquireSlot(run agentteam.Run, workerID, token string) bool {
	expires := e.now().Add(e.leaseTTL)
	limit := run.Snapshot.Team.Limits.MaxConcurrentWorkers
	acquired := false
	err := e.updateSlot(run.ID, "team_run.slot_acquired", func(current teamSlots, _ bool) (teamSlots, error) {
		if current.Held == nil {
			current.Held = map[string]time.Time{}
		}
		now := e.now()
		for id, until := range current.Held {
			if !until.After(now) {
				delete(current.Held, id)
				delete(current.Tokens, id)
			}
		}
		// A held entry means another attempt owns this worker. Refusing here, rather
		// than sharing it, keeps a losing attempt from freeing the winner's slot.
		if _, held := current.Held[workerID]; held || len(current.Held) >= limit {
			return current, store.ErrSkipWrite
		}
		if current.Tokens == nil {
			current.Tokens = map[string]string{}
		}
		current.Tokens[workerID] = token
		current.Held[workerID] = expires
		acquired = true
		return current, nil
	})
	return err == nil && acquired
}

func (e *teamEngine) renewSlot(runID, workerID, token string) bool {
	renewed := false
	err := e.updateSlot(runID, "team_run.slot_renewed", func(current teamSlots, _ bool) (teamSlots, error) {
		if _, held := current.Held[workerID]; !held || current.Tokens[workerID] != token {
			return current, store.ErrSkipWrite
		}
		if !current.Held[workerID].After(e.now()) {
			return current, store.ErrSkipWrite
		}
		current.Held[workerID] = e.now().Add(e.leaseTTL)
		renewed = true
		return current, nil
	})
	return err == nil && renewed
}

func (e *teamEngine) releaseSlot(runID, workerID, token string) {
	_ = e.updateSlot(runID, "team_run.slot_released", func(current teamSlots, _ bool) (teamSlots, error) {
		if _, held := current.Held[workerID]; !held || current.Tokens[workerID] != token {
			return current, store.ErrSkipWrite
		}
		delete(current.Held, workerID)
		delete(current.Tokens, workerID)
		return current, nil
	})
}

func (e *teamEngine) updateSlot(runID, action string, update func(teamSlots, bool) (teamSlots, error)) error {
	return e.transition(runID, action, []string{}, func(c *teamChange) error {
		if action != "team_run.slot_released" && c.run.Status != agentteam.RunRunning {
			return errLeaseLost
		}
		_, err := store.UpdateDoc(c.tx, teamSlotKind, runID, update, "", "")
		return err
	})
}

// teamLease is this gateway's hold on one worker.
type teamLease struct {
	turnCtx   context.Context
	runID     string
	workerID  string
	token     string
	slotToken string
}

// acquireLease takes the lease with compare-and-set and applies the crash rule in
// the same write. Two schedulers racing here serialize on the row lock; the loser
// finds the winner's unexpired lease and backs off.
func (e *teamEngine) acquireLease(run agentteam.Run, workerID string, decided bool) (agentteam.Worker, *teamLease, bool, []string) {
	token := randomToken()
	takeover := false
	var unknown []string
	var worker agentteam.Worker
	err := e.transition(run.ID, "team_run.worker_acquired", []string{workerID}, func(c *teamChange) error {
		now := e.now()
		if c.run.Status != agentteam.RunRunning || c.run.ContentSHA256 != run.ContentSHA256 {
			return errLeaseLost
		}
		current := *c.workers[workerID]
		if !agentteam.Eligible(current, decided, now) {
			return errLeaseLost
		}
		takeover = current.LeaseOwner != ""
		tools := agentteam.ToolsFor(run.Snapshot, current.Role, current.Agent)
		_, unknown = agentteam.RecoverInterrupted(&current, func(name string) (agentteam.Class, bool) {
			tool, ok := agentteam.FindTool(tools, name)
			return tool.Class, ok
		}, randomToken)
		redactSettledArguments(&current)
		expires := now.Add(e.leaseTTL)
		started := now
		current.LeaseOwner, current.LeaseToken, current.LeaseExpiresAt = e.owner, token, &expires
		current.ActiveSince = &started
		current.Status, current.NextAttemptAt = agentteam.WorkerRunning, nil
		current.UpdatedAt = now
		worker = current
		*c.workers[workerID] = current
		c.changed[workerID] = true
		if takeover {
			c.run.ResumeCount++
			c.run.UpdatedAt = now
			c.saveRun = true
			c.events = append(c.events, teamEvent{Type: "run.resumed", RunID: run.ID, WorkerID: worker.ID, Agent: worker.Agent, Status: c.run.Status, ResumeCount: &c.run.ResumeCount})
		}
		for _, id := range unknown {
			c.events = append(c.events, teamEvent{Type: "worker.tool_result", RunID: run.ID, WorkerID: worker.ID, Agent: worker.Agent, Tool: eventToolName(toolNameOf(worker, id)), ToolCallID: id, Error: eventError(agentteam.ErrOutcomeUnknown, "The call was interrupted and was not run again.")})
		}
		return nil
	})
	if err != nil || worker.LeaseToken != token {
		return agentteam.Worker{}, nil, false, nil
	}
	return worker, &teamLease{runID: run.ID, workerID: workerID, token: token}, takeover, unknown
}

// apply writes under the lease. It fails with errLeaseLost once another gateway
// holds the worker, which is the fence that stops a stalled gateway.
func (e *teamEngine) apply(lease *teamLease, change func(*agentteam.Worker) error) (agentteam.Worker, error) {
	var saved agentteam.Worker
	err := e.transition(lease.runID, "team_run.worker_updated", []string{lease.workerID}, func(c *teamChange) error {
		now := e.now()
		w, err := c.leased(lease, e.owner, now)
		if err != nil || c.run.Status != agentteam.RunRunning {
			return errLeaseLost
		}
		if err := change(w); err != nil {
			return err
		}
		redactSettledArguments(w)
		c.save(w, now)
		saved = *w
		return nil
	})
	return saved, err
}

func (e *teamEngine) release(lease *teamLease) {
	_ = e.transition(lease.runID, "team_run.worker_released", []string{lease.workerID}, func(c *teamChange) error {
		w := c.workers[lease.workerID]
		if lease.token == "" || w.LeaseToken != lease.token || w.LeaseOwner != e.owner {
			return errLeaseLost
		}
		now := e.now()
		if w.LeaseExpiresAt != nil && now.After(*w.LeaseExpiresAt) {
			now = *w.LeaseExpiresAt
		}
		c.save(w, now)
		w.ActiveSince = nil
		w.LeaseOwner, w.LeaseToken, w.LeaseExpiresAt = "", "", nil
		return nil
	})
}

func (e *teamEngine) renew(lease *teamLease) error {
	_, err := e.apply(lease, func(w *agentteam.Worker) error {
		expires := e.now().Add(e.leaseTTL)
		w.LeaseExpiresAt = &expires
		return nil
	})
	return err
}

// keepAlive renews the lease and watches the run. It cancels the worker's context
// as soon as the lease is lost or the run stops, including from another replica.
func (e *teamEngine) keepAlive(ctx context.Context, cancel context.CancelFunc, run agentteam.Run, lease *teamLease, isWorker bool) {
	renew := time.NewTicker(e.renewEvery)
	watch := time.NewTicker(e.watchEvery)
	defer renew.Stop()
	defer watch.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-renew.C:
			if err := e.renew(lease); err != nil {
				cancel()
				return
			}
			if isWorker {
				if !e.renewSlot(run.ID, lease.workerID, lease.slotToken) {
					cancel()
					return
				}
			}
		case <-watch.C:
			current, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, run.ID)
			if err == nil && current.Status != agentteam.RunRunning {
				cancel()
				return
			}
		}
	}
}

func (e *teamEngine) runWorker(parent context.Context, runID, workerID string, decided bool) {
	run, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, runID)
	if err != nil || run.Status != agentteam.RunRunning {
		return
	}
	if !e.canCommitTeamWork(run.ID) {
		return
	}
	slotToken := randomToken()
	isWorker := workerID != run.CoordinatorID
	if isWorker {
		if !e.acquireSlot(run, workerID, slotToken) {
			return
		}
		defer e.releaseSlot(runID, workerID, slotToken)
	}
	worker, lease, _, _ := e.acquireLease(run, workerID, decided)
	if lease == nil {
		return
	}
	lease.slotToken = slotToken
	// A message can wake this worker while its lease is still held, so look again.
	if run.Verification == nil {
		defer kickTeamScheduler()
	}
	defer e.release(lease)
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	monitor := ctx
	if grace, ok := parent.Value(drainContextKey{}).(context.Context); ok {
		var stop context.CancelFunc
		monitor, stop = context.WithCancel(grace)
		lease.turnCtx = monitor
		stopWorker := cancel
		cancel = func() { stopWorker(); stop() }
	}
	var alive sync.WaitGroup
	alive.Add(1)
	go func() {
		defer alive.Done()
		e.keepAlive(monitor, cancel, run, lease, isWorker)
	}()
	defer alive.Wait()
	defer cancel()
	e.loop(ctx, run.ID, worker, lease)
}

func toolNameOf(worker agentteam.Worker, id string) string {
	for _, message := range worker.Transcript {
		for _, call := range message.ToolCalls {
			if call.ID == id {
				return call.Name
			}
		}
	}
	return "unknown"
}

// loop is the turn loop. Each pass re-reads the run and re-resolves the starter,
// so a cancellation or lost access stops the worker before its next model call
// or tool call.
func (e *teamEngine) loop(ctx context.Context, runID string, worker agentteam.Worker, lease *teamLease) {
	for {
		if ctx.Err() != nil {
			e.stopIfRunEnded(runID, lease, worker)
			return
		}
		run, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, runID)
		if err != nil {
			return
		}
		if run.Status != agentteam.RunRunning {
			e.cancelLeased(run, lease, worker)
			return
		}
		starter, lost, err := e.s.starterAccess(run)
		if err != nil {
			return
		}
		if lost {
			e.failRun(run.ID, agentteam.ErrOwnerAccessLost, "The person who started this run lost access.")
			e.cancelLeased(run, lease, worker)
			return
		}
		if run.Verification != nil {
			if run.ReportPlan != "" {
				e.executeReport(ctx, run, worker, lease)
				return
			}
			e.verifyLeased(ctx, run, worker, lease, starter)
			return
		}
		var proceed bool
		switch agentteam.NextStep(worker) {
		case agentteam.StepDeliver:
			worker, err = e.apply(lease, func(current *agentteam.Worker) error {
				agentteam.Deliver(current, randomToken)
				return nil
			})
			proceed = err == nil
		case agentteam.StepModel:
			worker, proceed = e.modelStep(ctx, run, worker, lease)
		case agentteam.StepTool:
			worker, proceed = e.toolStep(ctx, run, worker, lease, starter)
		case agentteam.StepEnd:
			worker, proceed = e.endStep(run, worker, lease)
		}
		if !proceed {
			if ctx.Err() != nil {
				e.stopIfRunEnded(runID, lease, worker)
			}
			return
		}
	}
}

// stopIfRunEnded handles a cancelled context: a stopped run cancels the worker,
// while a gateway shutdown leaves it for another replica.
func (e *teamEngine) stopIfRunEnded(runID string, lease *teamLease, worker agentteam.Worker) {
	run, err := store.GetDoc[agentteam.Run](e.docs(), teamRunKind, runID)
	if err == nil && run.Status != agentteam.RunRunning {
		e.cancelLeased(run, lease, worker)
	}
}

func (e *teamEngine) canCommitTeamWork(id string) bool {
	if err := e.s.store.TeamWriteCapacity(); err != nil {
		e.failRun(id, "team_outbox_full", "Team audit storage is full. Contact the operator.")
		return false
	}
	return true
}

// modelStep checks budgets, then makes one model call.
func (e *teamEngine) modelStep(ctx context.Context, run agentteam.Run, worker agentteam.Worker, lease *teamLease) (agentteam.Worker, bool) {
	if reason := agentteam.WorkerBudget(worker, run.Snapshot); reason != "" {
		return e.failWorker(run, lease, worker, agentteam.ErrBudgetExceeded, reason, false), false
	}
	workers := teamWorkers(e.docs(), run)
	// A tool call can wake a completed specialist inside this same lease.
	// Yield until it has handed back again before asking for a synthesis.
	if worker.Role == agentteam.RoleCoordinator && swarmPending(run, workers) {
		return worker, false
	}
	if reason := agentteam.TeamBudget(run.Snapshot, sumUsage(workers), run.CreatedAt, e.now()); reason != "" {
		e.failRun(run.ID, agentteam.ErrBudgetExceeded, reason)
		e.cancelLeased(run, lease, worker)
		return worker, false
	}
	// Crossing the threshold only compacts more. It never fails a worker: the
	// provider decides what is too long, through invalid_request below.
	if worker.LastInputTokens > e.compactAt && worker.Turns > worker.CompactedAtTurn {
		saved, err := e.apply(lease, func(current *agentteam.Worker) error {
			agentteam.AdvanceCompaction(current, e.compactAt)
			return nil
		})
		if err != nil {
			return worker, false
		}
		worker = saved
	}
	model := run.Snapshot.Team.Coordinator.Model
	if member, ok := run.Snapshot.Member(worker.Agent); ok {
		model = member.Model
	}
	if !e.canCommitTeamWork(run.ID) {
		return worker, false
	}
	if ctx.Err() != nil {
		return worker, false
	}
	turnCtx := ctx
	if lease.turnCtx != nil {
		turnCtx = lease.turnCtx
	}
	response, err := e.s.teamRunnerFor().Turn(turnCtx, turnRequest{
		RunID: run.ID, WorkerID: worker.ID, Turn: worker.Turns + 1, Model: model,
		System:          agentteam.SystemPrompt(run.Snapshot, worker.Role, worker.Agent),
		Messages:        turnMessages(worker),
		Tools:           agentteam.ToolsFor(run.Snapshot, worker.Role, worker.Agent),
		MaxOutputTokens: 8000,
	})
	if ctx.Err() != nil {
		if err == nil && response.Error == nil {
			e.chargeStoppedTurn(run, worker, lease, response.Usage)
		}
		return worker, false
	}
	if err != nil {
		log.Printf("team run %s worker %s: runner call failed: %s", run.ID, worker.ID, redact.String(err.Error()))
		return e.waitOrFail(run, worker, lease, agentteam.ErrProviderUnavailable, "The agent runner could not be reached.", 0)
	}
	if response.Error != nil {
		switch response.Error.Code {
		case "rate_limited", agentteam.ErrProviderUnavailable:
			return e.waitOrFail(run, worker, lease, response.Error.Code, response.Error.Message, response.Error.RetryAfterSeconds)
		case "invalid_request":
			return e.compactOrExhaust(run, worker, lease, response.Error.Message)
		}
		return e.failWorker(run, lease, worker, response.Error.Code, response.Error.Message, true), false
	}
	usage := response.Usage
	event := teamEvent{Type: "worker.turn", RunID: run.ID, WorkerID: worker.ID, Agent: worker.Agent, Role: worker.Role, Turn: worker.Turns + 1, Status: agentteam.WorkerRunning, Usage: &usage, OutputPreview: preview(response.Content)}
	saved, err := e.commitWorkerEvent(run, worker, lease, "team_run.turn", event, "", func(current *agentteam.Worker) error {
		agentteam.ApplyReply(current, agentteam.ModelReply{Content: redact.String(response.Content), ToolCalls: response.ToolCalls, Usage: response.Usage})
		return nil
	})
	if err != nil {
		log.Printf("team run %s worker %s: model reply commit failed (%T)", run.ID, worker.ID, err)
		code := "turn_commit_failed"
		if errors.Is(err, store.ErrTeamOutboxFull) {
			code = "team_outbox_full"
		}
		e.recordUncommittedTurn(run, worker, lease, usage, code)
		return worker, false
	}
	return saved, true
}

// A valid response can race the stop watcher. Keep only its cost, once,
// under the same live lease. Never commit a late answer or tool intent.
func (e *teamEngine) chargeStoppedTurn(run agentteam.Run, worker agentteam.Worker, lease *teamLease, usage agentteam.Usage) {
	e.recordUncommittedTurn(run, worker, lease, usage, "")
}

// If a reply commit failed, reconcile by turn number under the lease.
// A lost acknowledgement may already have advanced the turn. Otherwise
// stop and charge in one transaction, without accepting any new intent.
func (e *teamEngine) recordUncommittedTurn(run agentteam.Run, worker agentteam.Worker, lease *teamLease, usage agentteam.Usage, code string) {
	err := e.transition(run.ID, "team_run.stopped_usage", []string{worker.ID}, func(c *teamChange) error {
		if c.run.SettledAt != nil {
			return errLeaseLost
		}
		w, err := c.leased(lease, e.owner, e.now())
		if err != nil || w.Turns != worker.Turns {
			return errLeaseLost
		}
		// Shutdown cancels the context even when the run is healthy.
		// Charge the discarded reply but leave the next turn to a new lease.
		if c.run.Status == agentteam.RunRunning && code != "" {
			now := e.now()
			c.run.Status, c.run.Error, c.run.ErrorMessage = agentteam.RunFailed, code, "Model reply could not be committed. Check usage before resuming."
			c.run.UpdatedAt, c.run.FinishedAt = now, &now
			c.saveRun = true
		}
		w.Usage = w.Usage.Add(usage)
		w.Turns++
		c.save(w, e.now())
		return nil
	})
	if err != nil {
		log.Printf("team run %s: unable to record final usage (%T)", run.ID, err)
	}
}

// compactOrExhaust answers invalid_request. Below the top level it compacts further
// and tries again without spending a turn, so one level gets one retry and a request
// that is simply bad stops within agentteam.MaxCompactionLevel attempts. At the top
// level there is nothing left to remove.
func (e *teamEngine) compactOrExhaust(run agentteam.Run, worker agentteam.Worker, lease *teamLease, message string) (agentteam.Worker, bool) {
	raised := false
	saved, err := e.apply(lease, func(current *agentteam.Worker) error {
		raised = agentteam.RaiseCompaction(current)
		return nil
	})
	if err != nil {
		return worker, false
	}
	if raised {
		return saved, true
	}
	return e.failWorker(run, lease, saved, agentteam.ErrContextExhausted, "The model refused the request with old tool results already removed: "+message, true), false
}

// turnMessages sends only what the contract lists, never scheduler state. Old tool
// results go as markers; the stored transcript stays complete.
func turnMessages(worker agentteam.Worker) []turnMessage {
	transcript := agentteam.CompactedTranscript(worker)
	messages := make([]turnMessage, 0, len(transcript))
	for _, item := range transcript {
		message := turnMessage{Role: item.Role, Content: item.Content, ToolCallID: item.ToolCallID}
		for _, call := range item.ToolCalls {
			arguments := call.Arguments
			var object map[string]any
			if json.Unmarshal(arguments, &object) != nil || object == nil {
				arguments = json.RawMessage(`{}`)
			}
			message.ToolCalls = append(message.ToolCalls, turnToolCall{ID: call.ID, Name: eventToolName(call.Name), Arguments: arguments})
		}
		messages = append(messages, message)
	}
	return messages
}

// endStep handles a model turn with no tool call. A worker hands back what it
// said. A coordinator waits for live workers, sleeping until its inbox fills, or
// ends the run when none remain.
func (e *teamEngine) endStep(run agentteam.Run, worker agentteam.Worker, lease *teamLease) (agentteam.Worker, bool) {
	lastSaid := ""
	if n := len(worker.Transcript); n > 0 {
		lastSaid = worker.Transcript[n-1].Content
	}
	report := agentteam.Cap(redact.String(lastSaid), agentteam.MaxToolOutput)
	if boundaryLeak(report) {
		return e.failWorker(run, lease, worker, agentteam.ErrInvalidArguments, "The model returned internal message framing instead of a report. Check model compatibility.", false), false
	}
	saved, err := e.commitFinish(run, worker, lease, "", report)
	if errors.Is(err, errFinishBusy) || errors.Is(err, errFinishInbox) {
		// Re-read under the lease. A message may have arrived since the
		// transaction declined completion. Never park with a nonempty inbox.
		saved, err = e.apply(lease, func(item *agentteam.Worker) error {
			if len(item.Inbox) == 0 && item.Role == agentteam.RoleCoordinator {
				item.Status = agentteam.WorkerIdle
			}
			return nil
		})
		return saved, err == nil && len(saved.Inbox) > 0
	}
	if err != nil {
		return worker, false
	}
	return saved, false
}

// notifyCoordinator moves a hand-back or failure into the coordinator's inbox.
// The ID is stable until NotifyPending clears, so a re-drive cannot deliver twice.
func (e *teamEngine) notifyCoordinator(run agentteam.Run, worker agentteam.Worker) {
	err := e.transition(run.ID, "team_run.hand_back", []string{worker.ID, run.CoordinatorID}, func(c *teamChange) error {
		w := c.workers[worker.ID]
		lead := c.workers[run.CoordinatorID]
		if c.run.Status != agentteam.RunRunning || !w.NotifyPending || w.CompletionGeneration != worker.CompletionGeneration || lead.ID != c.run.CoordinatorID {
			return nil
		}
		body := fmt.Sprintf("Worker %s (%s) finished with status %s.\n\n%s", w.ID, w.Agent, w.Status, w.Report)
		if w.Status == agentteam.WorkerFailed {
			body = fmt.Sprintf("Worker %s (%s) failed: %s: %s", w.ID, w.Agent, w.LastError, w.LastErrorMessage)
		}
		id := fmt.Sprintf("%s:notify:%d", w.ID, w.CompletionGeneration)
		if err := agentteam.AddInbox(lead, agentteam.InboxMessage{ID: id, Source: "worker:" + w.Agent, Kind: "hand-back", Body: body}); err != nil {
			return err
		}
		w.NotifyPending = false
		lead.UpdatedAt = e.now()
		c.changed[w.ID], c.changed[lead.ID] = true, true
		c.events = []teamEvent{{Type: "worker.message", RunID: run.ID, From: w.ID, To: lead.ID, WorkerID: w.ID, Agent: w.Agent, MessagePreview: preview(body)}}
		return nil
	})
	if err == nil {
		kickTeamScheduler()
	}
}

// finishRun ends a running run successfully.
func (e *teamEngine) finishRun(runID, report string) {
	e.endRun(runID, agentteam.RunSucceeded, "", "", report, "team_run.succeeded")
}

// failRun fails a running run. The settle sweep then cancels its live workers.
func (e *teamEngine) failRun(runID, code, message string) {
	e.endRun(runID, agentteam.RunFailed, code, message, "", "team_run.failed")
	kickTeamScheduler()
}

func (e *teamEngine) endRun(runID, status, code, message, report, action string) {
	err := e.transition(runID, action, []string{}, func(c *teamChange) error {
		if c.run.Status != agentteam.RunRunning {
			return nil
		}
		now := e.now()
		if c.run.Verification != nil && status == agentteam.RunSucceeded {
			return nil
		}
		closeVerification(&c.run)
		c.run.Status, c.run.Error, c.run.ErrorMessage, c.run.Report = status, code, previewText(message, 500), report
		c.run.FinishedAt, c.run.UpdatedAt = &now, now
		c.saveRun = true
		return nil
	})
	if err != nil {
		log.Printf("team run %s: failed to record stop (%T)", runID, err)
	}
}

func runEventError(run agentteam.Run) *teamEventError {
	if run.Error == "" {
		return nil
	}
	return eventError(run.Error, run.ErrorMessage)
}
