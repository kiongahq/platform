# Build, test and publish an agent

This guide follows one agent from an empty canvas to a published version in the
**Agent designer** (`/console/agent-designer`).

## 1. Build and save

Choose the project first. It is filled in for you only when the page filter
selects a project or you have just one.

Choose a starter or select **Add input and output**, then connect components.
A component you select in the list lands in free space in view; you can also drag
it to a place of your choice. To remove a node or a connection, select it and
press Delete or choose **Delete selection**; **Undo** brings it back.
Select **Save revision**. Each save makes a new revision. **Revision history**
keeps the last 20 earlier revisions; a save beyond that drops the oldest one.
Published versions are stored separately and are not dropped.

A draft that cannot run yet can still be saved. The line below the canvas says
whether the draft can be saved and, once you select **Validate graph**, whether it
can run. After an edit it asks you to validate again.

## 2. Try it in the playground

Enter a message and select **Run agent**. The graph of the run appears beside
the conversation and marks each node as it works. **Run target** chooses the
saved revision or a published version.

A run that reaches an approval step waits below the conversation. The box shows
the name of the step and the text to review. Read it, choose **Approve** or
**Reject**, then select **Submit decision**; nothing is chosen for you. The box
says so when the text may be shortened (the limit is 2,000 characters). The run
continues with the text the step received, not with the message, so the box shows
that text too unless the message is exactly the same.

## 3. Require a reply format (optional)

A prompt can ask a model for JSON, but it cannot make the model comply. Set
**Settings → Required reply format** to **JSON object** and list the keys the
object must have. A key with a null value counts as present. The Structured
extraction starter has this set.

When a finished reply does not match, the run fails and says why. The reply stays
visible. The rule applies to playground runs, version runs and evaluations. It is
saved with the revision and the published version. It does not apply to:

- a run stopped at a chosen node, which has no final reply
- a version used as a step inside another graph
- a deployed agent. The deployed artifact has no field for the rule, so validate
  the reply in the application that calls the agent.

Only the top-level keys are checked, not their types or nested values. Designs
saved before this setting existed accept any text until you set it.

API clients send the rule as `output` when they save a design:

```json
{"output": {"format": "json", "required_keys": ["name", "action"]}}
```

## 4. Test and evaluate

Add cases in **Tests**, or save a playground run as a case. Then run them in
**Evaluations**. An evaluation passes when the share of passing cases reaches its
quality gate.

If the design has a required reply format, at least one reply must have that
format. An evaluation in which none does fails at every gate, also at 0%, and
says so. A gate of 0% otherwise passes whatever the cases show, so use it to
measure, not to approve. Saved evaluations and their gates stay readable.

## 5. Publish

**Versions → Publish version** stores the saved revision as a version that never
changes. Attach a passing evaluation if you plan to deploy it. The console
offers only evaluations that tested exactly the saved graph and reply format, and
the API rejects any other.

You can publish first and evaluate later. Publish the same design again with the
passing evaluation: this creates the next version and leaves the first one as it
was.

Repeating a request creates nothing and returns the version that already holds
the same design and evaluation. If several match, it returns the lowest number,
so a retry gets the same answer after later versions exist. A request without an
evaluation matches any version of the same design, evaluated or not.

If the published versions cannot be read, publishing stops with
`503 versions_unavailable` and saves nothing. The same happens when the version is
not saved within 10 seconds. Try again. After `503 publish_unconfirmed` the
version may have been saved: publish again, and you get that version if it was.

The gateway keeps the newest 20 evaluations of a design, and every evaluation that
a published version cites. It deletes the others when an evaluation starts. If that
request ends too early, the next evaluation deletes them. An older one can be deleted
while you publish. Publishing then stops with `404 not_found`; run the evaluation again.

## 6. Deploy

Deployment needs a Kubernetes cluster with the managed agent runtime. If this
installation has none, the designer says so from the start. You can still build,
test, evaluate, publish and run versions in the playground.

**Require a passing evaluation to deploy** is on by default. A version without
one stays available to run but not to deploy with this check.

Every deployment starts a new agent with its own ID. It does not replace an agent
that is already running, and it does not move that agent's callers. To go back to
an earlier version:

1. Deploy the earlier version. If its agent is still running, use that one instead.
2. Wait until the agent is ready in **Agents**.
3. Change your application to call the ID of that agent.

The other agent keeps running and keeps answering requests sent to its ID. The
canary weight of an agent is recorded only. It does not divide requests between
agents.
