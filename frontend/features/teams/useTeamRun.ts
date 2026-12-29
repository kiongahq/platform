"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { APIError, errorMessage } from "@/lib/api";
import { isRefusal } from "@/lib/refusal";
import { approvalsApi, runEventsStreamUrl, runsApi } from "./api";
import { lastSeq, mergeEvents } from "./runState";
import type { Approval, RunEvent, TeamRun, TeamWorker } from "./types";

const REFRESH_DEBOUNCE_MS = 250;
const SAFETY_REFRESH_MS = 10_000;
// The gateway ends a stream after 5 minutes. A stream that lived this long reconnects; one that
// fails sooner means streaming does not work here, so the view polls instead.
const STREAM_HEALTHY_MS = 30_000;
export type RunConnection = "connecting" | "live" | "polling" | "finished";

/**
 * Live state of one run. The event log is the change signal; the run, worker and approval
 * documents stay the source of truth, so a lost event cannot leave the view wrong.
 * Reads the log until the gateway says it is complete (`done`, or the stream's `end`). That comes
 * after the run settles, so the last events of a run that just finished are not lost. A resume
 * changes `resume_count`, which starts the subscription again.
 */
export function useTeamRun(id: string, pollMs = 2000) {
  const [run, setRun] = useState<TeamRun | null>(null),
    [workers, setWorkers] = useState<TeamWorker[]>([]),
    [planMode, setPlanMode] = useState<"unknown" | "ordinary" | "checked">("unknown"),
    [events, setEvents] = useState<RunEvent[]>([]),
    [approvals, setApprovals] = useState<Approval[]>([]),
    [approvalsError, setApprovalsError] = useState(""),
    [error, setError] = useState(""),
    [loading, setLoading] = useState(true),
    [connection, setConnection] = useState<RunConnection>("connecting");
  const after = useRef(-1),
    latestRefresh = useRef(0),
    newestRefresh = useRef<Promise<boolean>>(Promise.resolve(true)),
    alive = useRef(true),
    catchUp = useRef<() => Promise<unknown>>(() => Promise.resolve());
  /** Takes everything about the run off the screen. */
  const withdraw = useCallback((message: string) => {
    latestRefresh.current++;
    newestRefresh.current = Promise.resolve(true);
    after.current = -1;
    setPlanMode("unknown");
    setEvents([]);
    setWorkers([]);
    setApprovals([]);
    setApprovalsError("");
    setRun(null);
    setError(message);
    setLoading(false);
  }, []);
  /** Resolves to false when the run could not be read, but may be later. */
  const refresh = useCallback(() => (newestRefresh.current = (async () => {
    const ticket = ++latestRefresh.current;
    const [runResult, workersResult, approvalsResult] = await Promise.allSettled([
      runsApi.get(id),
      runsApi.workers(id),
      approvalsApi.pending(id),
    ]);
    if (!alive.current) return true;
    // An older, slower response never overwrites a newer one, whose result counts.
    if (ticket !== latestRefresh.current) return newestRefresh.current;
    const failed = [runResult, workersResult].flatMap((result) => (result.status === "rejected" ? [result.reason] : []));
    // Access can end while a run is open, also when the run itself is over.
    const refusal = failed.find(isRefusal);
    if (refusal) {
      withdraw(errorMessage(refusal));
      return true;
    }
    if (runResult.status === "fulfilled") setRun(runResult.value);
    if (workersResult.status === "fulfilled") setWorkers(workersResult.value);
    if (approvalsResult.status === "fulfilled") {
      setApprovals(approvalsResult.value);
      setApprovalsError("");
    } else {
      if (isRefusal(approvalsResult.reason)) setApprovals([]);
      setApprovalsError(errorMessage(approvalsResult.reason));
    }
    setError(failed.length ? errorMessage(failed[0]) : "");
    setLoading(false);
    return !failed.length;
  })()), [id, withdraw]);
  useEffect(() => {
    alive.current = true;
    after.current = -1;
    setRun(null);
    setWorkers([]);
    setEvents([]);
    setPlanMode("unknown");
    setApprovals([]);
    setLoading(true);
    void refresh();
    const reread = () => void refresh();
    window.addEventListener("kionga:refresh", reread);
    return () => {
      alive.current = false;
      window.removeEventListener("kionga:refresh", reread);
    };
  }, [id, refresh]);
  const known = !!run;
  const resumes = run?.resume_count ?? 0;
  useEffect(() => {
    if (!known) return;
    const controller = new AbortController();
    let source: EventSource | null = null,
      pollTimer: ReturnType<typeof setTimeout> | undefined,
      debounce: ReturnType<typeof setTimeout> | undefined,
      safety: ReturnType<typeof setInterval> | undefined,
      stopped = false;
    const unavailable = (message = "Run unavailable. Retry to reload it.") => {
      if (controller.signal.aborted) return;
      stopped = true;
      controller.abort();
      source?.close();
      clearInterval(safety);
      clearTimeout(debounce);
      clearTimeout(pollTimer);
      withdraw(message);
    };
    const ingest = (incoming: RunEvent[]) => {
      // An explicit resume still needs to consume events after the stream finished.
      if (controller.signal.aborted) return;
      // Keep the plan marker even when the rolling event window evicts it.
      if (incoming.some(e => e.type === "plan.set" || !!e.step_id)) setPlanMode("checked");
      // appendTeamStart omits the task preview on checked runs. A positive
      // preview identifies an ordinary live run even when page reads fail.
      else if (incoming.some(e => e.type === "run.started" && e.input_preview))
        setPlanMode(mode => mode === "unknown" ? "ordinary" : mode);
      if (!incoming.length) return;
      after.current = lastSeq(incoming, after.current);
      setEvents((old) => mergeEvents(old, incoming));
      clearTimeout(debounce);
      // After the end, whoever asked for these events also reads the run.
      if (!stopped) debounce = setTimeout(() => void refresh(), REFRESH_DEBOUNCE_MS);
    };
    const finish = () => {
      if (stopped) return;
      // A complete stream can supply the log even if the initial page failed.
      setPlanMode(mode => mode === "unknown" ? "ordinary" : mode);
      stopped = true;
      source?.close();
      clearTimeout(pollTimer);
      clearTimeout(debounce);
      clearInterval(safety);
      setConnection("finished");
      // Nothing else reads the run after this, so its last state is asked for until it comes.
      const settle = async () => {
        if (!(await refresh()) && !controller.signal.aborted) pollTimer = setTimeout(settle, pollMs);
      };
      void settle();
    };
    /** Reads pages until none is left. Returns true when the log says it is complete. */
    const readPages = async () => {
      for (;;) {
        const cursor = after.current;
        const page = await runsApi.events(id, cursor, controller.signal).catch(error => {
          if (error instanceof APIError && error.status === 404) unavailable();
          else if (isRefusal(error)) unavailable(errorMessage(error));
          throw error;
        });
        if (controller.signal.aborted) return false;
        ingest(page.events || []);
        setPlanMode(mode => mode === "unknown" ? "ordinary" : mode);
        if (page.done) return true;
        if (!page.events?.length || after.current <= cursor) return false;
      }
    };
    const poll = async () => {
      if (stopped) return;
      try {
        if (await readPages()) return finish();
      } catch (failure) {
        if (stopped) return;
        setError(errorMessage(failure));
      }
      if (!stopped) pollTimer = setTimeout(poll, pollMs);
    };
    const connect = () => {
      if (typeof EventSource !== "function") {
        setConnection("polling");
        void poll();
        return;
      }
      let openedAt = 0;
      source = new EventSource(runEventsStreamUrl(id, after.current));
      source.onopen = () => {
        openedAt = Date.now();
        setConnection("live");
      };
      source.addEventListener("run", (event) => {
        try {
          ingest([JSON.parse((event as MessageEvent).data)]);
        } catch {
          /* A malformed event is ignored; the documents remain authoritative. */
        }
        setConnection("live");
      });
      source.addEventListener("end", event => {
        if (stopped) return;
        try {
          const { status } = JSON.parse((event as MessageEvent).data);
          if (status === "missing") return unavailable();
          if (["succeeded", "failed", "cancelled"].includes(status)) return finish();
        } catch {
          // Missing or malformed status cannot confirm the log was complete.
        }
        source?.close();
        setConnection("polling");
        void poll();
      });
      source.onerror = () => {
        if (stopped) return;
        source?.close();
        source = null;
        if (openedAt && Date.now() - openedAt >= STREAM_HEALTHY_MS) return connect();
        setConnection("polling");
        void poll();
      };
    };
    const start = async () => {
      setConnection("connecting");
      // Catch up from the log first, so the stream starts after what is already shown.
      try {
        if (await readPages()) return finish();
      } catch (failure) {
        if (stopped) return;
        setError(errorMessage(failure));
      }
      // A safety read can have found the end of the log meanwhile.
      if (!stopped) connect();
    };
    // A proxy can hold a stream open and deliver nothing, so the log is also read directly.
    // It can also be the one to learn that the log is complete.
    catchUp.current = () => readPages().then((done) => { if (done) finish(); }, () => undefined);
    void start();
    safety = setInterval(() => {
      void catchUp.current();
      void refresh();
    }, SAFETY_REFRESH_MS);
    return () => {
      stopped = true;
      controller.abort();
      source?.close();
      clearTimeout(pollTimer);
      clearTimeout(debounce);
      clearInterval(safety);
    };
  }, [id, known, resumes, pollMs, refresh, withdraw]);
  /** After an action: shows its effect now rather than when the next event arrives. */
  const sync = useCallback(async () => {
    await catchUp.current();
    await refresh();
  }, [refresh]);
  return { run, workers, events, planMode, approvals, approvalsError, error, loading, connection, refresh: sync };
}
