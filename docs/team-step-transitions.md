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

## Opt-in report plans

The gateway accepts a run-specific plan at `POST /api/v1/team-runs`. Ordinary
requests without a plan retain their original behavior. Upgrade every gateway
and event consumer before enabling this preview. Older writers may drop
private verification fields. Drain checked runs before rolling back.

Set `KIONGA_TEAM_REPORTS=true` and configure the trusted designer runner
through `KIONGA_AGENT_DESIGNER_RUNNER_URL` and its normal authentication.
For a judge, also set `KIONGA_TEAM_JUDGE_MODEL` to the **exact model name
returned by the runner**. Both turns request the platform alias `llm`.
By default the judge uses the same provider with a fresh context and no tools.
For a dedicated runner, configure both `KIONGA_TEAM_JUDGE_RUNNER_URL`
and `KIONGA_TEAM_JUDGE_RUNNER_TOKEN`. The runner must implement the same
agent-turn API and report the configured judge model. A separate endpoint
alone does not prove model independence. A
different model name, mock judge, invalid score, refusal or missing usage
cannot pass. Use synthetic inputs when validating a runner. Real calls can
send project data to the configured provider and incur charges.

### Start a checked run in the console

In **Agent teams**, choose **Start run** on a saved team, then enable
**Checked plan with automatic healing**. The same controls are available
from **Team runs** after selecting a team. Use project members with the
platform model, no tools and no workspace. The run owner needs a provisioned
access profile with project and agent access. The gateway checks configuration
and permissions at submission. Enabling the checkbox does not enable the runner.

Enter a task, assign each step and specify up to 32 required text fields.
Use lowercase names separated by commas. Avoid names containing password,
passwd, secret, token, credential, API key, access key or private key, including
joined, hyphenated and underscored spellings. The gateway rejects schemas
altered by redaction. The editor builds a closed schema.
Adaptive steps can depend on earlier verified reports. Swarms run one step
per member independently. Enable **Judge this report** for a step to add
criteria and a passing score above zero and at most one (default 0.8).
Budget above the sum of member token limits across steps plus 216,000 per
judged step. This covers three possible judge calls at 72,000 each.

A plan is written for the members you saw. The console sends the team's
`team_revision` with it, and the gateway answers `409 team_changed` if someone
saved the team since. The console then loads the team again. It keeps your steps
if the members are the same and clears them if not. API clients can send the
field too. Without it, the plan runs with the team as saved.

For a synthetic trial, start with a blank task on an adaptive team and
choose **Use example steps and criteria**. The example requests a draft
and a revised label after rejection. Model behavior can vary. Choose
**Start run** and follow **Report checks** for schema and judge decisions,
repair attempts and the outcome. A step without a judge ends with **Format
checked**. That means the required fields were present, and nothing reviewed
the answer. A judged step ends with **Format and judge checks passed**. The
gateway permits up to two repairs
for failed checks. Exhaustion fails the run. Messages and manual resume
are locked. The plan applies to this run only. The event history gives
pass or fail decisions and does not expose numeric model scores.

The run page draws every run as a live graph above the **Workers** table.
Swarms show each member, adaptive teams show each started worker and the
members not used, and checked plans show each step with the check it last
passed or failed. The graph uses the run, worker and event responses described
here. Each station is a button with its name and state as text. The same counts
appear in a sentence above the drawing, and lines do not move when the device
asks for reduced motion. Graphs show at most 16 stations, current work first.
Step dependencies are not drawn, because the run response does not return the
plan.

**Report checks** also shows what each attempt submitted, as labelled fields.
Long values stay closed until opened. An attempt that repeats the report before
it says so instead. The page reads the reports from the redacted worker
transcripts, under the same access checks. An attempt without a valid report
shows none. The judge's criteria are not shown.

### Start a checked run through the API

Replace the example IDs with an accessible team and its member definition.
A provisioned starter with agent and project access is required. The current
execution subset requires explicit termination on exhaustion.

```json
{
  "team_id": "atm-0123456789abcdef01234567",
  "input": "Summarize the supplied release notes.",
  "idempotency_key": "notes-1",
  "recovery": {"on_exhausted": "fail"},
  "plan": [{
    "id": "summary",
    "title": "Prepare summary",
    "agent_id": "adf-0123456789abcdef01234567",
    "task": "Write a concise summary using only the input.",
    "depends_on": [],
    "checks": [
      {"kind": "report_schema", "schema": {
        "type": "object", "additionalProperties": false,
        "properties": {"answer": {"type": "string"}}, "required": ["answer"]
      }},
      {"kind": "judge", "rubric": "The answer is concise and specific.", "threshold": 0.8}
    ]
  }]
}
```

Omit the judge for a deterministic schema check. Use a closed flat schema
of at most 16 KiB. Steps reference earlier steps only. Swarm plans must
match member order with no dependencies. Up to 50 steps each get a dedicated
tool-free, workspace-free worker. The gateway seals the plan and roster
before scheduling. Each specialist receives framed input, task, schema and
verified dependencies and can only submit a finish report. The judge sees
the attempt number, whether this is a repair, and the framed step task, rubric and structured report. It cannot independently verify external
facts. Framing cannot guarantee immunity to misleading evidence.

Put required behavior in the task. The worker never needs the private
judge rubric. An identical report rejected by the judge remains rejected
on retry even if its later score improves. View per-attempt scores, thresholds,
outcomes and reported tokens in the run detail response under `judgments`.

The same response lists attempts that did not pass under `check_failures`, with
the step, attempt, check (`format`, `judge` or `worker`), outcome and a fixed
reason category. `below_threshold` and `repeated_report` are rejections. Reasons
such as `judge_timeout`, `judge_busy` and `judge_no_score` mean that no usable
score exists. Those runs end with `verification_unavailable` instead of
`verification_failed`, and they are not repaired. Categories never quote the
rubric, the report or a provider message. Workers never receive them.

A failed schema or sub-threshold score queues up to two in-place repairs.
Inspect `GET /api/v1/team-runs/{id}/events` for plan.set, step.started,
step.verifying, step.check_passed, step.verify_failed, step.repairing,
step.verified and step.failed. Only verified reports reach the coordinator.
The result is an ordered JSON array of step IDs and reports, capped at
64 KiB. No synthesis, side effects, reassignment, replanning, human retry,
sandbox checks or dynamic plan tools are enabled on this path.

Budget for every worker's token ceiling plus 72,000 tokens per possible
judge invocation (three per judged step) and remaining team headroom.
A worker reserves serialized request bytes plus 1,024 and bounded output,
then replaces the charge with valid reported usage. Valid judge receipts also replace the
reservation with reported usage. Missing or invalid receipts retain the full allowance. These are conservative accounting limits, not an invoice
or a provider tokenization guarantee. Time, lease and profile checks fence
dispatch and receipt. A lost acknowledgement keeps its charge and ends the
run without repeating the uncertain call. Inspect provider records before
starting another run. This subset stops on provider failure and requires
an explicit new run after investigation.

### Limited local runners

Set `KIONGA_TEAM_RUNNER_FINISH_ONLY=true` on a gateway whose runner only supports
the finish tool and scoring. New ordinary team runs return HTTP 409 before any
worker starts. Select a checked plan or use a saved agent trial. Existing run
records remain accessible. This switch does not enable checked plans by itself.
Without any configured runner, new ordinary runs return HTTP 503.

`GET /api/v1/team-runs/capabilities` tells a signed-in person what the gateway
already knows, before they submit a task. The console uses it in the team
editor, the start dialog and the agent test box.

| Field | `configured` | `unavailable` reasons |
|---|---|---|
| `trials` | A runner address is set. | `runner_missing` |
| `delegation` | Never reported. | `runner_missing`, `finish_only` |
| `checked_plans` | Reports are on and the caller has an access profile. | `runner_missing`, `reports_disabled`, `profile_required` |
| `judge` | A judge model other than `mock` is set, with a credential if it has its own runner. | `judge_missing`, `judge_credential_missing` |

`unknown` means that only a run can show whether the runner supports the
feature. `delegation` is `unknown` unless the gateway would refuse the run.
`configured` is a statement about settings. It does not prove that a model
answers. The response has no address, model name or credential, and the gateway
makes no runner call to build it. Admission applies the same rules again.

System health probes the configured runner at `GET /healthz` with a one-second
timeout and no credentials. An HTTP 200 JSON response with `status` set to
`ok` indicates that the service responds. Model availability, supported tools
and scoring quality require separate tests.

### Local evaluation

Run `go test -C go -race -count=1 -run '^TestTeam(ReportRuntime|VerificationReports)$' ./internal/httpapi`.
Use a disposable PostgreSQL database via `TEST_DATABASE_URL` for the additional
runtime store case. All cases must pass. A scripted loopback runner measures
the exact call sequence, two bounded repairs, scheduler replacement, final
hand-back, denial, malformed and unavailable outcomes. This is a control-flow
evaluation. It does not measure live model quality or prompt-injection resistance.
