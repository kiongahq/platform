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
  const [filters, setFilters] = useState({
      project_id: project,
      run_id: run,
      node,
      severity: "",
      source: "",
      q: "",
      // The logs of one run are read in full: it may have ended long ago.
      window: run ? "" : "1h",
    }),
    // The lines carry the filters they answer. Lines of other filters are not shown.
    [page, setPage] = useState<{ of: string; lines: RecordData[]; before: number }>({ of: "", lines: [], before: 0 }),
    [loading, setLoading] = useState(false),
    [error, setError] = useState(""),
    [live, setLive] = useState(false),
    [revision, setRevision] = useState(0);
  const key = JSON.stringify(filters),
    shown = useRef(key);
  shown.current = key;
  const { lines, before } = page.of === key ? page : { lines: [], before: 0 };
  const newest = useRef(0);
  // Every read of the newest lines says what this person may read at its moment.
  // An answer to an older question than the one on screen would bring back lines
  // that were withdrawn since.
  const asked = useRef(0),
    answered = useRef(0),
    lastEarlier = useRef(0),
    reading = useRef(0),
    first = useRef(before);
  first.current = before;
  // The live tail stops while the newest lines are read, and starts again behind
  // the last line of the answer. So a line that it brought never outlives an
  // answer without it, and nothing arrives after a refusal.
  const tail = useRef<EventSource | null>(null),
    tailing = useRef(live);
  tailing.current = live;
  const [round, setRound] = useState(0);
  function stopTail() {
    tail.current?.close();
    tail.current = null;
  }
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
    const gone = () => signal?.aborted || shown.current !== key,
      turn = ++asked.current,
      // Of two requests for earlier lines, only the last one asked counts.
      replaced = () => earlier && lastEarlier.current !== turn,
      outdated = () => gone() || replaced() || turn < answered.current;
    if (earlier) lastEarlier.current = turn;
    else {
      reading.current = turn;
      stopTail();
    }
    setLoading(true);
    setError("");
    try {
      const answer = await request<RecordData>(
        `/api/v1/logs?${params({ order: "desc", limit: 200, ...(earlier ? { before: first.current } : {}) })}`,
        { signal },
      );
      if (outdated()) {
        // The lines were read again meanwhile, so the earlier ones are too.
        if (earlier && !gone() && !replaced() && first.current > 0) await load(true, signal);
        return;
      }
      if (!earlier) answered.current = turn;
      const next = [...(answer.items || [])].reverse();
      setPage((old) => {
        const known = old.of === key ? old.lines : [];
        return {
          of: key,
          before: answer.next_before || 0,
          lines: earlier ? [...next, ...known] : next,
        };
      });
      // A page that was withheld as a whole still says how far it reached.
      if (!earlier) newest.current = next.at(-1)?.sequence || answer.next_before || 0;
    } catch (error) {
      if (outdated()) return;
      if (isRefusal(error)) {
        answered.current = turn;
        stopTail();
        setLive(false);
        setPage({ of: key, lines: [], before: 0 });
      }
      setError((error as Error).message);
    } finally {
      if (!gone() && !replaced()) setLoading(false);
      if (!gone() && reading.current === turn) {
        reading.current = 0;
        setRound((value) => value + 1);
      }
    }
  }
  useEffect(() => {
    setFilters((old) => ({ ...old, project_id: project, run_id: run, node }));
  }, [project, run, node]);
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
  useEffect(() => {
    const controller = new AbortController();
    void load(false, controller.signal);
    return () => controller.abort();
  }, [key, revision]);
  // Adds the lines that arrived since. The place in the list, the filters and the
  // earlier lines stay. The next refresh makes up for one that fails, but a refusal
  // takes the lines away.
  const opened = useRef(false);
  useEffect(() => {
    if (!opened.current || live) {
      opened.current = true;
      return;
    }
    const controller = new AbortController(),
      turn = ++asked.current;
    // The live tail may have brought newer lines than an answer asked for before it.
    const outdated = () => controller.signal.aborted || tailing.current || shown.current !== key || turn < answered.current;
    request<RecordData>(`/api/v1/logs?${params({ order: "desc", limit: 200 })}`, { signal: controller.signal })
      .then((answer) => {
        if (outdated()) return;
        answered.current = turn;
        setError("");
        const next: RecordData[] = [...(answer.items || [])].reverse();
        newest.current = Math.max(newest.current, next.at(-1)?.sequence || 0);
        setPage((old) => {
          const known = old.of === key ? old.lines : [],
            from: number = answer.next_before || 0,
            // The answer holds every line from here on that this person may read now.
            // One that it leaves out was withdrawn, and with no line left all were.
            // A gap to the lines shown means starting over.
            earlier = next.length && from <= (known.at(-1)?.sequence || 0) ? known.filter((line) => line.sequence < from) : [],
            lines = [...earlier, ...next];
          if (old.of === key && lines.length === known.length && lines.every((line, i) => line.sequence === known[i].sequence)) return old;
          return { of: key, lines, before: earlier.length ? old.before : from };
        });
      })
      .catch((failure) => {
        if (outdated() || !isRefusal(failure)) return;
        answered.current = turn;
        setPage({ of: key, lines: [], before: 0 });
        setError((failure as Error).message);
      });
    return () => controller.abort();
  }, [refresh]);
  // On the Logs page the Refresh button in the header reloads the lines. The
  // logs of one run stand in a dialog over the header and have their own button.
  useEffect(() => {
    if (run) return;
    const refresh = () => setRevision((value) => value + 1);
    window.addEventListener("kionga:refresh", refresh);
    return () => window.removeEventListener("kionga:refresh", refresh);
  }, [run]);
  useEffect(() => {
    if (!live || reading.current) return;
    const stream = new EventSource(
      `/api/v1/logs/stream?${params({ after: newest.current })}`,
    );
    tail.current = stream;
    stream.addEventListener("logs", (event) => {
      if (tail.current !== stream) return;
      try {
        const next = JSON.parse((event as MessageEvent).data);
        setPage((old) => {
          const known = old.of === key ? old.lines : [],
            seen = new Set(known.map((item) => item.sequence));
          return {
            of: key,
            before: old.of === key ? old.before : 0,
            lines: [...known, ...next.filter((entry: RecordData) => !seen.has(entry.sequence))],
          };
        });
        newest.current = next.at(-1)?.sequence || newest.current;
      } catch {
        setError("A log update could not be read.");
      }
    });
    stream.onerror = () => {
      if (tail.current === stream) setError("Live tail is reconnecting.");
    };
    stream.onopen = () => {
      if (tail.current === stream) setError("");
    };
    return () => {
      stream.close();
      if (tail.current === stream) tail.current = null;
    };
  }, [live, key, round]);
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
            value={filters.run_id}
            onChange={(event) => change("run_id", event.target.value)}
          />
        </label>
        <label>
          Node
          <input
            value={filters.node}
            onChange={(event) => change("node", event.target.value)}
          />
        </label>
        <label>
          Time window
          <Select
            value={filters.window}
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
            value={filters.severity}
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
            value={filters.source}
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
            value={filters.q}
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
      <State
        error={error}
        data={lines.length ? lines : undefined}
        loading={loading && !lines.length}
        retry={() => setRevision((value) => value + 1)}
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
          <button disabled={loading} onClick={() => void load(true)}>
            Load earlier lines
          </button>
        )}
        <p role="status">
          {lines.length} lines shown. Live tail {live ? "on" : "off"}.
        </p>
      </div>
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
            <label>Team run
              <Select value={id} onChange={event => setSelected(event.target.value)}>
                {list.map(run => <option key={run.id} value={run.id}>
                  {run.snapshot?.team?.name || run.team_id} · {date(run.created_at)} · {run.status} · {run.id}
                </option>)}
              </Select>
            </label>
            <p>First page of events. Open the run for the full timeline and worker transcripts.</p>
            <button onClick={() => onNavigate("team-runs", id)}>Open team run</button>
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
