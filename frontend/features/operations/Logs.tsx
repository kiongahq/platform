"use client";
import {Select} from "@/components/ui/Select";
import { useEffect, useRef, useState } from "react";
import { request } from "@/lib/api";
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
  /** Changes whenever the caller refreshed; newer lines are then added. */
  refresh?: unknown;
}) {
  const [filters, setFilters] = useState({
      project_id: project,
      run_id: run,
      node,
      severity: "",
      source: "",
      q: "",
      window: "1h",
    }),
    [lines, setLines] = useState<RecordData[]>([]),
    [before, setBefore] = useState(0),
    [loading, setLoading] = useState(false),
    [error, setError] = useState(""),
    [live, setLive] = useState(false),
    [revision, setRevision] = useState(0);
  const newest = useRef(0);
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
    try {
      const page = await request<RecordData>(
        `/api/v1/logs?${params({ order: "desc", limit: 200, ...(earlier ? { before } : {}) })}`,
        { signal },
      );
      const next = [...(page.items || [])].reverse();
      setLines((old) => (earlier ? [...next, ...old] : next));
      setBefore(page.next_before || 0);
      newest.current = Math.max(newest.current, page.items?.[0]?.sequence || 0);
    } catch (error) {
      if (!signal?.aborted) setError((error as Error).message);
    } finally {
      if (!signal?.aborted) setLoading(false);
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
  const key = JSON.stringify(filters);
  useEffect(() => {
    const controller = new AbortController();
    void load(false, controller.signal);
    return () => controller.abort();
  }, [key, revision]);
  // Adds lines that arrived since, keeping the reader's place, filters and
  // earlier pages. The next refresh makes up for one that fails.
  const first = useRef(true),
    current = useRef(key);
  current.current = key;
  useEffect(() => {
    if (first.current || live) {
      first.current = false;
      return;
    }
    const controller = new AbortController();
    request<RecordData>(`/api/v1/logs?${params({ order: "desc", limit: 200 })}`, {
      signal: controller.signal,
    })
      .then((page) => {
        if (controller.signal.aborted || current.current !== key) return;
        const next: RecordData[] = [...(page.items || [])].reverse();
        // More lines arrived than one page holds: start over from this page
        // rather than hide a gap.
        const gap = page.next_before > newest.current;
        if (gap) setBefore(page.next_before);
        setLines((old) => {
          if (gap) return next;
          const seen = new Set(old.map((item) => item.sequence));
          const added = next.filter((item) => !seen.has(item.sequence));
          return added.length ? [...old, ...added] : old;
        });
        newest.current = Math.max(newest.current, next.at(-1)?.sequence || 0);
      })
      .catch(() => {});
    return () => controller.abort();
  }, [refresh]);
  useEffect(() => {
    if (!live) return;
    const stream = new EventSource(
      `/api/v1/logs/stream?${params({ after: newest.current })}`,
    );
    stream.addEventListener("logs", (event) => {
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
    stream.onerror = () => setError("Live tail is reconnecting.");
    stream.onopen = () => setError("");
    return () => stream.close();
  }, [live, key]);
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
        <button onClick={() => setRevision((value) => value + 1)}>
          Refresh
        </button>
      </div>
      <State
        error={error}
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
  return <>
    {permitted && <div className="tabs" aria-label="Log source">
      <button aria-pressed={!teams} onClick={() => setTeams(false)}>Service logs</button>
      <button aria-pressed={teams} onClick={() => setTeams(true)}>Agent team events</button>
    </div>}
    {!active ? <Logs project={project} /> :
      <section className="panel">
        <h2>Agent team events</h2>
        <State loading={runs.loading} error={runs.error} retry={runs.reload}>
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
            <State loading={page.loading} error={page.error} retry={page.reload}>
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
      </section>}
  </>;
}
