import "./setup-dom";
import { readFileSync } from "node:fs";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { DesignStudio } from "../features/designer/DesignStudio";
import { AgentOperations, AgentsView } from "../features/agents/AgentsView";
import { cost, duration } from "../lib/measures";

Object.assign(globalThis, { FormData: window.FormData });
const originalFetch = globalThis.fetch;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});
const identity: any = { subject: "admin", roles: ["admin"], services: [], mode: "local", provisioned: true, permissions: { agents_write: true } };
const overview = { designs: 4, versions: 2, deployments: 0, runs: 4, success_rate: 1, p95_latency_ms: 25998, cost_usd: 0 };
function answers(extra: Record<string, unknown> = {}) {
  const found: Record<string, unknown> = {
    "/api/v1/agent-designs/overview": overview,
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project" }] },
    ...extra,
  };
  globalThis.fetch = async (input) => Response.json(found[String(input).split("?")[0]] ?? { items: [] });
}

test("a duration reads in the unit that suits it", () => {
  for (const [milliseconds, text] of [
    [0, "0 ms"], [4.52, "4.5 ms"], [9.97, "10 ms"], [640, "640 ms"], [999.4, "999 ms"], [999.6, "1 s"], [1240, "1.2 s"], [25998, "26 s"],
    [59940, "59.9 s"], [59960, "1 min"], [125000, "2 min 5 s"], [3599600, "1 h"], [3900000, "1 h 5 min"],
    [null, "Not measured"], [undefined, "Not measured"], [-1, "Not measured"], [NaN, "Not measured"],
  ] as const) assert.equal(duration(milliseconds), text, String(milliseconds));
});

test("a cost has its currency, and 0 is no measurement", () => {
  for (const [usd, text] of [
    [0, "Not measured"], [undefined, "Not measured"], [null, "Not measured"], [0.00004, "Under $0.0001"], [0.0042, "$0.0042"], [0.5, "$0.5000"], [12.345, "$12.35"],
  ] as const) assert.equal(cost(usd), text, String(usd));
});

const kpis = (view: ReturnType<typeof render>) =>
  Object.fromEntries([...view.container.querySelectorAll("#design-kpis > div")].map((item) => [item.querySelector("dt")!.textContent, item.querySelector("dd")!.textContent]));
test("the counters carry their units in the value", async () => {
  answers();
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="" onNavigate={() => {}} />);
  await waitFor(() => assert.deepEqual(kpis(view), {
    Designs: "4", "Published versions": "2", Deployments: "0", Runs: "4", "Success rate": "100%", "P95 latency": "26 s", "Measured cost": "Not measured",
  }));
  cleanup();
  answers({ "/api/v1/agent-designs/overview": { ...overview, runs: 0, success_rate: null, p95_latency_ms: null, cost_usd: 0.0123 } });
  const none = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="" onNavigate={() => {}} />);
  await waitFor(() => assert.equal(kpis(none).Runs, "0"));
  assert.equal(kpis(none)["P95 latency"], "Not measured");
  assert.equal(kpis(none)["Success rate"], "Not measured");
  assert.equal(kpis(none)["Measured cost"], "$0.0123");
});

test("the seven counters fill every line at every width", () => {
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  assert.match(css, /#design-kpis \{ display: grid; grid-template-columns: repeat\(7,/);
  // Three of four columns, then four of three columns, of twelve.
  assert.match(css, /max-width: 1280px\) \{ #design-kpis \{ grid-template-columns: repeat\(12,[^}]*\} #design-kpis > div \{ grid-column: span 3; \} #design-kpis > div:nth-child\(-n\+3\) \{ grid-column: span 4; \} \}/);
  // One across, then three pairs.
  assert.match(css, /max-width: 640px\) \{ #design-kpis \{ grid-template-columns: repeat\(2,[^}]*\} #design-kpis > div:nth-child\(n\) \{ grid-column: auto; \} #design-kpis > div:first-child \{ grid-column: 1 \/ -1; \} \}/);
});

test("the graph summary keeps the state, the size and the problem apart", async () => {
  // With two projects none is chosen in advance.
  answers({ "/api/v1/project-options": { items: [{ id: "p1", name: "Project" }, { id: "p2", name: "Other" }] } });
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="" resource="" onNavigate={() => {}} />);
  const parts = () => [...view.container.querySelectorAll("#design-graph-summary > *")].map((part) => part.textContent);
  const start = await view.findByRole("button", { name: "Add input and output" });
  assert.deepEqual(parts(), ["Cannot be saved yet", "0 nodes, 0 connections", "Choose a project."]);
  assert.ok(view.container.querySelector("#design-graph-summary")!.matches('[role="status"]:has(> strong.blocked)'));
  fireEvent.click(start);
  assert.deepEqual(parts(), ["Cannot be saved yet", "2 nodes, 1 connection", "Choose a project."]);
  cleanup();
  const chosen = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="" onNavigate={() => {}} />);
  await waitFor(() => assert.equal(chosen.container.querySelector("#design-graph-summary > strong")?.textContent, "Can be saved"));
  assert.equal(chosen.container.querySelectorAll("#design-graph-summary > .blocked").length, 0);
});

test("evaluations show latency, cost and judge scores in words", async () => {
  answers({
    "/api/v1/agent-designs/d1/evaluations": { items: [
      { id: "e1", status: "completed", passed: true, gate: 0.8, pass_rate: 1, p95_latency_ms: 1240, cost_usd: 0, judge_scores: { accuracy: 0.9, tone: 1 }, failure_reasons: { not_equal: 2, run_failed: 1 } },
      { id: "e2", status: "completed", passed: true, gate: 0.8, pass_rate: 1, p95_latency_ms: 640, cost_usd: 0.0042 },
      { id: "e3", status: "completed", passed: false, gate: 0.667, pass_rate: 2 / 3 },
      { id: "e4", status: "completed", passed: true, gate: 0.29, pass_rate: 0.29 },
      { id: "e5", status: "completed", passed: false, gate: 0.8000000000001, pass_rate: 0.8 },
      { id: "e6", status: "completed", passed: true, gate: 0.57, pass_rate: 0.6 },
      { id: "e7", status: "completed", passed: true, gate: 1e-7, pass_rate: 0.6 },
      { id: "e8", status: "completed", passed: false, gate: 0.35000000000000003, pass_rate: 7 / 20 },
      { id: "e9", status: "completed", passed: true, gate: 0, pass_rate: 0.6 },
      { id: "e10", status: "completed", passed: true, gate: 1, pass_rate: 1 },
      { id: "e11", status: "completed", passed: true, gate: 0.005, pass_rate: 0.6 },
    ] },
  });
  const design: any = { id: "d1", project_id: "p1", name: "Support", description: "", revision: 1, nodes: [], edges: [] };
  const view = render(<DesignStudio draft={design} dirty={false} writable onValidate={async () => {}} onIssueNode={() => {}}
    onSettingsChange={() => {}} onOutputChange={() => {}} onNodeStatus={() => {}} validation={null} />);
  fireEvent.click(view.getByRole("tab", { name: "Evaluations" }));
  await view.findByText("1.2 s");
  const text = view.container.textContent!;
  for (const part of ["accuracy 0.9, tone 1", "not equal: 2, run failed: 1", "None", "Not judged", "640 ms", "$0.0042", "Not measured"]) assert.ok(text.includes(part), part);
  assert.ok(!text.includes("{"), "no raw record is shown");
  for (const part of ["66.6%", "66.7% failed", "29%", "29% passed", "80%", "80.00000000001% failed", "57% passed", "0.00001% passed", "35%", "35.000000000000003% failed", "0% passed", "100% passed", "0.5% passed"]) view.getByRole("cell", { name: part });
});

const DESIGN: any = { id: "d1", project_id: "p1", name: "Support", description: "", revision: 1, nodes: [], edges: [] };
const studio = () => render(<DesignStudio draft={DESIGN} dirty={false} writable onValidate={async () => {}} onIssueNode={() => {}}
  onSettingsChange={() => {}} onOutputChange={() => {}} onNodeStatus={() => {}} validation={null} />);

test("an evaluation that still runs has no verdict and no measurements of 0", async () => {
  const running = { status: "running", passed: false, gate: 0.8, pass_rate: 0, p95_latency_ms: 0, cost_usd: 0, case_count: 4, failure_reasons: {} };
  const full = { ...running, id: "e2", completed: 1, p95_latency_ms: 640, pass_rate: 0.25, cases: [
    { id: "c1", status: "succeeded", passed: true, judge: { accuracy: { score: 0.9, reason: "Names the right day" }, tone: { score: 0.6999999999999998 } } },
    { id: "c2", status: "failed", passed: false },
    { id: "c3", status: "pending", passed: false },
  ] };
  answers({
    "/api/v1/agent-designs/d1/evaluations": { items: [
      { ...running, id: "e1", completed: 0 }, full, { ...running, id: "e3", status: "cancelled", completed: 2, p95_latency_ms: 1240 },
      { ...running, id: "e4", completed: 1, p95_latency_ms: null },
    ] },
    "/api/v1/agent-evaluations/e2": full,
  });
  const view = studio();
  fireEvent.click(view.getByRole("tab", { name: "Evaluations" }));
  await view.findByText("0 of 4 cases run");
  const rows = () => [...view.container.querySelectorAll("tbody > tr")].map((row) => [...row.children].slice(2, 8).map((cell) => cell.textContent));
  assert.deepEqual(rows(), [
    ["0 of 4 cases run", "80% not decided", "Not measured", "Not measured", "Not judged so far", "None so far"],
    ["1 of 4 cases run", "80% not decided", "640 ms", "Not measured", "Not judged so far", "None so far"],
    ["2 of 4 cases run", "80% not decided", "1.2 s", "Not measured", "Not judged so far", "None so far"],
    ["1 of 4 cases run", "80% not decided", "Not measured", "Not measured", "Not judged so far", "None so far"],
  ]);
  fireEvent.click(view.getAllByRole("button", { name: "View" })[1]);
  const heading = await view.findByRole("heading", { name: "Evaluation e2" });
  const opened = heading.parentElement!;
  assert.equal(opened.querySelector("p")!.textContent, "running / 1 of 4 cases");
  const cases = [...opened.querySelectorAll("tbody > tr")].map((row) => [row.children[3].textContent!.toLowerCase(), row.children[5].textContent]);
  assert.deepEqual(cases, [["passed", "accuracy 0.9 (Names the right day), tone 0.6999999999999998"], ["failed", "Not judged"], ["pending", "Not judged"]]);
});

test("the counters tell loading, a failure and a second reading apart", async () => {
  let answer: (response: Response) => void = () => {};
  globalThis.fetch = async (input) => String(input).includes("/overview") ? new Promise<Response>((resolve) => { answer = resolve; }) : Response.json({ items: [] });
  const view = studio();
  const busy = () => view.container.querySelector("#design-kpis")!.getAttribute("aria-busy");
  await waitFor(() => assert.equal(kpis(view).Runs, "Loading"));
  answer(Response.json({ message: "The store does not answer." }, { status: 503 }));
  await waitFor(() => assert.equal(kpis(view).Runs, "Not loaded"));
  assert.match(view.getByRole("alert").textContent!, /The counters could not be loaded\. The store does not answer\./);
  fireEvent.click(view.getByRole("button", { name: "Load counters again" }));
  await waitFor(() => assert.equal(busy(), "true"));
  answer(Response.json(overview));
  await waitFor(() => assert.equal(kpis(view).Runs, "4"));
  assert.equal(busy(), "false");
  assert.equal(view.queryByRole("alert"), null);
  fireEvent(window, new window.Event("kionga:refresh"));
  await waitFor(() => assert.equal(busy(), "true"));
  assert.equal(kpis(view).Runs, "4", "the counters of before stay while they are read again");
  assert.match(readFileSync(new URL("../app/globals.css", import.meta.url), "utf8"), /#design-kpis\[aria-busy="true"\] dd \{ color: var\(--color-muted\); \}/);
  answer(Response.json({ ...overview, runs: 5 }));
  await waitFor(() => assert.equal(kpis(view).Runs, "5"));
});

test("a graph that somebody may only look at reads View only, whatever its state", async () => {
  const node = (id: string, kind: string) => ({ id, kind, name: id, x: 0, y: 0, config: {} });
  const design = { id: "d1", project_id: "p1", name: "Support", description: "", revision: 1, nodes: [node("input", "input"), node("output", "output")], edges: [{ from: "input", to: "output" }] };
  const chip = async (writable: boolean, item: object, resource: string) => {
    answers({ "/api/v1/agent-designs": { items: [item] } });
    const who = writable ? identity : { ...identity, roles: ["user"], permissions: {} };
    const view = render(<AgentDesigner identity={who} view="agent-designer" project="p1" resource={resource} onNavigate={() => {}} />);
    await waitFor(() => assert.ok(view.container.querySelector(resource ? '[data-design-select="input"]' : "#design-graph-summary")));
    const found = view.container.querySelector("#design-graph-summary > strong")!, shown = [found.textContent, found.className];
    view.unmount();
    return shown;
  };
  const unnamed = { ...design, name: "" };
  assert.deepEqual(await chip(true, design, "d1"), ["Saved", "saved"]);
  assert.deepEqual(await chip(true, unnamed, "d1"), ["Cannot be saved yet", "blocked"]);
  for (const [item, resource] of [[design, "d1"], [unnamed, "d1"], [design, ""]] as const) assert.deepEqual(await chip(false, item, resource), ["View only", ""]);
});

test("the agents page words a cost as the designer does", async () => {
  const costOf = (container: HTMLElement) => [...container.querySelectorAll("dl > div")].find((part) => part.querySelector("dt")!.textContent === "Measured cost")!.querySelector("dd")!.textContent;
  const sessions = [{ id: "s1", cost_usd: 0.0000004 }, { id: "s2", cost_usd: 0 }, { id: "s3", usage_available: false }];
  for (const [items, total, cells] of [
    [sessions, "Under $0.0001 + unmetered sessions", ["Under $0.0001", "Not measured", "Unavailable"]],
    [sessions.slice(1), "Not measured", ["Not measured", "Unavailable"]],
    [[{ id: "s4", cost_usd: 0.0123 }], "$0.0123", ["$0.0123"]],
  ] as const) {
    answers({ "/api/v1/agents": { items: [{ id: "a1", name: "Support" }] }, "/api/v1/agents/a1/sessions": { items } });
    const view = render(<AgentsView view="agents" identity={identity} project="" resource="" onNavigate={() => {}} />);
    await view.findByText(items[0].id);
    assert.equal(costOf(view.container), total);
    const table = [...view.container.querySelectorAll("table")].find((table) => [...table.querySelectorAll("th")].some((head) => head.textContent === "Cost"))!;
    const column = [...table.querySelectorAll("th")].findIndex((head) => head.textContent === "Cost");
    assert.deepEqual([...table.querySelectorAll("tbody tr")].map((row) => row.children[column].textContent), cells);
    view.unmount();
  }
  for (const [usd, text, bucket] of [[0.0000004, "Under $0.0001", "0.0000004"], [0, "Not measured", "0"]] as const) {
    answers({ "/api/v1/agents/a1/operations": { totals: { cost_usd: usd }, series: [{ start: "2026-12-28T01:00:00Z", cost_usd: usd }] } });
    const view = render(<AgentOperations agent={{ id: "a1", name: "Support" }} />);
    await waitFor(() => assert.equal(costOf(view.container), text));
    assert.equal([...view.container.querySelectorAll("details tbody td")].at(-1)!.textContent, bucket);
    view.unmount();
  }
});
