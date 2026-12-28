# Access rules and policy evaluation

Access combines identity, role baselines, user and group policy attachments,
service/project assignments and operational resource limits. The gateway is the
authority; hiding a UI action is not an authorization boundary.

## Define access

1. Provision the user's stable subject, role, services, projects and compute/storage limits.
2. Create a group containing user subjects. IDs use 2–63 lowercase letters, digits or hyphens. Groups do not nest.
3. Create a policy containing named statements with `effect`, `actions`, `resources` and optional `conditions`.
4. Attach the policy to a user or group. A policy without an attachment does not grant anything.
5. Simulate the actual subject/action/resource request before applying broad changes. Inspect evaluated policies, matched statements and the decision reason.

Resources use `kionga:project/<project-id>/pipeline/<definition-id>` for pipelines.
Use `*` only where a scoped pattern is intended. Actions are namespaced, for
example `pipeline:Read` or `pipeline:Run`. The Access simulator lists supported
actions and resource examples. Managed role baselines are read-only.

## How rules combine

The gateway collects all applicable role baselines, direct user attachments and
attachments to the user's groups. These are evaluated together. There is no
ordering by attachment time, group hierarchy or specificity.

| Condition | Result |
| --- | --- |
| Account suspended | Denied before evaluating statements |
| Any applicable, matching explicit deny | Denied, even when an administrator baseline or a more specific statement allows it |
| No matching deny and at least one matching allow | Policy evaluation allows the request |
| No matching allow | Default deny |

A statement matches both its action and resource. All configured condition types
are combined with AND; alternatives within one condition use OR. Supported
conditions include source IP CIDRs, a half-open UTC hour range, resource tags and
resource profile. All configured resource-tag pairs must match. A condition that
does not hold skips the entire statement, including a deny statement.

Policy authorization does not bypass independent service grants, assigned project
boundaries, compute/storage quotas, pipeline override limits or workspace
isolation. The applicable API also checks those constraints.

## Changes and propagation

An active policy update affects all its attached users and current group members.
Removing a user from a group or detaching a policy removes that source of access;
other group memberships, direct attachments or role baselines may still allow the
request. Use an explicit deny when the intent is to prohibit an action regardless
of another allow. Deleting a grant alone does not implement a deny.

Policies retain revisions and changes are audited. Group membership and policy
attachments do not create nested inheritance. The last administrator cannot be
removed through access management. Simulating another user's identity uses its
provisioned profile; identity-provider-only roles may be absent from that preview,
so compare the actual user's effective-policy view when investigating a decision.

## Retrieval-augmented assistants

[Manage RAG permissions](rags.md#prompt-roles-and-safeguards) for
configuration, queries, model generation and specific knowledge bases.
The console uses the same Langflow service assignment as knowledge bases.

## Resource actions

Use `GET /api/v1/iam/catalog` for the action list and examples. A direct
request must pass its existing role, service, assignment and ownership
checks and the policy decision. Managed baselines preserve those grants.
Before upgrading, simulate representative requests for each affected user
and group. An existing deny on `*` or a matching action pattern such as
`function:*` applies to the new actions too. It overrides an exact allow
and the administrator baseline. Check the resource pattern before narrowing
a deny. Lists are filtered before totals or runtime probes.

To find those statements, run `kionga-cli iam upgrade-check` against the
installation before upgrading, with `KIONGA_URL` and an administrator
`KIONGA_TOKEN`. It reads policies and attachments through the existing
admin API, which earlier gateways also serve. It prints each deny statement
that will match a model, agent, function, storage or catalog action, with
the actions, resources, conditions flag and attached principals. Exit code
3 means at least one statement needs a decision. To check a saved
`GET /api/v1/admin/iam/policies` response offline, pass its file path.
It also reports `feature:Read` denials, because they now hide the feature
from catalog discovery too. The check reads statements only. Confirm the
outcome for real accounts with the effective-policy view after the upgrade.

Two other changes can stop work that ran before. Function pipelines now
run only functions their own project owns. Flows saved before save-time
validation existed, or that call unmanaged OpenFaaS functions, fail
preflight until every function they call belongs to the flow's project.
Deploy a missing function in that project. If another project already owns
the name, names are global and a deploy returns 409, so update the flow to
call a function of its own. Storage
Explorer accepts only valid S3 bucket names. A legacy bucket with
uppercase letters or underscores, or a name shorter than three characters,
still appears in the bucket list but cannot be browsed.

| Resource | Actions |
| --- | --- |
| `kionga:project/<project>/model/<id>` | `model:Read`, `model:Promote`, `model:Deploy` (including rollback), `model:Predict` |
| `kionga:project/<project>/model/*` | `model:Register` (including imports) |
| `kionga:project/<project>/agent/<id>` | `agent:Read`, `agent:Traffic`, `agent:Invoke` |
| `kionga:project/<project>/agent/*` | `agent:Deploy` |
| `kionga:project/<project>/function/<name>` | `function:Read`, `function:Deploy`, `function:Invoke`, `function:Delete` |
| `kionga:storage/bucket/<bucket>` | `storage:List`, `storage:Read` |
| `kionga:catalog/<kind>/<name>` | `catalog:Read` |

Creation checks use a literal wildcard when the ID is generated. Function
names are known before deployment. Unmanaged OpenFaaS functions use the
project segment `unmanaged` and require privileged access. Adopting one
requires deployment access to both the unmanaged function and the target
project. New names require a successful OpenFaaS inventory check. Use one
gateway writer in Compose and avoid out-of-band changes during deployment.
The inventory check and provider update are separate operations.
On Kubernetes, invocation and deletion require registration and a matching
project label on the live function. Reconcile orphaned resources with a
cluster operator. A missing runtime does not prevent registry cleanup.

Function names are shared across projects. A deployment can reveal that
a name is unavailable (409) without identifying the owner or workload kind.
For ordinary users, invoking or deleting an unassigned or unmanaged function
returns the same 404 as a missing function. Function pipelines run only
functions that their own project owns. Preflight and submission refuse
other names, and each step checks ownership again before it runs. That
covers pinned retries, reruns and scheduled runs after a name changes hands.
Provider failures return the HTTP status without provider addresses or
system responses. Invocations still show the function's own error output,
except for 404, 502, 503 and 504, and gateway messages such as "can't
reach service", which the runtime gateway answers itself. If the registry
cannot be read, the attempt fails as unknown and the step retries instead
of reporting the function as missing. The gateway lets each step run until
its own `timeoutSeconds` (default five minutes), even past its client limit
of 15 seconds on Compose or two minutes on Kubernetes. That limit still
applies to direct synchronous invocations; Kubernetes background
invocations stop after five minutes. Timeouts inside the runtime, such as
the OpenFaaS gateway's or the KEDA interceptor's, can still end a long
step first. A timeout is reported only when the
step's own deadline passes. Engine submission failures, from Prefect or the
Kubernetes executor, appear in the run as a generic message; the engine's
own error stays in the gateway log. When Prefect ends a run after accepting
it, the run says so in the gateway's own words, which anyone who may read the
run can read. Prefect's message is neither stored nor logged. See
[Pipeline runs](pipeline-runs.md).
On Compose, ownership is checked immediately before each OpenFaaS call, not
held during it. A function deleted and redeployed by another project in that
instant would receive the call; Kubernetes also checks the workload's
project label at invoke time and refuses it.

Logs follow the run page. A log query and the live log stream return a run's
entries only to someone who has both `pipeline:Read` and `logs:Read` on its
pipeline. Hidden entries are left out before a page is cut, so its size and
cursor do not tell whether a search matched one, and neither does the number of
queries behind it. PostgreSQL compares what a search looks for only with entries
that the policies allow. An entry that names neither a pipeline nor a run that still
exists is shown to people whose access comes from their role alone, within their
projects.
Anyone with a policy attached, directly or through a group, does not see it,
because the gateway cannot tell which pipeline the policy should be checked
against.

Every page of logs, and every page of an open log stream, applies the policies of
its moment. It holds only lines that were written before the policies were read,
so a line written after a denial was attached is not sent, not even once. After a
denial is removed, a stream sends the lines written from then on. Lines written
while the denial applied appear when the page is loaded again.

Groups, attachments and policies are read together, as they were at one moment. A
denial that moves from a person to a group while a page is made is always found.
If a stored group or attachment is damaged so that it does not say whom it is
about, it may deny something to anyone. Everybody's access is refused with 503
until it is repaired, and the gateway log names the record. A group without a
list of members is damaged; an empty list is not. A damaged policy refuses only
the people it is attached to. A policy is damaged when it has no statements, or
when a statement could not be saved today because of its effect, actions,
resources or conditions.

A run or an agent is checked against what its owner already uses. If the owner's
projects, grant, runs or agents cannot be read, the gateway answers 503 and starts
nothing. "Check run" then says which check to try again.

The same holds for the flow, the previous run of a rerun, the owner of each function
and the connection that says which engine runs it. If the previous run can no longer
be read once the rerun is recorded, the rerun ends as failed: without it nobody can
tell which steps succeeded, and they would run again. The gateway keeps what the
functions of a run return, up to 1 MiB for one run, until every step has succeeded. A
rerun continues with those outputs, and is refused when a step needs one that was not
kept. A step whose function was deployed again since runs again, with every step after
it, because the same name can now do other work. That also holds for a deployment that
began and failed. The gateway records that one begins before it changes the function; if
it cannot, it answers 503 and changes nothing.

A rerun of a rerun also takes over what the first one had from the run before it. It
uses a result only when it uses the result of every step before that one too. If such a
step has to run again, the steps after it run again as well.

A schedule whose owner's access cannot be read starts nothing for that time. It never
runs with the roles of the local administrator instead.

If the policies, groups, access profile, projects, runs or entries that decide a
page cannot be read, a log query answers 503 and an open stream ends with an `error`
event. Neither moves the reader's position, so asking again, or connecting again
with the last event id, continues where it stopped.

For someone with a policy attached, each page first looks up which pipelines and
runs have entries between the reader's position and the newest line. The gateway
cannot stop earlier: a page shorter than its limit means that no more entries
follow, so a short page would have to be explained, and that would tell that
hidden entries exist. Paging through a long history therefore reads the rest of
it again for every page. Choosing a run or a pipeline makes that part smaller. A
time range or a search does not. An open stream is not affected once it has caught
up, because each page starts after the last line it looked at. People whose access
comes from their role alone skip this step.

The answer to a step report, cancel, retry or submission leaves out the run's
logs without `logs:Read`, and everything but the run's identity and status
without `pipeline:Read`.

Bucket names apply across connections and must be plain S3 bucket names.
A value with a slash, uppercase letters or `..` is rejected before any
policy check, so it cannot address another bucket. List and content access
are independent.

A denial of a read action hides that item from lists and related discovery
summaries. A catalog-only user retains discovery without direct registry
access. An explicit function invocation denial also blocks signed-in
function hosts and function pipeline admission, including scheduled runs
and retries. Kubernetes predictions check the requested version and the
version selected by traffic routing. To freeze an entire model family,
cover every version. Compose uses a shared name for its endpoint.

These policies cover gateway calls. Separate controls govern design drafts,
agent teams, direct object-store clients and public workload endpoints.
A machine registering a training output acts as the runner service.
