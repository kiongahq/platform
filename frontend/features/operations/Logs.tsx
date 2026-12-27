"use client";
import {Select} from "@/components/ui/Select";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import { DesignerActivity, RagActivity, TeamActivity } from "./AgentActivity";
import { has, State, Table, type OperationsProps, type RecordData } from "./shared";
// Keyed by project, filters and window. A change drops the lines, the paging
// position, the live cursor and every reply still on its way, all at once.
function LogLines({
  filters,
  live,
  revision,
  retry,
}: {
  filters: Record<string, string>;
  live: boolean;
  revision: number;
  retry: () => void;
}) {
  const [lines, setLines] = useState<RecordData[]>([]),
    [before, setBefore] = useState(0),
    [loading, setLoading] = useState(false),
    [loaded, setLoaded] = useState(false),
    [error, setError] = useState("");
  // Counts the reads, so that the live tail opens again after each one.
  const [pages, setPages] = useState(0);
  const newest = useRef(0);
  const stopTail = useRef(() => {});
  const reading = useRef<AbortSignal>(undefined);
  function params(extra: RecordData = {}) {
    const { window: time, ...values } = filters;
    const query = new URLSearchParams(
      Object.entries({ ...values, ...extra })
        .filter(([, value]) => value !== "" && value !== undefined)
        .map(([key, value]) => [key, String(value)]),
    );
    const duration: Record<string, number> = {
      "15m": 900000,
      "1h": 3600000,
      "24h": 86400000,
      "7d": 604800000,
    };
    if (duration[time])
      query.set("since", new Date(Date.now() - duration[time]).toISOString());
    return query;
  }
  async function load(earlier = false, signal?: AbortSignal) {
    setLoading(true);
    setError("");
    // Lines still on their way were allowed before this read, and perhaps not
    // after it. The tail starts again behind what is read, so none is lost.
    stopTail.current();
    try {
      // Every line on the page is read again, also to add earlier ones, because
      // access or the time window may have changed. Pages never overlap.
      const next: RecordData[] = [];
      let cursor = 0, top = newest.current, more = true;
      while (more) {
        const page = await request<RecordData>(
          `/api/v1/logs?${params({ order: "desc", limit: 200, before: cursor || undefined })}`,
          { signal },
        );
        if (signal?.aborted) return;
        next.unshift(...[...(page.items || [])].reverse());
        const following = page.next_before || 0;
        // A page can hold only lines that this person may not read. The tail
        // then starts at its end, so that it does not repeat earlier lines.
        if (!cursor && !page.items?.length && following) top = Math.max(top, following - 1);
        // Earlier lines are one full page that starts where the old ones ended.
        more = earlier && following > 0 && (!cursor || cursor > before);
        cursor = following;
      }
      // Someone may have turned the tail off and on during the read.
      stopTail.current();
      setBefore(cursor);
      setLines(next);
      newest.current = next.at(-1)?.sequence || top;
      setLoaded(true);
      setPages((count) => count + 1);
    } catch (error) {
      if (!signal?.aborted) {
        setError((error as Error).message);
        // Lines from before a failed read may no longer be permitted.
        setLines([]);
        setBefore(0);
        setLoaded(false);
      }
    } finally {
      if (!signal?.aborted) setLoading(false);
    }
  }
  useEffect(() => {
    const controller = new AbortController();
    reading.current = controller.signal;
    void load(false, controller.signal);
    return () => controller.abort();
  }, [revision]);
  // The first page sets the cursor, so the tail opens after it.
  useEffect(() => {
    if (!live || !loaded) return;
    const stream = new EventSource(
      `/api/v1/logs/stream?${params({ after: newest.current })}`,
    );
    let stopped = false;
    const stop = () => {
      stopped = true;
      stream.close();
    };
    stopTail.current = stop;
    stream.addEventListener("logs", (event) => {
      if (stopped) return;
      try {
        const next = JSON.parse((event as MessageEvent).data);
        setLines((old) => {
          const seen = new Set(old.map((item) => item.sequence));
          return [
            ...old,
            ...next.filter((entry: RecordData) => !seen.has(entry.sequence)),
          ];
        });
        newest.current = next.at(-1)?.sequence || newest.current;
      } catch {
        setError("A log update could not be read.");
      }
    });
    stream.onerror = () => { if (!stopped) setError("Live tail is reconnecting."); };
    stream.onopen = () => { if (!stopped) setError(""); };
    return stop;
  }, [live, loaded, pages]);
  return (
    <>
      <State
        error={error}
        loading={loading && !lines.length}
        retry={retry}
      >
        <div className="logs" role="log" aria-live="polite" tabIndex={0}>
          <Table
            rows={lines}
            columns={[
              {
                key: "ts",
                label: "Time",
                render: (row) => new Date(row.ts).toLocaleTimeString(),
              },
              { key: "run_id", label: "Run" },
              { key: "node", label: "Node" },
              { key: "severity", label: "Severity" },
              { key: "source", label: "Source" },
              { key: "message", label: "Message" },
            ]}
          />
        </div>
      </State>
      <div className="button-row">
        {before > 0 && (
          <button disabled={loading} onClick={() => void load(true, reading.current)}>
            Load earlier lines
          </button>
        )}
        <p role="status">
          {lines.length} lines shown. Live tail {live ? "on" : "off"}.
        </p>
      </div>
    </>
  );
}

export function Logs({
  project = "",
  run = "",
  node = "",
}: {
  project?: string;
  run?: string;
  node?: string;
}) {
  const [choices, setFilters] = useState({
      run_id: run,
      node,
      severity: "",
      source: "",
      q: "",
      window: "1h",
    }),
    [live, setLive] = useState(false),
    [revision, setRevision] = useState(0);
  const filters = { project_id: project, ...choices };
  useEffect(() => {
    setFilters((old) => ({ ...old, run_id: run, node }));
  }, [run, node]);
  useEffect(() => {
    const read = () => {
      const query = new URLSearchParams(location.search);
      setFilters((old) => ({
        ...old,
        ...Object.fromEntries(
          ["run_id", "node", "severity", "source", "q", "window"]
            .filter((key) => query.has(key))
            .map((key) => [key, query.get(key) || ""]),
        ),
      }));
    };
    read();
    window.addEventListener("popstate", read);
    return () => window.removeEventListener("popstate", read);
  }, []);
  const change = (field: string, value: string) => {
    setFilters((old) => ({ ...old, [field]: value }));
    const url = new URL(location.href);
    value ? url.searchParams.set(field, value) : url.searchParams.delete(field);
    history.replaceState(null, "", url);
  };
  return (
    <section className="panel">
      <div className="toolbar">
        <label>
          Run
          <input
            value={choices.run_id}
            onChange={(event) => change("run_id", event.target.value)}
          />
        </label>
        <label>
          Node
          <input
            value={choices.node}
            onChange={(event) => change("node", event.target.value)}
          />
        </label>
        <label>
          Time window
          <Select
            value={choices.window}
            onChange={(event) => change("window", event.target.value)}
          >
            {[
              ["15m", "Last 15 minutes"],
              ["1h", "Last hour"],
              ["24h", "Last day"],
              ["7d", "Last week"],
              ["", "All time"],
            ].map(([value, label]) => (
              <option key={value} value={value}>
                {label}
              </option>
            ))}
          </Select>
        </label>
        <label>
          Severity
          <Select
            value={choices.severity}
            onChange={(event) => change("severity", event.target.value)}
          >
            <option value="">All</option>
            <option value="error">Errors</option>
            <option value="warn,error">Warnings and errors</option>
            <option value="info,warn,error">Info and above</option>
          </Select>
        </label>
        <label>
          Source
          <Select
            value={choices.source}
            onChange={(event) => change("source", event.target.value)}
          >
            {["", "runner", "platform", "engine", "k8s"].map((value) => (
              <option key={value} value={value}>
                {value || "All sources"}
              </option>
            ))}
          </Select>
        </label>
        <label>
          Search
          <input
            type="search"
            value={choices.q}
            onChange={(event) => change("q", event.target.value)}
          />
        </label>
        <label>
          <input
            type="checkbox"
            checked={live}
            onChange={(event) => setLive(event.target.checked)}
          />
          Live tail
        </label>
        <button onClick={() => setRevision((value) => value + 1)}>
          Refresh
        </button>
      </div>
      <LogLines
        key={JSON.stringify(filters)}
        filters={filters}
        live={live}
        revision={revision}
        retry={() => setRevision((value) => value + 1)}
      />
    </section>
  );
}

export function ConsoleLogs({ identity, project, onNavigate }: OperationsProps) {
  const [chosen, setChosen] = useState("service");
  const sources = [
    ["service", "Service logs"],
    ...(has(identity, "agents") ? [["teams", "Agent team events"], ["designer", "Designer activity"]] : []),
    ...(has(identity, "langflow") ? [["rags", "RAG indexes"]] : []),
  ];
  // A grant can end while its tab is open.
  const active = sources.some(([key]) => key === chosen) ? chosen : "service";
  return <>
    {sources.length > 1 && <div className="tabs" aria-label="Log source">
      {sources.map(([key, label]) => <button key={key} aria-pressed={active === key} onClick={() => setChosen(key)}>{label}</button>)}
    </div>}
    {active === "service" && <>
      {sources.length > 1 && <p>Service logs cover pipeline runs. Agent teams, the designer and RAGs keep their own records in the other tabs.</p>}
      <Logs project={project} />
    </>}
    {active === "teams" && <TeamActivity project={project} onNavigate={onNavigate}/>}
    {active === "designer" && <DesignerActivity project={project} onNavigate={onNavigate}/>}
    {active === "rags" && <RagActivity project={project} onNavigate={onNavigate}/>}
  </>;
}
