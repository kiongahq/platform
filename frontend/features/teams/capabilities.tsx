import { useQuery } from "@/hooks/useQuery";

/** What the gateway can say before a run starts. Configured is not proof that a model answers. */
export type Capability = { status: "configured" | "unavailable" | "unknown"; reason?: string };
export type TeamCapabilities = Record<"trials" | "delegation" | "checked_plans" | "judge", Capability>;

export const CAPABILITIES_PATH = "/api/v1/team-runs/capabilities";

/** A failed lookup leaves everything unknown. The gateway still checks each start. */
export const useCapabilities = () => useQuery<TeamCapabilities>(CAPABILITIES_PATH).data;

const reasons: Record<string, string> = {
  runner_missing: "No agent runner is connected. Ask an administrator to connect one before running agents.",
  finish_only: "This runner cannot start team members on its own.",
  reports_disabled: "Checked plans are turned off here. An administrator can turn them on.",
  profile_required: "Checked plans need an access profile for your account. Ask an administrator to add one under Access.",
  judge_credential_missing: "The judge's runner has no credential. An administrator must add it. Reports are still checked for their required fields.",
  judge_missing: "No judge model is set up. Reports are still checked for their required fields.",
};

export function blocked(capability?: Capability) {
  if (capability?.status !== "unavailable") return "";
  return reasons[capability.reason || ""] || "This is not available here. Ask an administrator to check the agent runner.";
}

/** Why an ordinary run cannot start, and the next step that would work. */
export function delegationBlocked(value?: TeamCapabilities) {
  const reason = blocked(value?.delegation);
  if (!reason || value?.delegation.reason === "runner_missing") return reason;
  const plan = blocked(value?.checked_plans);
  return reason + " " + (plan || "Use a checked plan, where you give each step to a named member.");
}
