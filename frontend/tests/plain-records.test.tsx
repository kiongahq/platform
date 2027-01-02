import { dom } from "./setup-dom";
import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { cleanup, fireEvent, render, within } from "@testing-library/react";
import { OperationsView } from "../features/operations/OperationsView";
import type { Identity } from "../lib/types";

const admin: Identity = {
  subject: "admin", roles: ["admin"], services: [], mode: "local", provisioned: true,
  permissions: { connections_write: true, pipelines_write: true },
};
const ID = "prj-1798321476524678000";
const PROJECTS = { items: [{ id: ID, name: "Churn prediction" }] };
function page(view: string, answers: Record<string, unknown>, resource = "") {
  globalThis.fetch = async (input) => new Response(JSON.stringify(answers[String(input)] ?? { items: [] }));
  return render(<OperationsView view={view} identity={admin} project="" resource={resource} onNavigate={() => {}} />);
}
const cell = (row: Element, label: string) => {
  const heads = Array.from(row.closest("table")!.querySelectorAll("th")).map((head) => head.textContent);
  return row.children[heads.indexOf(label)]?.textContent;
};
const rowOf = (element: HTMLElement) => element.closest("tr") as HTMLTableRowElement;
const facts = (element: Element) =>
  Object.fromEntries(Array.from(element.querySelectorAll("dt")).map((term) => [term.textContent, term.nextElementSibling?.textContent]));
beforeEach(() => {
  history.replaceState(null, "", "/console");
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  dom.window.HTMLDialogElement.prototype.close = function () { this.open = false; };
});
afterEach(cleanup);

const connection = (id: string, type: string, activated_at?: string) =>
  ({ id, name: id, type, endpoint: `http://${id}.example`, status: "ready", activated_at });
const CONNECTIONS = { "/api/v1/connections": { items: [
  connection("old-engine", "prefect", "2026-12-01T10:00:00Z"),
  connection("current-engine", "prefect", "2026-12-02T10:00:00Z"),
  connection("spare-engine", "prefect"),
  connection("only-functions", "openfaas", "2026-11-01T10:00:00Z"),
  connection("tracker", "mlflow"),
] } };

test("only a connection that is not the active runtime offers to become it", async () => {
  const view = page("platform", CONNECTIONS);
  await view.findByText("old-engine");
  const state = (name: string) => {
    const row = rowOf(view.getByText(name));
    return [/Used for new operations/.test(cell(row, "Status") || ""), !!within(row).queryByRole("button", { name: "Use for new operations" })];
  };
  assert.deepEqual(state("current-engine"), [true, false]);
  assert.deepEqual(state("only-functions"), [true, false]);
  // The gateway uses the one activated last. Going back to an earlier one stays possible.
  assert.deepEqual(state("old-engine"), [false, true]);
  assert.deepEqual(state("spare-engine"), [false, true]);
  assert.deepEqual(state("tracker"), [false, false]);
});

test("of two activations in one millisecond, one connection is the active runtime", async () => {
  const time = (digits: string) => `2026-12-02T10:00:00.123${digits}Z`;
  const active = async (...rows: ReturnType<typeof connection>[]) => {
    const view = page("platform", { "/api/v1/connections": { items: rows } });
    await view.findByText(rows[0].id);
    const names = rows.filter((row) => cell(rowOf(view.getByText(row.id)), "Status")?.includes("Used for new operations")).map((row) => row.id);
    cleanup();
    return names;
  };
  assert.deepEqual(await active(connection("early", "prefect", time("4")), connection("late", "prefect", time("45"))), ["late"]);
  assert.deepEqual(await active(connection("late", "prefect", time("456789")), connection("early", "prefect", time(""))), ["late"]);
  // The gateway keeps the first of two equal times.
  assert.deepEqual(await active(connection("first", "prefect", time("4")), connection("second", "prefect", time("4"))), ["first"]);
});

test("row actions stay in reach while a wide table scrolls", async () => {
  const view = page("platform", CONNECTIONS);
  const row = rowOf(await view.findByText("old-engine"));
  assert.ok(row.lastElementChild?.classList.contains("actions-column"));
  assert.ok(within(row).getByText("http://old-engine.example").classList.contains("cell-break"), "a long address wraps");
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /@media \(min-width: 641px\) \{\s*:is\(\.table-wrap, \.sticky-actions\) \.actions-column \{ position: sticky; right: 0;/);
});

test("a long service name wraps and leaves its status in the right column", () => {
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /#service-health li \{ flex-wrap: nowrap;/);
  assert.match(css, /#service-health li > div:first-child \{ flex: 1; min-width: 0; \}/);
});

const RUN = {
  id: "run-1", name: "nightly", project_id: ID, status: "succeeded", steps: [], execution_mode: "functions",
  engine_run_id: "engine-9", owner_subject: "admin", trigger: "manual",
};
test("run history names the project and falls back to its id", async () => {
  const view = page("pipelines", {
    "/api/v1/project-options": PROJECTS,
    "/api/v1/pipelines/runs": { items: [RUN, { ...RUN, id: "run-2", name: "other", project_id: "prj-gone" }] },
  });
  assert.ok(await view.findByText("Churn prediction"));
  assert.equal(cell(rowOf(view.getByText("nightly")), "Project"), "Churn prediction");
  assert.equal(cell(rowOf(view.getByText("other")), "Project"), "prj-gone");
});

test("the run dialog uses plain labels and the project name", async () => {
  const view = page("pipelines", { "/api/v1/project-options": PROJECTS, "/api/v1/pipelines/runs/run-1": RUN }, "run-1");
  const dialog = await view.findByRole("dialog", { hidden: true });
  await within(dialog).findByText("Churn prediction");
  const shown = facts(dialog);
  assert.deepEqual(Object.keys(shown), ["status", "run ID", "project", "owner", "trigger", "Engine run ID", "execution", "progress", "ended", "provenance"]);
  assert.equal(shown.project, "Churn prediction");
  assert.equal(shown.execution, "Functions / OpenFaaS");
  assert.ok(!dialog.textContent?.includes(ID));
});

test("the flow dialog uses plain labels and the project name", async () => {
  const view = page("pipelines", {
    "/api/v1/project-options": PROJECTS,
    "/api/v1/pipelines/definitions": { items: [{ id: "def-1", name: "Training", project_id: ID, version: "3", execution_mode: "prefect", jobs: [] }] },
  });
  fireEvent.click(await view.findByRole("button", { name: "Details" }));
  const dialog = await view.findByRole("dialog", { hidden: true });
  await within(dialog).findByText("Churn prediction");
  assert.deepEqual(facts(dialog), { ID: "def-1", project: "Churn prediction", version: "3", execution: "Containers / pipeline runner" });
});

test("access names projects and shows no zero limits for administrators", async () => {
  const view = page("access", {
    "/api/v1/project-options": PROJECTS,
    "/api/v1/admin/users": { items: [
      { subject: "root", role: "admin", services: [], project_ids: [], compute: {}, storage: {} },
      { subject: "ops", role: "operator" },
      { subject: "ada", role: "user", services: ["storage"], project_ids: [ID, "prj-gone"], compute: { vcpus: 2, memory_gb: 4 }, storage: { size_gb: 25 } },
    ] },
  });
  await view.findByText("Churn prediction, prj-gone");
  for (const name of ["root", "ops"]) {
    const row = rowOf(view.getAllByText(name)[0]);
    assert.deepEqual([cell(row, "Services"), cell(row, "Projects"), cell(row, "Capacity")], ["Every service", "Every project", "No limits apply"]);
  }
  const ada = rowOf(view.getAllByText("ada")[0]);
  assert.deepEqual([cell(ada, "Services"), cell(ada, "Capacity")], ["Storage", "2 vCPU, 4 GB RAM, 25 GB storage"]);
});
