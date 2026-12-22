# Give an agent a personality and run a swarm

## Try the decision panel

Use a panel when you want independent judgments about the same question. Use an
adaptive team when one specialist needs another specialist’s work before it can start.

1. Open **Agent teams**, choose **Use template**, and select **decision-panel**.
2. Choose a project and select **Create agents and open team**. This creates
   missing agents immediately. Existing agents with matching names are reused.
   Check their instructions and tool grants before running them.
3. Review the three members. Mira explains who benefits, Pax tests the weakest
   assumption, and Nori proposes a small experiment. The starter agents have no
   resource tools or sandbox. You can give the coordinator its own personality.
4. Save the team, choose **Start run**, and enter a decision with its constraints.
   Leave **Allow side effects** off for this example.

> Our support team has two weeks to cut first-response time. We can either
> summarize incoming tickets or suggest replies for a human to review. We have
> 200 anonymized tickets and no baseline for accuracy. Which experiment should
> we run first, and what would make us stop?

Open **Team runs** to see the specialists’ states. Select a specialist to inspect
its task, transcript and report. Compare their evidence with the coordinator’s
final report. Repeated opinions can still share the same faulty assumption.

## Customize a specialist

Open **Reusable agents** and create or edit an agent. In the full editor under **Personality**,
pick a starting point or choose **Custom**. Choosing a preset fills in the
personality fields. Edit the display name, communication style, avatar and
voice before saving. **Remove personality** clears the customization.

Keep the job itself in **Instructions**. For a support analyst, instructions
might say “Identify the customer’s issue and cite a relevant support article.”
The communication style might say “Acknowledge the customer’s concern in one
sentence. Give the shortest next step and explain unfamiliar terms.”

The display name is a label. The original agent name still controls routing.
Style influences model responses and cannot grant tools, change budgets or
approve actions. A run keeps the team and agent revisions it started with.

The **Preview voice** line is a sample. Select **Listen** on a reply or report
to play the actual text. Voice presets adjust pace and pitch. Playback requires
an on-device speech voice and starts only on request. If no local voice is
available, the text stays visible. Select **Stop playback** to interrupt it.
Choose **Off** for silence and **None** for no avatar. The animations respect
the device’s reduced motion preference.

## Choose how a team works

- **Adaptive** keeps the existing behavior. The coordinator decides whom to
  start and assigns tasks as it goes.
- **Parallel swarm** sends the entire task to one worker per selected member.
  Share only information appropriate for every member. Total workers must
  cover the roster. A smaller concurrency limit queues the remaining workers.
  For six members and two concurrent workers, at most two run at once.
  The coordinator waits for all outcomes before combining the reports, including
  any missing contributions. It cannot spawn additional workers.

More workers can consume more tokens. Set time and token limits before starting.
Each worker retains its own permissions. External actions still require approval
when enabled, and a message cannot approve a tool call.

## Use a personality in Agent Designer

Select a model node that uses the platform chat model. Pick a personality, preview
the voice and choose **Add style**. The editor appends ordinary text to the
system instructions. Edit the text to customize it. **Replace style** swaps
an intact preset at the end of the prompt. Save the graph to keep the changes.

Run the graph in the playground and choose a playback voice for completed
replies. This voice choice stays in the playground. It does not change the
graph or provision a speech service. Deployed model endpoints that take their
own input do not use the platform chat system prompt.

## Upgrade order

Release the updated agent-team schemas before deploying the gateway and
console together. Older gateways reject the new fields, and old editors can
lose them when saving a revision. Existing teams default to adaptive mode.
Existing agents have no personality or voice until one is selected.

## Read the activity view

Orbit, Spark and Wave each have a distinct shape and motion. **Pause animation**
holds the preview still while you edit. It does not stop voice playback. The
preview changes pace during playback using speech start and stop events. It
does not record or analyze audio. The console honors reduced motion.

In the team editor the lines show which specialists report to the coordinator.
During a run, a pulse marks a specialist starting work. Select a specialist
or the coordinator to open its transcript. The count shows completed specialists.
The status text distinguishes a failed worker from one waiting for approval.
A follow-up can reopen a completed worker.

The designer opens on an empty canvas. Drag in a component or select **Add
input and output** to create a connected pair. Undo removes the pair.

The designer marks running nodes and highlights incoming connections from the
selected output ports. The node labels keep the outcome visible when the
animation ends.
