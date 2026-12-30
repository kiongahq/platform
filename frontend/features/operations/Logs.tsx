"use client";
import {Select} from "@/components/ui/Select";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import { DesignerActivity, RagActivity, TeamActivity } from "./AgentActivity";
import { has, State, Table, type OperationsProps, type RecordData } from "./shared";
const pageLines = 200, mostLines = 1000; // the gateway returns up to 1,000
// The lines before a sequence number, or the newest ones when end is 0.
type Range = { end: number; limit: number };
// Keyed by project, filters and window. A change drops the lines, the paging
// position, the live cursor and every reply still on its way, all at once.
function LogLines({
  filters,
  live,
  revision,
  retry,
  refresh,
}: {
  filters: Record<string, string>;
  live: boolean;
  revision: number;
  retry: () => void;
  refresh?: unknown;
}) {
  const [lines, setLines] = useState<RecordData[]>([]),
    [before, setBefore] = useState(0),
    [range, setRange] = useState<Range>({ end: 0, limit: pageLines }),
    [loading, setLoading] = useState(false),
    [loaded, setLoaded] = useState(false),
    [error, setError] = useState("");
  // Counts the reads, so that the live tail opens again after each one.
  const [pages, setPages] = useState(0);
  const newest = useRef(0);
  const stopTail = useRef(() => {});
  const reading = useRef<AbortSignal>(undefined);
  // An answer from before a later read is out of date.
  const reads = useRef(0);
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
  async function load(wanted: Range, signal?: AbortSignal, past = 0) {
    setLoading(true);
    setError("");
    // Lines still on their way were allowed before this read, and perhaps not
    // after it. The tail starts again behind what is read, so none is lost.
    stopTail.current();
    reads.current++;
    try {
      // One request reads every line that is shown, also to add earlier ones.
      // Access or the time window may have changed, and one reply is checked
      // at one moment. past is where the lines on the page began.
      const read = (range: Range) => request<RecordData>(
        `/api/v1/logs?${params({ order: "desc", limit: range.limit, before: range.end || undefined })}`,
        { signal },
      );
      let next = wanted;
      let page = await read(next);
      if (past && page.next_before >= past) {
        // So many lines came in that this reply holds nothing earlier.
        next = { end: past, limit: mostLines };
        page = await read(next);
      }
      if (signal?.aborted) return;
      const found = [...(page.items || [])].reverse();
      // Someone may have turned the tail off and on during the read.
      stopTail.current();
      setRange(next);
      setBefore(page.next_before || 0);
      setLines(found);
      // A page can hold only lines that this person may not read. The tail then
      // starts at its end, so that it does not repeat earlier lines.
      if (!next.end)
        newest.current = found.at(-1)?.sequence || Math.max(newest.current, (page.next_before || 1) - 1);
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
  // Up to the most lines of one request, earlier ones are added. After that,
  // the lines before the shown ones take their place.
  const earlier = (): Range => range.limit < mostLines
    ? { end: range.end, limit: Math.min(mostLines, Math.max(range.limit, lines.length) + pageLines) }
    : { end: before, limit: mostLines };
  const atEnd = range.end === 0;
  useEffect(() => {
    const controller = new AbortController();
    reading.current = controller.signal;
    void load({ end: 0, limit: pageLines }, controller.signal);
    return () => controller.abort();
  }, [revision]);
  // Adds the lines that arrived since. The place in the list, the filters and the
  // earlier lines stay. The next refresh makes up for one that fails.
  const opened = useRef(false);
  useEffect(() => {
    if (!opened.current || live || !atEnd || loading) {
      opened.current = true;
      return;
    }
    const signal = reading.current,
      turn = reads.current;
    const outdated = () => signal?.aborted || turn !== reads.current;
    // One request reads the shown lines again too, because access may have changed.
    const limit = Math.min(mostLines, lines.length + pageLines);
    request<RecordData>(`/api/v1/logs?${params({ order: "desc", limit })}`, { signal })
      .then((page) => {
        if (outdated()) return;
        const found: RecordData[] = [...(page.items || [])].reverse(),
          top = lines[0]?.sequence || 0,
          kept = found.filter((line) => line.sequence >= top);
        // With more new lines than one reply holds, the list starts at its first line.
        setBefore(top && kept.length < found.length ? before : page.next_before || 0);
        setLines(kept);
        newest.current = found.at(-1)?.sequence || Math.max(newest.current, (page.next_before || 1) - 1);
      })
      .catch(() => {});
  }, [refresh]);
  // The first page sets the cursor, so the tail opens after it.
  useEffect(() => {
    if (!live || !loaded || !atEnd) return;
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
  }, [live, loaded, atEnd, pages]);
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
          <button disabled={loading} onClick={() => void load(earlier(), reading.current, before)}>
            Load earlier lines
          </button>
        )}
        {!atEnd && (
          <button disabled={loading} onClick={() => void load({ end: 0, limit: pageLines }, reading.current)}>
            Show newest lines
          </button>
        )}
        <p role="status">
          {lines.length} lines shown. Live tail {!live ? "off" : atEnd ? "on" : "paused while earlier lines are shown"}.
        </p>
      </div>
    </>
  );
}

export function Logs({
  project = "",
  run = "",
  node = "",
  refresh,
}: {
  project?: string;
  run?: string;
  node?: string;
  /** Changes whenever the caller read its run again. Newer lines are then added. */
  refresh?: unknown;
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
        refresh={refresh}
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
