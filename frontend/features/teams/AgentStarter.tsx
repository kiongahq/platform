import { Portrait } from "../persona/Persona";
import { TextField } from "./shared";
import type { AgentDefinition } from "./types";
import { TEXT_LIMITS, type FieldErrors } from "./validation";

const examples = [
  { title: "Meeting notes", avatar: "orbit", goal: "Summarize meeting notes into decisions, action items and open questions." },
  { title: "Writing coach", avatar: "spark", goal: "Review a draft for clarity and suggest three specific edits." },
  { title: "Project planner", avatar: "wave", goal: "Turn a project brief into milestones, dependencies and risks." },
] as const;

// Fixed names for the first word of a task. The rest of the goal never reaches a name.
const roles: Record<string, string> = {
  write: "Writer", draft: "Writer", summarize: "Summarizer", summarise: "Summarizer", review: "Reviewer", plan: "Planner",
  analyze: "Analyst", analyse: "Analyst", extract: "Extractor", answer: "Question answerer", check: "Checker",
  compare: "Comparison helper", translate: "Translator",
};
const slug = (title: string) => title.toLowerCase().replaceAll(" ", "-");
const SUGGESTED_NAME = new RegExp(`^(?:assistant|${[...examples.map(item => item.title), ...Object.values(roles)].map(slug).join("|")})-([a-f0-9]{12})$`);

export function starterFields(goal: string, name: string): Partial<AgentDefinition> {
  const task = goal.trim().replace(/^(?:please +)?(?:create|build|make) +(?:me +)?(?:an? +)?(?:ai +)?(?:assistant|agent) +(?:that|to|which) +/i,"")
    .replace(/^(summari[sz]e|review|plan|analy[sz]e|write|draft|extract|answer|check|compare|translate)s\b/i,"$1");
  const verb = task.match(/^[a-z]+/i)?.[0].toLowerCase() || "";
  const role = Object.hasOwn(roles, verb) ? roles[verb] : undefined;
  const card = examples.find(item => item.goal === goal) ||
    (role === "Writer" ? undefined : /\b(meeting|minutes)\b/i.test(task) ? examples[0] : /\b(writing|draft|grammar)\b/i.test(task) ? examples[1] : /\b(milestones|dependencies)\b/i.test(task) ? examples[2] : undefined);
  const title = card?.title || role;
  const label = title ? slug(title) : "assistant";
  // Keep arbitrary goal text out of identifiers, URLs and audit labels.
  const suffix = name.match(SUGGESTED_NAME)?.[1] || Array.from(crypto.getRandomValues(new Uint8Array(6)),
    byte => byte.toString(16).padStart(2, "0")).join("");
  return {
    description: goal,
    name: label + "-" + suffix,
    persona: { display_name: title || "Project assistant", avatar: card?.avatar || "orbit" },
    instructions: !goal.trim() ? "" : "Use only information supplied in the task or obtained through explicitly granted tools. Identify missing information explicitly. Report external actions only when confirmed by a tool result.\n\nYour task:\n" + task + "\n\nReturn the requested result directly. If essential input is missing, ask one specific question.",
    limits: { max_turns: 5, max_tokens: 16000, max_seconds: 300 },
  };
}

const editable = {
  name: (item: Partial<AgentDefinition>) => item.name || "",
  persona: (item: Partial<AgentDefinition>) => item.persona?.display_name || "",
  instructions: (item: Partial<AgentDefinition>) => item.instructions || "",
};
type Editable = keyof typeof editable;
/** The suggestions a person has changed. An emptied field takes the next suggestion. */
function editedFields(draft: AgentDefinition) {
  const suggested = starterFields(draft.description, draft.name);
  return (Object.keys(editable) as Editable[]).filter(key => editable[key](draft) && editable[key](draft) !== editable[key](suggested));
}

export function AgentStarter({ draft, disabled, errors, change, customize }: {
  draft: AgentDefinition;
  disabled: boolean;
  errors: FieldErrors;
  change: (patch: Partial<AgentDefinition>) => void;
  customize: () => void;
}) {
  const edited = editedFields(draft);
  function propose(goal: string) {
    const next = starterFields(goal, draft.name);
    for (const key of edited) delete next[key];
    change(next);
  }
  return (
    <fieldset className="field-wide persona-editor" disabled={disabled}>
      <legend>Create an agent</legend>
      <TextField id="definition-description" label="What should this agent do?" required multiline rows={3}
        value={draft.description} onChange={propose} error={errors.description}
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
      {draft.description.trim() && <>
        <p>Review what will be saved. The name and instructions are filled in from a fixed template, not written by a model. Edit anything that does not fit.</p>
        <TextField id="definition-persona-display_name" label="Display name" value={draft.persona?.display_name ?? ""} error={errors["persona.display_name"]}
          onChange={display_name => change({ persona: { ...draft.persona, display_name } })} />
        <TextField id="definition-name" label="Name" required mono value={draft.name} error={errors.name}
          help="Lowercase letters, digits and hyphens. The coordinator starts this agent by name." onChange={name => change({ name })} />
        <TextField id="definition-instructions" label="Instructions" required multiline rows={8} value={draft.instructions} error={errors.instructions}
          help="This agent's system prompt." onChange={instructions => change({ instructions })} />
        {edited.length > 0 && <>
          <p role="status">Your edits stay when the goal changes.</p>
          <button type="button" onClick={() => change(starterFields(draft.description, ""))}>Use the suggestions again</button>
        </>}
      </>}
      <p>This template stays in your browser until you save. Creating a definition does not run or deploy it.</p>
      <button type="button" onClick={customize}>Advanced</button>
    </fieldset>
  );
}
