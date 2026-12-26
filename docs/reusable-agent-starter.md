# Create a reusable team member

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
