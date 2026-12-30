"use client";
import { useEffect, useState } from "react";
import { Select } from "@/components/ui/Select";
import { useQuery } from "@/hooks/useQuery";
import { errorMessage, request } from "@/lib/api";
import { RUNS_PATH } from "@/features/teams/api";
import type { EventPage, List, RunEvent, TeamRun } from "@/features/teams/types";
import { date, encode, State, Table, type OperationsProps, type RecordData } from "./shared";

// These views list only times, states and counts. Inputs, replies, tool
// previews and source text stay on the page of the run that owns them.
type Props = Pick<OperationsProps, "project" | "onNavigate">;

/** Reads the event log of one run page by page. A failed read clears the view. */
function useEvents(path: string) {
  const [cursor, setCursor] = useState({ after: -1, attempt: 0 });
  const [state, setState] = useState<{ events: RunEvent[]; done: boolean; loading: boolean; error: string }>(
    { events: [], done: false, loading: true, error: "" });
  const restart = () => setCursor(old => ({ after: -1, attempt: old.attempt + 1 }));
  useEffect(() => {
    window.addEventListener("kionga:refresh", restart);
    return () => window.removeEventListener("kionga:refresh", restart);
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    setState(old => ({ ...old, events: cursor.after < 0 ? [] : old.events, loading: true, error: "" }));
    request<EventPage>(`${path}?after=${cursor.after}`, { signal: controller.signal })
      .then(page => {
        if (!controller.signal.aborted) setState(old => ({ events: [...old.events, ...(page.events || [])], done: !!page.done, loading: false, error: "" }));
      })
      .catch(error => {
        if (!controller.signal.aborted) setState({ events: [], done: false, loading: false, error: errorMessage(error) });
      });
    return () => controller.abort();
  }, [path, cursor]);
  const more = () => setCursor(old => ({ after: state.events.at(-1)?.seq ?? -1, attempt: old.attempt + 1 }));
  return { ...state, restart, more };
}

function TeamEvents({ path }: { path: string }) {
  const log = useEvents(path);
  const count = log.events.length;
  return <State loading={log.loading && !count} error={log.error} retry={log.restart}>
    <Table rows={log.events} columns={[
      { key: "seq", label: "Sequence" },
      { key: "ts", label: "Time", render: row => date(row.ts) },
      { key: "type", label: "Event" },
      { key: "agent", label: "Agent" },
      { key: "step_id", label: "Step" },
      { key: "status", label: "Status" },
    ]}/>
    <div className="button-row">
      {!log.done && <button disabled={log.loading} onClick={log.more}>Load later events</button>}
      <p role="status">{count} {count === 1 ? "event" : "events"} shown. {log.done ? "This is the full record." : "There may be more."}</p>
    </div>
  </State>;
}

export function TeamActivity({ project, onNavigate }: Props) {
  const [selected, setSelected] = useState("");
  const runs = useQuery<List<TeamRun>>(RUNS_PATH + (project ? "?project_id=" + encode(project) : ""));
  const list = (runs.data?.items || []).filter(run => !project || run.project_id === project);
  const id = list.find(run => run.id === selected)?.id || list[0]?.id;
  return <section className="panel">
    <h2>Agent team events</h2>
    <State loading={runs.loading && !runs.data} error={runs.error} retry={runs.reload}>
      {!id ? <p>No team runs in this project.</p> : <>
        <label className="field">Team run
          <Select value={id} onChange={event => setSelected(event.target.value)}>
            {list.map(run => <option key={run.id} value={run.id}>
              {run.snapshot?.team?.name || run.team_id} · {date(run.created_at)} · {run.status} · {run.id}
            </option>)}
          </Select>
        </label>
        <div className="button-row">
          <p>Open the run for its report and worker transcripts.</p>
          <button onClick={() => onNavigate("team-runs", id)}>Open team run</button>
        </div>
        <TeamEvents key={id} path={RUNS_PATH + "/" + encode(id) + "/events"}/>
      </>}
    </State>
  </section>;
}

const seconds = (value: unknown) => typeof value === "number" ? (value / 1000).toFixed(1) + " s" : "—";
const percent = (value: unknown) => typeof value === "number" ? Math.round(value * 100) + "%" : "—";
// A model that reports no usage sends zeros. That is not a free run.
const cost = (value: unknown) => typeof value === "number" && value > 0 ? "$" + value.toFixed(4) : "Not measured";
const tokens = (input = 0, output = 0) => input + output > 0 ? `${input} / ${output}` : "Not measured";

// Keyed by design, so results of one design never show under another.
function DesignResults({ id }: { id: string }) {
  const path = "/api/v1/agent-designs/" + encode(id);
  const runs = useQuery<List<RecordData>>(path + "/runs");
  const evaluations = useQuery<List<RecordData>>(path + "/evaluations");
  // Only for the numbers: without them a run still says that it used a version.
  const versions = useQuery<List<RecordData>>(path + "/versions");
  const ran = (run: RecordData) => run.version_id
    ? `Published version ${versions.data?.items?.find(version => version.id === run.version_id)?.version ?? ""}`.trim()
    : `Revision ${run.revision ?? "—"}`;
  return <>
    <h3>Playground runs</h3>
    <p>Runs of saved revisions and of published versions. The gateway keeps the latest runs of each design. Older runs are removed.</p>
    <State loading={runs.loading && !runs.data} error={runs.error} empty={!runs.data?.items?.length} retry={runs.reload}>
      <Table rows={runs.data?.items || []} columns={[
        { key: "created_at", label: "Started", render: row => date(row.created_at) },
        { key: "id", label: "Run" },
        { key: "status", label: "Status" },
        { key: "revision", label: "Ran", render: ran },
        { key: "duration_ms", label: "Duration", render: row => seconds(row.duration_ms) },
        { key: "tokens", label: "Tokens in / out", render: row => tokens(row.usage?.input_tokens, row.usage?.output_tokens) },
        { key: "cost", label: "Cost", render: row => cost(row.usage?.cost_usd) },
      ]}/>
    </State>
    <h3>Evaluations and judge scores</h3>
    <State loading={evaluations.loading && !evaluations.data} error={evaluations.error} empty={!evaluations.data?.items?.length} retry={evaluations.reload}>
      <Table rows={evaluations.data?.items || []} columns={[
        { key: "created_at", label: "Started", render: row => date(row.created_at) },
        { key: "id", label: "Evaluation" },
        { key: "status", label: "Status" },
        { key: "revision", label: "Revision" },
        { key: "completed", label: "Cases done", render: row => `${row.completed ?? 0} of ${row.case_count ?? 0}` },
        { key: "pass_rate", label: "Pass rate", render: row => row.status === "completed" ? percent(row.pass_rate) : "—" },
        { key: "judge", label: "Judge model", render: row => row.judge?.model || "Not judged" },
        { key: "judge_scores", label: "Judge scores", render: row =>
          Object.entries(row.judge_scores || {}).map(([name, score]) => `${name.replaceAll("_", " ")} ${percent(score)}`).join(", ") || "—" },
      ]}/>
    </State>
  </>;
}

export function DesignerActivity({ project, onNavigate }: Props) {
  const [selected, setSelected] = useState("");
  const designs = useQuery<List<RecordData>>("/api/v1/agent-designs");
  const list = (designs.data?.items || []).filter(design => !project || design.project_id === project);
  const id: string | undefined = list.find(design => design.id === selected)?.id || list[0]?.id;
  return <section className="panel">
    <h2>Designer runs and evaluations</h2>
    <State loading={designs.loading && !designs.data} error={designs.error} retry={designs.reload}>
      {!id ? <p>No agent designs in this project.</p> : <>
        <label className="field">Agent design
          <Select value={id} onChange={event => setSelected(event.target.value)}>
            {list.map(design => <option key={design.id} value={design.id}>{design.name || design.id}</option>)}
          </Select>
        </label>
        <div className="button-row"><button onClick={() => onNavigate("agent-designer", id)}>Open design</button></div>
        <DesignResults key={id} id={id}/>
      </>}
    </State>
  </section>;
}

export function RagActivity({ project, onNavigate }: Props) {
  const library = useQuery<List<RecordData>>("/api/v1/rags");
  const list = (library.data?.items || []).filter(item => !project || item.project_id === project);
  return <section className="panel">
    <h2>RAG indexes</h2>
    <p>The gateway does not record the questions asked of a RAG, so this shows the state of each index only.</p>
    <State loading={library.loading && !library.data} error={library.error} retry={library.reload}>
      {!list.length ? <p>No RAGs in this project.</p> :
        <Table rows={list} columns={[
          { key: "name", label: "RAG" },
          { key: "status", label: "Status" },
          { key: "revision", label: "Revision" },
          { key: "sources", label: "Sources", render: row => String(row.sources?.length ?? 0) },
          { key: "chunks", label: "Chunks" },
        ]} actions={row => <button aria-label={"Open " + row.name} onClick={() => onNavigate("rags", row.id)}>Open</button>}/>}
    </State>
  </section>;
}
