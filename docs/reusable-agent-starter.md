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

**Create agent** saves a definition. To run it, add it to a team.
This form provides no solo chat, deployment or server-generated draft.

## Internal trial policy

The Go package has a tested text-only solo worker policy. A trial strips
workspace and resource tools, accepts only text or a single finish call,
and uses the shared inbox, framing, turn accounting and completion helpers.
Access must be rechecked before the turn and before releasing the answer.
Run `go test -C go -race -run TestSolo ./internal/agentteam`.

This policy is not exposed through the API or console. Integration still
needs fenced storage, retention disclosure, a live permission resolver,
redaction before accepting messages, reserved model budgets, timeout and
retry handling, and cancellation through the gateway lease path.

Trial sessions expire 24 hours from creation. Only active model turns
consume the worker time limit. Valid usage on a refused turn still counts
toward the token budget. The answer is withheld.
