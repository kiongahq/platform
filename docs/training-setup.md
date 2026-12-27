# Set up training

The console can start a training run only when a pipeline engine is connected.
**Platform**, **Production readiness** shows what is there:

| Status | Meaning |
| --- | --- |
| `pending` | Nothing of this type is connected. |
| `untested` | It is connected, but was never checked. Select **Test**. |
| `unhealthy` | The last check failed. The connection list shows the reason. |
| `ready` | The last check passed. |

`ready` is about the service answering. It does not prove that a model can be
trained.

## Start the services

With Compose, run these in your copy of the
[deploy repository](https://github.com/kiongahq/deploy). Administrators see the
same list on the Platform page.

| Command | Result |
| --- | --- |
| `make local-start` | Starts the stack from images you already have. |
| `make local-up` | Also downloads or builds what is missing. |
| `make local-status` | Lists every service and its state. |
| `make preflight` | Checks the training services. |
| `make first-model` | Trains the sample model and serves it. |

With Kubernetes, use the Helm chart in the same repository. The built-in training
pipeline also needs Prefect there.

## Connect them

For each service, open **Platform**, select **Add connection**, then **Test**.

For Prefect there is one more step: select **Use for new operations**. A test
only shows that Prefect answers. Runs start on the active engine, so without this
step the run check still refuses. A gateway that was started with
`PREFECT_API_URL` already has one.

Until then the Overview, and the services that a project needs, say that the
connection is not in use.

The state of the pipeline engine is the state of the engine in use. Another
connection that answers does not count, and of several connections to the same
address the one checked last counts. On **Platform** it can be:

| Status | Meaning |
| --- | --- |
| `healthy`, `unhealthy` | The last check of the engine in use. Also `unhealthy`: the gateway cannot use the cluster that it should run flows on, or no engine is in use and the check of a Prefect connection failed. |
| `configured` | An engine is in use, but nothing has checked it. For a Prefect from `PREFECT_API_URL`, add a connection with the same address and test it. |
| `inactive` | A Prefect connection passed its check, but no engine is in use. |
| `not_configured` | There is no engine, or only a Prefect connection that nobody has tested. |

On Kubernetes, container flows run as Jobs that the gateway starts itself. No
connection checks that: one of type `kubernetes` may point at any service. So this
engine is at best `configured`. Built-in training still runs on Prefect. When both
are in use, **Platform** names both states and shows the worse one.

A failed check is shown as an error with its reason: no server has that name,
nothing accepts connections at that address, the certificate is not trusted, or
the service did not answer in time. The gateway log has the original error.
`localhost` means the gateway's own machine or container.

## Edit a connection

On **Platform**, select **Edit** next to a connection, then **Save and test**. An
active runtime keeps its service, and a new address or credential is checked
before it is saved.

If somebody changes the connection after you opened the dialog, nothing is saved.
The dialog keeps what you typed and shows what changed. Select **Save and test**
again only if your entries should replace the current values. A changed credential
reference is reported, but its name is not shown.

With the API, a change needs the `version` of the record you read:
`PUT /api/v1/connections/{id}?version=...`. See the next section for the answers.

## Remove a connection

On **Platform**, select **Remove** next to a connection and confirm. Only people
who can add connections see it. The removal is written to the audit log.

- The active runtime cannot be removed, because new pipelines or functions use
  it. Select **Use for new operations** on another connection of the same service
  first.
- The service is not changed. A credential stays in its gateway variable, because
  the connection holds only the name of that variable.
- If somebody changes the connection after you opened the confirmation, nothing is
  removed. The confirmation shows what changed, and you decide again.

With the API, read `/api/v1/connections` first and send the `version` of the
record: `DELETE /api/v1/connections/{id}?version=...`. A missing version is
refused with `409 version_required`. An older one is refused with
`409 connection_changed`, and `latest` in the answer is the current record. Both
answers are the same when you edit a connection.

On Kubernetes, the integration worker also deletes the cluster's copies of the
connection that carry the label of the same tenant. It keeps a copy without a
tenant label and writes its name to its log.

One empty copy stays, with the annotation `kionga.dev/removed: "true"` and no
address or credential reference. Kafka can deliver an older command late, and the
marked copy keeps such a command from bringing the connection back. You can delete
it once the commands from before the removal have left the topic
`kionga.connection.commands`, after seven days with Kafka's default retention.

Each copy also has the annotation `kionga.dev/command-sequence`, and the worker
ignores a command with a lower number. The platform's database gives each command
its number when the change is saved, so you can run gateways of two releases
during an upgrade. Commands from before the upgrade have no number. They count as
older than all others, and `kionga.dev/command-time` orders them.

Upgrade the integration worker together with the gateway. A worker of an earlier
release does not know these numbers, so it refuses a numbered command and stops
with `unsupported lifecycle kind "connection_command"`. The command is not lost: a
worker of this release takes it over. Until one runs, the other commands of the
stopped worker wait too. Every five minutes the new worker deletes copies that an
earlier one wrote after a newer change.

After the upgrade a connection can have two copies: one named after the
connection, from the earlier release, and one from this release. While the new one
has the number 0, nothing says which is newer, so the worker keeps both. Save the
connection again to be left with one that is current.

If you go back to an older backup of the database, the worker may ignore changes
until the numbers catch up, and it logs each one. Delete the copy, then save the
connection again.

## Pages that need more setup

People who can add connections see the steps. Everyone else is told to ask an
administrator, and the gateway does not send them the steps or variable names.

| Page | When it is not set up |
| --- | --- |
| **Storage** | No storage address is set and nothing answers at the default one. A set address that does not answer is reported as a fault instead. |
| **Functions** | No OpenFaaS connection is in use and `OPENFAAS_URL` is not set. |
| **Container agents** | The gateway is not in Kubernetes mode and `AGENT_RUNTIME_URL` is not set, so nothing would run an agent. With `AGENT_RUNTIME_URL`, as in the Compose stack, one shared runtime runs the graph factory of each agent. The form then says that no container is started. |
| **JupyterLab**, **Browser IDE** | `KIONGA_JUPYTER_UPSTREAM` or `KIONGA_IDE_UPSTREAM` is not set on the gateway. On Kubernetes, `KIONGA_WORKSPACE_NAMESPACE` is not set. In production, `KIONGA_WORKSPACE_BASE_DOMAIN` is not set. The sidebar marks the entry as not set up. |
| **Realtime** | Kafka is not `ready`, or no terminal is available. The demo commands appear when both are known to be ready, so not for an account that may not read the state of Kafka. Kionga does not check the real-time processor. |

A workspace that is set up but stopped, refused or failing is reported as a fault
instead. In `GET /api/v1/workspaces` the two differ by `state`: `not_configured`,
with the explanation in `setup`, or one of the other states. The launch answers
`409 not_configured` in the first case and `503 workspace_unavailable` in the
second.

With the Compose stack, `make -C deploy local-up` starts JupyterLab,
`make -C deploy ide-up` the Browser IDE and `make -C deploy langflow-up` the
Langflow canvas. Run them from the folder that holds your copy of the deploy
repository.

A project, and the **New project** form, list the services that the template needs
with the state Kionga knows. The project status `ready` only means that its record
was saved.

## What the built-in pipeline trains on

It generates its own sample rows. It does not read a project's datasets, and it
ignores run parameters. The run form and the run check both say so.

To train on your own data, select **Define flow** and give it a container that
reads the data. Run parameters reach the container as JSON in
`KIONGA_PARAMETERS`.

## The sample run

A new file store has one example run, `run-demo`. Its trigger is `sample`. Nothing
executed it and it is not proof that training works.

## Deploy a model

**Models** has a **Deploy** action for models with an MLflow artifact, such as
`models:/churn/1`. The model server cannot load a Hugging Face repository, so an
imported one has **Download / notebook** only.
