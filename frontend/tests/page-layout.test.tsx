import "./setup-dom";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { GitHubConnection } from "../components/console/GitHubConnection";
import { AgentOperations, AgentsView } from "../features/agents/AgentsView";
import { DesignStudio } from "../features/designer/DesignStudio";
import { LangflowView } from "../features/langflow/LangflowView";
import { Facts, RecordDetails, Table } from "../features/operations/shared";
import { ResourceTable } from "../features/shared/View";
import { admin, button, editor, freshPage, gateway, page, refused, type View } from "./console.gateway";

freshPage();
const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
/** The stylesheet writes the first letter of a label and of a state large. */
const shown = (text: string | null) => text!.trim().replace(/^./, (letter) => letter.toUpperCase());
const factsIn = (scope: ParentNode) =>
  Object.fromEntries([...scope.querySelectorAll(".facts > div")].map((fact) => [shown(fact.querySelector("dt")!.textContent), fact.querySelector("dd")!.textContent!.trim()]));
const texts = (scope: ParentNode, selector: string) => [...scope.querySelectorAll(selector)].map((cell) => cell.textContent);
const chips = (scope: ParentNode) => texts(scope, ".facts .status[data-state]").map(shown);

test("a row's details open in a full-width row below it, and its cells stay as they were", () => {
  const rows = [{ id: "a", name: "First", note: "x" }, { id: "b", name: "Second", note: "y" }];
  const view = render(<ResourceTable rows={rows} columns={[{ key: "name", label: "Name" }, { key: "note", label: "Note" }]}
    actions={() => <button>Edit</button>} details={(row) => <p>All about {row.name}</p>} />);
  const lines = () => [...view.container.querySelectorAll("tbody > tr")];
  const before = lines()[0].querySelectorAll("td").length;
  assert.equal(lines().length, 2);
  const toggle = button(view, "Details", 0);
  assert.equal(toggle.getAttribute("aria-expanded"), "false");
  fireEvent.click(toggle);
  assert.equal(lines().length, 3);
  assert.equal(lines()[0].querySelectorAll("td").length, before);
  assert.ok(!lines()[0].textContent!.includes("All about"), "the details are inside the row");
  const cell = lines()[1].querySelector("td")!;
  assert.equal(cell.colSpan, 3);
  assert.equal(cell.textContent, "All about First");
  assert.equal(toggle.getAttribute("aria-expanded"), "true");
  assert.equal(toggle.getAttribute("aria-controls"), cell.id);
  fireEvent.click(button(view, "Details", 1));
  assert.deepEqual(texts(view.container, ".row-details"), ["All about First", "All about Second"]);
  fireEvent.click(toggle);
  assert.deepEqual(texts(view.container, ".row-details"), ["All about Second"]);
});

test("a table has an actions column for details alone, and none without either", () => {
  const columns = [{ key: "name", label: "Name" }];
  const withDetails = render(<ResourceTable rows={[{ id: "a", name: "First" }]} columns={columns} details={() => <p>More</p>} />);
  assert.deepEqual(texts(withDetails.container, "th"), ["Name", "Actions"]);
  withDetails.unmount();
  const plain = render(<ResourceTable rows={[{ id: "a", name: "First" }]} columns={columns} />);
  assert.deepEqual(texts(plain.container, "th"), ["Name"]);
});

test("a structured cell opens below its row as facts, with the JSON one step further", () => {
  const view = render(<Table rows={[{ id: "a", name: "Store", configuration: { bucket: "models", versioned: true } }]}
    columns={[{ key: "name", label: "Name" }, { key: "configuration", label: "Configuration" }]} />);
  assert.equal(view.container.querySelectorAll("td details").length, 0);
  fireEvent.click(button(view, "View details"));
  const details = view.container.querySelector<HTMLTableCellElement>("td.row-details")!;
  assert.equal(details.colSpan, 2);
  assert.equal(details.querySelector("h3")!.textContent, "Configuration");
  assert.deepEqual(factsIn(details), { Bucket: "models", Versioned: "Yes" });
  assert.equal(details.querySelector("details")!.open, false);
  assert.equal(details.querySelector("details > summary")!.textContent, "View as JSON");
});

test("facts show a state as a chip, a yes or no in words and a long text over the full width", () => {
  const long = "word ".repeat(40);
  const view = render(<Facts value={{ status: "needs_evaluation", enabled: false, owner: <b>Dana</b>, message: long, lines: "one\ntwo", empty: "" }} />);
  const found = factsIn(view.container);
  assert.deepEqual(chips(view.container), ["Needs evaluation"]);
  assert.equal(found.Enabled, "No");
  assert.equal(found.Owner, "Dana");
  assert.equal(found.Empty, "—");
  assert.deepEqual(texts(view.container, ".fact-wide dt"), ["message", "lines"]);
});

const DATASET = { id: "ds-1", name: "orders", project_id: "p1", bucket: "sales", prefix: "2026/" };
const langflow = (answers: Record<string, unknown> = {}) => {
  gateway({ "GET /api/v1/project-options": { items: [{ id: "p1", name: "Project" }] }, "GET /api/v1/datasets": { items: [DATASET] }, ...answers });
  return render(<LangflowView view="langflow" identity={admin} project="p1" resource="" onNavigate={() => {}} />);
};
test("a project dataset shows its check and its details below the row", async () => {
  let answer: unknown = { state: "readable" };
  const view = langflow({ "GET /api/v1/datasets/ds-1/location": () => answer });
  const check = await view.findByRole("button", { name: /^Check location of / });
  const row = check.closest("tr")!, before = texts(row, "td");
  fireEvent.click(check);
  const found = await view.findByText(/^Files are listed/);
  assert.ok(found.matches("td.row-note > p.feedback[role=status]:not(.error)"));
  answer = refused("No bucket", 502);
  fireEvent.click(check);
  assert.ok((await view.findByText(/No bucket/)).matches(".feedback.error"));
  fireEvent.click(button(within(row), "Details"));
  const details = view.container.querySelector("td.row-details")!;
  assert.equal(factsIn(details).Bucket, "sales");
  assert.deepEqual(texts(row, "td"), before, "the row changed");
  assert.equal(row.querySelectorAll("pre, .code-frame, details").length, 0);
});

test("a list without workspaces says so once", async () => {
  const view = langflow();
  await view.findByRole("heading", { name: "No Langflow workspaces" });
  assert.equal(view.container.querySelectorAll("#langflow-list table").length, 0);
});

test("My access and Settings show the account as facts with a state", async () => {
  for (const [view, heading] of [["profile", "Your account"], ["settings", "Profile and session"]]) {
    gateway({});
    const screen = page(view);
    const panel = screen.getByRole("heading", { name: heading }).closest("section")!;
    assert.deepEqual(factsIn(panel), { Account: "admin@example.com", "Signed in with": "Local account", Role: "Admin", Access: "active" });
    assert.deepEqual(chips(panel), ["Active"]);
    screen.unmount();
  }
});

test("a connected account, a runtime and an application state are facts", async () => {
  gateway({ "GET /api/v1/settings/github": { configured: true, connected: true, username: "octo", installation_id: 7 } });
  const github = render(<GitHubConnection canImport={false} />);
  await github.findByText("octo");
  assert.deepEqual(factsIn(github.container), { Account: "octo", Connection: "connected", Installation: "7" });
  assert.equal(github.container.querySelectorAll("[role=status] > .facts").length, 1);
  github.unmount();

  gateway({ "GET /api/v1/settings/huggingface": { configured: true, connected: true, username: "hugger" } });
  const settings = page("settings");
  const name = await settings.findByText("hugger");
  assert.deepEqual(factsIn(name.closest("section")!), { Account: "hugger", Connection: "connected" });
  settings.unmount();

  gateway({ "GET /api/v1/functions": { runtime: "", configured: false, items: [] } });
  const functions = page("functions");
  await waitFor(() => assert.deepEqual(chips(functions.container), ["Not configured"]));
});

test("schedules are facts, with their actions below", async () => {
  const { view } = await editor({ "GET /api/v1/pipelines/definitions/a/schedules": { items: [] } });
  const section = view.getByRole("heading", { name: "Active schedules" }).closest("section")!;
  await waitFor(() => assert.equal(section.querySelectorAll(".facts").length, 2));
  const first = factsIn(section.querySelector(".facts")!.parentElement!);
  assert.equal(first["Time zone"], "UTC");
  assert.equal(section.querySelectorAll(".facts + .button-row").length, 2);
  assert.equal(chips(section).length, 2);
});

const agents = (session: object) => {
  gateway({
    "GET /api/v1/agents": { items: [{ id: "a1", name: "Support", version: "1", project_id: "p1", status: "ready" }] },
    "GET /api/v1/agents/a1/sessions": { items: [{ id: "s1", agent_id: "a1", status: "succeeded", ...session }] },
    "GET /api/v1/agents/a1/traces": { items: [{ id: "t1", agent_id: "a1", status: "succeeded", created_at: "2026-12-01T00:00:00Z", duration_ms: 25998,
      metadata: { lfx_timing: { component_timings: [{ component: "Prompt", duration: 0.0123 }, { component: "Model", duration: 2.5 }, { component: "Tool" }] } } }] },
  });
  return render(<AgentsView view="agents" identity={admin} project="" resource="" onNavigate={() => {}} />);
};
const total = (view: View) => [...view.container.querySelectorAll(".stat-row > div")].find((item) => item.querySelector("dt")!.textContent === "Measured cost")!.querySelector("dd")!.textContent;
test("agents show a cost only when one was measured, and durations with their unit", async () => {
  const free = agents({ cost_usd: 0 });
  await free.findByText("26 s");
  assert.equal(total(free), "Not measured");
  assert.ok(!free.container.textContent!.includes("$0.0000"));
  const row = free.getByText("3 components").closest("tr")!;
  fireEvent.click(button(within(row), "Details"));
  assert.deepEqual(texts(row.nextElementSibling!, "ul:not(.fact-values) > li"), ["Prompt: 12 ms", "Model: 2.5 s", "Tool: Not measured"]);
  free.unmount();
  const paid = agents({ cost_usd: 0.0123 });
  await waitFor(() => assert.equal(total(paid), "$0.0123"));
});

test("what fills the width keeps a distance to what follows it", () => {
  const rule = css.split("\n").find((line) => line.includes(":where(form, fieldset, .form-grid,"))!;
  for (const part of ["form", ".code-frame", ".table-wrap", ".field", ".button-row", ".resource-list"]) assert.ok(rule.match(/> :where\(([^)]*)\)/)![1].split(", ").includes(part), part);
  assert.match(rule, /:where\(:not\(:last-child\)\) \{ margin-bottom: var\(--space-4\); \}/);
  // The selector has to hold in a page: a search form, a block of code and a field, each before a container.
  document.body.innerHTML = `<main class="app-main"><section class="panel"><form></form><div class="table-wrap"></div><div class="code-frame"></div><button></button></section>
    <section class="panel"><label>Run</label><p></p></section><div class="tab-panel"><form></form><div class="table-wrap"></div></div>
    <label class="field"></label><section class="panel"></section><div class="stack"><form></form><p></p></div></main>`;
  const selector = rule.slice(0, rule.indexOf(" {"));
  assert.deepEqual([...document.querySelectorAll(selector)].map((item) => item.className || item.tagName), ["FORM", "table-wrap", "code-frame", "LABEL", "FORM", "field"]);
  // A form or detail view that is a grid keeps its distances with its own gap.
  document.body.innerHTML = `<main class="app-main">${["action-form", "resource-detail", "team-transcript"].map((name) => `<section class="panel ${name}"><label class="field"></label><details></details><p></p></section>`).join("")}</main>`;
  assert.equal(document.querySelectorAll(selector).length, 0);
  // The sign-in page has no main area of the console around its form.
  document.body.innerHTML = `<main class="login-shell"><section class="login-card"><form></form><p></p></section></main>`;
  assert.equal(document.querySelectorAll(selector).length, 1);
  document.body.innerHTML = "";
  // A stack or grid has a gap of its own, which the distance between panels must not double.
  assert.ok(css.indexOf(":is(.stack, .grid, .card-grid, .stat-grid, .resource-detail) > .panel + .panel { margin-top: 0; }") > css.indexOf(".panel + .panel, .field + .panel"));
  assert.match(css, /\.execution-graph:not\(:last-child\) \{ margin-bottom: var\(--space-4\); \}/);
});

test("open details never widen the table, and exactly four facts never leave one alone", () => {
  assert.match(css, /:has\(\.row-details\) \{ container-type: inline-size; \}/);
  assert.match(css, /\.row-details > div \{ position: sticky;[^}]*width: calc\(100cqi - /);
  assert.match(css, /max-width: 1250px\) \{ \.facts:has\(> :nth-child\(4\):last-child\) \{ grid-template-columns: repeat\(2,/);
});

test("on a phone a heading keeps its button beside it, and a dialog its close button in the corner", () => {
  const phone = css.match(/@media \(max-width: 640px\) \{\n  \.page-header:not\(\.console-page-header\) \{([^}]*)\}\n  \.dialog > \.page-header \{([^}]*)\}/);
  assert.match(phone?.[1] || "", /flex-direction: row; flex-wrap: wrap;/);
  assert.match(phone?.[2] || "", /flex-wrap: nowrap;/);
  assert.ok(phone!.index! > css.indexOf(".page-header, .section-heading { flex-direction: column; }"));
});

test("a single button keeps a distance to the block below it, and none to a button beside it", () => {
  const rule = css.split("\n").find((line) => line.includes("> :where(button, .button):where(:has(+ "))!;
  assert.match(rule, / \{ margin-bottom: var\(--space-4\); \}$/);
  const [scope, after] = rule.slice(0, rule.indexOf(" {")).split(" > :where(button, .button):where(:has(+ ");
  const next = after.slice(0, -2);
  document.body.innerHTML = `<main class="app-main"><section class="panel"><button>a</button><div class="table-wrap"></div><button>b</button><button>c</button><p></p><button>d</button></section>
    ${["action-form", "resource-detail", "team-transcript"].map((name) => `<section class="panel ${name}"><button>in a grid</button><p></p></section>`).join("")}</main>`;
  const spaced = [...document.querySelectorAll("button")].filter((item) => item.parentElement!.matches(scope) && item.nextElementSibling?.matches(next));
  assert.deepEqual(spaced.map((item) => item.textContent), ["a", "c"]);
  document.body.innerHTML = "";
});

test("on Logs the team events keep the run, its help and its button apart from the table", async () => {
  const runs = { items: [{ id: "atr-1", project_id: "p1", team_id: "desk", created_at: "2026-01-01T00:00:00Z", status: "succeeded" }] };
  gateway({ "GET /api/v1/team-runs": runs, "GET /api/v1/team-runs/atr-1/events?after=-1": { events: [{ seq: 1, type: "run.started", status: "running" }] } });
  const view = page("logs");
  fireEvent.click(await view.findByRole("tab", { name: "Agent team events" }));
  await view.findByText("run.started");
  const open = button(view, "Open team run");
  const panel = open.closest(".panel")!;
  const row = open.parentElement!;
  assert.ok(row.matches(".panel .button-row"), "the button stands in a row of its own");
  assert.match(row.querySelector("p")!.textContent!, /^Open the run for its report/);
  assert.ok(row.previousElementSibling!.matches("label.field"), "the run select is a field");
  assert.ok(row.nextElementSibling!.matches(".table-wrap") || row.nextElementSibling!.querySelector(".table-wrap"), "the table follows the row");
  assert.deepEqual([...panel.children].filter((item) => item.matches("button, p")).length, 0, "nothing loose in the panel");
  assert.match(css, /\.button-row > p \{ margin-block: 0; \}/);
});

test("the line under a row goes on below its actions, and stops where a note or details follow", () => {
  // The browser draws a collapsed border with the table, below a sticky cell and its background.
  assert.doesNotMatch(css, /border-collapse: collapse/);
  assert.match(css, /\ntable, [^{]*\{[^}]*border-collapse: separate; border-spacing: 0;/);
  assert.match(css, /\nth, td \{ border-bottom: 1px solid var\(--color-rule\);/);
  // A line drawn in another way would stay when the border goes, and be double when it does not.
  for (const line of css.split("\n").filter((item) => item.includes("actions-column"))) assert.doesNotMatch(line, /box-shadow|border-bottom/);
  const without = css.match(/\n(tbody tr:has\([^{]*) \{ border-bottom: 0; \}/)![1];
  const view = render(<ResourceTable rows={[{ id: "a", name: "First" }, { id: "b", name: "Second" }, { id: "c", name: "Third" }]} columns={[{ key: "name", label: "Name" }]}
    actions={() => <button>Edit</button>} details={(row) => <p>All about {row.name}</p>} note={(row) => row.id === "b" ? <p>Checked</p> : undefined} />);
  fireEvent.click(button(view, "Details", 0));
  const lineless = [...view.container.querySelectorAll("tbody > tr")].filter((row) => [...row.children].every((cell) => cell.matches(without)));
  assert.deepEqual(lineless.map((row) => row.firstElementChild!.textContent), ["First", "Second"]);
});

test("a value that is gone after a reload closes its details, and does not break the page", () => {
  const columns = [{ key: "name", label: "Name" }, { key: "configuration", label: "Configuration" }];
  const table = (configuration: unknown) => <Table rows={[{ id: "a", name: "Store", configuration }]} columns={columns} />;
  const view = render(table({ bucket: "models" }));
  fireEvent.click(button(view, "View details"));
  assert.equal(texts(view.container, ".row-details").length, 1);
  for (const [value, cell] of [[null, "—"], [undefined, "—"], ["none", "none"], [["a", "b"], "a, b"]] as const) {
    view.rerender(table(value));
    assert.equal(view.container.querySelector("tbody td:nth-child(2)")!.textContent, cell);
    assert.equal(texts(view.container, ".row-details").length, 0);
  }
});

const event = (at: string, action: string, details: unknown) => ({ at, action, actor: "ada", agent_id: "a1", version: "1", resource: "agent", details });
const operations = (timeline: unknown[], series: unknown[] = []) => ({
  "GET /api/v1/agents/a1/operations?hours=24": { totals: { requests: 1, errors: 0 }, success_rate: 1, series, siblings: [], recent_traces: [], timeline },
});
test("the details of a rollout event stay with it when a newer one comes on top", async () => {
  const first = event("2026-01-01T00:00:00Z", "agent.deployed", { image: "agent:1" });
  gateway(operations([first]));
  const view = render(<AgentOperations agent={{ id: "a1", name: "Support" }} />);
  fireEvent.click(await view.findByRole("button", { name: "Details" }));
  assert.deepEqual(factsIn(view.container.querySelector(".row-details")!), { Image: "agent:1" });
  gateway(operations([event("2026-01-02T00:00:00Z", "agent.traffic_changed", { canary_weight: 20 }), first]));
  fireEvent.click(button(view, "Refresh operations"));
  await view.findByText("agent.traffic_changed");
  assert.equal(view.container.querySelectorAll(".row-details").length, 1);
  assert.deepEqual(factsIn(view.container.querySelector(".row-details")!), { Image: "agent:1" });
  assert.deepEqual(view.getAllByRole("button", { name: "Details" }).map((item) => item.getAttribute("aria-expanded")), ["false", "true"]);
});

test("the cost chart draws no point where nothing was priced", async () => {
  const bucket = (start: string, cost_usd: number) => ({ start, requests: 1, errors: 0, p50_ms: 1, p95_ms: 1, p99_ms: 1, input_tokens: 1, output_tokens: 1, cost_usd });
  const costs = async (values: number[]) => {
    gateway(operations([], values.map((value, index) => bucket(`2026-01-01T0${index}:00:00Z`, value))));
    const view = render(<AgentOperations agent={{ id: "a1", name: "Support" }} />);
    const title = await view.findByText("Cost (USD)");
    const chart = title.closest("figure")!, found = [chart.querySelectorAll("circle").length, chart.querySelector(".empty-state")?.textContent,
      ...[...chart.querySelectorAll("polyline")].map((line) => line.getAttribute("points")!.split(" ").length)];
    view.unmount();
    return found;
  };
  assert.deepEqual(await costs([0, 0.02]), [1, undefined, 1]);
  assert.deepEqual(await costs([0.02, 0.03, 0, 0.04]), [3, undefined, 2, 1], "a line runs across a gap");
  assert.deepEqual(await costs([0, 0]), [0, "Not measured in this window."]);
});

test("the details of a run's event close when the next run starts", async () => {
  let runs = 0;
  const events = (name: string) => ({ events: [{ seq: 1, type: "node.started", node_id: name }, { seq: 2, type: "run.completed", output: name }], done: true });
  gateway({
    "POST /api/v1/agent-designs/d1/runs": () => ({ id: `run-${++runs}` }),
    "GET /api/v1/agent-designs/d1/runs/run-1/events?after=-1": events("first"), "GET /api/v1/agent-designs/d1/runs/run-2/events?after=-1": events("second"),
  });
  const design: any = { id: "d1", project_id: "p1", name: "Support", description: "", revision: 1, nodes: [], edges: [] };
  const view = render(<DesignStudio draft={design} dirty={false} writable onValidate={async () => {}} onIssueNode={() => {}}
    onOutputChange={() => {}} onSettingsChange={() => {}} onNodeStatus={() => {}} validation={null} />);
  const ask = async (node: string) => {
    fireEvent.change(view.container.querySelector("textarea[name=input], input[name=input]")!, { target: { value: "Hello" } });
    fireEvent.submit(view.container.querySelector("[name=input]")!.closest("form")!);
    await waitFor(() => assert.ok(texts(view.container, "td").includes(node)));
  };
  await ask("first");
  fireEvent.click(button(view, "Details", 0));
  assert.equal(view.container.querySelectorAll(".row-details").length, 1);
  await ask("second");
  assert.equal(view.container.querySelectorAll(".row-details").length, 0);
});

test("open details close, and never move to another record without a name of its own", () => {
  const columns = [{ key: "at", label: "Time" }, { key: "payload", label: "Payload" }];
  const [a, b] = [{ at: "1", payload: { of: "a" } }, { at: "2", payload: { of: "b" } }];
  const same = (row: object) => ({ ...row, name: "Shared" });
  const tables = [
    (rows: any[]) => <ResourceTable rows={rows} columns={columns.slice(0, 1)} details={(row) => <Facts value={row.payload} />} />,
    (rows: any[]) => <Table rows={rows} columns={columns} />,
  ];
  for (const table of tables) for (const [one, two] of [[a, b], [same(a), same(b)], [{ ...a, id: "x" }, { ...b, id: "x" }]]) {
    const view = render(table([one, two]));
    const open = () => [...view.container.querySelectorAll(".row-details")].map((row) => factsIn(row).Of);
    fireEvent.click(view.container.querySelector(".details-toggle")!);
    assert.deepEqual(open(), ["a"]);
    view.rerender(table([two, one]));
    assert.deepEqual(open(), ["a"], "the details follow their record");
    view.rerender(table([two]));
    assert.deepEqual(open(), [], "the details of a record that is gone show another");
    view.unmount();
  }
  // One name at a time says as little: another record can have it after a reload.
  for (const table of tables) {
    const view = render(table([]));
    const open = () => view.container.querySelectorAll(".row-details").length;
    for (const shared of [{ name: "Shared" }, { key: "shared" }, { subject: "shared" }, { id: "" }]) {
      view.rerender(table([{ ...a, ...shared }]));
      fireEvent.click(view.container.querySelector(".details-toggle")!);
      assert.equal(open(), 1);
      view.rerender(table([{ ...b, ...shared }]));
      assert.equal(open(), 0, `the details moved to another record with the ${Object.keys(shared)[0]}`);
    }
    for (const known of [{ id: "r1" }, { name: "Shared", created_at: "2026-01-01T00:00:00Z" }, { id: "", name: "Other", created_at: "2026-01-01T00:00:00Z" }]) {
      view.rerender(table([{ ...a, ...known }]));
      fireEvent.click(view.container.querySelector(".details-toggle")!);
      view.rerender(table([{ ...b, ...known }]));
      assert.equal(open(), 1, "the details close when their own record changes");
    }
    view.unmount();
  }
  // An empty key from the page is no name either.
  for (const table of [
    (row: any) => <ResourceTable rows={[row]} columns={[]} rowKey={() => ""} details={(item) => <Facts value={item.payload} />} />,
    (row: any) => <Table rows={[row]} columns={columns} rowKey={() => ""} />,
  ]) {
    const view = render(table(a));
    fireEvent.click(view.container.querySelector(".details-toggle")!);
    assert.equal(view.container.querySelectorAll(".row-details").length, 1);
    view.rerender(table(b));
    assert.equal(view.container.querySelectorAll(".row-details").length, 0, "the details moved to another record with an empty key");
    view.unmount();
  }
});

test("what is open inside the details stays with its record", () => {
  const columns = [{ key: "payload", label: "Payload" }];
  const rows = ["a", "b"].map((of) => ({ name: "Shared", payload: { of } }));
  for (const table of [
    (rows: any[]) => <ResourceTable rows={rows} columns={[]} details={(row) => <RecordDetails value={row.payload} />} />,
    (rows: any[]) => <Table rows={rows} columns={columns} />,
  ]) {
    const view = render(table(rows));
    for (const toggle of [...view.container.querySelectorAll(".details-toggle")]) fireEvent.click(toggle);
    const json = () => [...view.container.querySelectorAll<HTMLDetailsElement>(".row-details details")];
    assert.equal(json().length, 2);
    json()[0].open = true;
    view.rerender(table([...rows].reverse()));
    assert.equal(json().length, 2);
    for (const part of json()) if (part.open) assert.match(part.textContent!, /"a"/, "the JSON of the other record is open");
    view.unmount();
  }
});

test("a session's details do not move to another agent's session with the same id", async () => {
  const agent = (id: string) => ({ id, name: id, version: "1", project_id: "p1", status: "ready" });
  const session = (agent_id: string) => ({ items: [{ id: "shared", agent_id, status: "succeeded" }] });
  const answers = (first: object, second: object) => gateway({
    "GET /api/v1/agents": () => ({ items: [agent("a1"), agent("a2")] }), "GET /api/v1/agents/a1/sessions": first, "GET /api/v1/agents/a2/sessions": second,
  });
  answers(session("a1"), { items: [] });
  const view = render(<AgentsView view="agents" identity={admin} project="" resource="" onNavigate={() => {}} />);
  const sessions = () => within(view.getByRole("heading", { name: "Sessions" }).closest("section")!);
  fireEvent.click(await waitFor(() => sessions().getByRole("button", { name: "Details" })));
  assert.equal(view.container.querySelectorAll(".row-details").length, 1);
  answers({ items: [] }, session("a2"));
  fireEvent(window, new window.Event("kionga:refresh"));
  await waitFor(() => assert.equal(sessions().getAllByRole("cell")[1].textContent, "a2"));
  assert.equal(view.container.querySelectorAll(".row-details").length, 0);
});
