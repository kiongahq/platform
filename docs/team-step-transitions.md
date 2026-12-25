# Team step transition tests

This internal Go package models dependency and recovery decisions. It is
used by an internal verification scheduler for already pinned candidates.
There is no production driver or public admission route. Ordinary teams
continue through the existing execution path. There is no new request or snapshot field.

Run `go test -C go -race -count=1 ./internal/agentteam`. The tests exercise
ordered dependencies, a failed second check, a successful repair, bounded
reassignment and replanning, and refusal of stale or duplicate results.
Only accepted output references are visible through Inputs. A step with
no checks is unverified and can only be admitted when checks are optional.

The caller must derive failures from trusted state and match the lease,
revision, worker and attempt when committing. It must enforce limits and
live grants, validate the snapshot and immutable check definitions,
preserve receipts and require human approvals. An uncertain effect requires
inspection. No transition issues an external call or authorizes replay.
These tests cannot prove restart safety or delivery of events.

NewReportCheck accepts a closed object schema up to 16 KiB with 1–32
scalar properties and at least one declared required field. Pass rejects
reports over 64 KiB, duplicate keys, unknown properties, invalid types and
trailing data. Numbers are checked without rounding through floating point.
The validator has no reference loader and returns no report text. The limits
are local admission decisions for this prototype. No worker invokes it yet.

SettleReport handles a single bound report schema on a non-sandbox worker.
Call it before publishing a completion. It checks run and worker identity,
live access, lease, revision, attempt and completion generation. It returns
a proposed plan and worker for one atomic commit. On failure it withholds
the report, queues bounded repair feedback through the existing inbox or
returns a recovery decision. Prior non-finish calls require inspection.
The caller must bind worker IDs to approved definitions, reserve budgets,
and keep completed reports immutable by worker ID and generation. The
package does not schedule a replacement, save a run or publish events.

FindReplacements scores distinct words in authorized capability cards from
the run snapshot. Only explicitly pinned reserves and selected members
qualify. ReplaceWorker checks authorization again, requires a live coordinator
lease and proposes a fresh worker and a worker slot together. Only matching
workspace and subset grants are eligible. This conservative path refuses
external call history and sandbox state. It requires a trusted locked list of
reserves and workers, a current run usage total and live resource checks.
The scheduler does not advertise a discovery tool or persist reserves yet.

A verified worker retains its pending hand-back. Context exhaustion and
oversize transcripts can request fresh context even when the worker failed.
If replacement is impossible, the gateway must call ReplacementUnavailable
with the locked revision, attempt and swarm mode. A swarm cannot replan.
Never use this transition for authority loss or a stale lease.

Treat provider waits before Fail, while the existing retry lease path
can continue. This package does not implement human resume or inspection
clearance. Reassignment, escalation and revision suppress normal hand-back.
The eventual gateway transaction must instead wake the coordinator with
that decision and block success while any required step remains unresolved.

For context failure, retain undelivered messages on the failed attempt
for inspection. Never forward them implicitly to a different agent.
A transcript over the byte limit with budget_exceeded counts as context
exhaustion. Swarms can repair but cannot dynamically assign or revise.
The concurrency cap queues an eligible replacement. Only total exhaustion
or no eligible selection permits fallback after exhausting alternatives.
Stale state requires reload, denied access and spent budgets stop recovery.
Even a prior successful read tool still forces inspection until the gateway
can prove its class and receipt against the immutable snapshot.

Before SettleReport the caller must verify the immutable snapshot digest
under the run lock. Never dispatch Revise for swarm mode. Reassignment
must save the non-resumable failed worker returned by SettleReport in the
same transaction as the plan decision. Do not apply a second Fail.
ErrIneligibleReplacement rejects a selection only. Try remaining eligible
names before fallback. ErrNoReplacement indicates a spent total limit.

All failed attempts except same-worker repair are terminal and cannot
be woken by a message. Replacement feedback carries the trusted field
list, never the failed report.

The internal sandbox verification adapter accepts a single relative file
path or a command argument vector. It uses the manager's confined file
reader for an immutable workspace. It requires explicit zero exit status
and a false timeout flag for commands. A missing receipt or timeout
requires inspection. No stdout or file content is returned. The admission
callback must verify pinned input, live access, the entire command policy,
lease and budget and commit intent first. Persist evidence under a new
fence. Tests use a synthetic backend. There is no live dispatch, judge
provider or claim of end-to-end sandbox confinement from these tests.

Only report-bound steps support replacement. File checks walk directory
listings from the root and reject symlink components and directories as
targets. A missing entry in a complete listing fails verification. Missing,
truncated or unreadable listings withhold verification. For command checks the dedicated
verification client uses only POST /sandboxes/{id}/exec-once. The manager
keeps the usual sandbox restrictions and disables command replay. Its
Kubernetes driver uses a single SPDY POST without redirects or fallback.
Unsupported transport, missing or malformed receipt, timeout, negative
exit and exit 125 or higher require inspection. Exit 1 through 124 fails
verification. Output truncation alone does not change an exit verdict.
The client discards stdout and stderr. Authorize the full executable and
arguments, including any interpreter, before recording intent.

Keep scheduler dispatch disabled until the contract is released, clients
are pinned, all managers are upgraded and durable intent and completion
checks are wired. Disable proxy retries. Single-attempt execution applies
per request. It cannot prevent a caller from submitting two requests.
Tests use local HTTP fixtures, a fake driver and no live sandbox runtime.

Require an explicit Kubernetes v4 or v5 completion status. Empty EOF cannot prove success. For a generic step without report binding, use ReplacementUnavailable after confirming no eligible replacement. Never treat a stale lease or access denial as exhaustion.

Progress follows the current plan order. It exposes only step ID, status
and attempt. Read it under the same lock as the definitions and revision.
Discovery cards include authorized definition IDs for identity checks. Select a replacement by its exact snapshot name. They do
not carry tool resource references. Neither view authorizes dispatch.

The local join test exercises the gateway verification client through
the real manager HTTP handler, with an in-memory driver for attestation
and execution. The manager logs only a bounded failure class for an
unconfirmed verification. Check upgrade HTTP status, access permissions
and protocol support before investigating a lost status stream.

Budget at most 30 seconds per command. Supply the original run deadline
to the verifier. It caps the manager timeout at the whole seconds left
and refuses dispatch below one second. Split slow checks into smaller
independent checks. A timeout is uncertain and requires inspection.

Kubernetes verification requires a direct API connection. Proxy routes
fail closed. Use dedicated per-worker sandboxes. After an interrupted
command the manager attempts one process sweep with no retry or restart.
A network failure can also prevent cleanup. Isolate the sandbox and
confirm no writer is active before inspecting or reusing the workspace.
A sweep does not prove that an external effect was rolled back.

The raw verifier reports intent_not_dispatched if it observes cancellation
or insufficient time after the claim and before calling the manager.
The scheduler must use execute, which closes that intent under the same
lease and attempt fence before returning intent_not_dispatched. Do not
close it again or charge a repair. If closure cannot be confirmed, follow
the reconciliation rules below.

### Recovery of sandbox verification

The internal scheduler has no production driver. No HTTP route admits a
new plan. Activation requires compatible readers, transactional run storage
and a trusted plan writer. The writer must install a ready slot for each
current step and supply a pure, locked check of the pinned plan, grants,
budgets and immutable workspace. Use the same run transaction for applying
the result to the plan and advancing its check index. Never use a free
standing response to unlock a dependent step.

The slot binds revision, attempt, worker, check index and hashes of the
candidate and check. Before dispatch, compare the run snapshot, tenant,
subject, worker, sandbox and current lease under lock. Only an acknowledged
claim permits a call. The slot records a nonce and lease digest. These
fields are private to storage and omitted from run list and detail views.

| Observation | Recovery |
| --- | --- |
| Claim failed and locked read confirms unchanged prior state and nonce (ready, unavailable or intent_not_dispatched) | Return intent_not_recorded. No call occurred. |
| Lost claim acknowledgement, own nonce still pending | Record intent_not_dispatched. A reread of this nonce already closed also confirms non-dispatch. Never close a competing nonce. |
| Lost receipt acknowledgement | Try the conditional receipt transaction at most three times total. Accept the same durable receipt without another audit. |
| Store still unavailable or conflicting ownership | Return reconcile_required. Reload under authority before proceeding. |
| Pending on same lease | Wait only for a known in-flight holder. Otherwise relinquish the lease. |
| Pending on lease takeover | Preserve outcome_unknown for commands. Only immutable file reads can be tried again. |
| File listing failed | Record unavailable. A missing backend before dispatch leaves the ready slot untouched. |
| Confirmed passed or check_failed | Only these outcomes may advance or fail a check. |

A confirmed intent_not_dispatched permits a fresh claim with a new nonce
on the next authorized invocation. No backend call was made. Every receipt
attempt uses the same observation, nonce and current authority. If the
last acknowledgement is lost, the caller must remember reconcile_required
and stop renewing. Release the lease or let it expire. A new holder reads
any committed result before considering a pending command unknown.
Never wait on your own pending claim. Only mutations emit audit and outbox
records, even when observations use the receipt transaction.

A terminal run or expired budget fences late writes. The terminal run
writer must retain unresolved intents for inspection. Never infer success
or failure from expiry. This adapter does not implement judge calls.

### Scheduler integration and release boundary

Test with `go test -C go -race -count=1 -run '^TestTeamVerificationScheduler$' ./internal/httpapi`.
The test creates synthetic candidates, simulates sandbox calls and uses
the gateway scheduler, concurrency slot, lease, release and starter checks.
Its local adapter is single-worker. Multi-row atomicity requires the
transactional store. No environment variable enables this path.

The internal batch covers revision one, attempt one of already frozen
sandbox candidates. It schedules verification of those outputs only.
It does not produce them or hand them to a model. Preparation is for a new
locked run only. Bind the run, project, starter, snapshot digest, dependency
order, task and workspace digests, member, worker, immutable output reference
and full check list. Each step needs its own worker and sandbox. Keep the
definition in trusted immutable storage. The journal holds hashes and
receipts. Never reconstruct missing slots as fresh work.

A scan restores the dependency graph from those receipts. A passed prefix
and the current result determine progress. The final receipt therefore
unlocks inputs in the same transaction. An intermediate pass advances to
the next check on a separate lease, retaining the previous receipt and
issuing no command during advancement. A failed or uncertain result keeps
dependents blocked. A lost advancement reply is resolved on the next scan.
A stopped run seals pending intents as unknown, without inferring a pass
or charging a repair. Disabled, unavailable and denied paths cannot fall
through to a legacy model turn or coordinator completion.

Before activation supply the released contract and upgraded readers and
managers, immutable definition storage, authoritative live policy and
budget checks and an atomic run transaction. The injected policy must be
pure and check the entire operation, trusted input provenance, workspace
isolation and active reservations. The current batch withholds hand-back
and final success even after all checks pass. A production writer must
integrate generation, recovery and human decisions, including a bounded
retry decision for unavailable or confirmed undispatched checks. Do not
enable this internal driver as a general-purpose worker loop.

While verification inputs are frozen, the message and resume routes return
HTTP 409 with verification_locked after checking access. Cancellation remains
available. A stale launch cannot automatically replace a closed unavailable
or undispatched receipt. On takeover a still-open immutable file read can be
claimed under the new lease and checked again. A closed failed listing
requires a separate retry decision. Never repeat an interrupted command.

The scheduled driver requires a provisioned starter profile. Each check
transaction reads it after locking the run and worker. A scoped starter
requires explicit project membership. Snapshot roles and ownership alone
cannot substitute for a missing grant. Revocation fences the receipt and a
transient profile error permits bounded receipt retries. A verification
manager still requires a separate policy for commands and workspace access.

Check the starter profile and project membership during preparation.
A driven verification run fails with owner_access_lost when the starter
lacks a profile or a scoped starter has only project ownership. Restoring
access cannot resume this frozen batch. Re-admission requires a fresh
authorized plan and prior inspection of any unresolved effect. When a runnable verification worker has
exhausted its budget or a ready command has under one second of active time
left, the scheduler fails the whole run with budget_exceeded. This seals
open intents, including commands still running on sibling workers, as unknown.
Failed, unknown, unavailable and undispatched slots are held for a decision
or the run deadline. They do not trigger this worker budget check. A missing transactional profile reader prevents leasing.

A missing backend or one without single-attempt command support holds a
ready command until a compatible backend is available, the run stops or
its deadline expires. Check manager support before investigating a held
command. File reads may still run with a positive subsecond worker budget.
Verification preflights and workers share the per-run concurrency cap and
use at most half of the local worker pool, rounded down with a minimum of
one. A single-slot pool cannot reserve separate capacity for ordinary work.

## Report plan integration preview

This separate internal driver is for synthetic integration tests. It has
no runtime registration, public tool, deployment flag or effect on ordinary
teams. It requires an atomic run transaction, a locked starter profile,
a trusted grant and reservation policy, and a preallocated set of unused
specialists without tools or workspaces. The coordinator admits one sealed
revision. Each definition binds its worker, member snapshot, task, ordered
dependencies, closed schema and optional single judge. Swarm order is fixed.
The driver checks worker token limits plus three judge allowances per step
against the remaining team budget at admission. The host must reserve time,
enforce provider input limits and keep capacity for other turns.

A start consumes only verified dependencies. The host must persist a fresh
charged, redacted finish turn without publishing a report. The driver checks
the last settled finish call against the start turn and current lease.
A schema failure or below-threshold score queues framed feedback on the
same worker, at most twice. Starting the next attempt is a separate leased
operation. The judge gets one tool-free call with framed evidence. It must
return a decimal in [0, 1] with at most nine fractional digits, the requested
model and positive usage within the allowance. The full allowance is charged
to coordinator input usage before dispatch even on an uncertain outcome.
This is conservative accounting, not a provider invoice. Transport failure
is uncertain. Missing, refused or malformed results cannot pass. A pending
intent after a lost acknowledgement requires inspection. Never replay it.

Only verified outputs enter the coordinator inbox. Finalization checks all
receipts and inbox items and returns the reports in plan order as JSON.
It refuses an aggregate above 64 KiB. This path does no synthesis.
Exhaustion, uncertainty and unavailable checks hold for intervention.
Automatic reassignment, replanning, human decisions, event projection,
provider-specific reservation and live scheduler dispatch remain gated.
Do not enable until the contracts release, compatible readers, atomic
storage and an independent review of the complete writer path.

Run `go test -C go -race -count=1 -run '^TestTeamVerificationReports$' ./internal/httpapi`.
The standalone fixture simulates leases and worker replies, scripts judge
responses and uses sequential in-memory updates. It does not demonstrate
transactional rollback or provider quality.

First start delivers the framed task, schema, rubric if present, and only
accepted dependencies. The host must restrict this path to finish calls.
A working attempt may rebind to the current worker lease after backoff or
takeover without changing the start turn. First settle any pending finish
under the new lease. Never rebind an open judge intent. A judge requires
at least a second of lease and run time at preparation. The host must
renew the lease during calls and cancel the call context on ownership
loss. The receipt checks the current lease, including renewals.
Oversize final JSON returns a distinct aggregate error and leaves the
run unfinalized. Allow space for escaping and framing when choosing a
report schema. No attempt to truncate or summarize is made.

Use the report driver's read-only prepare operation for worker requests.
It replaces the ordinary prose report format with the checked schema in
the system prompt and offers only finish. It does not dispatch a turn,
reserve model calls or enforce exactly-once model invocation. The host
must serialize dispatch and hold the lease. A worker failed through the
ordinary failure path stays held with its notification pending. Its siblings
can record receipts, but it cannot publish that failure as an accepted
output, resume automatically or allow successful finalization. Inspect
the failure and cancel or wait for the original deadline.

Call the report driver's finish operation after each persisted reply and
all of its finish results. Prose without a finish, multiple settled finish
calls or a failed finish result consume one schema failure. Pending calls,
inconsistent call history and any other tool name hold for inspection.
Do not execute unoffered tools or automatically retry a held step.
