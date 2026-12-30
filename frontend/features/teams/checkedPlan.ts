import type { AgentDefinition, Team } from "./types";

export function newStep(agent: string, id: string) {
  return { id, agent, task: "", fields: "answer", dependencies: [] as string[], judge: false, rubric: "", threshold: "0.8" };
}
export type DraftStep = ReturnType<typeof newStep>;

export function initialSteps(team: Team) {
  const members = team.orchestration === "swarm" ? team.members : team.members.slice(0, 1);
  return members.map((member, index) => newStep(member, "step-" + (index + 1)));
}

export function eligible(member?: AgentDefinition) {
  return member && member.workspace === "none" && !member.tools?.length && member.model === "llm";
}

/** Give a step nobody has written yet to the first member that can take it. */
export function assignEligible(team: Team, steps: DraftStep[], members: AgentDefinition[]) {
  const usable = (id: string) => eligible(members.find(m => m.id === id && m.project_id === team.project_id));
  const first = team.orchestration === "swarm" ? undefined : team.members.find(usable);
  return first ? steps.map(step => step.task || usable(step.agent) ? step : { ...step, agent: first }) : steps;
}

const bytes = (text: string) => new TextEncoder().encode(text).length;
export function checkedPlan(team: Team, steps: DraftStep[], members: AgentDefinition[]) {
  const swarm = team.orchestration === "swarm";
  if (!steps.length || steps.length > Math.min(team.limits.max_workers_total, 50))
    throw Error("Use at least one step and stay within the team worker limit and 50 steps.");
  if (swarm && steps.length !== team.members.length) throw Error("Use one step per swarm member.");
  let reserved = 0;
  const plan = steps.map((step, index) => {
    const prefix = "Step " + (index + 1) + " — ";
    const member = members.find(m => m.id === step.agent && m.project_id === team.project_id);
    if (!member || !team.members.includes(step.agent) || !eligible(member))
      throw Error(prefix + "Choose a team member using llm with no tools or workspace.");
    if (swarm && (step.agent !== team.members[index] || step.dependencies.length))
      throw Error(prefix + "Swarm steps must follow team order and run independently.");
    if (step.dependencies.some(id => !steps.slice(0, index).some(s => s.id === id)))
      throw Error(prefix + "Select only earlier dependencies.");
    if (!step.task.trim() || bytes(step.task) > 4000) throw Error(prefix + "Enter instructions up to 4,000 bytes.");
    const required = step.fields.split(",").map(name => name.trim());
    if (required.length > 32) throw Error(prefix + "Use at most 32 fields.");
    if (new Set(required).size !== required.length || required.some(name => !/^[a-z][a-z0-9_-]{0,63}$/.test(name)))
      throw Error(prefix + "Use unique field names starting with a lowercase letter, up to 64 lowercase letters, numbers, underscores or hyphens.");
    // The gateway rejects schemas changed by the keyValue rule in internal/redact.
    if (required.some(name => /password|passwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential/.test(name)))
      throw Error(prefix + "Rename fields that resemble secret or credential keys. The gateway redacts those names.");
    const schema = { type: "object", properties: Object.fromEntries(required.map(name => [name, { type: "string" }])), required, additionalProperties: false };
    if (bytes(JSON.stringify(schema)) > 16384) throw Error(prefix + "Reduce the number of fields to fit 16 KiB.");
    reserved += member.limits.max_tokens;
    const threshold = Number(step.threshold);
    if (step.judge) {
      if (!step.rubric.trim() || bytes(step.rubric) > 2000) throw Error(prefix + "Enter judge criteria up to 2,000 bytes.");
      if (!(threshold > 0 && threshold <= 1)) throw Error(prefix + "Enter a passing score above 0 and at most 1.");
      reserved += 3 * 72000;
    }
    return {
      id: step.id, title: step.id, agent_id: step.agent, task: step.task, depends_on: step.dependencies,
      checks: [{ kind: "report_schema" as const, schema }, ...(step.judge ? [{ kind: "judge" as const, rubric: step.rubric, threshold }] : [])],
    };
  });
  if (reserved >= team.limits.max_tokens)
    throw Error("Increase the team token limit above " + reserved.toLocaleString() + " or remove steps or judges. Each step reserves its member limit plus 216,000 tokens if judged.");
  return { plan, recovery: { on_exhausted: "fail" as const } };
}

/** Match the gateway's character limit and its cap on the complete JSON body. */
export function validateRunSize(body: { input: string }) {
  if (Array.from(body.input).length > 64000)
    throw Error("Keep the task within 64,000 characters.");
  if (bytes(JSON.stringify(body)) > 128 * 1024)
    throw Error("The run request exceeds 128 KiB. Shorten the task or instructions, or remove steps.");
}
