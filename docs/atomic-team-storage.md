# Atomic team run admission

A new team run becomes eligible for scheduling only with its coordinator,
initial swarm workers, initial event tail, active index entry, audit event and
outbox record. Admission takes the run lock first, then worker IDs in sorted
order, then the event tail and the active index. The transaction only uses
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
Provider failures, approval records, cancellation, lease housekeeping,
hand-back delivery and final cleanup still have separate write paths. Future recovery decisions require their
own transaction with fresh lease, revision, receipt and budget checks.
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
The local outbox stops accepting new transactions at 100,000 entries.
No entries are silently discarded. Use PostgreSQL for sustained workloads
and monitor capacity well before this ceiling. The file backend has no
online drain and reaching the limit can stall active runs.

At capacity the scheduler fails running work with team_outbox_full before
dispatch. If another writer takes the last slot during inference, the
gateway fails the run and attempts a separate lease-fenced usage update.
This exceptional cost update and failure are not atomic. A crash or lease
loss can still lose the final charge. No rejected answer or tool intent
is published. Check provider usage before manually resuming. Reaching the
limit requires operator intervention. PostgreSQL commit acknowledgement
loss is also reported as commit_uncertain. Check the run before retrying.

A settled replay leaves the retention index untouched. Adaptive spawn
checks the coordinator lease inside the roster transaction. A known tool
receipt can also settle during failure while the original lease is valid.
