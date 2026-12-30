# Access rules and policy evaluation

Access combines identity, role baselines, user and group policy attachments,
service/project assignments and operational resource limits. The gateway is the
authority; hiding a UI action is not an authorization boundary.

## Define access

1. Provision the user's stable subject, role, services, projects and compute/storage limits.
   Projects and buckets are picked from lists. A bucket that is not listed can be typed. No service is ticked for you: **Tick the usual services for a new account** adds the ones that sign-up gives by default.
2. Create a group containing user subjects. IDs use 2–63 lowercase letters, digits or hyphens. Groups do not nest.
3. Create a policy containing named statements with `effect`, `actions`, `resources` and optional `conditions`.
4. Attach the policy to a user or group. A policy without an attachment does not grant anything.
5. Simulate the actual subject/action/resource request before applying broad changes. Inspect evaluated policies, matched statements, the decision reason and the limits outside the policies.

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

### Accounts that cannot sign in

A profile grants access but does not create a sign-in. Without single sign-on the
user list tells administrators when a profile has no local password, because
nobody can sign in with that account until one is set. A stored password hash
that cannot be verified, for example after a damaged restore, counts as no
password, here and for the last administrator. With single sign-on
configured the gateway cannot know which subjects the identity provider has, so
the list says nothing.

`DELETE /api/v1/admin/users/{subject}/local-password` removes a password. It is
refused when nobody could sign in as an administrator afterwards, see
[The last administrator](#the-last-administrator).

### Reading the Access simulator

The simulator (`GET /api/v1/iam/explain`) answers in two parts. `decision` is the
answer of the policies alone. `access` adds the limits outside the policies for
that person and resource, per route that uses the action: whether the limit
passes and why. It calls the same functions as the routes.

| `access.outcome` | Meaning |
| --- | --- |
| `allowed` | The policies and every limit allow it on every route |
| `denied` | The policies refuse it |
| `limited` | The policies allow it on this resource, but every route is refused by a limit or needs more |
| `partly` | It depends on the route, for example when the Storage page refuses a bucket that a registered store serves |
| `not_enforced` | No route asks the policies about this action, or about this action on such a resource |

The Storage page needs the storage service and the bucket in the person's granted
buckets. A registered store goes by the projects it is open to instead. Registered
stores that the person asking cannot open are left out of the answer, unless
they are an administrator or operator. `on_request` names what depends on the
request itself, such as the CPU and memory asked for, and is not simulated.

Some routes always ask about the same resource. Registering a model asks about
every model of the project (`kionga:project/<project>/model/*`), deploying an
agent about every agent, and creating a project about every project. A grant on
one model does not open the registration. The answer then follows the route:
`resource` names what the route asks about, `limits` has the policy answer for
it, and `note` says so.

The answer says whether a catalog item or a function exists only to someone who
can see it on its own page at that moment. This goes by the real request of the
person asking: their own access, address and time. The simulated `ip`, `at` and
`resource_profile` change the answer about the access, never what the person
asking is shown. The same holds for a question about oneself, and for
administrators. Otherwise the answer is the same whether or not the item exists.

A resource of another kind than the action uses, such as `function:Deploy` on
`kionga:project/prj-demo/model/score`, is not looked up at all. The answer is
`not_enforced` and names the resource of the action.

A policy can have a condition on the tags of a project (`resource_tags`). The
simulator uses the tags only for someone who can open that project now. For
anyone else the condition counts as not met, both in `decision` and in `access`,
and `note` says that the real answer can differ. This includes the projects of
the models and agents in the catalog.

Which projects a person reaches is part of their access. `principal.project_scope`
lists the ones assigned to them and the ones they own, so whoever may read that
access learns the ids of those projects, also of one they cannot open. The answer
tells nothing else about such a project.

The quotas in an answer count projects, runs, functions and agents. They count
only what is in the projects that the asking person can open, and the reason of
the limit says that the real answer can differ. It says so whether or not
anything is left out, because the difference would tell that a hidden project
exists. An administrator or operator without attached policies gets the full
count without that note, and so does the person when they really ask for
capacity: the routes always count everything.

When the records that a quota counts cannot be read, the limit is not passed and
its reason asks to try again. The route answers `503 unavailable` then, not
`403 quota_exceeded`, and creates nothing.

A resource is read as the routes read it. `kionga:user/%20ada%20` and
`kionga:user/%61da` are both `kionga:user/ada`, and `decision` names that one.

## Changes and propagation

An active policy update affects all its attached users and current group members.
Removing a user from a group or detaching a policy removes that source of access;
other group memberships, direct attachments or role baselines may still allow the
request. Use an explicit deny when the intent is to prohibit an action regardless
of another allow. Deleting a grant alone does not implement a deny.

Policies retain revisions and changes are audited. Group membership and policy
attachments do not create nested inheritance. Simulating another user's identity
uses its provisioned profile; identity-provider-only roles may be absent from
that preview, so compare the actual user's effective-policy view when
investigating a decision.

### The last administrator

Suspending, demoting or removing the last administrator is refused with status
409. The gateway makes one change to an access profile at a time in the whole
installation, and decides on the profiles as they are stored at that moment.
After the change, at least one administrator that the gateway knows, and who can
sign in, must remain, whoever makes the change. Removing a local password is
such a change too. These are known administrators:

- everyone with an access profile that has the administrator role and is not
  suspended
- the local administrator from the gateway's settings, while local sign-in is on
  and that account has no access profile. Next to single sign-on it needs
  `KIONGA_LOCAL_PASSWORD` too.
- the person making the change, if the identity provider makes them an
  administrator and they have no access profile

Who can sign in depends on the installation:

- Without single sign-on, an administrator with an access profile counts only
  while they also have a local password. The local administrator from the
  settings signs in with the configured password and needs no other.
- With single sign-on, the identity provider signs people in. An administrator
  profile counts without a local password, also when local sign-in is on next to
  it, and removing a password is never refused for this reason.

Without single sign-on, two changes are therefore refused with status 409: the
removal of the password of the last administrator who can sign in, and the
suspension, demotion or removal of an administrator when those who remain have
no password. Set a password for another administrator first.

The gateway does not know which other people the identity provider makes
administrators. With single sign-on, someone without an access profile may be
one. Giving them a profile that is suspended or has another role is therefore
refused too while no other known administrator remains. The message says what to
do: give someone an administrator profile first. Without a known administrator,
an operator cannot provision new people either. An identity-provider
administrator can, and so can open sign-up, because the sign-in has just said
that the person is a user.

A profile that cannot be read counts for nobody. Its owner is not an
administrator, and is not a person without a profile.

Two administrators may act on each other at the same moment. The first change
goes through. The second is refused with status 403, because the person making
it no longer has the access they signed in with. If you rely on
identity-provider administrators, give at least one of them an administrator
profile as well.

Subjects are stored without spaces around them, and the administration routes
read them the same way. A sign-in whose subject starts or ends with a space is
refused: it is not the person whose name is left without the space.

The rule goes by role. A policy that denies an administrator an action does not
change the count.

### When access records cannot be read

A failed read never gives access. While the gateway cannot read a profile,
group, policy, access request or API key that decides a request, it refuses the
request and changes nothing. The answer is normally status 503: send the same
request again later. The cause is in the gateway log only. A workspace session
stays valid, and open sign-up creates no profile until it can check for an
earlier one. A change that could remove the last administrator is refused too.

Published blog articles (`GET /api/v1/blogs` and `GET /api/v1/blogs/{slug}`)
are open to everyone and do not depend on the reader's profile.

## Personal API keys

A key made in **Settings > API keys** can do only what all of these allow:

- the services and projects chosen for the key
- the owner's current services and projects
- the owner's current role

The gateway checks the owner's access profile on every request, and refuses
the request with status 503 when the profile or the keys cannot be read; 401
means the key itself is unknown, expired or revoked. A viewer's key
can read, and can submit an access request as the viewer can, but it cannot
change anything else. When someone becomes a viewer, their existing keys stop
writing at once and keep reading. If they get a writing role back, the same
keys can write again. A key never gains rights from its owner's role: a key
of an engineer or administrator still reaches only its own services, and no
key can open workspaces, account settings or access administration.

Suspending a user or removing their access profile revokes their keys, and
stops a key they are making at that moment. This also holds the first time an
administrator without an access profile is suspended. Revoked keys do not work
again when the account is restored.

An administrator whose role comes only from the identity provider has no access
profile, so the gateway cannot see a later role change there. Their keys keep
the chosen services until they expire or are revoked. To limit or stop those
keys, give that person an access profile or suspend them.

Responses that stay open apply changes too. Event streams for team runs,
designer runs, logs, application logs and the activity digest check the caller
again at least about every two seconds, and the digest every three. A stream
ends when
the account is suspended, its profile or service is removed, its API token is
revoked or expires, or its workspace credential is disabled or replaced. A
stream of one project's run, logs or application also ends when that project is
removed, and an application's stream ends if its name is given to another
application. The digest and an unfiltered log stream cover every assigned
project, so they drop a removed project and stay open.

What was sent since the last check, or was already being written, can still
arrive. A workspace credential can take one second longer to notice. If a write
stays blocked for ten seconds because the reader is not reading, the stream
ends. A quiet stream, or one whose data still fits in network buffers, stays
open. A stream also ends if current access cannot be read. Signing out does not
close a stream that is already open.

An API token never gains access from its owner's profile. Reading a team run
that searched a RAG needs a token with the services for both.

## Retrieval-augmented assistants

[Manage RAG permissions](rags.md#prompt-roles-and-safeguards) for
configuration, queries, model generation and specific knowledge bases.
The console uses the same Langflow service assignment as knowledge bases.

## Images

[Image builds](image-builds.md) follow applications. The `images` service opens
the Images page and its API for a provisioned user, limited to their projects.
Creating, building, cancelling and deleting need the `images_write` permission,
which administrators, operators, engineers and users with the service hold;
viewers and service accounts read only. An administrator must
add the service to existing users. Like applications, images have no
actions of their own in the policy catalogue.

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
| `kionga:project/<project>/dataset-bucket/<bucket>` | `dataset:Import` (administrators and operators have it; anyone else needs a policy, see [datasets](datasets.md)) |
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
own error stays in the gateway log.
"Check run" also asks Prefect whether a pipeline runner is polling for work. It
warns when none is, because the run would only wait. The warning never blocks a
run, and it cannot tell whether the runner can start containers. Prefect is
asked only when every other check passes. Somebody whom a policy keeps from
this run learns nothing about the engine: "Check run" then shows the refusal
that submission would give. A project that does not exist gets the same answer
as one that is not assigned to the caller.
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

A rerun needs `pipeline:Read` on the previous run. Without it, checking and starting
the rerun both answer as if that run did not exist. A run whose stored record is
damaged is also answered as missing, because nobody can tell which flow it belongs
to. The gateway log names the record.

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
