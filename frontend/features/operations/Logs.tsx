"use client";
import {Select} from "@/components/ui/Select";
import { TabPanel, Tabs } from "@/components/ui/Tabs";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
import { isRefusal } from "@/lib/refusal";
import { useQuery } from "@/hooks/useQuery";
import { RUNS_PATH } from "@/features/teams/api";
import type { List, TeamRun, EventPage } from "@/features/teams/types";
import { has, date, State, Table, type OperationsProps, type RecordData } from "./shared";
const pageLines = 200, mostLines = 1000; // the gateway returns up to 1,000
// The lines before a sequence number, or the newest ones when end is 0.
type Range = { end: number; limit: number };
const ended = "The live tail ended. Retry reads the logs and starts it again.";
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
    [busy, setBusy] = useState<"" | "read" | "refresh">(""),
    [loaded, setLoaded] = useState(false),
    [error, setError] = useState(""),
    // What is wrong with the live tail, for as long as this one is open.
    [trouble, setTrouble] = useState("");
  // The live tail starts behind this line.
  const newest = useRef(0);
  // The one read that is on its way. It says what this person may read at its
  // moment, so nothing else brings lines meanwhile: a new read takes its place,
  // and the live tail closes when it starts and opens at its end.
  const reading = useRef<AbortController>(undefined);
  const atEnd = range.end === 0;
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
  /** Shows what read brings, in the place of all lines. */
  async function show(
    kind: "read" | "refresh",
    read: (ask: (range: Range) => Promise<RecordData>) => Promise<{ page: RecordData; range: Range; top?: number }>,
  ) {
    reading.current?.abort();
    const { signal } = (reading.current = new AbortController());
    setBusy(kind);
    if (kind === "read") setError("");
    try {
      const { page, range, top = 0 } = await read((range) =>
        request<RecordData>(
          `/api/v1/logs?${params({ order: "desc", limit: range.limit, before: range.end || undefined })}`,
          { signal },
        ),
      );
      if (signal.aborted) return;
      const found: RecordData[] = [...(page.items || [])].reverse(),
        kept = found.filter((line) => line.sequence >= top);
      setError("");
      setRange(range);
      // Lines left out here come next, also those that were withheld until now.
      setBefore(kept.length < found.length ? top : page.next_before || 0);
      setLines(kept);
      setLoaded(true);
      // A page can hold only lines that this person may not read. The tail then
      // starts at its end, so that it does not repeat earlier lines.
      if (!range.end)
        newest.current = found.at(-1)?.sequence || Math.max(newest.current, (page.next_before || 1) - 1);
    } catch (failure) {
      // The next refresh makes up for one that fails, unless it was refused.
      if (signal.aborted || (kind === "refresh" && !isRefusal(failure))) return;
      setError((failure as Error).message);
      // The lines may no longer be permitted.
      setLines([]);
      setBefore(0);
      setLoaded(false);
    } finally {
      if (!signal.aborted) setBusy("");
    }
  }
  const showNewest = () =>
    show("read", async (ask) => {
      const range = { end: 0, limit: pageLines };
      return { page: await ask(range), range };
    });
  // One request reads every line that is shown, also to add earlier ones. Access
  // or the time window may have changed, and one reply is checked at one moment.
  // After the most lines of one request, the ones before them take their place.
  const showEarlier = () =>
    show("read", async (ask) => {
      let next = range.limit < mostLines
        ? { end: range.end, limit: Math.min(mostLines, Math.max(range.limit, lines.length) + pageLines) }
        : { end: before, limit: mostLines };
      let page = await ask(next);
      if (page.next_before >= before) {
        // So many lines came in that this reply holds nothing earlier.
        next = { end: before, limit: mostLines };
        page = await ask(next);
      }
      return { page, range: next };
    });
  useEffect(() => {
    void showNewest();
    return () => reading.current?.abort();
  }, [revision]);
  // Adds the lines that arrived since. The place in the list, the filters and the
  // earlier lines stay. One that comes during a read waits for its end. A tail that
  // ended brings nothing, so this goes on in its place and opens the next one.
  const asked = useRef(refresh);
  useEffect(() => {
    if (asked.current === refresh || (live && trouble !== ended) || !atEnd || busy) return;
    asked.current = refresh;
    void show("refresh", async (ask) => {
      const limit = Math.min(mostLines, lines.length + pageLines);
      // With more new lines than one reply holds, the list starts at its first line.
      return { page: await ask({ end: 0, limit }), range, top: lines[0]?.sequence };
    });
  }, [refresh, live, atEnd, busy, trouble]);
  // The first page sets the cursor, so the tail opens after it.
  useEffect(() => {
    if (!live || !loaded || !atEnd || busy) return;
    const stream = new EventSource(
      `/api/v1/logs/stream?${params({ after: newest.current })}`,
    );
    let stopped = false;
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
        setTrouble("A log update could not be read.");
      }
    });
    // The browser connects again after a lost connection, not after a refusal.
    stream.onerror = () => {
      if (!stopped) setTrouble(stream.readyState === EventSource.CLOSED ? ended : "Live tail is reconnecting.");
    };
    stream.onopen = () => { if (!stopped) setTrouble(""); };
    return () => {
      stopped = true;
      stream.close();
      setTrouble("");
    };
  }, [live, loaded, atEnd, busy]);
  return (
    <>
      <State
        error={error || trouble}
        data={lines.length ? lines : undefined}
        loading={busy === "read"}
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
          <button disabled={busy === "read"} onClick={() => void showEarlier()}>
            Load earlier lines
          </button>
        )}
        {!atEnd && (
          <button disabled={busy === "read"} onClick={() => void showNewest()}>
            Show newest lines
          </button>
        )}
        <p role="status">
          {lines.length} lines shown. Live tail {!live ? "off" : !atEnd ? "paused while earlier lines are shown" : error && !loaded ? "waits until the lines load" : trouble === ended ? "stopped" : "on"}.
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
      // The logs of one run are read in full: it may have ended long ago.
      window: run ? "" : "1h",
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
        ...(query.get("run_id") && { window: "" }),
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
  // On the Logs page the Refresh button in the header reloads the lines. The
  // logs of one run stand in a dialog over the header and have their own button.
  useEffect(() => {
    if (run) return;
    const refresh = () => setRevision((value) => value + 1);
    window.addEventListener("kionga:refresh", refresh);
    return () => window.removeEventListener("kionga:refresh", refresh);
  }, [run]);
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
        {run && (
          <button onClick={() => setRevision((value) => value + 1)}>
            Refresh logs
          </button>
        )}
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
  const [teams, setTeams] = useState(false);
  const [selected, setSelected] = useState("");
  const permitted = has(identity, "agents");
  const active = permitted && teams;
  const runs = useQuery<List<TeamRun>>(active ? RUNS_PATH + (project ? "?project_id=" + encodeURIComponent(project) : "") : null);
  const list = (runs.data?.items || []).filter(run => !project || run.project_id === project);
  const id = list.find(run => run.id === selected)?.id || list[0]?.id;
  const page = useQuery<EventPage>(active && id ? RUNS_PATH + "/" + encodeURIComponent(id) + "/events?after=-1" : null);
  if (!permitted) return <Logs project={project} />;
  const source = teams ? "teams" : "service";
  return <>
    <Tabs label="Log source" panel="logs-panel" tabs={[["service", "Service logs"], ["teams", "Agent team events"]]}
      value={source} onChange={value => setTeams(value === "teams")}/>
    <TabPanel id="logs-panel" value={source}>{!active ? <Logs project={project} /> :
      <section className="panel">
        <h2>Agent team events</h2>
        <State {...runs} error={runs.error} retry={runs.reload}>
          {!id ? <p>No team runs in this project.</p> : <>
            <label className="field">Team run
              <Select value={id} onChange={event => setSelected(event.target.value)}>
                {list.map(run => <option key={run.id} value={run.id}>
                  {run.snapshot?.team?.name || run.team_id} · {date(run.created_at)} · {run.status} · {run.id}
                </option>)}
              </Select>
            </label>
            <div className="button-row">
              <p>First page of events. Open the run for the full timeline and worker transcripts.</p>
              <button onClick={() => onNavigate("team-runs", id)}>Open team run</button>
            </div>
            <State {...page} error={page.error} retry={page.reload}>
              <Table rows={page.data?.events || []} columns={[
                { key: "seq", label: "Sequence" },
                { key: "ts", label: "Time", render: row => date(row.ts) },
                { key: "type", label: "Event" },
                { key: "agent", label: "Agent" },
                { key: "step_id", label: "Step" },
                { key: "status", label: "Status" },
              ]}/>
            </State>
          </>}
        </State>
      </section>}</TabPanel>
  </>;
}
