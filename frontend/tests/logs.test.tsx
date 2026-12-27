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
      usage: { input_tokens: 12, output_tokens: 34, cost_usd: 0.002 }, input: "PRIVATE PROMPT", output: "PRIVATE REPLY", error: "PRIVATE ERROR" }] },
    "/api/v1/agent-designs/d1/evaluations": { items: [{ id: "age-1", status: "completed", revision: 3, case_count: 2, completed: 2, pass_rate: 0.5,
      judge: { model: "judge-model" }, judge_scores: { task_completion: 0.82 }, created_at: "2026-01-01T00:00:00Z", failure_reasons: { "PRIVATE REASON": 1 } }] },
  });
  tab("Designer activity");
  await view.findByText("agr-1");
  await view.findByText("task completion 82%");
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
  release({ body: { items: [line(1, "earlier line")] } });
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.ok(!view.queryByText("earlier line"));
  mode = "denied";
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await view.findByText("project not found");
  await waitFor(() => view.getByText(/0 lines shown/));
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
function logGateway(entries: { sequence: number; pipeline: string }[], size: number) {
  const hidden = new Set<string>();
  const visible = (rows: typeof entries) => rows.filter(row => !hidden.has(row.pipeline))
    .map(row => ({ sequence: row.sequence, message: `${row.pipeline}${row.sequence}`, ts: "2026-01-01T00:00:00Z" }));
  const read = (path: string) => {
    const before = Number(new URL(path, "http://localhost").searchParams.get("before")) || Infinity;
    const page = entries.filter(row => row.sequence < before).sort((a, b) => b.sequence - a.sequence).slice(0, size);
    return { body: { items: visible(page), ...(page.length === size ? { next_before: page.at(-1)!.sequence } : {}) } };
  };
  const after = (tail: Tail) => visible(entries.filter(row => row.sequence > Number(new URL(tail.url, "http://localhost").searchParams.get("after"))));
  return { hidden, read, after };
}
const shown = () => [...document.querySelectorAll(".logs tbody tr")].map(row => row.lastElementChild?.textContent);
const numbered = (pipeline: string, from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => ({ pipeline, sequence: from + i }));

test("loading earlier lines reads the shown ones again, with the access of now", async () => {
  Object.assign(globalThis, { EventSource: Tail });
  Tail.all = [];
  const entries = [...numbered("A", 1, 4), ...numbered("B", 5, 6), ...numbered("A", 7, 8)];
  const logs = logGateway(entries, 3);
  const { view } = open({ "/api/v1/logs": logs.read });
  await view.findByText("A8");
  assert.deepEqual(shown(), ["B6", "A7", "A8"]);
  fireEvent.click(view.getByLabelText("Live tail"));
  await waitFor(() => assert.equal(Tail.all.length, 1));
  // New lines move the page borders. Every line still shows once, in order.
  entries.push(...numbered("B", 9, 10));
  Tail.all[0].send(...logs.after(Tail.all[0]));
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  await waitFor(() => assert.deepEqual(shown(), ["A2", "A3", "A4", "B5", "B6", "A7", "A8", "B9", "B10"]));
  await waitFor(() => assert.equal(Tail.all.length, 2));
  assert.match(Tail.all[1].url, /after=10(&|$)/);

  logs.hidden.add("B");
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  Tail.all[1].send({ sequence: 11, message: "B11", ts: "2026-01-01T00:00:00Z" });
  await waitFor(() => assert.deepEqual(shown(), ["A1", "A2", "A3", "A4", "A7", "A8"]));
  assert.ok(!view.queryByRole("button", { name: "Load earlier lines" }));
  await waitFor(() => assert.deepEqual(Tail.all.map(tail => tail.closed), [true, true, false]));
});

test("a page without readable lines does not make the tail repeat earlier ones", async () => {
  for (const tailFirst of [true, false]) {
    Object.assign(globalThis, { EventSource: Tail });
    Tail.all = [];
    const logs = logGateway([...numbered("A", 1, 3), ...numbered("B", 4, 6)], 3);
    logs.hidden.add("B");
    const { view } = open({ "/api/v1/logs": logs.read });
    const earlier = await view.findByRole("button", { name: "Load earlier lines" });
    fireEvent.click(view.getByLabelText("Live tail"));
    await waitFor(() => assert.equal(Tail.all.length, 1));
    if (tailFirst) Tail.all[0].send(...logs.after(Tail.all[0]));
    fireEvent.click(earlier);
    await waitFor(() => assert.deepEqual(shown(), ["A1", "A2", "A3"]));
    await waitFor(() => assert.equal(Tail.all.length, 2));
    Tail.all[1].send(...logs.after(Tail.all[1]));
    assert.deepEqual(shown(), ["A1", "A2", "A3"]);
    assert.match(Tail.all[0].url, /after=3(&|$)/);
    cleanup();
  }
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
