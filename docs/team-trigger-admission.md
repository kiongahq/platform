# Team trigger input checks

This internal Go policy has no live endpoint, scanner or secret provider.
It authenticates bytes and checks API invocation permission only. Run
`go test -C go -race -run TestTrigger ./internal/agentteam` with cached
dependencies. Tests use the public interoperability vector, no live key.

For integration, restrict webhook ingress to POST, limit reads to 64 KiB
before buffering and reject transformations, duplicate headers or trailers.
Use the raw bytes before parsing. Load an active, pinned deployment by
tenant and authorized route. Confirm that the trigger is enabled. Resolve
its secret using live activator access, with a unique key per deployment
and tenant. The signed envelope has no tenant field, so shared secrets
between tenants or deployments are unsafe. Recheck access and revision
under lock. A valid signature accepts timestamps within 300 seconds.
Never log raw input, signature, key or authorization data.

A successful check is insufficient to start work. Atomically claim a
delivery ID by tenant and deployment, or an API key by tenant, deployment
and caller bound to the body. Keep receipts at least 24 hours and through
completion. The same transaction needs budgets, breaker, concurrency and
queue checks, immutable snapshot, run admission, event, audit and outbox.
A duplicate must never create a second run. Frame payloads as untrusted
trigger input. Do not grant output access through invocation. Keep routes
disabled until those requirements and negative integration tests pass.
