# Team step transition tests

This internal Go package models dependency and recovery decisions. It is
disconnected from the scheduler, API and storage. Running a team still uses
the existing execution path. There is no new request or snapshot field.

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
