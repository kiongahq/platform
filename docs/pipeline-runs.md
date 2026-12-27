# Pipeline runs with Prefect

On Compose and single-host installations the gateway hands container pipelines, and
the built-in training pipeline, to a Prefect server. The
[pipeline runner](https://github.com/kiongahq/pipeline-runner) executes them and
reports each step back to the gateway. On Kubernetes the gateway runs the steps as
Jobs itself and none of this applies.

## Connect Prefect

1. Give the gateway the address of the Prefect API: set `PREFECT_API_URL`, or open
   **Platform**, add a connection of type `prefect` and activate it. An active
   connection wins over the variable.
2. Give the pipeline runner the same `PREFECT_API_URL`, and the gateway's address in
   `KIONGA_URL`.
3. Give the pipeline runner a credential for the gateway in `KIONGA_TOKEN`. It is
   required whenever the gateway requires sign-in. Use the value of the gateway's
   `KIONGA_INTERNAL_TOKEN`, which identifies platform services.

Testing the connection checks only that the gateway reaches Prefect. It does not check
that the runner can sign in to the gateway. Without a valid `KIONGA_TOKEN` the gateway
answers the runner's reports with 401. The runner does not resend a refused report, so
the results of that run are lost to Kionga. Set the token, restart the runner and
retry the run.

## How a run ends

Step reports decide the outcome. A run succeeds when every step reported success or
was skipped by the runner, and fails when a step reports a failure.

The gateway also asks Prefect about every unfinished run, every 15 seconds:

| Prefect says | Kionga does |
| --- | --- |
| Scheduled, pending, running, paused or cancelling | Nothing |
| Failed or crashed | Closes the run as failed after 30 seconds without a new report |
| Cancelled | Closes the run as cancelled after 30 seconds without a new report |
| Completed, and every step reported | Nothing: the reports already decided |
| Completed, and results are missing | Closes the run as failed after 2 minutes without a new report |
| Nothing: unreachable, 401, 404 or 5xx | Leaves the run as it is and writes a line in the gateway log |

The wait gives the runner time to deliver its last reports. After a gateway restart it
starts again. A completed run waits longer because the runner resends undelivered
reports every minute.

When the gateway closes a run:

- The run keeps the reason in `end_reason`, and the run page shows it. The gateway
  writes this text itself. It never copies Prefect's message, which can hold anything
  the flow printed. Open the flow run in Prefect for the details; the run page shows its
  id as the engine run id.
  This holds for a server that answers what it is asked. Bytes that a server sends without
  a request are written to the gateway log by Go's HTTP library, so connect only a Prefect
  server that you trust.
- Steps that reported keep their result. A step that had started is marked failed, or
  skipped when the run was cancelled. A step that never reported is marked skipped,
  with a message that no result arrived. It may still have run in the engine. Both kinds
  carry `unreported: true`.
- The run gets an `ended_at` time and one `pipeline.engine_closed` audit event.

A finished run stays finished. If a step's real report arrives later, it replaces what the
gateway wrote for that step and updates the progress. The run keeps its status.

## Reports that arrive late or twice

The runner resends what it could not deliver, so reports can arrive twice or out of order.
The gateway answers a report that is older than what it has with 200 and changes nothing.
It compares, in this order:

1. The attempt. A lower attempt is older.
2. The progress within one attempt. An end replaces a start and a start never replaces an
   end, whatever the times say.
3. The time the step reported. An earlier time is older.
4. Without a time, a report that moves a step backwards, or repeats what is recorded, is
   older.

After the gateway closed a step without a result, a result or a new attempt replaces what
it wrote. For a step that had never reported, its first start does too: the step did run,
so it shows as running until its result arrives. The run keeps its status.

The built-in training pipeline sends neither an attempt nor a time, so only the last rule
applies to it.

Prefect answers 404 for a run it does not know, for example after the active connection
moved to another server. Such a run stays open. Cancel it in the console.

## A run that stays queued

After one minute without a started step the run page says what to check. The usual
causes:

- The pipeline runner is not running, or is connected to another Prefect server.
- `KIONGA_TOKEN` is missing or wrong on the runner. Its log then shows
  `step report rejected` with `HTTP 401`.
- The gateway cannot reach Prefect. Its log then has lines that start with
  `pipeline engine watch:`.

With several gateway replicas one of them asks Prefect at a time. If it stops, another
takes over within a minute. `KIONGA_SCHEDULER=off` turns this off on a replica, together
with schedules, so leave it on for at least one.
