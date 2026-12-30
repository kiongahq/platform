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

The console fills out a fixed template locally. No model reads the goal and no
model key is needed. The form shows the suggested display name, name and
instructions, and the access the agent will request. Edit any of them before
saving. An edited field keeps your text when the goal changes. Choose **Use the
suggestions again** to replace your edits.

The suggested name comes from a fixed list, such as `reviewer` or `writer`,
chosen by the first word of the task. A random suffix keeps it unique, and the
rest of the goal never appears in a name. Other goals get `assistant`. The
gateway checks uniqueness. A goal never adds tools, a workspace or access to
data. Only your choices under **Choose tools** do.

Use **Advanced** for personality, limits, model and Git setup. Opening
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

**Create agent** saves a definition and confirms it beside the button. Open
**Test agent**, enter a short question without secrets and choose **Ask
agent**. The configured runner receives the saved instructions, persona and
framed question. Save edits first. A trial accepts text or one finish call. For tools, workspaces or
multi-turn work, add the agent to a project team.

A test uses no tools or knowledge. If the saved agent has any, the page says
which kinds were not used, before you ask and again with the answer. The model
is told the same thing for the test only, and is asked to say that it cannot
check instead of guessing. A model can still ignore that, so rely on the note
on the page. The saved instructions and real runs do not change.

An agent without tools is told, also for the test only, that it has no records
and did nothing for the person. It should answer about a policy or an order only
from its instructions or the question. Check facts and numbers yourself: a small
model can still compare numbers wrongly.

## Single-question trials

Send `POST /api/v1/agent-definitions/{id}/trial` with
`{"revision":1,"question":"Summarize these notes."}` using the current
revision. Requires agent execution access and visibility of the saved
definition. Personal agents remain owner-only. The synchronous response
includes answer, model and usage. Reload after a revision conflict.
A 503 means that no reply came. Its `error` says why: `runner_timeout`,
`runner_unavailable`, `rate_limited`, `provider_unavailable`,
`invalid_request` or `model_error`. The message says what to do next.

Each request starts from scratch. The gateway keeps no trial transcript
or durable run. Provider retention policies still apply. The gateway
checks the saved revision again before releasing a reply and enforces
single-turn time and reported usage limits. There is no shared session
budget, automatic retry or recovery. Retrying can incur another charge.

### Evaluate the test prompt

After changing a model or the test prompt, run the optional evaluation against
an approved runner. It asks five questions that need a missing knowledge base,
each twice, and two that do not. It passes when at least nine of the ten replies
say that they cannot check and match no pattern for an invented answer, and both
other replies answer the question. A second evaluation asks an agent without tools nine questions about
facts it does not have, and three it can answer. A reply to the first nine must
say that something is unknown and must not match a pattern for an invented fact
in any other sentence. One reply may fail. All three others must contain the
requested answer in an expected form, without a common phrase of refusal. These
are fixed patterns: an unusual refusal or invention can pass, and an unusual
correct answer can fail. Every reply that fails is logged, so read them as well. Both send synthetic questions to the runner set in
`KIONGA_AGENT_DESIGNER_RUNNER_URL`, can incur charges and are not part of the
default suite.

```sh
go test -C go -tags trialeval -count=1 ./internal/httpapi -run '^TestTrial(Abstention|InventsNothing)Eval$'
```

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
report and transcript. The run list then says how many runs are hidden in each
project the reader can see, without naming them. Opening one by its ID answers
like an unknown run. A background worker has no client IP. IP-based allows
cannot authorize it, and potentially applicable IP-based denies block it.
UTC-hour limits are checked at execution time. Review the configured model
provider before granting access.

For the API, use `GET /api/v1/knowledge-bases?for=agents` and submit the
returned opaque ID as a `knowledge` tool's `ref`. The same ID works in an
[agent designer knowledge node](rags.md#use-a-local-index-in-the-agent-designer).
The ordinary base list and external vector search are unchanged. Local grants require project access,
agent and knowledge service permissions and the RAG read, query, generate and
knowledge-use permissions. Access is checked again during execution. The
local search uses the saved retrieval settings, included sources and blocked
terms. It returns passages to the team model without running the RAG prompt
templates or the workbench's quote validator. A blocked or stale result is
withheld. Agent output still needs review. Trials and checked plans remain
tool-free.
