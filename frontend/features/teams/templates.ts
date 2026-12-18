// Starter teams. The JSON files are byte-for-byte copies of contracts agent-team/templates.
// Applying one creates any missing agents and opens an unsaved team, so nothing runs until a
// person reviews and saves it.
import codeChange from "./templates/code-change.json";
import decisionPanel from "./templates/decision-panel.json";
import research from "./templates/research.json";
import { definitionsApi } from "./api";
import { blankDefinition, blankTeam } from "./validation";
import type { AgentDefinition, Team } from "./types";

export type TeamTemplate = {
  id: string;
  name: string;
  description: string;
  team: Omit<Team, "id" | "revision" | "project_id">;
  agents: Array<Omit<AgentDefinition, "id" | "revision" | "project_id">>;
  setup_notes: string[];
};
export const TEAM_TEMPLATES = [codeChange, research, decisionPanel] as TeamTemplate[];
/** Reuses agents that already have the template's name, so a retry after a failure is safe. */
export async function applyTemplate(
  template: TeamTemplate,
  project: string,
  existing: AgentDefinition[],
): Promise<Team> {
  const ids = new Map<string, string>();
  for (const agent of template.agents) {
    const found = existing.find((item) => item.project_id === project && item.name === agent.name);
    const saved = found || (await definitionsApi.create({ ...blankDefinition(project), ...agent }));
    ids.set(agent.name, saved.id!);
  }
  return {
    ...blankTeam(project),
    ...template.team,
    members: template.team.members.map((name) => ids.get(name)!),
  };
}
