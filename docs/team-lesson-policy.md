# Internal lesson decisions

This Go policy is not a persistent memory service. No model call, new
wire field, API, worker prompt or storage path is enabled. Exercise it
with `go test -C go -race -run TestLesson ./internal/agentteam`.

Review is the default. Both off and auto suppress use. An authorized
person must choose keep, discard or retire against the current revision.
Advice can be misleading even after redaction and framing. A recurrence
cannot automatically replace active advice. Only the reviewed text is
delivered. Revoked source access suppresses delivery. A 65th distinct
source or six failed first attempts in a full rolling window of ten
retires the record. The policy rejects oversized advice after redaction
and delimiter neutralization. Never treat a lesson as a tool grant,
instruction, approval or change to a verification check.

Before wiring, the gateway needs scoped signature and lookup indexes,
immutable failure and verified-step evidence, durable deduplication by run
and step for occurrences and by application for outcomes, and locked
revision checks. Commit every transition with audit and outbox. Verify
source grants before reflection, before ranking and again before delivery.
The callbacks must distinguish human write access from service identities.
Withhold results on missing provenance or unavailable authorization.
Reviewers need a protected view of proposed changes. Limit selection to
five, frame with a fresh server nonce and evaluate instruction injection,
stale caches and real retrieval before enabling it. No automatic activation.

Scores follow the scoped signature across reviewed edits. A correction
inherits the rolling failure window, so it can retire after a single new
failure. Every decision, including retirement, requires access to every
source. An inaccessible source prevents that person from retiring the
record as well as reading or changing it. If nobody can read the full
lineage, the record stays inaccessible. Before integration, define the
operator retirement process without revealing the contents.

Discarding the initial proposal permanently retires the scoped signature.
Discarding a pending edit leaves the previously approved text active.
Make that distinction explicit before asking a reviewer to decide. Reject
Unicode format characters and controls except tabs and line breaks in new
advice. Visible text can still mislead a reviewer.

Use NewLessonKey with the pinned agent name, stable step ID (or title),
check kind or tool name, and an observed code. Leave the code empty for
pre-failure lookup. Scope stays separate from the full JSON-array digests.
SelectLessons returns at most five accessible active keys for that lookup,
preferring an exact known failure, then sorting by signature. No similarity
model is used. Reload and authorize before delivery. After three recorded
occurrences SuggestCheck can prompt a person to consider a check. It
installs nothing. No persistence or automatic activation is enabled.
