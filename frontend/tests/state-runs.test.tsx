import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { act, cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { consoleAddress } from "../lib/consoleAddress";
import { Logs } from "../features/operations/Logs";
import { OperationsView } from "../features/operations/OperationsView";
import { FLOWS, admin, button, freshPage, gateway, held, page, refused, settle } from "./console.gateway";

freshPage();
const RUN = "GET /api/v1/pipelines/runs/r1";
const run = (id: string, extra = {}) => ({
  id, name: `run-${id}`, project_id: "p1", status: "queued", progress: 0,
  provenance: { commit: `commit-of-${id}` }, steps: [{ name: "train", status: "pending" }], ...extra,
});
const refresh = () => act(() => { window.dispatchEvent(new window.Event("kionga:refresh")); });
const at = (resource: string) => <OperationsView view="pipelines" identity={admin} project="" resource={resource} onNavigate={() => {}} />;
const opened = async (view: ReturnType<typeof render>, id: string) =>
  within(await view.findByRole("dialog", { name: `run-${id}`, hidden: true }));
/** Answers the requests for logs, whose address holds a time, with the lines so far. */
function withLogs(lines: unknown[]) {
  const other = globalThis.fetch;
  globalThis.fetch = async (input, options) =>
    String(input).startsWith("/api/v1/logs?") ? new Response(JSON.stringify({ items: [...lines].reverse() })) : other(input, options);
}
/** For a busy machine. Not one of the waits that `quickly` shortens. */
const PATIENT = { timeout: 8000 };
/** The page waits seconds between two refreshes. The test does not. */
async function quickly(work: () => Promise<void>) {
  const real = globalThis.setTimeout;
  globalThis.setTimeout = ((done: () => void, ms = 0, ...rest: unknown[]) =>
    real(done, [2000, 5000].includes(ms) ? ms / 100 : ms, ...rest)) as typeof setTimeout;
  try { await work(); } finally { cleanup(); globalThis.setTimeout = real; }
}

test("an open run stays as it is while it is read again", async () => {
  const answers = held(), lines = [{ sequence: 1, ts: "2026-12-27T08:00:00Z", message: "first line" }];
  gateway({ [RUN]: answers.answer });
  withLogs(lines);
  const view = render(at("r1"));
  await waitFor(() => assert.equal(answers.asked.length, 1));
  answers.asked[0](run("r1"));
  const dialog = await opened(view, "r1");
  await dialog.findByText("first line");
  const cancel = button(dialog, "Cancel run"), search = dialog.getByLabelText("Search") as HTMLInputElement;
  const provenance = dialog.getByText("View provenance").closest("details")!;
  provenance.open = true;
  fireEvent.change(search, { target: { value: "line" } });
  await dialog.findByText("first line");
  const kept = (when: string) => {
    assert.ok(cancel.isConnected && button(dialog, "Cancel run") === cancel, `the same Cancel run ${when}`);
    assert.ok(provenance.isConnected && provenance.open, `provenance stays open ${when}`);
    assert.ok(search.isConnected && search.value === "line", `the log filter stays ${when}`);
    assert.equal(dialog.queryAllByText("first line").length, 1, `the lines stay ${when}`);
  };
  refresh();
  await waitFor(() => assert.equal(answers.asked.length, 2));
  kept("while the run is read");
  lines.push({ sequence: 2, ts: "2026-12-27T08:00:01Z", message: "second line" });
  answers.asked[1](run("r1", { status: "running", progress: 40 }));
  await dialog.findByText("second line");
  assert.ok(dialog.getAllByText("40%").length, "the new state is shown");
  kept("after the answer");
});

test("a refresh that fails shows its error with the run, and the refreshing goes on", () => quickly(async () => {
  const answers = held();
  const next = async (count: number, answer: unknown) => {
    await waitFor(() => assert.equal(answers.asked.length, count), PATIENT);
    answers.asked[count - 1](answer);
  };
  gateway({ [RUN]: answers.answer });
  const view = render(at("r1"));
  await next(1, run("r1"));
  const dialog = await opened(view, "r1"), search = dialog.getByLabelText("Search");
  await next(2, refused("Bad gateway", 502));
  await dialog.findByText(/Could not refresh this run: Bad gateway/);
  assert.ok(search.isConnected, "the run stays with the error");
  await next(3, refused("Bad gateway", 502));
  await waitFor(() => assert.equal(answers.asked.length, 4), PATIENT);
  dialog.getByText(/Could not refresh this run: Bad gateway/);
  await next(4, run("r1", { status: "succeeded", progress: 100 }));
  await waitFor(() => assert.equal(dialog.queryAllByRole("button", { name: "Cancel run", hidden: true }).length, 0, "the run has ended"));
  assert.ok(search.isConnected);
  assert.equal(dialog.queryAllByText(/Could not refresh/).length, 0);
  await settle(); await settle(); await settle();
  assert.equal(answers.asked.length, 4, "a run that ended is not asked for again");
}));

test("a run leaves the screen when the gateway refuses it", () => quickly(async () => {
  let asked = 0;
  gateway({ [RUN]: () => (asked++ ? refused("Run not found", 404) : run("r1")) });
  const view = render(at("r1"));
  await opened(view, "r1");
  await view.findByText("Run not found");
  assert.equal(view.queryAllByText("View provenance").length, 0);
  await settle(); await settle(); await settle();
  assert.equal(asked, 2, "a refusal is not asked again");
}));

test("another run never shows what the first one had on screen", async () => {
  const first = held(), second = held();
  gateway({ [RUN]: first.answer, "GET /api/v1/pipelines/runs/r2": second.answer });
  const view = render(at("r1"));
  await waitFor(() => assert.equal(first.asked.length, 1));
  first.asked[0](run("r1"));
  const dialog = await opened(view, "r1");
  dialog.getByText("View provenance").closest("details")!.open = true;
  fireEvent.change(dialog.getByLabelText("Search"), { target: { value: "typed" } });
  refresh();
  await waitFor(() => assert.equal(first.asked.length, 2));
  assert.match(location.search, /q=typed/, "the address holds the search of the first run");
  history.pushState(null, "", consoleAddress("pipelines", "r2"));
  view.rerender(at("r2"));
  const nothing = () => assert.equal(view.queryAllByText(/commit-of-r1|run-r1/).length + view.queryAllByRole("button", { name: "Cancel run", hidden: true }).length, 0);
  nothing();
  first.asked[1](run("r1"));
  await settle();
  nothing();
  await waitFor(() => assert.ok(second.asked.length > 0));
  second.asked.at(-1)!(run("r2"));
  const next = await opened(view, "r2");
  assert.equal(next.getByText("View provenance").closest("details")!.open, false);
  assert.equal((next.getByLabelText("Search") as HTMLInputElement).value, "");
  assert.equal(view.queryAllByText(/commit-of-r1/).length, 0);
});

test("a flow that allows no changes says so once", async () => {
  const jobs = [{ name: "train", kind: "container", image: "train:1" }, { name: "test", kind: "container", image: "test:1" }];
  const flows = [
    { id: "fixed", name: "Fixed", project_id: "p1", version: "1", jobs, parameters: { epochs: 3 }, overridable: { parameters: [] } },
    { id: "open", name: "Open", project_id: "p1", version: "1", jobs, parameters: { epochs: 3 }, overridable: { parameters: ["epochs"], resources: true } },
  ];
  gateway({ ...FLOWS, "GET /api/v1/pipelines/definitions": { items: flows } });
  const view = page("pipelines");
  await view.findByText("Fixed");
  fireEvent.click(view.getByRole("button", { name: "Run pipeline" }));
  const dialog = within(await view.findByRole("dialog", { name: "Run pipeline", hidden: true }));
  const choose = (id: string) => fireEvent.change(dialog.getByLabelText("Flow definition"), { target: { value: id } });
  choose("fixed");
  await dialog.findByText("This flow does not allow changes to its nodes for one run.");
  dialog.getByText(/epochs = 3/);
  assert.equal(dialog.queryAllByText(/Not overridable/).length, 0);
  assert.equal(dialog.queryAllByLabelText(/^CPU/).length, 0);
  assert.equal(dialog.queryAllByText("Additional permitted overrides").length, 0);
  choose("open");
  await waitFor(() => assert.equal(dialog.queryAllByLabelText(/^CPU/).length, 2));
  assert.ok(dialog.getByLabelText(/^epochs/).matches(":enabled"));
});

test("a queued run says since when, and that no worker has started it", async () => {
  const words = /No worker has started it yet/;
  const shown = async (extra: object) => {
    gateway({ [RUN]: run("r1", { created_at: new Date().toISOString(), ...extra }) });
    const view = render(at("r1"));
    const text = (await view.findByRole("dialog", { name: "run-r1", hidden: true })).textContent || "";
    cleanup();
    return text;
  };
  const queued = await shown({});
  assert.match(queued, /Queued since \d{1,2}[:.]\d{2}.*\. No worker has started it yet\./);
  assert.match(queued, /Progress0%/i);
  assert.doesNotMatch(await shown({ status: "running" }), words);
  assert.doesNotMatch(await shown({ status: "succeeded" }), words);
  assert.doesNotMatch(await shown({ steps: [{ name: "train", status: "running", started_at: "2026-12-27T08:00:00Z" }] }), words);
  assert.match(await shown({ created_at: undefined }), /Queued\. No worker has started it yet\./);
});

test("a long run name wraps and a short progress bar leave room for the date", async () => {
  gateway({ ...FLOWS, "GET /api/v1/pipelines/runs": { items: [run("r1", { created_at: "2026-12-27T17:03:11Z" })] } });
  const view = page("pipelines");
  assert.ok((await view.findByText("run-r1")).classList.contains("run-name"));
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /\.table-wrap progress \{ width: 72px;/);
  assert.match(css, /\.run-name \{[^}]*overflow-wrap: anywhere;/);
});

const line = (sequence: number) => ({ sequence, ts: "2026-12-27T08:00:00Z", message: `line-${sequence}` });
/** The logs of a run that is read again whenever the test says so. */
async function runLogs(first: any) {
  let answer = first;
  globalThis.fetch = async (input) => {
    const now = String(input).startsWith("/api/v1/logs?") ? answer : { items: [] };
    return new Response(JSON.stringify(now.__status ? now.body : now), { status: now.__status || 200 });
  };
  const at = (refresh: number) => <Logs run="r1" refresh={refresh} />;
  const view = render(at(1));
  let round = 1;
  const shown = () => view.queryAllByText(/^line-/).map((cell) => cell.textContent);
  return { view, shown, again: async (next: any) => { answer = next; view.rerender(at(++round)); await settle(); } };
}

test("lines that a person may no longer read leave the screen when the run is read again", async () => {
  const newestFirst = { items: [line(3), line(2), line(1)] };
  const { view, shown, again } = await runLogs(newestFirst);
  await view.findByText("line-3");
  await again(refused("Bad gateway", 502));
  assert.deepEqual(shown(), ["line-1", "line-2", "line-3"], "a passing fault leaves them");
  await again({ items: [line(4), line(3), line(1)] });
  assert.deepEqual(shown(), ["line-1", "line-3", "line-4"], "one withdrawn line goes");
  await again({ items: [] });
  assert.deepEqual(shown(), [], "all go when none may be read");
  await again(newestFirst);
  assert.deepEqual(shown(), ["line-1", "line-2", "line-3"]);
  await again(refused("You may not read these logs", 403));
  assert.deepEqual(shown(), []);
  view.getByText("You may not read these logs");
  await again({ items: [line(6), line(3)], next_before: 3 });
  assert.equal(view.queryAllByText("You may not read these logs").length, 0, "the refusal goes with the next answer");
  assert.deepEqual(shown(), ["line-3", "line-6"], "and what was refused does not come back with it");
});

test("a refresh keeps the earlier lines that its answer does not reach, and never hides a gap", async () => {
  const { view, shown, again } = await runLogs({ items: [line(12), line(11)], next_before: 11 });
  await view.findByText("line-12");
  await again({ items: [line(13), line(12)], next_before: 12 });
  assert.deepEqual(shown(), ["line-11", "line-12", "line-13"]);
  await again({ items: [line(30), line(29)], next_before: 29 });
  assert.deepEqual(shown(), ["line-29", "line-30"]);
  await again({ items: [line(31), line(30)], next_before: 30 });
  assert.deepEqual(shown(), ["line-29", "line-30", "line-31"]);
  await again({ items: [], next_before: 31 });
  assert.deepEqual(shown(), [], "a full page of lines that all were withheld");
});

/** The logs of a run, whose answers the test gives in the order it wants. */
async function heldLogs() {
  const asked: { url: string; give: (answer: any) => Promise<void> }[] = [];
  globalThis.fetch = (input) => new Promise((done) => asked.push({
    url: String(input),
    give: async (answer) => {
      done(new Response(JSON.stringify(answer.__status ? answer.body : answer), { status: answer.__status || 200 }));
      await settle();
    },
  }));
  const at = (refresh: number) => <Logs run="r1" refresh={refresh} />;
  const view = render(at(1));
  let round = 1;
  await waitFor(() => assert.equal(asked.length, 1));
  const shown = () => view.queryAllByText(/^line-/).map((cell) => cell.textContent);
  return { view, asked, shown, again: () => view.rerender(at(++round)) };
}

test("a slow answer to an older question never brings withdrawn lines back", async () => {
  const { view, asked, shown, again } = await heldLogs();
  again();
  assert.equal(asked.length, 2);
  await asked[1].give({ items: [] });
  await asked[0].give({ items: [line(2), line(1)] });
  assert.deepEqual(shown(), [], "the first load is older than the refresh");
  assert.equal(view.queryAllByText("Loading…").length, 0);
  again();
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  assert.equal(asked.length, 4);
  await asked[3].give({ items: [line(3)] });
  await asked[2].give({ items: [line(3), line(2)] });
  assert.deepEqual(shown(), ["line-3"], "the refresh is older than the load");
  again();
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  await asked[5].give(refused("You may not read these logs", 403));
  await asked[4].give({ items: [line(3), line(2)] });
  assert.deepEqual(shown(), [], "a refusal is an answer too");
  view.getByText("You may not read these logs");
});

test("earlier lines are asked for again when the lines were read again meanwhile", async () => {
  const { view, asked, shown, again } = await heldLogs();
  await asked[0].give({ items: [line(12), line(11)], next_before: 11 });
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  assert.match(asked[1].url, /before=11(&|$)/);
  again();
  await asked[2].give({ items: [line(30)], next_before: 30 });
  await asked[1].give({ items: [line(10), line(9)] });
  assert.deepEqual(shown(), ["line-30"], "lines from before the last answer are not added to it");
  assert.match(asked[3].url, /before=30(&|$)/);
  await asked[3].give({ items: [line(29)], next_before: 0 });
  assert.deepEqual(shown(), ["line-29", "line-30"]);
  assert.equal(view.queryAllByRole("button", { name: "Load earlier lines" }).length, 0);
});

test("earlier lines do not appear after all lines were withdrawn", async () => {
  const { view, asked, shown, again } = await heldLogs();
  await asked[0].give({ items: [line(12)], next_before: 12 });
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  again();
  await asked[2].give({ items: [] });
  await asked[1].give({ items: [line(10)] });
  assert.deepEqual(shown(), []);
  assert.equal(asked.length, 3, "nothing is left to ask for");
});

/** Stands in for the browser's event streams, and keeps every one that was opened. */
async function tailing(work: (streams: { url: string; closed: boolean; send: (...lines: any[]) => void }[]) => Promise<void>) {
  const streams: any[] = [], before = (globalThis as any).EventSource;
  (globalThis as any).EventSource = class {
    closed = false;
    constructor(public url: string) { streams.push(this); }
    // A test may send to a closed stream: an event can be on its way already.
    addEventListener(_: string, listener: (event: unknown) => void) {
      (this as any).send = (...lines: any[]) => act(() => listener({ data: JSON.stringify(lines) }));
    }
    close() { this.closed = true; }
  };
  try { await work(streams); } finally { cleanup(); (globalThis as any).EventSource = before; }
}
const open = (streams: { closed: boolean }[]) => streams.filter((stream) => !stream.closed).length;

test("a line of the live tail leaves with the first answer that does not have it", () => tailing(async (streams) => {
  const { view, asked, shown } = await heldLogs();
  await asked[0].give({ items: [line(4)], next_before: 4 });
  fireEvent.click(view.getByLabelText("Live tail"));
  assert.match(streams[0].url, /after=4(&|$)/);
  streams[0].send(line(5));
  assert.deepEqual(shown(), ["line-4", "line-5"]);
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  assert.equal(open(streams), 0, "the tail waits for the answer");
  streams[0].send(line(6));
  assert.deepEqual(shown(), ["line-4", "line-5"], "and an event on its way is dropped");
  await asked[1].give({ items: [] });
  assert.deepEqual(shown(), []);
  assert.equal(open(streams), 1);
  assert.match(streams[1].url, /after=0(&|$)/, "what may still be read comes again");
  streams[1].send(line(6));
  assert.deepEqual(shown(), ["line-6"]);
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  await asked[2].give({ items: [], next_before: 7 });
  assert.match(streams[2].url, /after=7(&|$)/, "a page that was withheld as a whole is not read again");
}));

test("the live tail goes on after a passing fault and stops at a refusal", () => tailing(async (streams) => {
  const { view, asked, shown } = await heldLogs();
  fireEvent.click(view.getByLabelText("Live tail"));
  assert.equal(streams.length, 0, "it starts behind the first answer");
  await asked[0].give({ items: [line(4)] });
  assert.equal(open(streams), 1);
  streams[0].send(line(5));
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  await asked[1].give(refused("Bad gateway", 502));
  assert.deepEqual(shown(), ["line-4", "line-5"]);
  assert.match(streams[1].url, /after=5(&|$)/);
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  await asked[2].give(refused("You may not read these logs", 403));
  for (const stream of streams) stream.send(line(6));
  assert.deepEqual(shown(), []);
  assert.equal(open(streams), 0);
  assert.equal((view.getByLabelText("Live tail") as HTMLInputElement).checked, false);
  view.getByText("You may not read these logs");
  assert.equal(asked.length, 3, "nothing is asked for again on its own");
}));

test("a refusal of earlier lines stops the live tail too", () => tailing(async (streams) => {
  const { view, asked, shown } = await heldLogs();
  await asked[0].give({ items: [line(4)], next_before: 4 });
  fireEvent.click(view.getByLabelText("Live tail"));
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  assert.equal(open(streams), 1, "asking for them does not stop it");
  await asked[1].give(refused("You may not read these logs", 403));
  streams[0].send(line(5));
  assert.deepEqual(shown(), []);
  assert.equal(open(streams), 0);
}));

test("a refresh asked for before the live tail does not take its lines away", () => tailing(async (streams) => {
  const { view, asked, shown, again } = await heldLogs();
  await asked[0].give({ items: [line(4)] });
  again();
  fireEvent.click(view.getByLabelText("Live tail"));
  streams[0].send(line(5));
  await asked[1].give({ items: [line(4)] });
  assert.deepEqual(shown(), ["line-4", "line-5"]);
}));

test("of two requests for earlier lines only the last one asked counts", async () => {
  for (const order of [[3, 1], [1, 3]]) {
    const { view, asked, shown } = await heldLogs();
    await asked[0].give({ items: [line(11)], next_before: 11 });
    fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
    fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
    await asked[2].give(refused("Bad gateway", 502));
    fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
    assert.equal(asked.length, 4);
    for (const which of order) {
      await asked[which].give(which === 1 ? { items: [line(10)], next_before: 10 } : { items: [], next_before: 0 });
      assert.deepEqual(shown(), ["line-11"], `line 10 was withdrawn before the last request, answers ${order}`);
      const waiting = order[0] === 1 && which === 1;
      assert.equal(view.queryAllByRole("button", { name: "Load earlier lines" }).filter((button) => (button as HTMLButtonElement).disabled).length, waiting ? 1 : 0, "the page waits for the last request");
    }
    assert.equal(asked.length, 4, "an older request is not sent again");
    cleanup();
  }
});

test("lines stay on screen with the error when loading them again fails for a while", async () => {
  const { view, asked, shown } = await heldLogs();
  await asked[0].give({ items: [line(1)] });
  fireEvent.click(view.getByRole("button", { name: "Refresh logs" }));
  await asked[1].give(refused("Bad gateway", 502));
  view.getByText("Bad gateway");
  assert.deepEqual(shown(), ["line-1"]);
  fireEvent.click(view.getByRole("button", { name: "Retry" }));
  await asked[2].give({ items: [line(2), line(1)] });
  assert.deepEqual(shown(), ["line-1", "line-2"]);
  assert.equal(view.queryAllByText("Bad gateway").length, 0);
});
