import "./setup-dom";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { GitHubConnection } from "../components/console/GitHubConnection";
import { AgentsView } from "../features/agents/AgentsView";
import { LangflowView } from "../features/langflow/LangflowView";
import { Facts, Table } from "../features/operations/shared";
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
  let answer: unknown = { objects: [{ key: "orders.csv" }] };
  const view = langflow({ "GET /api/v1/datasets/ds-1/objects": () => answer });
  const check = await view.findByRole("button", { name: "Check location" });
  const row = check.closest("tr")!, before = texts(row, "td");
  fireEvent.click(check);
  const found = await view.findByText(/^Objects listed/);
  assert.ok(found.matches("td.row-note > p.feedback[role=status]:not(.error)"));
  answer = refused("No bucket", 502);
  fireEvent.click(check);
  assert.ok((await view.findByText(/^Could not verify/)).matches(".feedback.error"));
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
      metadata: { lfx_timing: { component_timings: [{ component: "Prompt", duration: 0.0123 }, { component: "Model", duration: 2.5 }] } } }] },
  });
  return render(<AgentsView view="agents" identity={admin} project="" resource="" onNavigate={() => {}} />);
};
const total = (view: View) => [...view.container.querySelectorAll(".stat-row > div")].find((item) => item.querySelector("dt")!.textContent === "Measured cost")!.querySelector("dd")!.textContent;
test("agents show a cost only when one was measured, and durations with their unit", async () => {
  const free = agents({ cost_usd: 0 });
  await free.findByText("26 s");
  assert.equal(total(free), "Not measured");
  assert.ok(!free.container.textContent!.includes("$0.0000"));
  const row = free.getByText("2 components").closest("tr")!;
  fireEvent.click(button(within(row), "Details"));
  assert.deepEqual(texts(row.nextElementSibling!, "ul:not(.fact-values) > li"), ["Prompt: 12 ms", "Model: 2.5 s"]);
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
  assert.match(row.querySelector("p")!.textContent!, /^First page of events\./);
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
