# Create a reusable team member

## Which agent page to use

Start with **Reusable agents**. The other agent pages solve narrower problems.
Each one shows this list under the page title, limited to the pages your account
can open.

| Page | What it is for |
| --- | --- |
| Reusable agents | A saved role with instructions, limits and granted tools. Nothing to build or deploy. |
| Agent teams | Reusable agents working on one task, with tools, a workspace or several steps. |
| RAGs | Answers from your own documents. A reusable agent can search one if you grant it. |
| Agent designer | An agent drawn as a graph of steps and branches. Deploying a version needs Kubernetes. |
| Langflow | A separate visual flow editor with its own workspace. |
| Container agents | Your own agent code, already built as a container image. |

## Create the agent

Open **Reusable agents → Create an agent**. Select a project if one is
not already selected. Write a goal or choose an example to replace it.
Keep secrets out of the goal. The goal becomes the description shown to the
coordinator and part of the saved worker instructions.

The console fills out a template locally. No model key is needed to prepare
it. The identifier uses a random suffix to avoid putting free text in names.
The gateway checks uniqueness. Use **Advanced** to change the name or
review instructions, tools, personality and limits before saving. Opening
Advanced continues in the full editor. The existing new-definition link
still opens that editor directly.

The starter uses the platform chat model, five turns, 16,000 tokens and
300 seconds, no workspace and no tools. Use **Choose tools** for optional
knowledge, datasets, functions, API connections or a code sandbox.
Selecting code adds a sandbox workspace. Git setup stays in Advanced.
Changing project clears grants and workspace. Replacing the goal retains
them. Review the requested access before saving. API and registered tool
calls and Git pushes need side effects enabled and human approval.

In the team editor, **Find agents for a job** matches whole words in member
names, descriptions and capability labels locally. It shows up to five
unselected project candidates by overlap, then name. Review their limits
and grants. Add candidates individually and save the team to keep changes.
This search uses no model and makes no suitability guarantees.

**Create agent** saves a definition. Open **Test agent**, enter a short
question without secrets and choose **Ask agent**. The configured runner
receives the saved instructions, persona and framed question. Save edits
first. A trial accepts text or one finish call. For tools, workspaces or
multi-turn work, add the agent to a project team.

## Single-question trials

Send `POST /api/v1/agent-definitions/{id}/trial` with
`{"revision":1,"question":"Summarize these notes."}` using the current
revision. Requires agent execution access and visibility of the saved
definition. Personal agents remain owner-only. The synchronous response
includes answer, model and usage. Reload after a revision conflict.
Check the configured agent runner and model if the gateway returns 503.

Each request starts from scratch. The gateway keeps no trial transcript
or durable run. Provider retention policies still apply. The gateway
checks the saved revision again before releasing a reply and enforces
single-turn time and reported usage limits. There is no shared session
budget, automatic retry or recovery. Retrying can incur another charge.

## Delegate a project knowledge search

1. Create a project RAG. Add a local base and index a source such as
   `The standard refund period is 30 days.` Check retrieval in the workbench.
2. In **Reusable agents**, select the same project. Choose tools and select
   the entry labelled with the base and RAG names. Save a worker with
   instructions to search for relevant facts and cite the source. Repeat for
   a second worker to compare independent reports.
3. Add both workers to an adaptive team or a swarm. Use an ordinary run.
   Ask about the refund period. Adaptive coordinators can call
   `spawn_worker` using a name from the admitted roster. Swarms dispatch all
   members. The runner must support tool calling and the worker must have
   enough turns for search and a final report.
4. Open the worker transcripts. Check the knowledge tool results for source,
   revision, chunk and score. Inspect the final report separately. A model
   can omit a citation or get the answer wrong.

A grant covers one RAG and one base. It follows included sources in the current
revision, including future updates. Other RAGs using the same base stay out
of scope. Removing a source from retrieval takes effect on subsequent
searches. Earlier run transcripts can still contain previously retrieved text.
All readers of a local knowledge run must still have access to every granted
local index. Losing access or removing an index hides that run, including its
report and transcript. A background worker has no client IP. IP-based allows
cannot authorize it, and potentially applicable IP-based denies block it.
UTC-hour limits are checked at execution time. Review the configured model
provider before granting access.

For the API, use `GET /api/v1/knowledge-bases?for=agents` and submit the
returned opaque ID as a `knowledge` tool's `ref`. The ordinary base list and
external vector search are unchanged. Local grants require project access,
agent and knowledge service permissions and the RAG read, query, generate and
knowledge-use permissions. Access is checked again during execution. The
local search uses the saved retrieval settings, included sources and blocked
terms. It returns passages to the team model without running the RAG prompt
templates or the workbench's quote validator. A blocked or stale result is
withheld. Agent output still needs review. Trials and checked plans remain
tool-free.
