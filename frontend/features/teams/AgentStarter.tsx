import { Portrait } from "../persona/Persona";
import { TextField } from "./shared";
import type { AgentDefinition } from "./types";
import { TEXT_LIMITS } from "./validation";

const examples = [
  { title: "Meeting notes", avatar: "orbit", goal: "Summarize meeting notes into decisions, action items and open questions." },
  { title: "Writing coach", avatar: "spark", goal: "Review a draft for clarity and suggest three specific edits." },
  { title: "Project planner", avatar: "wave", goal: "Turn a project brief into milestones, dependencies and risks." },
] as const;

export function starterFields(goal: string, name: string): Partial<AgentDefinition> {
  const task = goal.trim().replace(/^(?:please +)?(?:create|build|make) +(?:me +)?(?:an? +)?(?:ai +)?(?:assistant|agent) +(?:that|to|which) +/i,"")
    .replace(/^(summarize|review|plan|analyze|write|draft|extract|answer|check|compare)s\b/i,"$1");
  const card = examples.find(item => item.goal === goal) ||
    (/\b(meeting|minutes)\b/i.test(task) ? examples[0] : /\b(writing|draft|grammar)\b/i.test(task) ? examples[1] : /\b(milestones|dependencies)\b/i.test(task) ? examples[2] : undefined);
  const label = card?.title.toLowerCase().replaceAll(" ","-") || "assistant";
  // Keep arbitrary goal text out of identifiers, URLs and audit labels.
  const suffix = name.match(/^(?:assistant|meeting-notes|writing-coach|project-planner)-([a-f0-9]{12})$/)?.[1] || Array.from(crypto.getRandomValues(new Uint8Array(6)),
    byte => byte.toString(16).padStart(2, "0")).join("");
  return {
    description: goal,
    name: label + "-" + suffix,
    persona: { display_name: card?.title || "Project assistant", avatar: card?.avatar || "orbit" },
    instructions: !goal.trim() ? "" : "Use only information supplied in the task or obtained through explicitly granted tools. Identify missing information explicitly. Report external actions only when confirmed by a tool result.\n\nYour task:\n" + task + "\n\nReturn the requested result directly. If essential input is missing, ask one specific question.",
    limits: { max_turns: 5, max_tokens: 16000, max_seconds: 300 },
  };
}

export function AgentStarter({ draft, disabled, error, change, customize }: {
  draft: AgentDefinition;
  disabled: boolean;
  error?: string;
  change: (patch: Partial<AgentDefinition>) => void;
  customize: () => void;
}) {
  const propose = (goal: string) => change(starterFields(goal, draft.name));
  return (
    <fieldset className="field-wide persona-editor" disabled={disabled}>
      <legend>Create an agent</legend>
      <TextField id="definition-description" label="What should this agent do?" required multiline rows={3}
        value={draft.description} onChange={propose} error={error}
        help={`Describe a reusable team member in up to ${TEXT_LIMITS.description} characters. Leave out secrets.`} />
      <p>Choose a starting point to replace the goal.</p>
      <div className="persona-presets">
        {examples.map(item => (
          <button key={item.title} type="button" aria-pressed={item.goal === draft.description} onClick={() => propose(item.goal)}>
            <Portrait shape={item.avatar} />
            <span>{item.title}<small>{item.goal}</small></span>
          </button>
        ))}
      </div>
      <p aria-live="polite">{draft.name && <strong>{draft.persona?.display_name} ({draft.name}) · </strong>}
        {draft.tools.length === 0 && draft.workspace === "none" &&
          "Can respond to text supplied by the team. Cannot access project resources, run code or call tools. No tool approvals needed."}
      </p>
      <p>This template stays in your browser until you save. Creating a definition does not run or deploy it.</p>
      <button type="button" onClick={customize}>Advanced</button>
    </fieldset>
  );
}
