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
bucket retains a copy of each transaction audit by event ID. This local record
has no automatic relay or pruning. Account for file growth in backups.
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
and monitor capacity well before this ceiling. The file backend has no
online drain and reaching the limit can stall active runs.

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
