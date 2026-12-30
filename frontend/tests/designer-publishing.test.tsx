import "./setup-dom";
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import React, { useState } from "react";
import { act, cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { DesignStudio } from "../features/designer/DesignStudio";
import { fromGraph, graphIdentity, graphPayload, type GraphDraft } from "../features/designer/graph";

Object.assign(globalThis, { FormData: window.FormData });
Object.assign(window.HTMLDialogElement.prototype, {
  showModal(this: HTMLDialogElement) { this.open = true; },
  close(this: HTMLDialogElement) { this.open = false; },
});
const originalFetch = globalThis.fetch;
const design: GraphDraft = {
  id: "d1", project_id: "p1", name: "Support", description: "", revision: 1,
  nodes: [
    { id: "input", kind: "input", name: "Question", x: 40, y: 100, config: {} },
    { id: "chat", kind: "model", name: "Chat", x: 300, y: 100, config: {} },
    { id: "output", kind: "output", name: "Reply", x: 600, y: 100, config: {} },
  ],
  edges: [{ from: "input", to: "chat" }, { from: "chat", to: "output" }],
};
type Reply = unknown | Promise<unknown>;
let routes: Record<string, (init?: RequestInit) => Reply>;
let calls: string[];
beforeEach(() => {
  calls = [];
  routes = {};
  globalThis.fetch = async (input, init) => {
    const key = `${init?.method || "GET"} ${String(input).split("?")[0]}`;
    calls.push(key);
    const value = await (routes[key]?.(init) ?? { items: [] });
    return value instanceof Response ? value : Response.json(value);
  };
});
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});
const base = "/api/v1/agent-designs/d1";
const counterLoads = () => calls.filter((call) => call.endsWith("/overview")).length;
function Studio({ initial = design }: { initial?: GraphDraft }) {
  const [draft, setDraft] = useState(initial);
  return (
    <>
      <button onClick={() => setDraft({ ...draft, revision: draft.revision + 1 })}>Save next revision</button>
      <output data-testid="draft">{JSON.stringify(draft.output ?? null)}</output>
      <DesignStudio draft={draft} dirty={false} writable validation={null} onValidate={async () => {}}
        onIssueNode={() => {}} onSettingsChange={() => {}} onNodeStatus={() => {}}
        onOutputChange={(output) => setDraft({ ...draft, output })} />
    </>
  );
}
type View = ReturnType<typeof render>;
const tab = (view: View, name: string) => fireEvent.click(view.getByRole("tab", { name }));
function send(view: View, text = "Hello") {
  const input = view.getByRole("textbox", { name: "Message" });
  fireEvent.change(input, { target: { value: text } });
  fireEvent.submit(input.closest("form")!);
}
const finishedRun = (output: string, extra = {}) => {
  routes[`POST ${base}/runs`] = () => ({ id: "r1", ...extra });
  routes[`GET ${base}/runs/r1/events`] = () => ({ events: [{ type: "run.completed", seq: 1, output, duration_ms: 5 }], done: true });
};

test("a run that finishes leaves an open deployment confirmation open until it is answered", async () => {
  let finish!: () => void;
  const waiting = new Promise<void>((resolve) => { finish = resolve; });
  finishedRun("Done");
  const events = routes[`GET ${base}/runs/r1/events`];
  routes[`GET ${base}/runs/r1/events`] = async () => { await waiting; return events(); };
  routes[`GET ${base}/versions`] = () => ({ items: [{ id: "v1", version: 1, evaluation: { passed: true }, created_at: "2026-12-26T00:00:00Z" }] });
  const view = render(<Studio />);
  send(view);
  await view.findByText("Working…");
  tab(view, "Versions");
  fireEvent.click(await view.findByRole("button", { name: "Deploy" }));
  await view.findByRole("dialog", { name: "Deploy version 1?" });
  await act(async () => finish());
  await view.findByText("Succeeded in 5 ms.");
  await waitFor(() => assert.ok(calls.filter((call) => call.endsWith("/evaluations")).length > 1));
  assert.ok(view.getByRole("dialog", { name: "Deploy version 1?" }));
  assert.ok(!calls.some((call) => call.endsWith("/deploy")));
  const loads = counterLoads();
  fireEvent.click(view.getByRole("button", { name: "Confirm deployment" }));
  await view.findByText(/Deployment requested/);
  await waitFor(() => assert.ok(counterLoads() > loads, "the counters were not refreshed"));
  assert.ok(!view.queryByRole("dialog"));
  assert.equal(calls.filter((call) => call === "POST /api/v1/agent-versions/v1/deploy").length, 1);
});

test("the deployment blocker shows before the design is saved", async () => {
  routes["GET /api/v1/agent-designs/overview"] = () => ({ designs: 0, deployment_blocker: "Deployment requires a Kubernetes managed agent runtime." });
  const view = render(<Studio initial={{ ...design, id: undefined, revision: 0 }} />);
  assert.match((await view.findByRole("note")).textContent || "", /Kubernetes/);
  assert.ok(!calls.some((call) => call.endsWith("/versions")));
});

test("publishing offers only evaluations of the saved design and says when nothing new was published", async () => {
  const evaluation = { status: "completed", passed: true, pass_rate: 1, created_at: "2026-12-26T00:00:00Z" };
  let evaluations: unknown[] = [{ ...evaluation, id: "age-old", covers_current: false }];
  const versions = [{ id: "v1", version: 1, created_at: "2026-12-26T00:00:00Z" }];
  const sent: any[] = [];
  routes[`GET ${base}/evaluations`] = () => ({ items: evaluations });
  routes[`GET ${base}/versions`] = () => ({ items: versions });
  routes[`POST ${base}/publish`] = (init) => {
    const body = JSON.parse(String(init?.body));
    sent.push(body);
    if (!body.evaluation_id) return versions[0];
    versions.unshift({ id: "v2", version: 2, created_at: "2026-12-27T00:00:00Z", evaluation: { passed: true } } as any);
    return versions[0];
  };
  const view = render(<Studio />);
  tab(view, "Versions");
  await view.findByText(/tested a different design/);
  const choice = () => view.getByRole("combobox", { name: /^Passing evaluation/ }) as HTMLSelectElement;
  assert.deepEqual([...choice().options].map((option) => option.value), [""]);
  fireEvent.click(view.getByRole("button", { name: "Publish version" }));
  await view.findByText("Nothing new to publish. This design is already version 1.");
  assert.ok(!view.queryByText("Saved."));

  evaluations = [{ ...evaluation, id: "age-new", covers_current: true }, ...evaluations];
  fireEvent.click(view.getByRole("button", { name: "Save next revision" }));
  await waitFor(() => assert.equal(choice().value, "age-new"));
  assert.match(choice().selectedOptions[0].textContent || "", /^100% passed on /);
  const loads = counterLoads();
  fireEvent.click(view.getByRole("button", { name: "Publish version" }));
  await view.findByText("Published v2.");
  await waitFor(() => assert.ok(counterLoads() > loads, "the counters were not refreshed"));
  assert.deepEqual(sent.map((body) => [body.revision, body.evaluation_id]), [[1, ""], [2, "age-new"]]);
});

test("versions show a readable date and a short hash", async () => {
  const hash = "a1b2c3d4e5f6".padEnd(64, "0"), created = "2026-12-26T10:00:00Z";
  routes[`GET ${base}/versions`] = () => ({ items: [{ id: "v1", version: 1, created_at: created, content_sha256: hash }] });
  const view = render(<Studio />);
  tab(view, "Versions");
  const cells = within((await view.findByText("a1b2c3d4e5f6")).closest("tr")!).getAllByRole("cell").slice(0, -1).map((cell) => cell.textContent);
  assert.ok(cells.includes(new Date(created).toLocaleString()));
  assert.ok(!cells.includes(created) && !cells.includes(hash));
});

test("Run version selects the version and shows the graph that version runs", async () => {
  routes[`GET ${base}/versions`] = () => ({ items: [{ id: "v1", version: 1, created_at: "2026-12-26T00:00:00Z" }] });
  routes["GET /api/v1/agent-versions/v1"] = () => ({ graph: { nodes: [{ id: "input", kind: "input", name: "Old question", x: 0, y: 0 }], edges: [] } });
  routes["POST /api/v1/agent-versions/v1/runs"] = () => ({ id: "r1" });
  finishedRun("Done");
  const view = render(<Studio />);
  tab(view, "Versions");
  fireEvent.click(await view.findByRole("button", { name: "Run version" }));
  assert.equal((view.getByRole("combobox", { name: "Run target" }) as HTMLSelectElement).value, "v1");
  send(view);
  await view.findByText("Succeeded in 5 ms.");
  assert.ok(calls.includes("POST /api/v1/agent-versions/v1/runs"));
  assert.match(view.container.querySelector('[data-run-node="input"]')?.textContent || "", /Old question/);
  assert.ok(!view.container.querySelector('[data-run-node="chat"]'));
});

test("a reply that breaks the required format is reported as an error, not as success", async () => {
  const issue = "The agent replied, but the reply is not the required JSON object.";
  finishedRun("Amina", { output_requirement: { format: "json" } });
  routes[`GET ${base}/runs/r1`] = () => ({ id: "r1", status: "failed", error: issue });
  const view = render(<Studio />);
  send(view);
  assert.equal((await view.findByRole("alert")).textContent, issue);
  assert.ok(view.getByText("Amina"));
  assert.ok(!view.queryByText(/Succeeded/));

  routes[`GET ${base}/runs/r1`] = () => ({ id: "r1", status: "succeeded" });
  await waitFor(() => assert.equal((view.getByRole("textbox", { name: "Message" }) as HTMLTextAreaElement).disabled, false));
  send(view);
  await view.findByText("Succeeded in 5 ms.");
  assert.ok(!view.queryByRole("alert"));

  routes[`GET ${base}/runs/r1`] = () => new Response("{}", { status: 500 });
  await waitFor(() => assert.equal((view.getByRole("textbox", { name: "Message" }) as HTMLTextAreaElement).disabled, false));
  send(view);
  assert.match((await view.findByRole("alert")).textContent || "", /format check could not be read/);
  assert.ok(!view.queryByText(/Succeeded/));
});

test("the required reply format is edited in settings and travels with the graph", () => {
  const view = render(<Studio />);
  tab(view, "Settings");
  const rule = () => JSON.parse(view.getByTestId("draft").textContent!);
  fireEvent.change(view.getByRole("combobox", { name: /Required reply format/ }), { target: { value: "json" } });
  const keys = view.getByRole("textbox", { name: /Required JSON keys/ }) as HTMLInputElement;
  // One key at a time: a comma must stay while the next name is typed.
  for (const text of ["name", "name,", "name, action"]) {
    fireEvent.change(keys, { target: { value: text } });
    assert.equal(keys.value, text);
  }
  assert.deepEqual(rule(), { format: "json", required_keys: ["name", "action"] });
  fireEvent.change(view.getByRole("combobox", { name: /Required reply format/ }), { target: { value: "" } });
  assert.equal(rule(), null);

  const output = { format: "json" as const, required_keys: ["name"] };
  assert.deepEqual(graphPayload({ ...design, output }).output, output);
  assert.ok(!("output" in graphPayload(design)));
  assert.deepEqual(fromGraph({ nodes: [], edges: [], output }, "p1").output, output);
});

test("test case lists accept a second entry", async () => {
  routes[`GET ${base}/fixtures`] = () => ({ revision: 1, cases: [{ id: "one", input: "Hi", expected: {} }] });
  const view = render(<Studio />);
  tab(view, "Tests");
  const contains = await view.findByLabelText("Contains") as HTMLInputElement;
  fireEvent.change(contains, { target: { value: "refund," } });
  assert.equal(contains.value, "refund,");
});

test("a list keeps what is typed in the moment it appears", async () => {
  routes[`GET ${base}/fixtures`] = () => ({ revision: 1, cases: [{ id: "one", input: "Hi", expected: {} }] });
  const view = render(<Studio />);
  let contains: HTMLInputElement | undefined;
  // Runs right after the field is in the page, before React runs its effects.
  const watch = new window.MutationObserver(() => {
    if (contains || !(contains = view.queryByLabelText("Contains") as HTMLInputElement || undefined)) return;
    fireEvent.change(contains, { target: { value: "refund," } });
  });
  watch.observe(view.container, { childList: true, subtree: true });
  tab(view, "Tests");
  await view.findByLabelText("Contains");
  await new Promise((resolve) => setTimeout(resolve, 50));
  watch.disconnect();
  assert.equal(contains?.value, "refund,");
});

test("a prompt that asks for JSON without a required format says replies are not checked", () => {
  const nodes = [...design.nodes, { id: "prompt", kind: "prompt", name: "Prompt", x: 0, y: 0, config: { template: "Reply with only a JSON object." } }];
  const view = render(<Studio initial={{ ...design, nodes }} />);
  assert.ok(view.getByText(/replies are not checked/));
  view.unmount();
  assert.ok(!render(<Studio initial={{ ...design, nodes, output: { format: "json" } }} />).queryByText(/replies are not checked/));
});

test("validation shows its findings without an unexplained hash", () => {
  const content_sha256 = "b".repeat(64);
  const view = render(<DesignStudio draft={design} dirty={false} writable onValidate={async () => {}} onIssueNode={() => {}}
    onSettingsChange={() => {}} onOutputChange={() => {}} onNodeStatus={() => {}}
    validation={{ runnable: false, content_sha256, issues: [{ severity: "error", message: "Search knowledge needs a knowledge base.", node_id: "retrieve" }] }} />);
  tab(view, "Validation");
  assert.ok(view.getByText(/Search knowledge needs a knowledge base/));
  assert.ok(!view.container.textContent?.includes(content_sha256));
});

test("a failed run shows one outcome and updates the counters", async () => {
  let runs = 0, designs = 1;
  routes["GET /api/v1/agent-designs/overview"] = () => ({ designs, runs });
  finishedRun("");
  routes[`GET ${base}/runs/r1/events`] = () => {
    runs = 1;
    return { events: [{ type: "run.failed", seq: 1, error: { message: "The agent designer runner is unavailable." } }], done: true };
  };
  const view = render(<Studio />);
  const counter = (label: string) => within(view.container.querySelector<HTMLElement>("#design-kpis")!).getByText(label).nextElementSibling?.textContent;
  await waitFor(() => assert.equal(counter("Runs"), "0"));
  send(view);
  assert.match((await view.findByRole("alert")).textContent || "", /runner is unavailable/);
  assert.ok(!view.queryByText("Saved."));
  await waitFor(() => assert.equal(counter("Runs"), "1"));
  designs = 2;
  fireEvent.click(view.getByRole("button", { name: "Save next revision" }));
  await waitFor(() => assert.equal(counter("Designs"), "2"));
});

test("a finished evaluation updates the counters", async () => {
  routes[`GET ${base}/fixtures`] = () => ({ revision: 1, cases: [{ id: "one", input: "Hi", expected: {} }] });
  routes[`POST ${base}/evaluations`] = () => ({ id: "e1", status: "running" });
  routes["GET /api/v1/agent-evaluations/e1"] = () => ({ id: "e1", status: "completed", passed: true, pass_rate: 1 });
  const view = render(<Studio />);
  tab(view, "Evaluations");
  const button = await view.findByRole("button", { name: "Run evaluation" });
  const loads = counterLoads();
  fireEvent.submit(button.closest("form")!);
  await view.findByText("Evaluation started.");
  await view.findByText("Evaluation completed: passed quality gate.", {}, { timeout: 3000 });
  assert.equal(view.queryByText("Evaluation started."), null, "the page still says that it started");
  await waitFor(() => assert.ok(counterLoads() > loads, "the counters were not refreshed"));
});

test("an evaluation that stopped says so, and the list shows its state as a badge", async () => {
  let status = "running";
  routes[`GET ${base}/fixtures`] = () => ({ revision: 1, cases: [{ id: "one", input: "Hi", expected: {} }] });
  routes[`GET ${base}/evaluations`] = () => ({ items: [{ id: "e1", status }] });
  routes[`POST ${base}/evaluations`] = () => ({ id: "e1", status: "running" });
  routes["GET /api/v1/agent-evaluations/e1"] = () => ({ id: "e1", status: status = "failed", error: "The gateway restarted." });
  const view = render(<Studio />);
  tab(view, "Evaluations");
  fireEvent.submit((await view.findByRole("button", { name: "Run evaluation" })).closest("form")!);
  await view.findByText("Evaluation failed. The gateway restarted.", {}, { timeout: 3000 });
  assert.equal(view.queryByText("Evaluation started."), null);
  await waitFor(() => assert.equal(view.getByRole("checkbox", { name: "Compare evaluation e1" }).closest("tr")!.querySelector(".status")?.textContent, "failed"));
});

test("an evaluation without one reply in the required format says why it failed", async () => {
  const reason = "No reply had the required reply format, so this evaluation cannot pass at any quality gate.";
  routes[`GET ${base}/fixtures`] = () => ({ revision: 1, cases: [{ id: "one", input: "Hi", expected: {} }] });
  routes[`POST ${base}/evaluations`] = () => ({ id: "e1", status: "running" });
  routes["GET /api/v1/agent-evaluations/e1"] = () => ({ id: "e1", status: "completed", passed: false, gate: 0, pass_rate: 0, error: reason });
  const view = render(<Studio />);
  tab(view, "Evaluations");
  const button = await view.findByRole("button", { name: "Run evaluation" });
  fireEvent.submit(button.closest("form")!);
  await view.findByText(`Evaluation completed: failed quality gate. ${reason}`, {}, { timeout: 3000 });
  assert.ok(view.getByText(reason), "the open evaluation must show the reason too");
});

test("publishing does not claim a new version when the list of versions could not be read", async () => {
  routes[`GET ${base}/versions`] = () => Response.json({ error: "versions_unavailable", message: "The published versions of this design could not be read. Try again." }, { status: 503 });
  routes[`POST ${base}/publish`] = () => ({ id: "v1", version: 1 });
  const view = render(<Studio />);
  tab(view, "Versions");
  await view.findByText(/could not be read/);
  fireEvent.click(view.getByRole("button", { name: "Publish version" }));
  await view.findByText("This design is published as version 1.");
});

test("the deployment confirmation says that running agents are not replaced", async () => {
  routes[`GET ${base}/versions`] = () => ({ items: [{ id: "v1", version: 1, evaluation: { passed: true }, created_at: "2026-12-26T00:00:00Z" }] });
  const view = render(<Studio />);
  tab(view, "Versions");
  fireEvent.click(await view.findByRole("button", { name: "Deploy" }));
  assert.match((await view.findByRole("dialog")).textContent || "", /new agent with its own ID.*does not replace/);
});

test("a playground run shows its own graph with live node states beside the conversation", async () => {
  let ended = false;
  routes["GET /api/v1/agent-designs"] = () => ({ items: [design] });
  routes["GET /api/v1/agent-designs/components"] = () => ({ components: [] });
  routes[`POST ${base}/runs`] = () => ({ id: "r1" });
  routes[`GET ${base}/runs/r1/events`] = () => ended
    ? { events: [{ type: "run.completed", seq: 3, output: "Hi" }], done: true }
    : { events: [{ type: "node.completed", seq: 1, node_id: "input" }, { type: "node.started", seq: 2, node_id: "chat" }], done: false };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={() => {}} />);
  await waitFor(() => assert.ok(view.container.querySelector('[data-design-node="chat"]'), "the design is not on the canvas"));
  assert.ok(!view.container.querySelector("[data-run-node]"));
  send(view);
  const state = (id: string) => view.container.querySelector(`[data-run-node="${id}"] .execution-node-status`)?.textContent;
  await waitFor(() => assert.equal(state("chat"), "running"));
  assert.equal(state("input"), "succeeded");
  const live = view.container.querySelector(".playground-live")!;
  assert.ok(live.querySelector("#design-chat-log") && live.querySelector('[data-run-node="chat"]'));
  ended = true;
  await view.findByText("Succeeded.", {}, { timeout: 3000 });
});

test("the save message uses a row that is always there with room for one line", async () => {
  routes["GET /api/v1/agent-designs"] = () => ({ items: [design] });
  routes["GET /api/v1/agent-designs/components"] = () => ({ components: [] });
  routes[`PUT ${base}`] = () => ({ ...design, revision: 2 });
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={() => {}} />);
  await waitFor(() => assert.equal(view.container.querySelector("#design-revision")?.textContent, "Revision 1"));
  const row = view.container.querySelector("#design-revision")!.parentElement!;
  assert.equal(row.className, "designer-status");
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  assert.ok(row.contains(await view.findByText("Saved revision 2.")));
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  const height = Number(css.match(/\.designer-status \{[^}]*min-height: (\d+)px/)?.[1]);
  // One line of 15px text at 1.55, 8px of padding above and below, two borders.
  assert.ok(height >= 15 * 1.55 + 16 + 2, `the row is ${height}px`);
});

// An answer that arrives after another design was opened changes nothing there.
const other = "/api/v1/agent-designs/d2";
const studio = (id: string) => (
  <DesignStudio draft={{ ...design, id }} dirty={false} writable validation={null} onValidate={async () => {}}
    onIssueNode={() => {}} onSettingsChange={() => {}} onNodeStatus={() => {}} onOutputChange={() => {}} />
);
function late(route: string) {
  let answer!: (value: unknown) => void;
  const reply = new Promise((resolve) => { answer = resolve; });
  routes[route] = () => reply;
  return {
    asked: () => waitFor(() => assert.equal(calls.includes(route), true, `${route} was not sent`)),
    answer: (value: unknown) => act(async () => answer(value)),
  };
}

test("a run that starts late does not appear in the design opened meanwhile", async () => {
  const run = late(`POST ${base}/runs`);
  const view = render(studio("d1"));
  send(view, "For the first design");
  await run.asked();
  view.rerender(studio("d2"));
  await run.answer({ id: "r1" });
  assert.equal(view.queryAllByText("Working…").length, 0, "the run of the first design started in the second");
  assert.equal(view.queryAllByText("For the first design").length, 0);
  assert.deepEqual(calls.filter((call) => call.startsWith(`GET ${other}/runs/`)), []);
});

test("no run is started for a design that was left while its version loaded", async () => {
  routes[`GET ${base}/versions`] = () => ({ items: [{ id: "v1", version: 1, created_at: "2026-12-26T00:00:00Z" }] });
  const version = late("GET /api/v1/agent-versions/v1");
  const view = render(studio("d1"));
  tab(view, "Versions");
  fireEvent.click(await view.findByRole("button", { name: "Run version" }));
  send(view);
  await version.asked();
  view.rerender(studio("d2"));
  await version.answer({ graph: design });
  assert.deepEqual(calls.filter((call) => call.startsWith("POST")), []);
});

test("test cases saved late do not replace those of the design opened meanwhile", async () => {
  const cases = (id: string, revision = 1) => ({ revision, cases: [{ id, input: "Hello", expected: {} }] });
  routes[`GET ${base}/fixtures`] = () => cases("of-d1");
  routes[`GET ${other}/fixtures`] = () => cases("of-d2");
  const saved = late(`PUT ${base}/fixtures`);
  const view = render(studio("d1"));
  tab(view, "Tests");
  await view.findByDisplayValue("of-d1");
  fireEvent.click(view.getByRole("button", { name: "Save test cases" }));
  await saved.asked();
  view.rerender(studio("d2"));
  await view.findByDisplayValue("of-d2");
  await saved.answer(cases("of-d1", 2));
  assert.equal(view.queryAllByDisplayValue("of-d1").length, 0, "the cases of the first design replaced those of the second");
  assert.equal(view.queryAllByText("Test cases saved.").length, 0);
});

test("an evaluation that starts late does not open in the design opened meanwhile", async () => {
  const evaluation = late(`POST ${base}/evaluations`);
  const view = render(studio("d1"));
  tab(view, "Evaluations");
  fireEvent.click(view.getByRole("button", { name: "Run evaluation" }));
  await evaluation.asked();
  view.rerender(studio("d2"));
  await evaluation.answer({ id: "e1", status: "running", cases: [] });
  assert.equal(view.queryAllByText(/e1/).length, 0, "the evaluation of the first design opened in the second");
});

test("a validation answers only for the design it was asked about", async () => {
  routes["GET /api/v1/agent-designs"] = () => ({ items: [design, { ...design, id: "d2", name: "Sales" }] });
  routes["GET /api/v1/agent-designs/components"] = () => ({ components: [] });
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={() => {}} />);
  const list = view.container.querySelector<HTMLSelectElement>("#design-list")!;
  const shown = (id: string) => waitFor(() => assert.equal(list.value, id));
  const choose = async (id: string) => {
    fireEvent.change(list, { target: { value: id } });
    await shown(id);
  };
  const ask = async () => {
    calls = [];
    const answer = late(`POST ${base}/validate`);
    fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
    await answer.asked();
    return answer;
  };
  const finding = { runnable: false, issues: [{ severity: "error", code: "x", message: "Chat has no model." }] };
  await shown("d1");
  tab(view, "Validation");

  const success = await ask();
  await choose("d2");
  await success.answer(finding);
  assert.equal(view.queryAllByText(/Chat has no model/).length, 0, "the findings of the first design appeared in the second");

  await choose("d1");
  const refusal = await ask();
  await choose("d2");
  await refusal.answer(Response.json({ error: "validation_error", message: "The first design is invalid.", issues: finding.issues }, { status: 422 }));
  assert.equal(view.queryAllByText(/Chat has no model|The first design is invalid/).length, 0, "the refusal of the first design appeared in the second");

  // The answer that was asked for last stays, whichever comes last.
  await choose("d1");
  const earlier = await ask();
  const later = late(`POST ${base}/validate`);
  fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
  await later.asked();
  await later.answer({ runnable: true, issues: [] });
  await view.findAllByText("Runnable");
  await earlier.answer(finding);
  assert.equal(view.queryAllByText(/Chat has no model/).length, 0, "an earlier validation replaced a later one");

  // Reading the same revision again does not lose the answer.
  await choose("d2");
  await choose("d1");
  const refreshed = await ask();
  await act(async () => { window.dispatchEvent(new window.Event("kionga:refresh")); });
  await waitFor(() => assert.equal(calls.includes("GET /api/v1/agent-designs"), true));
  await refreshed.answer(finding);
  await view.findAllByText(/Chat has no model/);

  // Saving what is being checked does not lose the answer either. One about a
  // graph that was corrected since, saved or not, is not shown.
  // The gateway completes what it saves: default ports, settings and model.
  const completed = {
    settings: { max_steps: 50, timeout_seconds: 60, max_tokens: 50000 },
  };
  const save = async (revision: number, nodes: any[] = design.nodes) => {
    let saved: any;
    routes[`PUT ${base}`] = (init) => {
      const { edges } = JSON.parse(String(init!.body));
      const ids = new Set(nodes.map((node) => node.id));
      assert.ok(edges.every((edge: any) => ids.has(edge.from) && ids.has(edge.to)), "a connection to a removed node was sent");
      saved = { ...design, ...completed, revision, nodes, edges: edges.map((edge: any) => ({ to_port: "in", from_port: "out", to: edge.to, from: edge.from })) };
      return saved;
    };
    routes["GET /api/v1/agent-designs"] = () => ({ items: [saved, { ...design, id: "d2", name: "Sales" }] });
    fireEvent.click(view.getByRole("button", { name: "Save revision" }));
    await view.findByText(`Saved revision ${revision}.`);
  };
  const about = (message: string) => ({ runnable: false, issues: [{ severity: "error", code: "x", message }] });
  const chat = (config: Record<string, string>) => design.nodes.map((node) => (node.id === "chat" ? { ...node, config } : node));
  const same = await ask();
  await save(2, chat({ model: "llm" }));
  await same.answer(about("The reply is not connected."));
  await view.findAllByText(/The reply is not connected/);
  const old = "The graph changed after this validation. Validate it again.";
  assert.ok(!view.queryByText(old), "a save without an edit made the findings old");
  await save(3, chat({ model: "llm" }));
  assert.ok(!view.queryByText(old), "a second save made the findings old");

  const removeChat = () => {
    fireEvent.click(view.container.querySelector('[data-design-select="chat"]')!);
    fireEvent.click(view.getByRole("button", { name: "Remove node" }));
  };
  const edited = await ask();
  removeChat();
  await edited.answer(about("This was corrected."));
  assert.equal(view.queryAllByText(/This was corrected/).length, 0, "findings about a graph from before an edit appeared");
  await view.findByText(/The graph changed while it was being checked/);

  // A new validation takes that message away. Its findings are marked once the graph is edited.
  const fresh = await ask();
  assert.ok(!view.queryByText(/The graph changed while it was being checked/), "an old message is still shown");
  await fresh.answer(about("The answer has no source."));
  await view.findAllByText(/The answer has no source/);
  assert.ok(!view.queryByText(old), "an old message is still shown");
  fireEvent.click(view.getByRole("button", { name: "Undo" }));
  await view.findByText(old);

  const replaced = await ask();
  removeChat();
  await save(4, design.nodes.filter((node) => node.id !== "chat"));
  await replaced.answer(about("The model is missing."));
  assert.equal(view.queryAllByText(/The model is missing/).length, 0, "findings about a replaced graph appeared");
  assert.match(view.container.textContent!, /2 nodes, 0 connections /);

  // The message is about this design, so it goes away with it.
  await view.findByText(/The graph changed while it was being checked/);
  await choose("d2");
  assert.ok(!view.queryByText(/The graph changed while it was being checked/), "the message about the first design is still shown");
});

test("only what a save returned counts as the graph that was sent", () => {
  const graph = (config: Record<string, string>, more = {}) =>
    ({ ...design, nodes: [{ id: "chat", kind: "model", name: "Chat", x: 0, y: 10, config }], ...more }) as GraphDraft;
  const graphs = graphIdentity();
  const sent = graph({}), stored = graph({ model: "llm" }, { settings: { max_steps: 50, timeout_seconds: 60, max_tokens: 50000 } });
  assert.notEqual(graphs.of(stored), graphs.of(sent), "nothing was saved yet");
  graphs.saved(sent, stored);
  assert.equal(graphs.of(stored), graphs.of(sent));
  // Saving what came back, once more, is still the first graph.
  const again = graph({ model: "llm" }, { settings: { max_steps: 50, timeout_seconds: 60, max_tokens: 50000 }, edges: [] });
  graphs.saved(stored, again);
  assert.equal(graphs.of(again), graphs.of(sent));
  // A setting without a value is still a setting that validation reports.
  assert.notEqual(graphs.of(graph({ obsolete: "" })), graphs.of(sent));
  assert.notEqual(graphs.of(graph({ model: "m1" })), graphs.of(sent));
  // The name is no part of what validation checks.
  assert.equal(graphs.of(graph({}, { name: "Other" })), graphs.of(sent));
});

test("findings from before an edit say so", () => {
  const studio = (validated: boolean) => <DesignStudio draft={design as any} dirty={false} writable validation={{ runnable: false, issues: [{ severity: "error", message: "Chat has no model." }] }} validated={validated}
    onValidate={async () => {}} onIssueNode={() => {}} onSettingsChange={() => {}} onOutputChange={() => {}} nodeStatus={{}} onNodeStatus={() => {}} />;
  const view = render(studio(true));
  tab(view, "Validation");
  assert.ok(view.getByText("Not runnable"));
  assert.equal(view.queryByText("Found before the change:"), null);
  view.rerender(studio(false));
  assert.ok(view.getByText("The graph changed after this validation. Validate it again."));
  assert.ok(view.getByText("Found before the change:") && view.getByText(/Chat has no model/));
  assert.equal(view.queryByText(/unnable$/), null);
});
