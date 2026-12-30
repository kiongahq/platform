# Kubernetes workloads

On Kubernetes the gateway records each workload and creates a
`kionga.dev/v1alpha1` custom resource. The operator reconciles it and writes
status; the gateway reads that status back. The gateway never creates
Deployments, Services or InferenceServices itself, and no endpoint reports a
workload as running before the operator says it is.

## Mode

The gateway is in Kubernetes mode when `KIONGA_RUNTIME=kubernetes`, or when
`KIONGA_RUNTIME` is unset and `KUBERNETES_SERVICE_HOST` is present (every pod
has it). `KIONGA_RUNTIME=compose` forces Compose mode.

## Gateway settings

| Variable | Default | Purpose |
| --- | --- | --- |
| `KIONGA_TARGET_NAMESPACE` | `default` | Namespace of the workload custom resources (the operator's namespace) |
| `KIONGA_APPLICATIONS_BASE_DOMAIN` | empty | Applications are served at `https://<name>.<base domain>`; empty disables applications |
| `KIONGA_BUILD_REGISTRY` | empty | Registry prefix the operator pushes builds to; empty disables [image builds](image-builds.md) |
| `KIONGA_KEDA_INTERCEPTOR_URL` | `http://keda-add-ons-http-interceptor-proxy.keda:8080` | KEDA HTTP add-on interceptor used to invoke functions |
| `KIONGA_EXECUTOR` | automatic | `kubernetes` in Kubernetes mode; any other value sends container flows to the pipeline runner |
| `KIONGA_WEBSITE_URL` | empty | Link to the Kionga website in the console and on sign-in; empty hides it |

The gateway's service account needs, in the target namespace: get, list,
create, update and delete on `kiongaapplications`, `kiongafunctions` and
`kiongamodeldeployments`; get, list, create, patch and delete on
`kiongaimagebuilds`; list on `pods`; get on `pods/log`; list on `events`; get on `secrets`
(named, to check `secret_refs`); get on `deployments`.

`secret_refs` may name only Secrets labelled `kionga.dev/workload-secret=true`;
the operator skips any other Secret, so the gateway answers 422 for a
missing or unlabelled one. The gateway creates no workload Secrets itself.

## Applications

`/api/v1/applications` creates, lists, reads, replaces, deletes and redeploys
applications, and returns their pod logs and events. On Compose every endpoint
answers `409` with `{"error":"not_configured","message":…,"steps":[…]}`.
`steps` is empty, and `message` names no variable, for people who cannot add
connections. This holds for every `not_configured` answer.

Names are DNS labels that start with a letter. Platform host names (`api`,
`auth`, `console`, `www` and others) and the workspace host families
(`workbench-`, `ide-`, `langflow-`, `kionga-`) are reserved, and a name whose
host equals the console host is refused. `visibility` is `sso` (the default:
signed-in users, through the gateway), `public`, or `internal` (no host; the
application has no `url`).

The `KiongaApplication` spec carries `image` or `source {git, ref, contextDir,
dockerfile}`, `port`, `env [{name, value}]`, `secretRefs [{name}]`,
`resources {requests, limits}`, `replicas {min, max}`, `scaling {metric,
target}`, `healthPath`, `visibility`, optionally `runAsUser` and, after a
redeploy, `restartedAt`.
The gateway reads `status.phase`, `status.url`, `status.readyReplicas`,
`status.message`, `status.conditions` and `status.lastBuild`. Status maps to
`failed` (phase `Failed`, or `Ready=False` with reason `Failed`), `ready`
(`Ready=True`), `scaled-to-zero` (`Ready=True` with no ready replicas) and
otherwise `pending`. Responses carry `generation` (`metadata.generation`) and
`observed_generation` (`status.observedGeneration`); while the operator has
not observed the current generation the status is `pending`, so a client
waiting after an update never reads the previous rollout. The operator must
write `status.observedGeneration`.

### Source builds and status

`Ready` for a generation means the pods run the image built for that
generation. While the build for the current source (or a redeploy of it) is
running, the operator reports phase `Building` and `Ready=False` with reason
`Building`, and the gateway reports `pending`, even when an earlier build is
healthy. The earlier build's pods are left alone, a redeploy included: they
roll only once the new image exists. The message says whether the earlier
build is still serving or is deployed but not ready. A failed build is phase
`Failed` with reason `BuildFailed` and the build's message, followed by the
same note; the earlier build stays deployed and a function in that state can
still be invoked. A first build that fails leaves nothing deployed. Changing a
source workload to an image drops `status.lastBuild`.

A source build belongs to its one application or function. To build an image
once and run it in several places, or from a private repository, see
[image builds](image-builds.md).

### Container user

Application and function pods always run with `runAsNonRoot`, so the kubelet
refuses to start an image that runs as root, and one whose `USER` is a name
(it cannot tell whether that name is root). `run_as_user` on the application
and function requests (`runAsUser` in the spec) sets the numeric user the
containers run as: 1 to 2147483647. Root (0) is refused with 422 on
applications and 400 on functions, and by the CRD schema and the operator.
Leaving it out keeps the image's own user; a `PUT` or a function deploy
without it clears it. Nothing else in the pod security context changes.

When a pod of the current pod template is refused, the operator sets phase
`Failed` and `Ready=False` with reason `ImageRunsAsRoot` or
`ImageUserNotNumeric` and a message that names the image and both fixes: set
a numeric non-root user, or rebuild the image with a numeric non-root `USER`.
The gateway reports it as `failed` with that message. Refused pods left over
from the previous template do not fail a rollout that fixes the problem.

Logs and events come from pods labelled `kionga.dev/application=<name>`;
events are matched by object UID. `GET …/logs?follow=true` is a Server-Sent
Events stream: each line is `id: <cursor>`, `event: log`,
`data: {"pod", "container", "time", "line"}`, and the stream ends with
`event: end` and a reason. It is bounded (20 pods, `max_seconds` default 600,
at most 3600) and resumes from `Last-Event-ID` or `?since=`.

The id is an opaque cursor (`v1.` followed by base64url, at most about 440
characters) that records the last line delivered for each pod and container.
Send the last id back unchanged: each pod continues exactly after its own
last delivered line, so a line one pod delivers late is not lost and lines
sharing a timestamp are neither repeated nor dropped. A pod the cursor does
not know, such as one started after it was issued, is read from the time
the stream first opened. An RFC 3339 timestamp is accepted in place of a
cursor (every pod then skips lines at or before it), which is what clients
written before the cursor send. A resume point that is neither is refused
with `400 invalid_request`. A stream with no resume point starts each pod at
the first of its last `tail` lines; when several lines share that line's
timestamp all of them are sent, so a pod can deliver a few more than `tail`.

### Sign-in for `sso` applications and functions

Applications and functions share the host family `<name>.<base>`, and a
`visibility: sso` function signs callers in exactly as an application does.
One name is one workload: deploying a function with an application's name,
or creating or updating an application with a function's name, answers `409
conflict`. A name that both kinds already carry (records from before this
rule) is served as neither: its host and both console routes answer `409`
until one of them is renamed.
A function with `visibility: sso` or `public` follows the application host
name rules (starts with a letter, no reserved platform name or prefix, not
the console host); an `internal` function keeps the wider function name rules.
If the name check cannot be made, the deploy answers `503`.

For `visibility: sso` the operator sends the workload's host to the
gateway (an ExternalName Service `<name>-sso`, `KIONGA_SSO_UPSTREAM` on the
operator) and records the upstream in the annotation `kionga.dev/upstream`
(else `status.internalURL`). The gateway, with
`KIONGA_APPLICATIONS_BASE_DOMAIN` and `KIONGA_ALLOWED_ORIGIN` set:

1. redirects a request without an application session to
   `<console>/applications/<name>/sso?next=<path>` (for a function
   `<console>/functions/<name>/sso?next=<path>`), which needs a signed-in
   console session (signed-out visitors go to sign-in and come back);
2. checks the caller may use the workload's project (the applications
   service for an application, the functions service for a function, project
   assignment, not suspended), then hands a signed ticket (60 seconds, this
   workload only, single use) to
   `https://<name>.<base>/_kionga/sso`;
3. records the ticket as used, sets a host-only `kionga_app_session` cookie
   (8 hours) and returns to the path;
4. re-checks access on every request, then reverse-proxies to the upstream
   with `X-Kionga-Subject` set and its own cookie removed.

Tickets and sessions are signed with a key derived from `KIONGA_SIGNING_KEY`
(falling back to `KIONGA_CREDENTIAL_KEY` with the static key provider, then
`KIONGA_INTERNAL_TOKEN`), so every gateway replica
accepts them. A ticket works once: the gateway records its id in its own
store when it is redeemed (PostgreSQL, shared by every replica; in memory for
the single-process file store) and refuses a second use on any replica with
`401`. If the store cannot record the redemption the ticket is refused with
`503`; opening the application again starts a new sign-in. No extra service
or setting is needed. A function's tickets and sessions are marked as a
function's (an application's carry no mark, as before), so neither is ever
accepted for the other kind under the same name. Public and internal applications and functions are
never served by the gateway.

On Compose there is no host per workload: applications run only on
Kubernetes, and faasd functions are reached through
`/api/v1/functions/<name>/invoke` whatever their `visibility`.

## Functions

On Kubernetes, `POST /api/v1/functions` creates a `KiongaFunction` (`image`,
`port` 8080, `env`, `resources`, `visibility` (default `internal`, or `sso`, see [Sign-in](#sign-in-for-sso-applications-and-functions), or `public`), `replicas {min: 0, max: 5}` and `scaling
{metric: requests, target: 100}` by default, and `runAsUser` when the request
carries `run_as_user`; see [Container user](#container-user)). Compose keeps
faasd, which ignores `run_as_user`.

Request `annotations` are kept on the function record. Only `schedule`
reaches the `KiongaFunction`; `KiongaFunction` has no field for the others.

### Triggers

`GET /api/v1/functions` reports the triggers the install runs in `triggers`:
`["http", "async", "cron"]` on Kubernetes, `["http", "async", "cron",
"kafka"]` on Compose (faasd receives the annotations unchanged and its
cron-connector and kafka-connector act on them when they are installed). The
console's Deploy function form disables the others and says why.

Schedules. A deploy with `annotations.topic` `cron-function` and
`annotations.schedule` (five-field cron expressions, several separated by
`;`, at most 10) becomes `spec.schedules [{cron}]`. The operator keeps one
CronJob per entry, `<function>-cron-<index>`, owned by the function, so
removing an entry or the function removes it. Each CronJob:

- runs in UTC (`timeZone: Etc/UTC`);
- skips a slot while the previous call of the same schedule still runs
  (`concurrencyPolicy: Forbid`);
- calls once per slot, never retried (`backoffLimit: 0`), within 180 seconds;
- skips a slot it missed by more than 300 seconds
  (`startingDeadlineSeconds`), so downtime never replays old slots;
- keeps the last 3 succeeded and 3 failed Jobs.

The Job runs the operator image (`KIONGA_FUNCTION_TRIGGER_IMAGE` on the
operator) with `invoke-function`, which sends an empty `POST /` with
`X-Kionga-Trigger: schedule` where the gateway sends a call: through the KEDA
HTTP interceptor with the function's route host (this wakes a function at
zero replicas), or to its Service when it scales on CPU. A non-2xx answer
fails the Job; its pod log records the status, size and duration. The pods
carry `kionga.dev/component=function-schedule`, run as user 65532 with a
read-only root filesystem and no service account token.

The `Scheduled` condition on the `KiongaFunction` is `True` with the
expressions, or `False` with reason `TriggerImageNotConfigured`,
`InvalidSchedule` or `InvalidName`; the gateway appends a `False` message to
the function's `message`. The operator needs get, list, watch, create, update
and delete on `cronjobs` (batch) in the workload namespace.

Topics. Nothing on Kubernetes consumes a topic, so a deploy whose
`annotations.topic` names anything but `cron-function` answers `422
unsupported_trigger`, as does `cron-function` without a schedule, an invalid
cron expression or more than 10 schedules; nothing is created.

Invocations of a function scaled on requests go to the KEDA HTTP add-on
interceptor with the function's host in the `Host` header: `status.host`
when the operator reports it, otherwise `<name>.<namespace>.svc.cluster.local`.
A function at zero replicas has no ready endpoints, so a call to its Service
fails and nothing scales it up. The interceptor counts the pending request,
which the add-on's scaler turns into the scale-from-zero signal, and holds the
request until a replica is ready. A function scaled on CPU always keeps a
replica and is called on its Service directly.

`invoke-async` on Kubernetes accepts the call and runs it in the background of
the gateway replica that received it. There is no queue: a call is lost if
that replica stops before it completes. The outcome is logged with the call id.

## Agents

Agent deploys (`POST /api/v1/agents` and `POST /api/v1/agent-versions/{id}/deploy`)
accept `scaling {metric, target}`: `requests` (1 to 10000 concurrent requests
per replica, default 100) or `cpu` (1 to 100 percent). It becomes
`spec.scaling` on the `KiongaAgent`. The gateway invokes an agent at its `status.url`, which leads
through the KEDA HTTP interceptor when the agent scales on requests; until the
operator publishes it, the gateway falls back to the agent's Service.

## Model deployment

Registering, downloading and serving a model are three separate steps.
Registering saves a record: the name, the version and the address of the
weights. For a Hugging Face model the version is the exact commit. Registering
downloads no weights and starts no model server. The weights of a Hugging Face
model are downloaded only when you run the generated code in a workspace, and
Kionga does not record that download. A version takes requests only when its
deployment status is `serving`.

`POST /api/v1/models/{id}/deploy` applies one `KiongaModelDeployment` per
model name and project with `modelName`, `version`, `canaryWeight` and, for a
canary, `canaryVersion`. The stable version is `serving` once `Ready=True`
with `status.url`; the canary once `CanaryReady=True` (or `Ready=True` when
the operator reports no `CanaryReady`) with `status.canaryURL`. While a canary
or another change rolls out, a stable version that was serving keeps serving.
Status written for an older generation is ignored. Phase `Failed`, or the
readiness condition `False` with reason `Failed`, makes it `failed` with the
reason in `deployment_message`.
`GET /api/v1/models/{id}/deployment` returns the live status.

A canary weight from 1 to 99 needs a serving stable version. Invocations
through `POST /api/v1/models/{id}/predict` for either version are split by the
weight (`status.canaryWeight` when the operator reports it, else `spec.canaryWeight`): without a routing key, exactly `w` of every 100 consecutive calls go to
the canary, evenly spread; with an `X-Kionga-Routing-Key` header the choice is
sticky for that key. The `X-Kionga-Model-Version` response header names the
version that answered.

On Compose, Deploy needs `SERVING_MANAGER_URL`. Without it Deploy answers
`409 not_configured` and records nothing.

`GET /api/v1/models/{id}/input-example` returns a sample `/invocations`
payload for the model version, for the console's Test dialog. The gateway
reads the version's `MLmodel` file, and its saved input example when it has
one, through the MLflow server's `model-versions/get-artifact` route, so it
needs `MLFLOW_URL` (and `MLFLOW_TOKEN`, a secret, when MLflow requires one)
but no object storage credentials. `source` is `input_example` for the saved
example, or `signature` for a skeleton built from the signature's input names
and types with placeholder values. Without `MLFLOW_URL` the route answers 409
`not_configured`; a model with neither, a Hub reference or a version MLflow
does not know answers 404 `input_example_unavailable`; an MLflow that is
unreachable, refuses the gateway or fails on a file answers 502
`mlflow_unavailable`, never a derived skeleton. Redirects are not followed. The
`MLmodel` file is read up to 256 KiB and the sample up to 64 KiB.
