import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { act, cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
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
  view.rerender(at("r2"));
  const nothing = () => assert.equal(view.queryAllByText(/commit-of-r1|run-r1/).length + view.queryAllByRole("button", { name: "Cancel run", hidden: true }).length, 0);
  nothing();
  first.asked[1](run("r1"));
  await settle();
  nothing();
  history.replaceState(null, "", "/console");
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
