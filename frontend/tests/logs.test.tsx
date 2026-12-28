import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React, { Profiler } from "react";
import { act, cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { ConsoleLogs } from "../features/operations/Logs";

const realFetch = globalThis.fetch;
afterEach(() => { cleanup(); globalThis.fetch = realFetch; Reflect.deleteProperty(globalThis, "EventSource"); });

class Tail {
  static all: Tail[] = [];
  closed = false;
  listeners: Record<string, (event: { data: string }) => void> = {};
  constructor(public url: string) { Tail.all.push(this); }
  addEventListener(name: string, listener: (event: { data: string }) => void) { this.listeners[name] = listener; }
  close() { this.closed = true; }
  send(...items: unknown[]) { act(() => this.listeners.logs({ data: JSON.stringify(items) })); }
}

type Reply = { status?: number; body: unknown };
function open(replies: Record<string, unknown>, { project = "p1", services = ["pipelines", "agents", "langflow"], onCommit = () => {} } = {}) {
  history.replaceState(null, "", "http://localhost/console/logs");
  const calls: string[] = [];
  const opened: string[] = [];
  globalThis.fetch = async input => {
    const path = String(input);
    calls.push(path);
    const key = Object.keys(replies).filter(item => path.startsWith(item)).sort((a, b) => b.length - a.length)[0];
    if (!key) throw new Error("Unexpected request " + path);
    const value = replies[key];
    const { status = 200, body } = (typeof value === "function" ? await value(path) : { body: value }) as Reply;
    return new Response(JSON.stringify(body), { status });
  };
  const element = (granted: string[], shown = project) => <ConsoleLogs view="logs" project={shown} resource=""
    identity={{ subject: "u", roles: ["user"], services: granted, mode: "local", permissions: {}, provisioned: true }}
    onNavigate={(view, id) => opened.push(view + ":" + id)}/>;
  // Every commit is checked, including one that a later update replaces at once.
  const view = render(element(services), { wrapper: ({ children }) => <Profiler id="logs" onRender={onCommit}>{children}</Profiler> });
  const tab = (name: string) => fireEvent.click(view.getByRole("button", { name }));
  return { view, calls, opened, tab, grant: (granted: string[]) => view.rerender(element(granted)), show: (next: string) => view.rerender(element(services, next)) };
}
const event = (seq: number) => ({ seq, type: "tool.finished", agent: "worker", ts: "2026-01-01T00:00:00Z", status: "succeeded",
  input_preview: "PRIVATE PROMPT", output_preview: "PRIVATE SOURCE", message_preview: "PRIVATE MESSAGE" });
const teamRun = (id: string, project_id = "p1") => ({ id, project_id, team_id: "t", status: "succeeded", created_at: "2026-01-01T00:00:00Z", input: "PRIVATE PROMPT" });
const noLogs = { "/api/v1/logs": { items: [] } };

test("team events load page by page without previews and clear when access ends", async () => {
  let denied = false;
  const { view, tab, calls, opened } = open({
    ...noLogs,
    "/api/v1/team-runs": { items: [teamRun("run-a"), teamRun("run-other", "p2")] },
    "/api/v1/team-runs/run-a/events": (path: string) => denied ? { status: 404, body: { message: "run not found" } }
      : { body: path.endsWith("after=-1") ? { events: [event(1), event(2)], done: false } : { events: [event(3)], done: false } },
  });
  tab("Agent team events");
  await view.findByText(/2 events shown/);
  assert.ok(!view.queryByText(/run-other/));
  fireEvent.click(view.getByRole("button", { name: "Load later events" }));
  await view.findByText(/3 events shown/);
  assert.ok(calls.includes("/api/v1/team-runs/run-a/events?after=2"));
  assert.equal(view.getAllByText("tool.finished").length, 3);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE/);
  fireEvent.click(view.getByRole("button", { name: "Open team run" }));
  assert.deepEqual(opened, ["team-runs:run-a"]);
  denied = true;
  fireEvent.click(view.getByRole("button", { name: "Load later events" }));
  await view.findByText("run not found");
  assert.ok(!view.queryByText("tool.finished"));
});

test("designer activity lists runs and judge scores of the selected project without prompts or replies", async () => {
  const { view, tab, calls, opened } = open({
    ...noLogs,
    "/api/v1/agent-designs": { items: [{ id: "d-other", name: "Elsewhere", project_id: "p2" }, { id: "d1", name: "Helper", project_id: "p1", graph: "PRIVATE PROMPT" }] },
    "/api/v1/agent-designs/d1/runs": { items: [{ id: "agr-1", status: "succeeded", revision: 3, created_at: "2026-01-01T00:00:00Z", duration_ms: 1500,
      usage: { input_tokens: 12, output_tokens: 34, cost_usd: 0.002 }, input: "PRIVATE PROMPT", output: "PRIVATE REPLY", error: "PRIVATE ERROR" },
      { id: "agr-2", status: "succeeded", revision: 3, version_id: "agv-2", usage: { input_tokens: 0, output_tokens: 0, cost_usd: 0 } }, { id: "agr-3", status: "failed", revision: 1, version_id: "agv-gone" }] },
    "/api/v1/agent-designs/d1/versions": { items: [{ id: "agv-2", version: 2, notes: "PRIVATE NOTES" }] },
    "/api/v1/agent-designs/d1/evaluations": { items: [{ id: "age-1", status: "completed", revision: 3, case_count: 2, completed: 2, pass_rate: 0.5,
      judge: { model: "judge-model" }, judge_scores: { task_completion: 0.82 }, created_at: "2026-01-01T00:00:00Z", failure_reasons: { "PRIVATE REASON": 1 } }] },
  });
  tab("Designer activity");
  await view.findByText("agr-1");
  await view.findByText("task completion 82%");
  await view.findByText("Published version 2");
  const ran = (id: string) => view.getByText(id).closest("tr")!.textContent;
  assert.match(ran("agr-1")!, /Revision 3/);
  assert.match(ran("agr-3")!, /Published version(?! \d)/);
  assert.match(ran("agr-2")!, /Not measuredNot measured$/);
  assert.doesNotMatch(ran("agr-2")!, /\$0/);
  for (const text of ["12 / 34", "1.5 s", "$0.0020", "judge-model", "50%", "2 of 2"]) view.getByText(text);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE|Elsewhere/);
  assert.equal(calls.some(path => path.includes("d-other")), false);
  fireEvent.click(view.getByRole("button", { name: "Open design" }));
  assert.deepEqual(opened, ["agent-designer:d1"]);
});

test("designer activity clears after access ends and explains a project without designs", async () => {
  let reply: Reply = { body: { items: [{ id: "d1", name: "Helper", project_id: "p1" }] } };
  const { view, tab } = open({
    ...noLogs, "/api/v1/agent-designs": () => reply,
    "/api/v1/agent-designs/d1/runs": { items: [{ id: "agr-1", status: "failed" }] }, "/api/v1/agent-designs/d1/evaluations": { items: [] },
  });
  tab("Designer activity");
  await view.findByText("agr-1");
  await view.findByText("No records found.");
  reply = { status: 403, body: { message: "Access denied" } };
  fireEvent(window, new window.Event("kionga:refresh"));
  await view.findByText("Access denied");
  assert.ok(!view.queryByText("agr-1"));
  reply = { body: { items: [] } };
  fireEvent.click(view.getByRole("button", { name: "Retry" }));
  await view.findByText("No agent designs in this project.");
});

test("RAG indexes show state only and say that questions are not recorded", async () => {
  const { view, tab, opened } = open({ ...noLogs, "/api/v1/rags": { items: [
    { id: "r1", name: "Handbook", project_id: "p1", status: "ready", revision: 4, chunks: 7, sources: [{ name: "PRIVATE SOURCE" }], settings: { system_prompt: "PRIVATE PROMPT" } },
    { id: "r2", name: "Elsewhere", project_id: "p2", status: "ready", revision: 1, chunks: 1, sources: [] },
  ] } });
  tab("RAG indexes");
  fireEvent.click(await view.findByRole("button", { name: "Open Handbook" }));
  assert.deepEqual(opened, ["rags:r1"]);
  view.getByText(/does not record the questions/);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE|Elsewhere/);
});

test("tabs follow service grants and close when a grant ends", async () => {
  const { view, tab, calls, grant } = open({ ...noLogs, "/api/v1/team-runs": { items: [] } });
  view.getByText(/Service logs cover pipeline runs/);
  tab("Agent team events");
  await view.findByText("No team runs in this project.");
  grant(["pipelines"]);
  assert.ok(!view.queryByRole("button", { name: "Agent team events" }));
  await view.findByText(/0 lines shown/);
  assert.equal(calls.some(path => path.includes("agent-designs") || path.includes("rags")), false);
});

test("a failed read removes old service log lines and earlier lines never mix with a new filter", async () => {
  let mode = "first";
  let release = (_: Reply) => {};
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  const { view } = open({ "/api/v1/logs": (path: string) => {
    if (path.includes("before=")) return new Promise<Reply>(resolve => { release = resolve; });
    if (mode === "denied") return { status: 404, body: { message: "project not found" } };
    return { body: path.includes("q=new") ? { items: [line(9, "new line")] } : { items: [line(5, "old line")], next_before: 5 } };
  } });
  await view.findByText("old line");
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  fireEvent.change(view.getByLabelText("Search"), { target: { value: "new" } });
  await view.findByText("new line");
  await act(async () => release({ body: { items: [line(1, "earlier line")] } }));
  assert.ok(!view.queryByText("earlier line"));
  mode = "denied";
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await view.findByText("project not found");
  await waitFor(() => view.getByText(/0 lines shown/));
});

test("a reply from before a refresh never replaces the lines after it", async () => {
  let reads = 0;
  let release = (_: Reply) => {};
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  // The second read, for earlier lines, is still on its way during the refresh.
  const { view } = open({ "/api/v1/logs": () => ++reads === 2
    ? new Promise<Reply>(resolve => { release = resolve; })
    : { body: { items: [line(5, `read ${reads}`)], next_before: 5 } } });
  await view.findByText("read 1");
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await view.findByText("read 3");
  await act(async () => release({ body: { items: [line(1, "no longer permitted")] } }));
  assert.ok(!view.queryByText("no longer permitted"));
  view.getByText("read 3");
});

test("a new filter or project drops lines, paging and the live cursor at once", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  const waiting: { path: string; answer: (reply: Reply) => void }[] = [];
  const { view, show } = open({ "/api/v1/logs": (path: string) => new Promise<Reply>(answer => waiting.push({ path, answer })) });
  const reply = (index: number, ...items: unknown[]) => act(async () => waiting[index].answer({ body: { items, next_before: 5 } }));
  await waitFor(() => assert.equal(waiting.length, 1));
  fireEvent.click(view.getByLabelText("Live tail"));
  assert.equal(Tail.all.length, 0, "the tail needs the cursor of the first page");
  await reply(0, line(50, "old line"));
  await view.findByText("old line");
  assert.match(Tail.all[0].url, /project_id=p1.*after=50/);
  Tail.all[0].send(line(51, "old live line"));
  await view.findByText("old live line");
  view.getByRole("button", { name: "Load earlier lines" });

  fireEvent.change(view.getByLabelText("Search"), { target: { value: "new" } });
  const cleared = () => {
    assert.ok(!view.queryByText(/old/));
    assert.ok(!view.queryByRole("button", { name: "Load earlier lines" }));
    view.getByText(/0 lines shown. Live tail on/);
  };
  cleared();
  assert.ok(Tail.all[0].closed);
  // A message already on its way when the stream closed.
  Tail.all[0].send(line(52, "old late line"));
  cleared();
  assert.equal(Tail.all.length, 1);
  await waitFor(() => assert.equal(waiting.length, 2));

  // The project changes before the page for the filter arrives.
  show("p2");
  await waitFor(() => assert.equal(waiting.length, 3));
  await reply(2, line(9, "current line"));
  await reply(1, line(60, "old filter line"));
  await view.findByText("current line");
  assert.ok(!view.queryByText(/old/));
  assert.equal(Tail.all.length, 2);
  assert.match(Tail.all[1].url, /project_id=p2.*q=new.*after=9/);

  // A refresh starts the tail again behind its page, so a line that comes in
  // between is read once more, with the access of now.
  Tail.all[1].send(line(10, "live line"));
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await waitFor(() => assert.equal(waiting.length, 4));
  assert.ok(Tail.all[1].closed);
  await reply(3, line(9, "current line"));
  await waitFor(() => assert.equal(Tail.all.length, 3));
  assert.match(Tail.all[2].url, /after=9(&|$)/);
  assert.ok(!view.queryByText("live line"));
  Tail.all[2].send(line(10, "live line"));
  view.getByText("live line");
  view.getByText("current line");
  view.getByText(/2 lines shown/);
});

test("a refresh drops lines that the new page no longer holds", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  let items = [line(50, "pipeline A"), line(51, "pipeline B")];
  const { view } = open({ "/api/v1/logs": () => ({ body: { items } }) });
  await view.findByText("pipeline B");
  fireEvent.click(view.getByLabelText("Live tail"));
  await waitFor(() => assert.equal(Tail.all.length, 1));
  Tail.all[0].send(line(52, "pipeline B, live"));
  await view.findByText("pipeline B, live");
  // Access to pipeline B ends. The gateway still answers, without its lines.
  items = [line(50, "pipeline A")];
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  // Allowed when the gateway sent it, but delivered only now.
  Tail.all[0].send(line(53, "pipeline B, delayed"));
  await view.findByText(/1 lines shown/);
  Tail.all[0].send(line(54, "pipeline B, later still"));
  await waitFor(() => assert.equal(Tail.all.length, 2));
  assert.match(Tail.all[1].url, /after=50(&|$)/);
  view.getByText("pipeline A");
  assert.ok(!view.queryByText(/pipeline B/));
  items = [];
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await view.findByText(/0 lines shown/);
  // Nothing may be read, so the cursor stays where it was.
  await waitFor(() => assert.equal(Tail.all.length, 3));
  assert.match(Tail.all[2].url, /after=50(&|$)/);
  // Every closed tail is ignored, and only one is open.
  assert.deepEqual(Tail.all.map(tail => tail.closed), [true, true, false]);
});

// The gateway's paging: newest first, a page of lines is cut before access is
// checked, so a page can come back short or empty with more behind it.
function logGateway(entries: { sequence: number; pipeline: string }[]) {
  const hidden = new Set<string>();
  const visible = (rows: typeof entries) => rows.filter(row => !hidden.has(row.pipeline))
    .map(row => ({ sequence: row.sequence, message: `${row.pipeline}${row.sequence}`, ts: "2026-01-01T00:00:00Z" }));
  const paths: string[] = [];
  const read = (path: string) => {
    paths.push(path);
    const query = new URL(path, "http://localhost").searchParams;
    const before = Number(query.get("before")) || Infinity;
    const limit = Number(query.get("limit"));
    assert.ok(limit <= 1000, "the gateway returns 200 lines when more than 1,000 are asked for");
    const page = entries.filter(row => row.sequence < before).sort((a, b) => b.sequence - a.sequence).slice(0, limit);
    return { body: { items: visible(page), ...(page.length === limit ? { next_before: page.at(-1)!.sequence } : {}) } };
  };
  return { hidden, read, visible, paths };
}
const shown = () => [...document.querySelectorAll(".logs tbody tr")].map(row => row.lastElementChild?.textContent);
const numbered = (pipeline: string, from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => ({ pipeline, sequence: from + i }));

test("loading earlier lines reads the shown ones again in one request, with the access of now", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const entries = [...numbered("A", 1, 300), ...numbered("B", 301, 390), ...numbered("A", 391, 500)];
  const logs = logGateway(entries);
  const { view } = open({ "/api/v1/logs": logs.read });
  const names = (from: number) => logs.visible(entries).filter(row => row.sequence >= from).map(row => row.message);
  await view.findByText("A500");
  assert.deepEqual(shown(), names(301));
  fireEvent.click(view.getByLabelText("Live tail"));
  await waitFor(() => assert.equal(Tail.all.length, 1));
  // New lines move the borders. Every line still shows once, in order.
  const added = numbered("B", 501, 510);
  entries.push(...added);
  Tail.all[0].send(...logs.visible(added));
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  await waitFor(() => assert.deepEqual(shown(), names(101)));
  await waitFor(() => assert.equal(Tail.all.length, 2));
  assert.match(Tail.all[1].url, /after=510(&|$)/);

  logs.hidden.add("B");
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  Tail.all[1].send({ sequence: 511, message: "B511", ts: "2026-01-01T00:00:00Z" });
  await waitFor(() => assert.deepEqual(shown(), names(1)));
  assert.ok(!view.queryByText(/^B/));
  assert.ok(!view.queryByRole("button", { name: "Load earlier lines" }));
  await waitFor(() => assert.deepEqual(Tail.all.map(tail => tail.closed), [true, true, false]));
  // Access can end between two requests, so each view is one.
  assert.equal(logs.paths.length, 3);
});

test("more than 1,000 lines are shown part by part, and the tail waits at the newest part", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const entries = numbered("A", 1, 1700);
  const logs = logGateway(entries);
  const { view } = open({ "/api/v1/logs": logs.read });
  const names = (from: number, to: number) => logs.visible(entries).slice(from - 1, to).map(row => row.message);
  await view.findByText("A1700");
  fireEvent.click(view.getByLabelText("Live tail"));
  for (const from of [1301, 1101, 901, 701]) {
    fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
    await waitFor(() => assert.equal(shown().length, 1701 - from));
    assert.deepEqual(shown(), names(from, 1700));
  }
  const openTails = () => Tail.all.filter(tail => !tail.closed).length;
  await waitFor(() => assert.equal(openTails(), 1));
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  await waitFor(() => assert.equal(shown().length, 700));
  assert.deepEqual(shown(), names(1, 700));
  view.getByText(/Live tail paused while earlier lines are shown/);
  assert.equal(openTails(), 0);
  assert.ok(!view.queryByRole("button", { name: "Load earlier lines" }));
  fireEvent.click(view.getByRole("button", { name: "Show newest lines" }));
  await waitFor(() => assert.deepEqual(shown(), names(1501, 1700)));
  await waitFor(() => assert.equal(openTails(), 1));
  assert.match(Tail.all.at(-1)!.url, /after=1700(&|$)/);
  assert.ok(!view.queryByRole("button", { name: "Show newest lines" }));
});

test("earlier lines appear however many lines came in meanwhile", async () => {
  // [clicks before, lines that come in, of a readable pipeline, first and last line shown then, requests for them]
  for (const [clicks, arrivals, readable, from, to, requests] of [
    [3, 300, true, 1, 900, 2], [3, 200, true, 1, 900, 2], [3, 199, true, 900, 1899, 1], [0, 900, false, 501, 1500, 2], [0, 50, false, 1351, 1700, 1],
  ] as [number, number, boolean, number, number, number][]) {
    Object.assign(globalThis, { EventSource: Tail });
    Tail.all = [];
    const entries = numbered("A", 1, 1700);
    const logs = logGateway(entries);
    logs.hidden.add("B");
    const { view } = open({ "/api/v1/logs": logs.read });
    await view.findByText("A1700");
    fireEvent.click(view.getByLabelText("Live tail"));
    for (let i = 1; i <= clicks; i++) {
      fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
      await waitFor(() => assert.equal(shown().length, 200 * (i + 1)));
    }
    await waitFor(() => assert.equal(Tail.all.at(-1)?.closed, false));
    const added = numbered(readable ? "A" : "B", 1701, 1700 + arrivals);
    entries.push(...added);
    Tail.all.at(-1)!.send(...logs.visible(added));
    const before = logs.paths.length;
    fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
    await waitFor(() => assert.equal(shown()[0], "A" + from));
    assert.equal(logs.paths.length - before, requests);
    assert.deepEqual(shown(), logs.visible(entries).slice(from - 1, to).map(row => row.message));
    cleanup();
  }
});

test("a page without readable lines does not make the tail repeat earlier ones", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const entries = [...numbered("A", 1, 3), ...numbered("B", 4, 203)];
  const logs = logGateway(entries);
  logs.hidden.add("B");
  const { view } = open({ "/api/v1/logs": logs.read });
  const earlier = await view.findByRole("button", { name: "Load earlier lines" });
  fireEvent.click(view.getByLabelText("Live tail"));
  await waitFor(() => assert.equal(Tail.all.length, 1));
  assert.match(Tail.all[0].url, /after=3(&|$)/);
  // The same lines from the tail, before and after the page has them.
  Tail.all[0].send(...logs.visible(entries));
  assert.deepEqual(shown(), ["A1", "A2", "A3"]);
  fireEvent.click(earlier);
  await waitFor(() => assert.equal(Tail.all.length, 2));
  assert.deepEqual(shown(), ["A1", "A2", "A3"]);
  Tail.all[1].send(...logs.visible(entries), { sequence: 204, message: "A204", ts: "2026-01-01T00:00:00Z" });
  assert.deepEqual(shown(), ["A1", "A2", "A3", "A204"]);
});

test("the live tail returns after a failed read and ignores one opened during a read", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  let answer = (_: Reply) => {};
  const { view } = open({ "/api/v1/logs": () => new Promise<Reply>(resolve => { answer = resolve; }) });
  const reply = (value: Reply) => act(async () => answer(value));
  await reply({ body: { items: [line(5, "first")] } });
  const live = view.getByLabelText("Live tail");
  fireEvent.click(live);
  await waitFor(() => assert.equal(Tail.all.length, 1));
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await reply({ status: 503, body: { message: "Try later" } });
  await view.findByText("Try later");
  assert.ok(Tail.all[0].closed);
  assert.ok(!view.queryByText("first"));
  fireEvent.click(view.getByRole("button", { name: "Retry" }));
  await reply({ body: { items: [line(5, "first")] } });
  await waitFor(() => assert.equal(Tail.all.length, 2));

  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  fireEvent.click(live);
  fireEvent.click(live);
  assert.equal(Tail.all.length, 3);
  Tail.all[2].send(line(6, "during"));
  await reply({ body: { items: [line(5, "first")] } });
  Tail.all[2].send(line(7, "late"));
  assert.deepEqual(shown(), ["first"]);
  await waitFor(() => assert.deepEqual(Tail.all.map(tail => tail.closed), [true, true, true, false]));
});

test("results of one design never show under another", async () => {
  const seen: string[] = [];
  const onCommit = () => {
    const chosen = (document.querySelector("select") as HTMLSelectElement | null)?.value;
    for (const id of ["d1", "d2"]) if (document.body.textContent?.includes("run-of-" + id)) seen.push(chosen + " shows " + id);
  };
  const { view, tab } = open({
    ...noLogs,
    "/api/v1/agent-designs": { items: [{ id: "d1", name: "First", project_id: "p1" }, { id: "d2", name: "Second", project_id: "p1" }] },
    "/api/v1/agent-designs/d1/": { items: [{ id: "run-of-d1", status: "completed" }] },
    "/api/v1/agent-designs/d2/": { items: [{ id: "run-of-d2", status: "completed" }] },
  }, { onCommit });
  tab("Designer activity");
  await waitFor(() => assert.equal(view.queryAllByText("run-of-d1").length, 2));
  fireEvent.change(view.getByLabelText("Agent design"), { target: { value: "d2" } });
  await waitFor(() => assert.equal(view.queryAllByText("run-of-d2").length, 2));
  assert.deepEqual([...new Set(seen)], ["d1 shows d1", "d2 shows d2"]);
});
