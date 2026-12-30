import { Select } from "@/components/ui/Select";
import type { CheckFailure, Team, AgentDefinition, RunEvent, TeamRun, TeamWorker } from "./types";
import { eventLabel } from "@/lib/labels";
import { useEffect, useRef, useState } from "react";
import { runsApi } from "./api";
import { ReportFields } from "./ReportBody";
import { attemptReports, isTerminalRun, issueText } from "./runState";
import { eligible, newStep, type DraftStep } from "./checkedPlan";
import { blocked, type Capability } from "./capabilities";

export function CheckedSteps({team, members, steps, change, sample, busy, judge}: {
  judge?: Capability;
  team: Team; members: AgentDefinition[]; steps: DraftStep[]; change: (steps: DraftStep[]) => void;
  sample: () => void; busy: boolean;
}) {
  const swarm = team.orchestration === "swarm";
  const noJudge = blocked(judge);
  const roster = team.members.map(id => members.find(m => m.id === id && m.project_id === team.project_id));
  return <>
    {swarm && <p className="team-muted">Swarm members work independently, one step per member in team order.</p>}
    {noJudge && <p className="team-muted" id="no-judge">{noJudge}</p>}
    <p className="team-muted">Each report must match its required fields. A failed check allows up to two repairs, then the run fails. No tools, workspaces, side effects or manual messages. The plan locks when you start.</p>
    {!swarm && steps.length === 1 && !steps[0].task && !steps[0].rubric && steps[0].fields === "answer" && !steps[0].judge && !noJudge &&
      <button type="button" disabled={busy} onClick={sample}>Use example steps and criteria</button>}
    {steps.map((step, index) => {
      const patch = (value: Partial<DraftStep>) => change(steps.map(s => s === step ? {...s, ...value} : s));
      return <fieldset className="team-members" key={step.id} disabled={busy}>
        <legend>Step {index + 1}</legend>
        <div className="field">
          <label htmlFor={step.id+"-member"}>Member</label>
          <Select id={step.id+"-member"} disabled={swarm || busy} value={step.agent} onChange={e => patch({agent:e.target.value})}>
            {team.members.map((id,i) => <option key={id} value={id} disabled={!eligible(roster[i])}>{roster[i]?.name || id}{eligible(roster[i]) ? "" : " · unavailable"}</option>)}
          </Select>
          {!eligible(roster[team.members.indexOf(step.agent)]) && <small>Use a project member with model llm, no tools and no workspace.</small>}
        </div>
        <div className="field">
          <label htmlFor={step.id+"-task"}>Step instructions</label>
          <textarea id={step.id+"-task"} rows={3} value={step.task} onChange={e => patch({task:e.target.value})}/>
        </div>
        {!swarm && index > 0 && <div>Wait for reports that passed their checks from
          {steps.slice(0,index).map((prev,i) => <label key={prev.id}>
            <input type="checkbox" checked={step.dependencies.includes(prev.id)} onChange={e => patch({dependencies:e.target.checked ? [...step.dependencies,prev.id] : step.dependencies.filter(id => id !== prev.id)})}/> Step {i+1}
          </label>)}
        </div>}
        <div className="field">
          <label htmlFor={step.id+"-fields"}>Required text fields</label>
          <input id={step.id+"-fields"} value={step.fields} onChange={e => patch({fields:e.target.value})}/>
          <small>Separate up to 32 names with commas. The report must contain exactly these fields.</small>
        </div>
        <label><input type="checkbox" checked={step.judge} disabled={!!noJudge && !step.judge} aria-describedby={noJudge ? "no-judge" : undefined} onChange={e => patch({judge:e.target.checked})}/> Judge this report</label>
        {!step.judge && <small>Only the format is checked. Nothing reviews what the answer says.</small>}
        {step.judge && <>
          <div className="field">
            <label htmlFor={step.id+"-rubric"}>Judge criteria</label>
            <textarea id={step.id+"-rubric"} rows={3} value={step.rubric} onChange={e => patch({rubric:e.target.value})}/>
            <small>Requires a configured judge model. It sees the task, report and criteria. Put all worker requirements in the task. Review criteria stay with the judge. It cannot independently check external facts.</small>
          </div>
          <div className="field">
            <label htmlFor={step.id+"-threshold"}>Passing score (above 0 to 1)</label>
            <input type="number" id={step.id+"-threshold"} min="0" max="1" step="any" value={step.threshold} onChange={e => patch({threshold:e.target.value})}/>
          </div>
        </>}
        {!swarm && index > 0 && index === steps.length-1 && <button type="button" onClick={() => change(steps.slice(0,-1))}>Remove last step</button>}
      </fieldset>;
    })}
    {!swarm && steps.length < Math.min(50,team.limits.max_workers_total) &&
      <button type="button" disabled={busy} onClick={() => change([...steps,newStep(steps.at(-1)?.agent || team.members[0], "step-"+(steps.length+1))])}>Add step</button>}
  </>;
}

/** Names the checks that ran. A step without a judge only had its format checked. */
const passedLabel = (judged: boolean) => judged ? "Format and judge checks passed" : "Format checked";

/** A score or a passed judge check on the same attempt is the evidence that a judge ran. */
const wasJudged = (events: RunEvent[], judgments: TeamRun["judgments"], step?: string, attempt?: number) =>
  !!judgments?.some(j => j.step === step && j.attempt === attempt) ||
  events.some(e => e.step_id === step && e.attempt === attempt && e.type === "step.check_passed" && e.check_index === 1);

/** What a step's worker is doing now, for the run graph. A stopped worker keeps its own status instead of its last step. */
export function stepProgress(run: TeamRun, events: RunEvent[], worker: TeamWorker) {
  const event = events.findLast(e => e.worker_id === worker.id && e.step_id && e.type.startsWith("step."));
  if (!event) return {};
  const passed = event.type === "step.verified", failed = event.type === "step.failed";
  if (!passed && !failed && (isTerminalRun(run) || worker.status === "cancelled" || worker.status === "failed")) return { step: event.step_id };
  return {
    step: event.step_id,
    label: passed ? passedLabel(wasJudged(events, run.judgments, event.step_id, event.attempt)) : describe(event),
    state: passed ? "completed" : failed ? "failed" : event.type === "step.repairing" ? "waiting_repair" : "running",
  };
}

function describe(event: RunEvent) {
  const check = event.check_index === 1 ? "Judge" : event.check_index === 0 ? "Schema" : "Check";
  switch (event.type) {
    case "step.started": return "Working";
    case "step.verifying": return "Checking report";
    case "step.check_passed": return check + " passed";
    case "step.verify_failed": return check + " failed";
    case "step.repairing": return "Repair requested";
    case "step.failed": return "Failed";
    default: return eventLabel(event.type);
  }
}

const failureText: Record<string, string> = {
  no_report: "The agent did not submit a report.",
  wrapper_text: "The report repeated internal message markers, so it was refused.",
  schema_mismatch: "The report did not contain exactly the required text fields.",
  below_threshold: "The judge scored this report below the passing score.",
  repeated_report: "The agent sent the same report the judge had already rejected.",
  no_budget: "Too few tokens were left to ask the judge. Raise the team's token limit.",
  no_time: "Too little time was left to ask the judge. Raise the time limit.",
  judge_missing: "No judge model is set up.",
  judge_timeout: "The judge did not answer in time.",
  judge_unreachable: "The judge could not be reached.",
  judge_busy: "The judge was busy.",
  judge_input_too_large: "The task, criteria and report were too long for the judge. Shorten them and start another run.",
  judge_bad_response: "The judge's runner answered with an error or an unreadable reply.",
  judge_error: "The judge's model reported an error.",
  judge_model_mismatch: "A different model answered than the configured judge.",
  judge_no_score: "The judge replied without a usable score.",
  judge_usage_invalid: "The judge's token usage was missing or over its limit.",
  interrupted: "The call was interrupted before its result was confirmed. It was not repeated.",
  rate_limited: "The agent runner was busy.",
  unexpected_tool: "The model called a tool that checked plans do not allow.",
  budget_exceeded: "The step ran out of tokens or time.",
};

/** A missing score is a problem with the judge. It says nothing about the answer. */
function explain(failure: CheckFailure) {
  const text = failureText[failure.reason || ""] || failureText[failure.outcome] ||
    (failure.check === "worker" ? "The agent's model returned no usable reply." : "This check did not pass.");
  return failure.check === "judge" && failure.outcome !== "check_failed" ? text + " The answer was not scored." : text;
}

export type AttemptReports = { byWorker: Record<string, (string | undefined)[]>; failed: boolean };

/**
 * What each attempt submitted, read from the same redacted worker transcripts this page
 * already shows. A worker is read again only after it takes another turn.
 */
export function useAttemptReports(runId: string, workers: TeamWorker[], events: RunEvent[]): AttemptReports {
  const [reports, setReports] = useState<AttemptReports>({ byWorker: {}, failed: false });
  const steps = new Set(events.flatMap(event => event.type.startsWith("step.") && event.worker_id ? [event.worker_id] : []));
  const wanted = workers.filter(worker => steps.has(worker.id) && worker.turns).map(worker => worker.id + ":" + worker.turns).join(" ");
  const read = useRef(new Set<string>());
  useEffect(() => {
    read.current.clear();
    setReports({ byWorker: {}, failed: false });
  }, [runId]);
  useEffect(() => {
    const controller = new AbortController();
    const pending = wanted.split(" ").filter(key => key && !read.current.has(key));
    void Promise.allSettled(pending.map(async key => {
      const id = key.slice(0, key.lastIndexOf(":"));
      const worker = await runsApi.worker(runId, id, controller.signal);
      if (controller.signal.aborted) return;
      read.current.add(key);
      setReports(old => ({ ...old, byWorker: { ...old.byWorker, [id]: attemptReports(worker.transcript) } }));
    })).then(results => {
      if (pending.length && !controller.signal.aborted) setReports(old => ({ ...old, failed: results.some(result => result.status === "rejected") }));
    });
    return () => controller.abort();
  }, [runId, wanted]);
  return reports;
}

const compact = (report?: string) => {
  try { return JSON.stringify(JSON.parse(report!)); } catch { return report; }
};
function AttemptReport({ reports, attempt }: { reports: (string | undefined)[]; attempt: number }) {
  const report = reports[attempt - 1];
  if (report === undefined) return null;
  if (attempt > 1 && compact(report) === compact(reports[attempt - 2])) return <p>Same answer as attempt {attempt - 1}.</p>;
  return <div className="team-attempt-report" aria-live="off"><small>Submitted report</small><ReportFields text={report} collapse /></div>;
}

export function CheckProgress({events, status, judgments, failures, reports}: {reports?: AttemptReports; failures?: CheckFailure[]; judgments?: TeamRun["judgments"]; events: RunEvent[]; status: TeamRun["status"]}) {
  const ended = isTerminalRun({ status });
  const rows = new Map<string, RunEvent[]>();
  for (const event of events) {
    if (!event.step_id || !event.type.startsWith("step.")) continue;
    const key = event.step_id + " · Attempt " + (event.attempt ?? "—");
    if (!rows.has(key)) rows.set(key, []);
    rows.get(key)!.push(event);
  }
  const scores = new Map((judgments || []).map(j => [j.step + " · Attempt " + j.attempt, j]));
  const reasons = new Map<string, string[]>();
  for (const failure of failures || []) {
    const key = failure.step + " · Attempt " + failure.attempt;
    reasons.set(key, [...(reasons.get(key) || []), explain(failure)]);
  }
  for (const key of [...scores.keys(), ...reasons.keys()]) if (!rows.has(key)) rows.set(key, []);
  return <section className="panel" aria-label="Report checks">
    <h2>Report checks</h2>
    <small>Passing checks does not guarantee factual accuracy. Pending or interrupted judge calls can include a token reservation.</small>
    {reports?.failed && <p className="team-muted">Some submitted reports could not be loaded. Open the worker's transcript to read them.</p>}
    <div aria-live="polite">
      {!rows.size && <p>{ended ? "Run " + status + ". No step events recorded." : "Waiting for step events…"}</p>}
      {Array.from(rows, ([key, history]) => {
        const j = scores.get(key);
        // The failed check and the stop that follows it both carry an error. The last one is the outcome.
        const last = history.findLast(e => e.error)?.error;
        const errors = new Set(reasons.get(key) || (last ? [issueText(last.code, last.message)] : []));
        const source = history.find(e => e.worker_id && e.attempt);
        const submitted = source && reports?.byWorker[source.worker_id!];
        return <div key={key}>
        <strong>{key}</strong>
        <p>{history.map(e => e.type === "step.verified" ? passedLabel(wasJudged(history, judgments, e.step_id, e.attempt)) : describe(e)).join(" → ")}</p>
        {j && <p>Judge score {j.score} / 1 · Threshold {j.threshold} · {j.tokens} judge tokens · {j.outcome === "passed" ? "Passed" : j.score >= j.threshold ? "Previously rejected identical report" : "Below threshold"}</p>}
        {source && submitted && <AttemptReport reports={submitted} attempt={source.attempt!} />}
        {ended && history.length > 0 && !["step.verified", "step.failed", "step.repairing"].includes(history.at(-1)!.type) &&
          <p>Run {status}. No verification result recorded for this attempt.</p>}
        {Array.from(errors, message => <p key={message} className="team-field-error">{message}</p>)}
      </div>;})}
    </div>
  </section>;
}
