# Atomic team run admission

A new team run becomes eligible for scheduling only with its coordinator,
initial swarm workers, initial event tail, active index entry, audit event and
outbox record. Admission takes the run lock first, then worker IDs in sorted
order, then approval IDs in sorted order, the event tail and the active index. The transaction only uses
the supplied document updater. Calling the repository from inside the
callback can deadlock. Keep network calls and model execution outside it.

Use a stable idempotency key for each intended start. A response of 202
means a new admission, 200 means a matching replay and 409 means a conflict.
A storage error or disconnected client can leave the outcome uncertain.
Check the existing run before retrying with the same key. A retry fills
missing initial records from an older partial creation without resetting
existing workers. A no-op replay emits no second audit. A repair of a
previously saved run records team_run.reconciled.

## Backends

PostgreSQL uses a tenant-scoped transaction and the existing advisory and
row locks. The audit record and corresponding kionga.audit.operations
outbox entry commit with the documents. The existing outbox publisher runs
only when configured. Consumers should deduplicate by audit event ID.

The file store assumes one process per state path. Document writes stage
changed buckets behind the store lock. A write failure before rename leaves
the previous documents and audit visible. After rename, directory sync
failure returns an uncertain commit and keeps the new visible version in
memory. Check the saved state after restart. The local team_audit_outbox
bucket retains a copy of each transaction audit by event ID. By default no events leave this store. Account for file growth in backups.
An in-memory store loses everything on process exit.

## Worker commits

Successful model turns, tool start and result receipts, and successful
worker completions use the same transaction boundary. The gateway checks
the run ID and snapshot, worker membership, lease holder and expiry, turn
number and completion generation. A coordinator finish also locks the
roster and rejects live workers before committing the run result. Events
enter the tail in the transaction. Copying sealed pages, notifying the
coordinator and final cleanup happen later. The pending notification
flag survives a crash.

External execution stays outside the transaction. A failed receipt write
prevents dispatch. An uncertain non-repeatable call remains subject to the
existing crash rule. This does not guarantee exactly-once external effects.
Run changes now cover failure, retry, takeover, worker leases, slots,
messages, hand-back, approval requests and decisions, cancellation,
settlement, resume and cleanup. Each transition has a run audit and outbox
entry. Approval changes also retain their own audit and outbox identity.
Lease and slot renewals increase audit volume. The latest 500 audit rows
may hide older activity in the default view.

A failed hand-back keeps the worker notification pending. The coordinator
inbox and the worker notification flag change together with the message
event. Cancellation first records intent. Settlement waits for live
workers and atomically closes pending approvals, cancels remaining workers,
records total usage, appends the terminal event and updates scheduling.
Failed runs must finish settling before resume. Resume requeues eligible
workers and restores scheduling in the same transaction as the event.

After retention the scheduler records a cleanup intent in the internal
active index. Resume waits for that intent to clear. Sandbox deletion can
repeat after crashes or concurrent scans. Treat missing sandboxes as
already removed. Record successful removals under the original settlement
timestamp and resume count. A persistent manager error keeps the run
indexed for retry instead of abandoning it after 48 hours. Monitor these
runs and restore manager access before resuming. No remote operation
participates in the database transaction.

The paged event cache and stale index repair are housekeeping. The event
tail remains authoritative until a page copy succeeds. Future recovery
decisions need their own lease, revision, receipt and budget checks.
The generic file rollback change covers document update and delete,
including RAG summary records. Other file-store APIs retain their existing
persistence behavior.

## Verification

Run each command separately from the repository root.

```sh
go test -C go -race -count=1 ./internal/store
go test -C go -race -count=1 -run '^Test(Team|RAGStorageInvariants)' ./internal/httpapi
```

The second command exercises both stores when TEST_DATABASE_URL points
to a disposable migrated PostgreSQL database. Without it the tests run
locally against the file store. The CI Go job supplies this database.

Adaptive worker creation uses the same transaction for the reservation,
worker and spawn event. Finishing ignores missing legacy adaptive worker
reservations. A missing swarm member still blocks completion. A late
receipt can settle an already-started call during cancellation under its
original live lease. The receipt cannot restart a stopped run.

A file admission with uncertain durability returns HTTP 503 with
`commit_uncertain` and the run ID in the message. Compare retries using
the stored redacted input. Different inputs that redact identically are
indistinguishable, so always issue a new key for a different task.
The local outbox stops normal transactions at 98,976 entries and reserves
1,024 entries for shutdown, late costs and receipts up to a hard 100,000.
No entries are silently discarded. Use PostgreSQL for sustained workloads
and monitor capacity well before this ceiling. A disabled or stalled relay can exhaust capacity and stall active runs.

At capacity the scheduler fails running work with team_outbox_full before
dispatch. If another writer takes the last slot during inference, the
gateway reconciles the turn under its original lease. A turn that has not
advanced is charged and the run stopped together. A crash, lease loss,
exhausted reserve or unavailable storage can still lose the final charge. No rejected answer or tool intent
is published. Check provider usage before manually resuming. Reaching the
limit requires operator intervention. PostgreSQL commit acknowledgement
loss is also reported as commit_uncertain. Check the run before retrying.

A settled replay leaves the retention index untouched. Adaptive spawn
checks the coordinator lease inside the roster transaction. A known tool
receipt can also settle during failure while the original lease is valid.

If a reply cannot commit and the turn has not advanced, reconciliation
stops the run for operator inspection. A manual resume of a failed adaptive
run requeues the eligible coordinator but does not automatically recreate
cancelled specialists. Inspect their tool receipts before assigning new
work. Expired leases stop accruing active time at expiry. Logs identify deferred
cleanup by run ID and error type without printing manager responses.

Team and reusable agent definition edits and deletions also share the
local outbox and its normal capacity limit. PostgreSQL already writes
these through the document audit transaction. If capacity is exhausted
the local store refuses the edit before publishing it. Monitor occupancy
before enabling sustained writes. A full queue returns HTTP 503 with team_outbox_full. On commit_uncertain reload before retrying. Cleanup uses one shared five-second
deadline per scan independent of live worker contexts. An expired scan
leaves outstanding cleanup indexed for another attempt.

Reload the approval and run before acting on an uncertain decision.
Message delivery can also be uncertain. Inspect events before resending.
Renewal failures conservatively stop work. A valid late model response
under the same live lease charges usage once. Gateway shutdown leaves a
healthy run available for takeover. The discarded reply consumes a turn
but adds no answer or tool intent. Actual reply commit failures still stop
the run for inspection. A sandbox created as a run stops is recorded for
cleanup while the lease is valid. Loss of the lease or storage before that
receipt still requires manager-side expiry or operator reconciliation.


## Local team audit relay

Only on a single-process file store, set KIONGA_TEAM_AUDIT_RELAY=kafka
and KAFKA_REST_URL to an authorized Kafka REST v2 endpoint. Configure
KAFKA_REST_TOKEN_FILE if the endpoint requires it. Use TLS outside a
trusted local network. The default is off, even with a Kafka URL. Enabling
the relay exports existing queued events too. Restrict access to the
kionga.audit.operations topic. It receives audit IDs, actions, resource
identifiers, actors and timestamps. The relay does not send run documents.

Each pass attempts up to 100 records, oldest first. Allow for duplicate
delivery and deduplicate by audit ID. A record needs an explicit partition
and offset without a record error. A failed publish stalls that record
and the ones behind it. Confirmed entries leave the queue in one persisted
write. The audit log stays intact. A crash before acknowledgement can
redeliver confirmed records. Retry delay doubles up to one minute.
Check the relay warning, endpoint, token, topic permissions, available
disk and queue occupancy if progress stops. Do not edit the state file.
The PostgreSQL publisher requires the same per-record acknowledgement
on every topic, including commands. Before enabling the publisher, verify
that Kafka REST returns individual offsets. A status-only proxy will
leave events pending. After a successful command, the publisher looks for
eligible successors again within the same 100-row budget.
Migration 008 adds a nullable retry_after timestamp. Failed PostgreSQL
rows on every topic wait 2, 4, 8, 16, 32 and then 60 seconds between attempts.
Audit rows and unrelated commands can pass a failed row. For commands,
only the earliest unpublished sequence per tenant, topic and resource
key is eligible. An unresolved grant holds back a later revoke of that
grant. Investigate failed access deliveries promptly. An existing
workspace may remain active until the pending commands reach the consumer.
A publisher locks the individual command row across the broker call
and checks its attempt count before sending. Budget a database connection
per active publisher. Migration 008 builds a partial index. Schedule the
upgrade for a quiet period as index creation can block writes.
Drain old publishers before upgrading. Older gateways ignore both
the delay and ordering rule. This is publication order, not an end-to-end
guarantee. Broker partitions, ambiguous acknowledgements and consumer
retries can still cause duplicates and reordering.
Monitor attempts, oldest pending age and the warning on powers of two.
Alert on pending kionga.workspace.commands older than the access removal
objective. Check the affected subject through authorized operator tooling.
Verify single-partition ordered delivery for command topics before rollout.
The publisher does not assign partition keys.
Check the warning class, broker topic permissions and disk capacity.
All topics now record failure classes in outbox_events.last_error.
Limit table access. Older rows may still contain raw integration errors.
The retry delay applies after a recorded failure. A database error,
a hung publisher or a broker outage can still stall the queue.
Never mark an uncertain record as delivered manually.

## Shutdown and recovery

On interrupt or SIGTERM the gateway shares ten seconds between HTTP
shutdown, scheduler drain and relay exit. In-flight model requests have
up to four seconds within this window to return usage. New steps stop
immediately. Lease loss or run cancellation still interrupts a model
request. Team event streams exit on the signal. Ordinary requests keep their
HTTP shutdown grace. A provider that finishes after grace can still bill an unrecorded
turn. Reconcile usage before retrying. PostgreSQL close gets up to
two additional seconds. Allow at least this much termination grace plus
scheduling margin. The engine waits for worker cleanup before signalling
completion. A discarded reply can exhaust max_turns, leaving the worker
unable to resume. A timeout or hard process kill can lose the last usage
charge and delay takeover until lease expiry. Reconcile provider usage
and uncertain side effects before resuming.

TestTeamProcessDrain signals a disposable child running the real scheduler
with a scripted runner, reopens the file store and acquires the released
lease. TestGatewaySignalDrain signals a child with an open HTTP request and a delayed worker. TestGatewayDrain checks the wait and timeout separately.
This does not exercise a live cluster, real model, or Kafka broker.


### Process restart exercise

Run `go test -race -count=1 ./cmd/gateway -run '^TestGatewayRestart$'`
from go on Unix. Allow two minutes. The test runs the gateway startup
path in disposable child processes with a minimal static fixture,
loopback listeners, a scripted turn endpoint and a Kafka REST fixture.
It sends SIGKILL during an unresolved turn and unconfirmed audit, checks
the persisted lease, restarts against the same file, observes the same
audit ID and waits for real lease expiry. It checks one takeover,
settlement, usage from the returned reply, then restarts after SIGTERM.

A lost provider response can still cost money. Only the returned usage
is known. Reconcile externally using provider records. Never infer
exactly-once execution from a successful restart. This test does not
simulate power loss, live side effects, real Kafka or Kubernetes.

TestGatewayCommandCrash also kills the gateway during an ordinary sandbox
exec against a loopback manager fixture. It verifies that durable started
intent becomes outcome_unknown on takeover, with one dispatch in total.
This covers the existing worker command path. The planned step verification
dispatcher remains disabled. The two process cases add about two minutes
to the race suite. Use -short to skip real lease waits during quick checks.

### Verification receipts

After opening existing state or a rename with uncertain directory sync,
the first read-only team_run.verification_ transaction checks the file
against its in-memory digest and rewrites the exact bytes through a fresh
file sync, rename and directory sync. It preserves the previous backup.
A successful ordinary persistence also clears the uncertainty. A digest
mismatch blocks confirmation. Use one writer per file as before. An error still means durability is uncertain.
A confirmation does not append another audit or outbox entry. Recording
a receipt can use emergency queue capacity. Starting an intent cannot.
These hooks do not activate a plan writer or a verification dispatcher.

### Verification authority

Verification transactions can call VerificationProfile after locking the
existing run and worker and before mutation. It returns a copy of the
transaction actor's profile. PostgreSQL uses a tenant-scoped FOR SHARE
read on the same transaction. The file store reads under its write lock.
Missing profiles fail closed. A profile read error aborts the transaction
even if the callback ignores it. Never call repository access methods
recursively. Use a bounded context for verification. The file lock wait
honors cancellation, but an operating system file sync already in progress
can still outlast a deadline. This primitive does not authorize commands.

A successful read can return a suspended profile. Always refuse Disabled
and recheck project and operation grants. The cancellable file wait uses
TryLock and can time out under sustained reader contention. Treat that
as storage unavailability. Retry only the receipt within its original
budget. Never repeat a command to compensate for a lock timeout.
