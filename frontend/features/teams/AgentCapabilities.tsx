import { useState } from "react";
import { ShortId } from "./shared";
import type { AgentDefinition, ToolGrant } from "./types";

// Keep aligned with ToolsFor. These describe requested grants. Runtime
// checks still decide whether a particular operation may be dispatched.
const abilities: Record<ToolGrant["kind"], string> = {
  knowledge: "Search selected knowledge bases",
  dataset: "List and read selected datasets",
  sandbox: "Run code and edit sandbox files",
  git: "Clone selected repositories and inspect changes",
  connection: "Call selected APIs",
  tool: "Call registered functions",
};
const approval: Partial<Record<ToolGrant["kind"], string>> = {
  tool: "registered function calls",
  connection: "API calls",
  git: "Git pushes",
};

const resources: Record<ToolGrant["kind"], [string, string]> = {
  knowledge: ["knowledge base", "knowledge bases"],
  dataset: ["dataset", "datasets"],
  sandbox: ["code workspace", "code workspace"],
  git: ["repository", "repositories"],
  connection: ["API connection", "API connections"],
  tool: ["registered tool", "registered tools"],
};
/** What a test question leaves out, for example "knowledge base and 2 datasets". Empty without grants. */
export function untested(tools: ToolGrant[]) {
  const names = (Object.keys(resources) as ToolGrant["kind"][]).flatMap(kind => {
    const count = tools.filter(tool => tool.kind === kind).length;
    return count ? [count === 1 || kind === "sandbox" ? resources[kind][0] : count + " " + resources[kind][1]] : [];
  });
  return names.length > 1 ? names.slice(0, -1).join(", ") + " and " + names.at(-1) : names.join("");
}

export function AuthoritySummary({ tools, names = {} }: { tools: ToolGrant[]; names?: Record<string, string> }) {
  const kinds = new Set(tools.map(tool => tool.kind));
  const all = Object.keys(abilities) as ToolGrant["kind"][];
  const requested = all.filter(kind => kinds.has(kind));
  const omitted = all.filter(kind => !kinds.has(kind)).map(kind => abilities[kind][0].toLowerCase() + abilities[kind].slice(1));
  const label = (kind: string, ref: string) => {
    const name = kind === "tool" ? ref : names[kind + ":" + ref];
    return name ? <span title={ref}>{name}</span> : <ShortId id={ref} />;
  };
  const chosen = tools.flatMap(tool => "ref" in tool ? [tool] : []);
  const ask = requested.flatMap(kind => approval[kind] ? [approval[kind]] : []);
  return (
    <section className="field-wide team-tool-group" aria-label="Requested access" aria-live="polite">
      <strong>Requested access</strong>
      <p>{requested.length ? requested.map(kind => abilities[kind]).join(" · ") : "Only text supplied by the team."}</p>
      {chosen.length > 0 && <p>Selected: {chosen.map((tool, index) => <span key={tool.kind + tool.ref}>{index > 0 && ", "}{label(tool.kind, tool.ref)}</span>)}.</p>}
      {tools.map((tool, index) => tool.kind === "git" &&
        <p key={index}>Repository {tool.repository || "not set"} · Connection {tool.connection ? label("connection", tool.connection) : "none"}</p>)}
      {ask.length > 0 ? <p>A person must give approval for {ask.join(", ")}. The run must also allow side effects.</p>
        : <p>No external actions requested.</p>}
      {requested.length < all.length && <p className="team-muted">Not requested: {omitted.join(", ")}.</p>}
      <small>Project access is checked again when a tool runs. Selecting a workspace alone grants no tools.</small>
    </section>
  );
}

const terms = (text: string) => new Set(text.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? []);

// The local fallback reads only project-visible cards, never prompts,
// credentials, resource IDs or source contents. No implicit selection.
export function MemberDiscovery({ agents, selected, add, disabled }: {
  agents: AgentDefinition[];
  selected: string[];
  add: (id: string) => void;
  disabled: boolean;
}) {
  const [goal, setGoal] = useState("");
  const keywords = terms(goal);
  const matches = agents.flatMap(agent => {
    if (!agent.id || selected.includes(agent.id)) return [];
    const granted = [...new Set((agent.tools ?? []).map(tool => abilities[tool.kind]))];
    const words = terms([agent.name, agent.description, ...granted].join(" "));
    const score = [...keywords].filter(word => words.has(word)).length;
    return score ? [{ agent, granted, score }] : [];
  }).sort((a,b) => b.score - a.score || a.agent.name.localeCompare(b.agent.name)).slice(0,5);

  return (
    <div className="team-tool-group">
      <label htmlFor="member-search">Find agents for a job</label>
      <input type="search" id="member-search" value={goal} maxLength={512} disabled={disabled}
        placeholder="For example, review code" onChange={event => setGoal(event.target.value)}
        onKeyDown={event => { if (event.key === "Enter") event.preventDefault(); }} />
      <small>Optional keyword search in this project. Adding a member changes only this draft until you save.</small>
      {goal.trim() && <div aria-live="polite">
        {!matches.length && <p>No other matching agents. Try a different term or browse the members below.</p>}
        {matches.map(({agent, granted}) => (
          <div key={agent.id} className="team-tool-group">
            <strong>{agent.name}</strong>
            <p>{agent.description}</p>
            <small>{granted.join(" · ") || "No resource tools"} · {agent.limits.max_turns} turns · {agent.limits.max_tokens} tokens · {agent.limits.max_seconds} seconds · Workspace {agent.workspace}</small>
            <button type="button" disabled={disabled || selected.length >= 16} onClick={() => {
              add(agent.id!);
              document.getElementById("member-search")?.focus();
            }}>Add {agent.name}</button>
          </div>
        ))}
      </div>}
    </div>
  );
}
