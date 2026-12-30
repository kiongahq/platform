// Pure derivations for the run view. No I/O, so each state transition is directly testable.
import { valueLabel } from "@/lib/labels";
import type {
  Approval,
  RunEvent,
  TeamRun,
  TeamWorker,
  ToolCall,
  TranscriptMessage,
  Usage,
} from "./types";

const TERMINAL_RUN = new Set(["succeeded", "failed", "cancelled"]);
const MAX_EVENTS = 2000;
export const isTerminalRun = (run?: Pick<TeamRun, "status"> | null) =>
  !!run && TERMINAL_RUN.has(run.status);
// Tools that only organise the team or change files. Any other tool can bring something in, also the file or diff of a worker.
const NO_SOURCE = new Set(["spawn_worker", "send_message", "list_workers", "finish", "write_file", "edit_file", "git_push"]);
/** The gateway numbers the events of a run without gaps, saves a tool's answer with its event, and ends with run.finished.
 * A failed run also ends with it, and can be resumed. Only after success does nothing follow. */
const wholeLog = (events: RunEvent[]) =>
  events[0]?.type === "run.started" && events.at(-1)?.type === "run.finished" && events.at(-1)?.status === "succeeded" &&
  events.every((event, index) => event.seq === events[0].seq + index);
/** True when the whole log of a finished run shows no answer of a tool that reads. An incomplete log proves nothing. */
export function noSourceRead(run: TeamRun, events: RunEvent[]) {
  return run.status === "succeeded" && wholeLog(events) &&
    !events.some((event) => event.type === "worker.tool_result" && !event.error && !NO_SOURCE.has(event.tool || ""));
}
export const canCancel = (run?: TeamRun | null) => run?.status === "running";
/** When the time of a run is up, in milliseconds. NaN when the run does not say. */
export const runEnds = (run?: TeamRun | null) =>
  Date.parse(run?.created_at || "") + (run?.snapshot?.team?.limits?.max_seconds ?? NaN) * 1000;
/** The gateway resumes no run that spent its budget or its time. */
const spent = (run: TeamRun, now: number) => run.error === "budget_exceeded" || now >= runEnds(run);
/** A failed swarm first stops its workers. A partial resume can leave cancelled members to requeue. */
export function canResume(run: TeamRun | null | undefined, workers: TeamWorker[], now = Date.now()) {
  if (!run || spent(run, now)) return false;
  const swarm = run.snapshot?.team?.orchestration === "swarm";
  if (run.status === "failed") return !swarm || !!run.settled_at;
  return run.status === "running" && workers.some((worker) =>
    (worker.status === "failed" && worker.last_error_resumable) ||
    (swarm && worker.status === "cancelled"),
  );
}
/** Why an ordinary run takes no messages, or nothing while it can take them. */
export function messagesClosed(run: TeamRun, workers: TeamWorker[], now = Date.now()) {
  const resumable = canResume(run, workers, now);
  if (run.status === "cancelling") return "This run is being cancelled. It takes no more messages.";
  if (run.status === "failed" && resumable) return "This run failed and takes no messages. Resume its failed workers first.";
  if (run.status === "failed" && !run.settled_at && !spent(run, now)) return "This run failed and is stopping its workers. You can resume it once they have stopped.";
  if (isTerminalRun(run)) return "This run has ended and takes no messages. Start a new run to continue.";
  if (!canMessage(run)) return "This run takes no messages now.";
  if (messageTargets(workers).length) return "";
  return resumable ? "No agent can take a message now. Resume the failed workers first." : "No agent can take a message now.";
}
/** The gateway masks secrets before it stores a call. Say so only where something was masked. */
export const resultLabel = (result: unknown, failed: boolean) =>
  `${failed ? "Error" : "Result"}${String(typeof result === "string" ? result : JSON.stringify(result) ?? "").includes("[REDACTED]") ? " (secrets hidden)" : ""}`;
export const canMessage = (run?: TeamRun | null) => run?.status === "running";
/** Mirrors the gateway: a completed worker can be messaged (it resumes); failed, cancelled and a completed coordinator cannot. */
export const messageTargets = (workers: TeamWorker[]) =>
  workers
    .filter(
      (worker) =>
        worker.status !== "failed" &&
        worker.status !== "cancelled" &&
        !(worker.status === "completed" && worker.role === "coordinator"),
    )
    .sort((a, b) => Number(b.role === "coordinator") - Number(a.role === "coordinator"));
/** Events keep their sequence order; a redelivered seq after a reconnect is ignored. */
export function mergeEvents(current: RunEvent[], incoming: RunEvent[]) {
  const known = new Set(current.map((event) => event.seq));
  const fresh = incoming.filter((event) => {
    if (typeof event.seq !== "number" || known.has(event.seq)) return false;
    known.add(event.seq);
    return true;
  });
  if (!fresh.length) return current;
  return [...current, ...fresh].sort((a, b) => a.seq - b.seq).slice(-MAX_EVENTS);
}
export const lastSeq = (events: RunEvent[], fallback = -1) =>
  events.reduce((max, event) => Math.max(max, event.seq), fallback);
/** Null means not reported. The console never shows an estimate in place of a measurement. */
export function tokens(usage?: Usage | null): number | null {
  if (!usage) return null;
  if (typeof usage.total_tokens === "number") return usage.total_tokens;
  if (typeof usage.input_tokens !== "number" && typeof usage.output_tokens !== "number")
    return null;
  return Number(usage.input_tokens || 0) + Number(usage.output_tokens || 0);
}
export function formatDuration(milliseconds: number) {
  const total = Math.max(0, Math.floor(milliseconds / 1000));
  const hours = Math.floor(total / 3600),
    minutes = Math.floor((total % 3600) / 60),
    seconds = total % 60;
  return hours
    ? `${hours}h ${minutes}m ${seconds}s`
    : minutes
      ? `${minutes}m ${seconds}s`
      : `${seconds}s`;
}
/** The gateway's measured active time. Null means not reported; it is never estimated. */
export const activeTime = (worker: TeamWorker) =>
  typeof worker.active_millis === "number" ? formatDuration(worker.active_millis) : null;
export const issueText = (code?: string, message?: string) =>
  [code && valueLabel(code), message].filter(Boolean).join(": ");
export const workerIssue = (worker?: TeamWorker | null) =>
  issueText(worker?.last_error, worker?.last_error_message);
const SANDBOX_UNAVAILABLE = "sandbox_unavailable";
/** An outage before the last resume is history, not the current state. */
function eventsSinceResume(events: RunEvent[]) {
  const resumed = events.findLastIndex((event) => event.type === "run.resumed");
  return resumed < 0 ? events : events.slice(resumed + 1);
}
/** Only the gateway's structured result counts. Command output that merely contains the word does not. */
function reportsSandboxUnavailable(event: RunEvent) {
  if (event.type !== "worker.tool_result") return false;
  if (event.error?.code === SANDBOX_UNAVAILABLE) return true;
  try {
    return JSON.parse(event.output_preview || "null")?.error === SANDBOX_UNAVAILABLE;
  } catch {
    return false;
  }
}
export type SandboxNotice = {
  kind: "unavailable" | "unsafe";
  title: string;
  detail: string;
};
/** Unavailable outranks unsafe: no sandbox work can run at all. */
export function sandboxNotice(
  run: TeamRun | null | undefined,
  workers: TeamWorker[],
  events: RunEvent[],
): SandboxNotice | null {
  const state = run?.sandbox;
  const reported =
    state?.available === false ||
    workers.some((worker) => worker.last_error === SANDBOX_UNAVAILABLE) ||
    eventsSinceResume(events).some(reportsSandboxUnavailable);
  if (reported)
    return {
      kind: "unavailable",
      title: "Sandbox unavailable",
      detail: `${state?.reason && state.reason !== SANDBOX_UNAVAILABLE ? `${state.reason} ` : ""}Workers that need a code workspace cannot run code. Agents without a sandbox are not affected. Ask an operator to check the sandbox manager and its runtime, then resume the run.`,
    };
  if (state?.unsafe_runtime || state?.runtime_verified === false)
    return {
      kind: "unsafe",
      title: "Sandbox runtime is not isolated as required",
      detail: `This run uses ${state.runtime ? `the ${state.runtime} runtime` : "a runtime"} that has not been verified as the required isolated runtime. Use it for local development only, and do not give it untrusted repositories or tasks.`,
    };
  return null;
}
export const finalReport = (run: TeamRun | null | undefined, workers: TeamWorker[]) =>
  run?.report ||
  workers.find((worker) => worker.role === "coordinator")?.report ||
  "";
/** The redacted text an event carries, for the log. */
export const eventPreview = (event: RunEvent) =>
  event.message_preview ||
  event.output_preview ||
  event.input_preview ||
  issueText(event.error?.code, event.error?.message);
/** Where a pending approval came from. The event log names the worker and tool. */
export function approvalOrigin(approval: Approval, events: RunEvent[]) {
  const event = events.find((item) => item.approval_id === approval.id);
  return {
    workerId: approval.worker_id || event?.worker_id,
    tool: approval.tool_name || event?.tool,
    input: event?.input_preview,
  };
}
export const messageFeed = (events: RunEvent[]) =>
  events.filter((event) => event.type === "worker.message");
const FRAME = /^\s*<kionga-data source="([^"]*)" kind="([^"]*)" nonce="[^"]*">([\s\S]*)<\/kionga-data>\s*$/;
/**
 * Reads the gateway's provenance wrapper so a transcript can name the sender. Only the outermost
 * wrapper counts. A second real closing tag means this is not one frame, so the text stays as received.
 */
export function unframe(text: string): { source?: string; kind?: string; body: string } {
  const match = FRAME.exec(text);
  if (!match || match[3].includes("</kionga-data>")) return { body: text };
  return { source: match[1], kind: match[2], body: match[3] };
}
export type TranscriptEntry =
  | { type: "message"; role: string; content: string }
  | { type: "tool"; call: ToolCall; result?: string };
/** Pairs each tool result with its call. A result with no call still appears. */
export function transcriptEntries(transcript: TranscriptMessage[] = []): TranscriptEntry[] {
  const entries: TranscriptEntry[] = [];
  const open = new Map<string, Extract<TranscriptEntry, { type: "tool" }>>();
  for (const message of transcript) {
    if (message.role === "tool") {
      const call = message.tool_call_id ? open.get(message.tool_call_id) : undefined;
      const result = unframe(message.content || "").body;
      if (call) call.result = result;
      else
        entries.push({
          type: "tool",
          call: { id: message.tool_call_id || "", name: "Tool result" },
          result,
        });
      continue;
    }
    if (message.content)
      entries.push({ type: "message", role: message.role, content: message.content });
    for (const call of message.tool_calls || []) {
      const entry = { type: "tool" as const, call };
      open.set(call.id, entry);
      entries.push(entry);
    }
  }
  return entries;
}
/** Shows JSON results as indented JSON; everything else stays exactly as received. */
/** The report text of a finish call, or nothing when its arguments hold anything else. */
export function submittedReport(call?: ToolCall) {
  const args = call?.name === "finish" ? call.arguments : undefined;
  if (!args || typeof args !== "object" || Object.keys(args).join() !== "report") return undefined;
  const { report } = args as { report: unknown };
  return typeof report === "string" ? report : undefined;
}
/** A checked attempt is exactly one model turn, so attempt N is the Nth assistant message. */
export const attemptReports = (transcript: TranscriptMessage[] = []) =>
  transcript
    .filter((message) => message.role === "assistant")
    .map((message) => (message.tool_calls?.length === 1 ? submittedReport(message.tool_calls[0]) : undefined));
export function codeView(value: unknown): { language: "json" | "text"; source: string } {
  if (typeof value !== "string")
    return { language: "json", source: JSON.stringify(value ?? null, null, 2) ?? "null" };
  try {
    const parsed = JSON.parse(value);
    if (parsed && typeof parsed === "object")
      return { language: "json", source: JSON.stringify(parsed, null, 2) };
  } catch {
    /* plain output */
  }
  return { language: "text", source: value };
}
