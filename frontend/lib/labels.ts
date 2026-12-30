/**
 * Plain words for the values and field names the gateway sends. Every screen uses
 * these, so one status reads the same everywhere. Anything not listed still reads as
 * words: "some_new_state" becomes "Some new state".
 */
const VALUES: Record<string, string> = {
  context_exhausted: "Out of context space",
  needs_evaluation: "Needs evaluation",
  not_configured: "Not configured",
  not_deployed: "Not deployed",
  team_outbox_full: "Audit storage is full",
  tool_no_function: "Tool has no function to run",
  turn_commit_failed: "Result could not be saved",
  verification_failed: "Verification failed",
};
const FIELDS: Record<string, string> = {
  avg_latency_ms: "Average latency (ms)",
  created_at: "Created",
  engine_run_id: "Engine run ID",
  output_dir: "Output folder",
  owner_subject: "Owner",
  project_id: "Project ID",
  redeployed_at: "Last redeployed",
  requested_profile: "Requested allocation",
  ttl_seconds: "Time to live (seconds)",
  updated_at: "Updated",
  working_dir: "Working folder",
};
const INITIALS = new Set(["api", "cpu", "gpu", "id", "ip", "sso", "uri", "url"]);

const words = (value: string) =>
  value
    .replaceAll("_", " ")
    .trim()
    .split(/\s+/)
    .map((word) => (INITIALS.has(word) ? word.toUpperCase() : word))
    .join(" ");
const sentence = (value: string) => {
  const text = words(value);
  return text.charAt(0).toUpperCase() + text.slice(1);
};

/** A status, state or error code in words. Empty values read as "Unknown". */
export const valueLabel = (value: unknown): string => {
  const text = String(value || "").trim();
  if (!text) return "Unknown";
  return Object.hasOwn(VALUES, text) ? VALUES[text] : sentence(text);
};

/**
 * The same words for a status badge or the middle of a sentence. They start in lower
 * case. The stylesheet gives badges their capital letter.
 */
export const statusText = (value: unknown): string => {
  const text = String(value || "").trim();
  if (!text) return "Unknown";
  return Object.hasOwn(VALUES, text)
    ? VALUES[text].charAt(0).toLowerCase() + VALUES[text].slice(1)
    : text.replaceAll("_", " ");
};

/** An event type in words: "worker.tool_call" becomes "Worker tool call". */
export const eventLabel = (type: unknown): string =>
  sentence(String(type || "unknown").replaceAll(".", "_"));

/** A record's field name in words. The stylesheet gives it a capital letter. */
export const fieldLabel = (name: string): string =>
  Object.hasOwn(FIELDS, name) ? FIELDS[name] : words(name);

/** Whether a record's field holds a state, so its value needs `valueLabel`. */
export const isStateField = (name: string) => /(^|_)(status|state|stage)$/.test(name);

/** A 40-character commit is cut to 12, enough to recognise it. Others stay whole. */
export const shortRevision = (value: unknown): string => {
  const text = String(value ?? "");
  return /^[a-f0-9]{40}$/i.test(text) ? text.slice(0, 12) : text;
};
