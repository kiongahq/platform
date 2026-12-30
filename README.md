# platform

[![Platform CI](https://github.com/kiongahq/platform/actions/workflows/cicd.yml/badge.svg)](https://github.com/kiongahq/platform/actions/workflows/cicd.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENCE)

The Kionga control plane: the gateway API, the web console and the services that run behind them.

## Background

Kionga is a self-hosted platform for machine learning, data and AI agents. This
repository is its control plane. The gateway serves the REST API and the web
console, signs people in (single sign-on or local accounts), enforces roles and
access policies, stores projects, pipelines, models, agents and audit events in
PostgreSQL, schedules and dispatches pipeline runs, and proxies personal Jupyter
and IDE workspaces.

Alongside the gateway, the repository builds the Kubernetes operator, the online
feature gateway, the object storage proxy, the Kafka integration worker, the
metrics collector, the log exporter and the `kionga` CLI. The other parts of
Kionga live in their own repositories in the [kiongahq](https://github.com/kiongahq)
organization.

## Install

Run the whole platform from [deploy](https://github.com/kiongahq/deploy), which
clones every component side by side and builds them together:

```bash
mkdir kionga && cd kionga
git clone git@github.com:kiongahq/deploy.git
make -C deploy workspace
make -C deploy local-up
```

Released images are published as `ghcr.io/kiongahq/<service>`, for example
`ghcr.io/kiongahq/gateway`.

## Usage

Open <http://localhost:8080> and sign in with the local development account
`admin` / `kionga-local`. To call the API from the CLI or the
[Python SDK](https://github.com/kiongahq/sdk-python), create a personal key in
**Settings > API keys** and export it:

```bash
export KIONGA_TOKEN=<your key>
make build && bin/kionga-cli project list
```

To run the gateway alone during development, with a file-backed store and no other
services, use `make run`.

### Model deployment and canaries

Check `canary_split` in `GET /api/v1/models` before requesting a partial rollout.
If it is absent, verify the runtime before proceeding.

- **Compose** returns `false`. The bundled manager stops the previous server for
  that name before starting its replacement. Use unique names across projects on
  the same host. A failed replacement can leave the model unavailable. The console
  offers only full deployment. The API still records `canary_weight` for existing
  clients, but it never splits traffic. Weights from 1 to 99 produce a warning in
  `deployment_message` on success.
- **Kubernetes** returns `true`. With a stable version already serving, set
  `canary_weight` from 1 to 99 to send that share of gateway predictions to a
  ready canary. Both 0 and 100 request full deployment. A target weight alone
  does not confirm readiness. Check `GET /api/v1/models/{id}/deployment`.

### Agent builders

For the full Langflow canvas, open **Agents → Langflow canvas** (or
`/console/langflow`). Kionga manages separate, persistent Langflow
workspaces on Kubernetes and offers an optional local Compose instance. The
native designer remains available beside it. See the
[Langflow guide](https://kiongahq.github.io/docs/guides/langflow/).

For the local Compose stack, start the canvas and its API helper with
`make -C ../deploy langflow-up`. The Compose gateway uses
`KIONGA_LANGFLOW_UPSTREAM=http://langflow:7860`. A gateway started separately with
`make run` requires its own upstream configuration using an address reachable
from the host; Compose service names resolve only inside the container network.
The shared local canvas is restricted to the bootstrap administrator account.

### Agent personalities and swarms

[Build a decision panel](docs/agent-personalities.md) to compare three independent
perspectives on one task. Customize each specialist’s communication style,
animated avatar and optional on-device voice, then inspect their reports in
Team runs. Adaptive teams still let the coordinator delegate as needed.

### Retrieval-augmented assistants

Open **Console → RAGs** to index selected text and Markdown, preview the
system and user prompts, and test answers with source citations. The
[setup and API guide](docs/rags.md) explains local extraction, optional
model-assisted quotation, existing vector stores and IAM controls.

### Project datasets

Open **Langflow → Project datasets** to register a bucket and prefix for a
project, check that its files can be read, and preview CSV files with inferred
column types. See the [dataset guide](docs/datasets.md) for the access each
person needs.

### Native agent designer

Open **Agents → Agent designer** (or `/console/agent-designer`) to build,
test, evaluate and publish agent graphs inside the Kionga console. The
[step-by-step guide](docs/agent-designer.md) covers one agent from start to finish.

- **Build.** Start from a template (RAG assistant, customer support, tool-using
  agent, structured extraction, API lookup, dataset-grounded answer), import JSON,
  or add nodes from the palette: prompt, model, tool, knowledge base, dataset
  object, API call, condition (true/false branches), memory, input and output.
  The inspector is generated from the component registry and lists only the
  models, tools, knowledge bases, datasets and API connections permitted in the
  design's project; graphs hold resource IDs, never credentials. Knowledge nodes
  can search a [local RAG index](docs/rags.md#use-a-local-index-in-the-agent-designer)
  or a Qdrant or pgvector base. Undo/redo,
  zoom-to-fit, groups, keyboard movement and revision restore (20 revisions,
  optimistic concurrency) are built in.
- **Validate.** Types, ports, required settings, condition grammar, cycles and
  resource access are checked by the gateway; issues badge the affected nodes.
- **Test.** The playground runs the saved revision in the isolated designer runner
  (`agent-runtime`), streams a node-by-node trace (status, timing, tokens, redacted
  input and output), supports multi-turn sessions, a "test up to this node" mode
  and cancellation. Tools and API calls run only when you allow side effects. A
  design can require a JSON reply with named keys; runs and evaluations fail when
  the reply does not match. Deployed agents do not check this.
- **Evaluate.** Save runs as regression test cases, evaluate a revision or a
  published version against a quality gate, and compare two evaluations case by
  case. A case fails when the end of its run could not be stored, whatever the reply was.
- **Publish and deploy.** Publishing creates an immutable version identified by a
  behavior hash; publishing unchanged behavior returns the existing version, and
  an evaluation of exactly that design can be attached as the quality gate, also
  after a first publish without one. Versions run from the
  designer without the draft and deploy to the managed Kubernetes agent runtime.
  Each deployment is a new agent with its own ID; to go back, deploy the earlier
  version and call that agent instead.

Graph, component, run-event and artifact schemas live in
[kiongahq/contracts `agent-graph/`](https://github.com/kiongahq/contracts/tree/main/agent-graph).
Version 1 drafts are upgraded on read without rewriting stored revisions.
`scripts/agent-designer-smoke.sh` exercises the whole flow across the real
gateway and runner processes.

## Documentation

- Product documentation: <https://kiongahq.github.io/docs/>, starting with
  [How Kionga works](https://kiongahq.github.io/docs/concepts/how-it-works/) and the
  [REST API reference](https://kiongahq.github.io/docs/reference/api/)
- Engineering handbook: [Gateway and control plane](https://kiongahq.github.io/docs/engineering/components/gateway/)
  and [Go packages](https://kiongahq.github.io/docs/engineering/components/go-packages/)
- How this repository is laid out: [ARCHITECTURE.md](ARCHITECTURE.md)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for the development setup, the checks CI
runs and the commit conventions.

## Frontend development

The [`frontend/`](frontend/README.md) application uses Next.js, React and
TypeScript. Run `make run` to build the frontend and start the Go gateway, or
`make frontend` before building Go directly. Canonical routes include `/console`,
`/studio` and `/api-docs`; `/` redirects to the console, which sends signed-out
visitors to sign-in. The install ships no marketing pages: set
`KIONGA_WEBSITE_URL` to show a link to the Kionga website. Each console and
studio screen has a page route. Retired `.html` page URLs are unavailable.

Kubernetes workloads (applications, functions, model deployments) are described
in [docs/kubernetes-workloads.md](docs/kubernetes-workloads.md). Building images
in the cluster is in [docs/image-builds.md](docs/image-builds.md).

Connecting Prefect, the credential the pipeline runner needs and how a run ends are
described in [docs/pipeline-runs.md](docs/pipeline-runs.md).

## License

[MIT](LICENCE) © Kionga contributors
