# Build, test and publish an agent

This guide follows one agent from an empty canvas to a published version in the
**Agent designer** (`/console/agent-designer`).

## 1. Build and save

Choose a starter or select **Add input and output**, then connect components.
Select **Save revision**. Each save makes a new revision, and earlier ones stay
under **Revision history**.

## 2. Try it in the playground

Enter a message and select **Run agent**. The graph of the run appears beside
the conversation and marks each node as it works. **Run target** chooses the
saved revision or a published version.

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
**Evaluations**. An evaluation passes when enough cases pass its quality gate.

## 5. Publish

**Versions → Publish version** stores the saved revision as a version that never
changes. Attach a passing evaluation if you plan to deploy it. The console
offers only evaluations that tested exactly the saved graph and reply format, and
the API rejects any other.

You can publish first and evaluate later. Publish the same design again with the
passing evaluation: this creates the next version and leaves the first one as it
was. Repeating a request returns the version that already exists.

## 6. Deploy

Deployment needs a Kubernetes cluster with the managed agent runtime. If this
installation has none, the designer says so from the start. You can still build,
test, evaluate, publish and run versions in the playground.

**Require a passing evaluation to deploy** is on by default. A version without
one stays available to run but not to deploy with this check. Deploying an earlier
version rolls back.
