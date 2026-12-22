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

NewReportCheck accepts a closed object schema up to 16 KiB with 1–32
scalar properties and at least one declared required field. Pass rejects
reports over 64 KiB, duplicate keys, unknown properties, invalid types and
trailing data. Numbers are checked without rounding through floating point.
The validator has no reference loader and returns no report text. The limits
are local admission decisions for this prototype. No worker invokes it yet.
