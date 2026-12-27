import { dom } from "./setup-dom";
import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import React, { useState } from "react";
import { act, cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { LateFailures } from "../components/layout/LateFailures";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { OperationsView } from "../features/operations/OperationsView";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import { AgentDefinitionsView } from "../features/teams/AgentDefinitionsView";
import { RagsView } from "../features/rags/RagsView";
import { TeamForm } from "../features/teams/TeamsView";
import { blankDefinition, blankTeam } from "../features/teams/validation";
import { Form, useAction, useResource } from "../features/operations/shared";
import { ActionForm, usePlacedFeedback } from "../features/shared/View";
import { lateFailures } from "../lib/lateFailure";
import type { Identity } from "../lib/types";

const admin: Identity = {
  subject: "admin", email: "admin@example.com", roles: ["admin"], services: [], mode: "local", provisioned: true,
  permissions: { connections_write: true, pipelines_write: true, agents_write: true, projects_write: true, models_write: true, functions_write: true },
};
type Answer = unknown | ((body: any) => unknown);
/** An answer that the test gives when it wants to, so answers can arrive out of order. */
function held() {
  const asked: ((value: unknown) => void)[] = [];
  return { answer: () => new Promise((give) => asked.push(give)), asked };
}
/** A browser moves focus to the page once the focused button is disabled. This DOM
 * does not, and refuses to blur a disabled button, so enable it for the blur. */
async function loseFocus(button: HTMLButtonElement) {
  await waitFor(() => assert.ok(button.matches(":disabled"), "the button waits for the answer"));
  button.disabled = false; button.blur(); button.disabled = true;
  assert.ok(document.activeElement === document.body, "focus is lost while the request runs");
}
const refused = (message: string, status = 422, extra = {}) => ({ __status: status, body: { message, ...extra } });
function gateway(answers: Record<string, Answer>) {
  globalThis.fetch = async (input, options) => {
    const method = options?.method || "GET", path = String(input);
    const found = answers[`${method} ${path}`] ?? (method === "GET" ? { items: [] } : refused("Not expected", 500));
    const answer: any = typeof found === "function" ? await found(options?.body ? JSON.parse(String(options.body)) : undefined) : found;
    return new Response(JSON.stringify(answer.__status ? answer.body : answer), { status: answer.__status || 200 });
  };
}
const page = (view: string, resource = "") =>
  render(<><LateFailures /><OperationsView view={view} identity={admin} project="" resource={resource} onNavigate={() => {}} /></>);
/** The message is an announced error and follows this control closely in the page. */
function beside(message: HTMLElement, control: HTMLElement) {
  assert.equal(message.getAttribute("role"), "alert");
  const row = control.closest("tr");
  if (row) {
    const holder = message.closest("tr");
    assert.ok(holder && (holder === row || holder === row.nextElementSibling), `"${message.textContent}" stands apart from its row`);
    return;
  }
  const group = control.closest(".button-row, .toolbar, fieldset") || control;
  assert.ok(group.contains(message) || group.nextElementSibling === message, `"${message.textContent}" stands apart from its button`);
}
beforeEach(() => {
  history.replaceState(null, "", "/console");
  Object.assign(globalThis, { localStorage: dom.window.localStorage, FormData: window.FormData });
  localStorage.clear();
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  dom.window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  window.confirm = () => true;
  globalThis.confirm = window.confirm;
});
afterEach(() => { cleanup(); act(() => lateFailures.dismiss()); });

test("a failed connection check shows under that connection only", async () => {
  const check = held();
  gateway({
    "GET /api/v1/connections": { items: [
      { id: "c1", name: "First", type: "mlflow", endpoint: "http://mlflow:5000", status: "ready" },
      { id: "c2", name: "Second", type: "redis", endpoint: "http://redis:6379", status: "ready" },
    ] },
    "POST /api/v1/connections/c2/test": check.answer,
  });
  const view = page("platform");
  const row = (await view.findByText("Second")).closest("tr")!;
  const button = within(row).getByRole("button", { name: "Test" }) as HTMLButtonElement;
  button.focus();
  fireEvent.click(button);
  await loseFocus(button);
  check.asked[0](refused("Connection refused"));
  const message = await view.findByText("Connection refused");
  beside(message, button);
  assert.equal(view.getAllByText("Connection refused").length, 1);
  await waitFor(() => assert.equal(button.matches(":disabled"), false));
  assert.ok(document.activeElement === button, "the keyboard stays on the button");
});

test("a failed revocation shows under that account", async () => {
  gateway({
    "GET /api/v1/admin/users": { items: [{ subject: "ada", role: "user" }, { subject: "grace", role: "user" }] },
    "DELETE /api/v1/admin/users/grace": refused("The last administrator cannot be removed"),
  });
  const view = page("access");
  const button = within((await view.findAllByText("grace"))[0].closest("tr")!).getByRole("button", { name: "Revoke access" });
  fireEvent.click(button);
  beside(await view.findByText("The last administrator cannot be removed"), button);
});

test("a failed retry shows inside the run dialog", async () => {
  gateway({
    "GET /api/v1/pipelines/runs/r1": { id: "r1", name: "nightly", project_id: "p1", status: "failed", steps: [] },
    "POST /api/v1/pipelines/runs/r1/retry": refused("No engine is running"),
  });
  const view = page("pipelines", "r1");
  const button = await view.findByRole("button", { name: "Retry whole run", hidden: true });
  fireEvent.click(button);
  const message = await view.findByText("No engine is running");
  assert.ok(message.closest("dialog"), "the message is in the dialog, not behind it");
  beside(message, button);
});

test("a revision that cannot be read says so beside its button", async () => {
  gateway({
    "GET /api/v1/pipelines/definitions": { items: [{ id: "d1", name: "Training", project_id: "p1", jobs: [], version: "1" }] },
    "GET /api/v1/pipelines/definitions/d1/revisions": { items: [{ revision: 1, message: "First" }] },
    "GET /api/v1/pipelines/definitions/d1/revisions/1": refused("Revision not found", 404),
    "GET /api/v1/pipelines/definitions/d1/yaml": refused("YAML not available", 503),
  });
  const view = page("pipelines");
  fireEvent.click(await view.findByRole("button", { name: "Details" }));
  const button = await view.findByRole("button", { name: "View revision", hidden: true });
  fireEvent.click(button);
  beside(await view.findByText("Revision not found"), button);
  fireEvent.click(view.getByRole("button", { name: "View YAML", hidden: true }));
  beside(await view.findByText("YAML not available"), view.getByRole("button", { name: "View YAML", hidden: true }));
});

test("the pipeline editor reports a failed roll back beside its revision", async () => {
  gateway({
    "GET /api/v1/pipelines/definitions/d1": { id: "d1", name: "Training", project_id: "p1", version: "1", revision: 2, jobs: [] },
    "GET /api/v1/pipelines/definitions/d1/revisions": { items: [{ revision: 2, message: "Second" }, { revision: 1, message: "First" }] },
    "POST /api/v1/pipelines/definitions/d1/revisions/1/rollback": refused("The definition changed", 409),
  });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="d1" onNavigate={() => {}} />);
  const button = await view.findByRole("button", { name: "Roll back" });
  await waitFor(() => assert.equal(button.matches(":disabled"), false));
  fireEvent.click(button);
  beside(await view.findByText("The definition changed"), button);
  view.getByRole("heading", { name: "Active schedules" });
});

test("the agent editor reports a refused save beside Save, with the way out of a conflict", async () => {
  const agent = { ...blankDefinition("p1"), id: "a1", revision: 1, name: "bug-fixer", description: "Fixes bugs", instructions: "Fix it" };
  let latest: unknown;
  const first = held();
  gateway({
    "GET /api/v1/agent-definitions/a1": agent,
    "PUT /api/v1/agent-definitions/a1": () => latest ? refused("Revision conflict", 409, { latest }) : first.answer(),
  });
  const view = render(<AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource="a1" onNavigate={() => {}} />);
  const save = (await view.findByRole("button", { name: "Save revision" })) as HTMLButtonElement;
  save.focus();
  fireEvent.click(save);
  await loseFocus(save);
  first.asked[0](refused("Model is not available"));
  beside(await view.findByText("Model is not available"), save);
  await waitFor(() => assert.ok(document.activeElement === save, "the keyboard stays on Save"));
  latest = { ...agent, revision: 2 };
  fireEvent.click(save);
  const conflict = await view.findByText("Someone else saved this agent after you opened it.");
  beside(conflict, save);
  assert.ok(conflict.nextElementSibling === view.getByRole("button", { name: "Discard my changes and load the latest revision" }), "the way out follows the message");
});

test("the agent editor reports a refused project beside Create project", async () => {
  gateway({ "POST /api/v1/projects": refused("Project limit reached", 403) });
  const view = render(<AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource="new" onNavigate={() => {}} />);
  fireEvent.click(await view.findByRole("button", { name: "New project" }));
  fireEvent.change(view.getByLabelText(/Project name/), { target: { value: "Claims" } });
  const create = view.getByRole("button", { name: "Create project" });
  fireEvent.click(create);
  beside(await view.findByText("Project limit reached"), create);
});

test("the team editor reports a refused save beside Save", async () => {
  gateway({ "PUT /api/v1/agent-teams/t1": refused("A member was deleted") });
  const team = { ...blankTeam("p1"), id: "t1", revision: 1, name: "code-change", coordinator: { instructions: "Coordinate", model: "llm" }, members: ["a1"] };
  const view = render(<TeamForm initial={team} writable notice="" onNotice={() => {}} onBack={() => {}} onStarted={() => {}} />);
  const save = view.getByRole("button", { name: "Save revision" });
  fireEvent.click(save);
  beside(await view.findByText("A member was deleted"), save);
});

test("the designer keeps canvas, validation and test case messages beside their own controls", async () => {
  const nodes = Array.from({ length: 100 }, (_, i) => ({ id: `n${i}`, kind: "prompt", name: `Prompt ${i}`, x: 40, y: 40, config: {} }));
  const design = { id: "d1", project_id: "p1", name: "Full", revision: 1, nodes, edges: [] };
  gateway({
    "GET /api/v1/agent-designs": { items: [design] },
    "GET /api/v1/agent-designs/components": { components: [{ kind: "prompt", label: "Prompt", config: [] }] },
    "GET /api/v1/agent-designs/d1/fixtures": { revision: 1, cases: [] },
    "POST /api/v1/agent-designs/d1/validate": refused("Validation is unavailable", 503),
    "PUT /api/v1/agent-designs/d1/fixtures": refused("Too many test cases"),
  });
  const view = render(<AgentDesigner view="agent-designer" identity={admin} project="p1" resource="d1" onNavigate={() => {}} />);
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "Full"));
  const add = await waitFor(() => {
    const found = view.container.querySelector<HTMLButtonElement>(".component-picker button");
    assert.ok(found, "the palette lists the component");
    return found;
  });
  fireEvent.click(add);
  const full = await view.findByText("A design can have at most 100 nodes.");
  assert.equal(full.getAttribute("role"), "alert");
  assert.ok(full.closest(".agent-graph-workspace"), "the message stands with the canvas");

  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  const validate = view.getByRole("button", { name: "Validate graph" });
  fireEvent.click(validate);
  beside(await view.findByText("Validation is unavailable"), validate);
  assert.ok(view.queryByText("A design can have at most 100 nodes."), "validating keeps the message about the canvas");

  fireEvent.click(view.getByRole("tab", { name: "Tests" }));
  const save = await view.findByRole("button", { name: "Save test cases" });
  fireEvent.click(save);
  beside(await view.findByText("Too many test cases"), save);
  assert.equal(view.container.querySelector("#design-message")?.textContent, "");
});

/** Two flows with two revisions and two schedules each. */
const flow = (id: string, name: string) => ({
  id, name, project_id: "p1", version: "1", jobs: [],
  triggers: [{ type: "schedule", cron: "0 1 * * *" }, { type: "schedule", cron: "0 2 * * *" }],
});
const FLOWS = {
  "GET /api/v1/pipelines/definitions": { items: [flow("a", "Flow A"), flow("b", "Flow B")] },
  "GET /api/v1/pipelines/definitions/a/revisions": { items: [{ revision: 1 }, { revision: 2 }] },
  "GET /api/v1/pipelines/definitions/b/revisions": { items: [{ revision: 1 }, { revision: 2 }] },
};
type View = ReturnType<typeof render>;
async function openFlow(view: View, name: string) {
  const row = (await view.findAllByText(name)).map((cell) => cell.closest("tr")).find(Boolean)!;
  fireEvent.click(within(row).getByRole("button", { name: "Details" }));
  const dialog = await view.findByRole("dialog", { name, hidden: true });
  await within(dialog).findAllByRole("button", { name: "View revision", hidden: true });
  return within(dialog);
}
const button = (scope: any, name: string, index = 0) =>
  scope.getAllByRole("button", { name, hidden: true })[index] as HTMLButtonElement;
const settle = () => act(() => new Promise((done) => setTimeout(done, 20)));

test("closing a flow drops its messages, so the next flow opens without them", async () => {
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions/a/yaml": refused("YAML not available", 503),
    "GET /api/v1/pipelines/definitions/a/revisions/1": refused("Revision not found", 404),
    "POST /api/v1/pipelines/definitions/a/triggers/0/pause": refused("The engine is offline", 503),
  });
  const view = page("pipelines");
  for (const next of ["Flow B", "Flow A"])
    for (const [name, message] of [
      ["View YAML", "YAML not available"], ["View revision", "Revision not found"], ["Pause", "The engine is offline"],
    ]) {
      const first = await openFlow(view, "Flow A");
      fireEvent.click(button(first, name));
      beside(await view.findByText(message), button(first, name));
      fireEvent.click(button(first, "Close Flow A"));
      const second = await openFlow(view, next);
      assert.deepEqual(second.queryAllByRole("alert", { hidden: true }).map((item) => item.textContent), []);
      fireEvent.click(button(second, `Close ${next}`));
    }
  const dialog = await openFlow(view, "Flow A");
  fireEvent.click(button(dialog, "View YAML"));
  await view.findByText("YAML not available");
  fireEvent.click(button(dialog, "View revision"));
  await view.findByText("Revision not found");
  assert.ok(view.queryByText("YAML not available"), "another place keeps its own message");
});

test("a late answer about one flow never appears in the dialog of another", async () => {
  const yaml = held(), pause = held(), restore = held();
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions/a/yaml": yaml.answer,
    "POST /api/v1/pipelines/definitions/a/triggers/0/pause": pause.answer,
    "POST /api/v1/pipelines/definitions/a/revisions/1/rollback": restore.answer,
  });
  const view = page("pipelines");
  const leave = async (name: string, asked: unknown[], count: number) => {
    const first = await openFlow(view, "Flow A");
    fireEvent.click(button(first, name));
    await waitFor(() => assert.equal(asked.length, count));
    fireEvent.click(button(first, "Close Flow A"));
    return openFlow(view, "Flow B");
  };
  const close = () => fireEvent.click(button(view, "Close Flow B"));

  let second = await leave("View YAML", yaml.asked, 1);
  yaml.asked[0](refused("YAML not available", 503));
  await settle();
  assert.equal(view.queryByText("YAML not available")?.textContent, undefined);
  close();

  second = await leave("View YAML", yaml.asked, 2);
  yaml.asked[1]({ yaml: "name: flow-a" });
  await settle();
  assert.doesNotMatch(view.getByRole("dialog", { hidden: true }).textContent!, /flow-a/, "the YAML of A is not offered as that of B");
  close();

  second = await leave("Pause", pause.asked, 1);
  assert.equal(button(second, "Pause").disabled, false, "B does not wait for A");
  pause.asked[0](refused("The engine is offline", 503));
  // The person is told, in words that cannot be read as an error of flow B.
  const late = await view.findByText("An action you started earlier did not succeed: The engine is offline");
  assert.equal(late.closest("dialog")?.textContent, undefined);
  assert.equal(second.queryAllByRole("alert", { hidden: true }).length, 0);
  close();

  second = await leave("Pause", pause.asked, 2);
  pause.asked[1](flow("a", "Flow A"));
  await settle();
  assert.equal(view.getByRole("dialog", { hidden: true }).getAttribute("aria-label"), "Flow B", "the dialog stays on B");
  close();

  second = await leave("Restore revision", restore.asked, 1);
  restore.asked[0]({});
  await settle();
  assert.ok(view.queryByRole("dialog", { name: "Flow B", hidden: true }), "restoring A does not close B");
});

test("restoring a revision closes the document that was open below the flow", async () => {
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions/a/yaml": { yaml: "name: flow-a" },
    "POST /api/v1/pipelines/definitions/a/revisions/1/rollback": {},
  });
  const view = page("pipelines");
  const first = await openFlow(view, "Flow A");
  fireEvent.click(button(first, "View YAML"));
  await waitFor(() => assert.match(view.getByRole("dialog", { hidden: true }).textContent!, /name: flow-a/));
  fireEvent.click(button(first, "Restore revision"));
  await waitFor(() => assert.equal(view.queryAllByRole("dialog", { hidden: true }).length, 0));
  const second = await openFlow(view, "Flow B");
  assert.doesNotMatch(view.getByRole("dialog", { hidden: true }).textContent!, /flow-a/);
  assert.equal(second.queryAllByRole("button", { name: "Download YAML", hidden: true }).length, 0);
});

test("a revision row shows what its newest action reported", async () => {
  const read = held();
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions/a/revisions/1": read.answer,
    "POST /api/v1/pipelines/definitions/a/revisions/1/rollback": refused("Restore refused", 409),
  });
  const view = page("pipelines");
  const dialog = await openFlow(view, "Flow A");
  const errors = () => dialog.queryAllByRole("alert", { hidden: true }).map((item) => item.textContent);
  const restore = async () => {
    fireEvent.click(button(dialog, "Restore revision"));
    await waitFor(() => assert.deepEqual(errors(), ["Restore refused"]));
  };
  await restore();
  fireEvent.click(button(dialog, "View revision"));
  await waitFor(() => assert.equal(read.asked.length, 1));
  read.asked[0](refused("Revision not found", 404));
  await waitFor(() => assert.deepEqual(errors(), ["Revision not found"]));
  await restore();
  fireEvent.click(button(dialog, "View revision"));
  await waitFor(() => assert.equal(read.asked.length, 2));
  read.asked[1]({ note: "first" });
  await waitFor(() => assert.deepEqual(errors(), []));
});

test("answers that arrive out of order stay with the revision they are about", async () => {
  const one = held(), two = held();
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions/a/revisions/1": one.answer,
    "GET /api/v1/pipelines/definitions/a/revisions/2": two.answer,
  });
  const view = page("pipelines");
  const dialog = await openFlow(view, "Flow A");
  const first = button(dialog, "View revision", 0), second = button(dialog, "View revision", 1);
  fireEvent.click(first);
  fireEvent.click(second);
  await waitFor(() => assert.equal(one.asked.length + two.asked.length, 2));
  two.asked[0]({ yaml: "name: second" });
  await waitFor(() => assert.match(view.getByRole("dialog", { hidden: true }).textContent!, /name: second/));
  one.asked[0](refused("Revision not found", 404));
  beside(await view.findByText("Revision not found"), first);
  assert.ok(view.getByText("Revision not found").closest("tr") !== second.closest("tr")!.nextElementSibling, "revision 2 shows no error");

  // The older of two answers for the same revision no longer counts.
  fireEvent.click(first);
  fireEvent.click(first);
  await waitFor(() => assert.equal(one.asked.length, 3));
  one.asked[2]({ yaml: "name: newest" });
  await waitFor(() => assert.match(view.getByRole("dialog", { hidden: true }).textContent!, /name: newest/));
  one.asked[1](refused("Revision not found", 404));
  await settle();
  assert.equal(view.queryByText("Revision not found")?.textContent, undefined);
  fireEvent.click(first);
  fireEvent.click(second);
  await waitFor(() => assert.equal(two.asked.length, 2));
  two.asked[1]({ yaml: "name: second" });
  await settle();
  one.asked[3]({ yaml: "name: late" });
  await settle();
  assert.doesNotMatch(view.getByRole("dialog", { hidden: true }).textContent!, /name: late/, "the revision asked for last stays");
});

test("a schedule that cannot be paused says so under that schedule", async () => {
  gateway({ ...FLOWS, "POST /api/v1/pipelines/definitions/a/triggers/0/pause": refused("The engine is offline", 503) });
  const view = page("pipelines");
  const dialog = await openFlow(view, "Flow A");
  fireEvent.click(button(dialog, "Pause", 0));
  const message = await view.findByText("The engine is offline");
  beside(message, button(dialog, "Pause", 0));
  assert.ok(message.nextElementSibling?.contains(button(dialog, "Pause", 1)), "the message comes before the second schedule");
});

test("the pipeline editor keeps a message with the flow it is about", async () => {
  const compare = held();
  const answers: Record<string, unknown> = { "GET /api/v1/pipelines/definitions/a/revisions/1": compare.answer };
  for (const id of ["a", "b"]) {
    answers[`GET /api/v1/pipelines/definitions/${id}`] = { ...flow(id, id), revision: 2 };
    answers[`GET /api/v1/pipelines/definitions/${id}/revisions`] = { items: [{ revision: 2 }, { revision: 1 }] };
  }
  gateway(answers);
  const editor = (resource: string) => <PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(editor("a"));
  fireEvent.click(await view.findByRole("button", { name: "Compare with current" }));
  await waitFor(() => assert.equal(compare.asked.length, 1));
  view.rerender(editor("b"));
  await view.findByRole("button", { name: "Compare with current" });
  compare.asked[0](refused("Revision not found", 404));
  await settle();
  assert.equal(view.queryByText("Revision not found")?.textContent, undefined);
});

test("loading the latest design clears the failure of the first attempt", async () => {
  const design = { id: "d1", project_id: "p1", name: "Mine", revision: 1, nodes: [], edges: [] };
  const load = held();
  gateway({
    "GET /api/v1/agent-designs": { items: [design] },
    "GET /api/v1/agent-designs/components": { components: [] },
    "PUT /api/v1/agent-designs/d1": refused("Revision conflict", 409, { latest: {} }),
    "GET /api/v1/agent-designs/d1": load.answer,
  });
  const view = render(<AgentDesigner view="agent-designer" identity={admin} project="p1" resource="d1" onNavigate={() => {}} />);
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "Mine"));
  const header = view.container.querySelector("#design-message")!;
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  const again = await view.findByRole("button", { name: "Load latest revision" });
  fireEvent.click(again);
  await waitFor(() => assert.equal(load.asked.length, 1));
  load.asked[0](refused("Gateway unavailable", 503));
  await waitFor(() => assert.match(header.textContent!, /Gateway unavailable/));
  fireEvent.click(again);
  fireEvent.click(again);
  await waitFor(() => assert.equal(load.asked.length, 3));
  load.asked[2]({ ...design, name: "Theirs", revision: 2 });
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "Theirs"));
  assert.equal(header.textContent, "");
  assert.equal(view.queryByRole("button", { name: "Load latest revision" })?.textContent, undefined);
  load.asked[1](refused("Gateway unavailable", 503));
  await settle();
  assert.equal(header.textContent, "", "a late failure of an older attempt says nothing");
});

test("a comparison is the newest one asked for, and ends with a new current revision", async () => {
  const one = held(), two = held();
  const at = (revision: number) => ({ ...flow("a", "a"), revision });
  let current = 3;
  gateway({
    "GET /api/v1/pipelines/definitions/a": () => at(current),
    "GET /api/v1/pipelines/definitions/a/revisions": () => ({ items: [3, 2, 1].map((revision) => ({ revision })) }),
    "GET /api/v1/pipelines/definitions/a/yaml": { yaml: "name: current" },
    "GET /api/v1/pipelines/definitions/a/revisions/1": one.answer,
    "GET /api/v1/pipelines/definitions/a/revisions/2": two.answer,
    "POST /api/v1/pipelines/definitions/a/revisions/1/rollback": () => ({ revision: (current = 4) }),
  });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="a" onNavigate={() => {}} />);
  await waitFor(() => assert.equal(view.getAllByRole("button", { name: "Compare with current" }).length, 2));
  const [second, first] = view.getAllByRole("button", { name: "Compare with current" });
  const shown = () => view.queryByRole("region", { name: "Line differences" })?.textContent;
  fireEvent.click(first);
  await waitFor(() => assert.equal(one.asked.length, 1));
  fireEvent.click(second);
  await waitFor(() => assert.equal(two.asked.length, 1));
  two.asked[0]({ yaml: "name: second" });
  await waitFor(() => assert.match(shown() || "", /Revision 2 to current/));
  one.asked[0]({ yaml: "name: first" });
  await settle();
  assert.match(shown()!, /Revision 2 to current/, "the slower answer does not replace it");
  fireEvent.click(view.getAllByRole("button", { name: "Roll back" })[1]);
  await view.findByText("Restored revision 1.");
  assert.equal(shown(), undefined, "the comparison was with the previous revision");
});

/** The editor of flow A, which the test can turn into the editor of flow B. */
async function editor(extra: Record<string, unknown> = {}) {
  gateway({
    ...Object.fromEntries(["a", "b"].map((id) => [`GET /api/v1/pipelines/definitions/${id}`, { ...flow(id, `flow-${id}`), revision: 2 }])),
    ...extra,
  });
  const at = (resource: string) => <><LateFailures /><PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource={resource} onNavigate={() => {}} /></>;
  const view = render(at("a"));
  const name = () => view.getByLabelText("Name") as HTMLInputElement;
  const shown = (id: string) => waitFor(() => assert.equal(name().value, `flow-${id}`));
  await shown("a");
  const mode = () => view.getByRole("tab", { selected: true }).textContent;
  return { view, name, mode, show: async (id: string) => { view.rerender(at(id)); await shown(id); } };
}

test("the pipeline editor loads the flow that its address names", async () => {
  const { show } = await editor();
  await show("b");
  await show("a");
});

test("the saved YAML of one flow never opens in the editor of another", async () => {
  const yaml = held();
  const { view, mode, show } = await editor({ "GET /api/v1/pipelines/definitions/a/yaml": yaml.answer });
  fireEvent.click(view.getByRole("button", { name: "View saved YAML" }));
  await waitFor(() => assert.equal(yaml.asked.length, 1));
  await show("b");
  yaml.asked[0]({ yaml: "name: flow-a" });
  await settle();
  assert.equal(mode(), "Form");
});

test("switching one flow to YAML does not switch the next one", async () => {
  const check = held();
  const { view, mode, show } = await editor({ "POST /api/v1/pipelines/validate": check.answer });
  const before = check.asked.length;
  fireEvent.click(view.getByRole("tab", { name: "YAML" }));
  await waitFor(() => assert.ok(check.asked.length > before));
  const answer = check.asked[before];
  await show("b");
  answer({ valid: true, issues: [], yaml: "name: flow-a", request: flow("a", "flow-a"), layers: [] });
  await settle();
  assert.equal(mode(), "Form");
});

test("pausing one flow neither reloads nor reports under the next one", async () => {
  const pause = held();
  const { view, name, show } = await editor({ "POST /api/v1/pipelines/definitions/a/triggers/0/pause": pause.answer });
  const press = async (count: number) => {
    fireEvent.click(view.getAllByRole("button", { name: "Pause" })[0]);
    await waitFor(() => assert.equal(pause.asked.length, count));
    await show("b");
  };
  await press(1);
  fireEvent.change(name(), { target: { value: "my edit" } });
  pause.asked[0]({});
  await settle();
  assert.equal(name().value, "my edit", "unsaved work stays");
  await show("a");
  await press(2);
  pause.asked[1](refused("The engine is offline", 503));
  await view.findByText("An action you started earlier did not succeed: The engine is offline");
});

const DESIGNS = ["d1", "d2"].map((id) => ({ id, project_id: "p1", name: `Design ${id}`, revision: 1, nodes: [], edges: [] }));
function designs(extra: Record<string, unknown>) {
  gateway({ "GET /api/v1/agent-designs": { items: DESIGNS }, "GET /api/v1/agent-designs/components": { components: [] }, ...extra });
  const view = render(<><LateFailures /><AgentDesigner view="agent-designer" identity={admin} project="p1" resource="d1" onNavigate={() => {}} /></>);
  const shown = (id: string) => waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, `Design ${id}`));
  const choose = async (id: string) => {
    fireEvent.change(view.container.querySelector("#design-list")!, { target: { value: id } });
    await shown(id);
  };
  return { view, shown, choose };
}

test("a validation answers only for the design it was asked about", async () => {
  const check = held();
  const { view, shown, choose } = designs({ "POST /api/v1/agent-designs/d1/validate": check.answer });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  const ask = async (count: number) => {
    fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
    await waitFor(() => assert.equal(check.asked.length, count));
  };
  await ask(1);
  await choose("d2");
  check.asked[0]({ runnable: true, issues: [] });
  await settle();
  assert.equal(view.queryByText("Runnable")?.textContent, undefined);
  await choose("d1");
  await ask(2);
  await choose("d2");
  check.asked[1](refused("Validation is unavailable", 503));
  await settle();
  assert.equal(view.queryByText(/Validation is unavailable/)?.textContent, undefined, "a check that nobody waits for says nothing");
  // A refresh of the same revision does not lose the answer.
  await choose("d1");
  await ask(3);
  act(() => { window.dispatchEvent(new window.Event("kionga:refresh")); });
  await settle();
  check.asked[2]({ runnable: true, issues: [] });
  await view.findByText("Runnable");
});

test("a late refusal about one design is not shown as one of another", async () => {
  const cases = held();
  const { view, shown, choose } = designs({ "PUT /api/v1/agent-designs/d1/fixtures": cases.answer });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Tests" }));
  fireEvent.click(await view.findByRole("button", { name: "Save test cases" }));
  await waitFor(() => assert.equal(cases.asked.length, 1));
  await choose("d2");
  assert.equal(view.getByRole("tab", { name: "Tests" }).getAttribute("aria-selected"), "true", "the open panel stays");
  cases.asked[0](refused("Too many test cases"));
  await waitFor(() => assert.equal(view.queryAllByText(/Too many test cases/).length, 1));
  assert.equal(view.getByText(/Too many test cases/).textContent, "An action you started earlier did not succeed: Too many test cases");
});

test("a run of one design does not start in the playground of another", async () => {
  const start = held();
  const { view, shown, choose } = designs({ "POST /api/v1/agent-designs/d1/runs": start.answer });
  await shown("d1");
  const message = () => view.getByRole("textbox", { name: "Message" }) as HTMLTextAreaElement;
  fireEvent.change(message(), { target: { value: "Hello" } });
  fireEvent.submit(message().closest("form")!);
  await waitFor(() => assert.equal(start.asked.length, 1));
  await choose("d2");
  start.asked[0]({ id: "run-of-d1" });
  await settle();
  assert.doesNotMatch(view.container.querySelector(".designer-studio")!.textContent!, /Hello|Working/);
});

test("the studio keeps the evaluation that was asked for last", async () => {
  const evaluation = held();
  const row = (id: string) => ({ id, status: "completed", completed: 0, case_count: 0 });
  const { view, shown } = designs({
    "GET /api/v1/agent-designs/d1/evaluations": { items: [row("e1"), row("e2")] },
    "GET /api/v1/agent-evaluations/e1": evaluation.answer,
    "GET /api/v1/agent-evaluations/e2": row("e2"),
  });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Evaluations" }));
  const views = await view.findAllByRole("button", { name: "View" });
  fireEvent.click(views[0]);
  await waitFor(() => assert.equal(evaluation.asked.length, 1));
  fireEvent.click(views[1]);
  await view.findByRole("heading", { name: "Evaluation e2" });
  evaluation.asked[0](row("e1"));
  await settle();
  assert.equal(view.queryAllByRole("heading", { name: "Evaluation e2" }).length, 1);
});

/** One control for each shared way to report a failure. */
function Actor({ kind, task }: { kind: string; task: () => Promise<unknown> }) {
  const action = useAction(), notes = usePlacedFeedback();
  if (kind === "Form") return <Form fields={[]} submit="Go" onSubmit={task} />;
  if (kind === "ActionForm") return <ActionForm fields={[{ name: "name", label: "Name" }]} submit="Go" onSubmit={task} />;
  const start = {
    "useAction": () => action.run(task, "Done.", "row").catch(() => {}),
    "useAction.read": () => action.read(task, "row", () => {}),
    "usePlacedFeedback": () => task().catch((failure) => notes.fail("row", failure.message)),
  }[kind]!;
  return <><button onClick={() => void start()}>Go</button>{action.feedbackAt("row")}{notes.at("row")}</>;
}
test("a refusal is reported once, whether its control is still on screen or not", async () => {
  for (const kind of ["useAction", "Form", "ActionForm", "usePlacedFeedback", "useAction.read"])
    for (const leaves of [false, true]) {
      let refuse = (_: Error) => {};
      const task = () => new Promise((_, reject) => { refuse = reject; });
      const at = (part: React.ReactNode) => <><LateFailures />{part}</>;
      const view = render(at(<Actor kind={kind} task={task} />));
      fireEvent.click(view.getByRole("button", { name: "Go" }));
      await settle();
      if (leaves) view.rerender(at(null));
      refuse(new Error("Refused by the gateway"));
      await settle();
      const alerts = view.queryAllByRole("alert").map((item) => item.textContent);
      const late = "An action you started earlier did not succeed: Refused by the gatewayDismiss";
      assert.deepEqual(alerts, !leaves ? ["Refused by the gateway"] : kind === "useAction.read" ? [] : [late], `${kind}, left: ${leaves}`);
      if (leaves && alerts.length) {
        fireEvent.click(view.getByRole("button", { name: "Dismiss" }));
        assert.equal(view.queryAllByRole("alert").length, 0);
      }
      cleanup();
    }
});

const LATE = "An action you started earlier did not succeed: ";
const alerts = (view: View) => view.queryAllByRole("alert", { hidden: true }).map((item) => item.textContent);
/** A flow can only be saved into a project that the editor offers. */
const PROJECT = { "GET /api/v1/project-options": { items: [{ id: "p1", name: "Project" }] } };
/** Answers a check of a flow the way the gateway does, in the text it was given. */
const checked = (body: any) => ({ valid: true, issues: [], layers: [], request: body.request || flow("x", "x"), yaml: body.yaml ?? `name: ${body.request.name}` });

test("YAML that is already open for one flow is never saved into another", async () => {
  const saved: any[] = [];
  const { view, mode, show } = await editor({
    ...PROJECT,
    "GET /api/v1/pipelines/definitions/a/yaml": { yaml: "name: flow-a" },
    "POST /api/v1/pipelines/validate": checked,
    "PUT /api/v1/pipelines/definitions/b/yaml": (body: any) => { saved.push(body); return { id: "b", revision: 3 }; },
  });
  fireEvent.click(view.getByRole("button", { name: "View saved YAML" }));
  await waitFor(() => assert.equal(mode(), "YAML"));
  await show("b");
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await waitFor(() => assert.equal(saved.length, 1));
  assert.equal(saved[0].yaml, "name: flow-b");
});

test("a flow opens in the form, whatever the flow before it was shown in", async () => {
  const { view, mode, show } = await editor({ "GET /api/v1/pipelines/definitions/a/yaml": { yaml: "name: flow-a" } });
  fireEvent.click(view.getByRole("button", { name: "View saved YAML" }));
  await waitFor(() => assert.equal(mode(), "YAML"));
  await show("b");
  assert.equal(mode(), "Form");
});

test("a revision message typed for one flow is not offered for the next", async () => {
  const { view, show } = await editor();
  const message = () => view.getByLabelText("Revision message") as HTMLInputElement;
  fireEvent.change(message(), { target: { value: "Fix flow A" } });
  await show("b");
  assert.equal(message().value, "");
});

test("a new flow keeps its editor and its message when the save gives it an id", async () => {
  gateway({
    ...PROJECT,
    "GET /api/v1/pipelines/definitions/n1": { ...flow("n1", "new-flow"), revision: 1 },
    "POST /api/v1/pipelines/validate": checked,
    "POST /api/v1/pipelines/definitions/yaml": { id: "n1", revision: 1 },
  });
  const at = (resource: string) => <PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at(""));
  await view.findByRole("option", { name: "Project" });
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await view.findByText("Saved as revision 1.");
  view.rerender(at("n1"));
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "new-flow"));
  assert.equal(view.queryAllByText("Saved as revision 1.").length, 1);
  view.rerender(at(""));
  await settle();
  assert.equal(view.queryAllByText("Saved as revision 1.").length, 0, "the next new flow starts empty");
});

test("the Form and YAML tabs follow the arrow keys and keep one tab in the Tab order", async () => {
  const { view, mode } = await editor({ "POST /api/v1/pipelines/validate": checked });
  const inOrder = () => view.getAllByRole("tab").filter((tab) => tab.tabIndex === 0).map((tab) => tab.textContent);
  assert.deepEqual(inOrder(), ["Form"]);
  view.getByRole("tab", { name: "Form" }).focus();
  for (const [key, name] of [["ArrowRight", "YAML"], ["ArrowRight", "Form"], ["End", "YAML"], ["Home", "Form"]]) {
    fireEvent.keyDown(document.activeElement!, { key });
    await waitFor(() => assert.equal(mode(), name));
    assert.equal(document.activeElement?.textContent, name);
    assert.deepEqual(inOrder(), [name]);
  }
  const panel = view.getByRole("tabpanel");
  assert.equal(view.getByRole("tab", { selected: true }).getAttribute("aria-controls"), panel.id);
  // Each switch waits for a check. The last key counts, not the last answer.
  fireEvent.keyDown(document.activeElement!, { key: "ArrowRight" });
  fireEvent.keyDown(document.activeElement!, { key: "ArrowLeft" });
  await settle();
  assert.equal(mode(), "Form");
  assert.equal(document.activeElement?.textContent, "Form");
});

for (const [name, view, list, open, path] of [
  ["prediction", "models", "GET /api/v1/models", "Test", "POST /api/v1/models/a/predict"],
  ["function result", "functions", "GET /api/v1/functions", "Invoke", "POST /api/v1/functions/a/invoke"],
])
  test(`a late ${name} never shows in the dialog of another item`, async () => {
    const answer = held();
    gateway({
      [list]: { configured: true, items: ["a", "b"].map((id) => ({ id, name: id, project_id: "p1", version: "1", endpoint_url: "http://model" })) },
      [path]: answer.answer,
    });
    const shown = page(view);
    fireEvent.click((await shown.findAllByRole("button", { name: open }))[0]);
    fireEvent.submit(shown.container.querySelector("dialog form")!);
    await waitFor(() => assert.equal(answer.asked.length, 1));
    fireEvent.click(shown.getByRole("button", { name: /^Close / , hidden: true }));
    fireEvent.click(shown.getAllByRole("button", { name: open })[1]);
    answer.asked[0]({ answered: "for-a" });
    await settle();
    assert.doesNotMatch(shown.container.querySelector("dialog")!.textContent!, /for-a/);
  });

test("the history of one feature view never shows for another", async () => {
  const versions = held();
  gateway({
    "GET /api/v1/features/views": { items: [{ name: "a" }, { name: "b" }] },
    "GET /api/v1/features/a/versions": versions.answer,
    "GET /api/v1/features/b/versions": { items: ["of-b"] },
  });
  const view = page("features");
  const rows = await view.findAllByRole("button", { name: "Schema and lineage" });
  fireEvent.click(rows[0]);
  await waitFor(() => assert.equal(versions.asked.length, 1));
  fireEvent.click(view.getByRole("button", { name: "Close a", hidden: true }));
  fireEvent.click(rows[1]);
  await waitFor(() => assert.match(view.container.querySelector("dialog")!.textContent!, /of-b/));
  versions.asked[0]({ items: ["of-a"] });
  await settle();
  assert.doesNotMatch(view.container.querySelector("dialog")!.textContent!, /of-a/);
});

test("a late save of one group does not close the dialog of another", async () => {
  const save = held();
  gateway({
    "GET /api/v1/admin/iam/groups": { items: [{ id: "a", name: "A" }, { id: "b", name: "B" }] },
    "PUT /api/v1/admin/iam/groups/a": save.answer,
  });
  const view = page("access");
  fireEvent.click(view.getByRole("tab", { name: "Groups" }));
  fireEvent.click((await view.findAllByRole("button", { name: "Edit" }))[0]);
  fireEvent.submit(view.container.querySelector("dialog form")!);
  await waitFor(() => assert.equal(save.asked.length, 1));
  fireEvent.click(view.getByRole("button", { name: "Close Edit A", hidden: true }));
  fireEvent.click(view.getAllByRole("button", { name: "Edit" })[1]);
  save.asked[0]({});
  await settle();
  assert.equal(view.queryAllByRole("dialog", { name: "Edit B", hidden: true }).length, 1);
});

test("a policy history that arrives late does not replace the dialog that is open", async () => {
  const history = held();
  gateway({
    "GET /api/v1/admin/iam/policies": { items: [{ id: "a", name: "A" }, { id: "b", name: "Built in", managed: true }] },
    "GET /api/v1/admin/iam/policies/a/revisions": history.answer,
  });
  const view = page("access");
  fireEvent.click(view.getByRole("tab", { name: "Policies" }));
  fireEvent.click(await view.findByRole("button", { name: "History" }));
  await waitFor(() => assert.equal(history.asked.length, 1));
  fireEvent.click(view.getByRole("button", { name: "View" }));
  history.asked[0]({ items: [{ version: 1, author: "ada", policy: {} }] });
  await settle();
  assert.equal(view.queryAllByRole("dialog", { name: "Built in", hidden: true }).length, 1);
});

test("data of the previous address is never handed out for the next one", async () => {
  gateway({ "GET /a": { of: "/a" }, "GET /b": { of: "/b" } });
  const seen: string[] = [];
  function Reader({ path }: { path: string }) {
    const { data } = useResource(path);
    if (data) seen.push(`${path} shows ${data.of}`);
    return null;
  }
  const view = render(<Reader path="/a" />);
  await settle();
  view.rerender(<Reader path="/b" />);
  await settle();
  assert.deepEqual([...new Set(seen)], ["/a shows /a", "/b shows /b"]);
});

test("a refused revocation is reported after the person went to another tab", async () => {
  const revoke = held();
  gateway({ "GET /api/v1/admin/users": { items: [{ subject: "ada", role: "user" }] }, "DELETE /api/v1/admin/users/ada": revoke.answer });
  const view = page("access");
  fireEvent.click(await view.findByRole("button", { name: "Revoke access" }));
  await waitFor(() => assert.equal(revoke.asked.length, 1));
  fireEvent.click(view.getByRole("tab", { name: "Groups" }));
  revoke.asked[0](refused("The last administrator cannot be removed"));
  await view.findByText(LATE + "The last administrator cannot be removed");
  fireEvent.click(view.getByRole("tab", { name: "Users" }));
  await view.findByRole("button", { name: "Revoke access" });
  assert.equal(view.getAllByText(/The last administrator/).length, 1, "it is not repeated at the row");
});

test("a refused save of test cases is reported after the person went to another panel", async () => {
  const cases = held();
  const { view, shown } = designs({ "PUT /api/v1/agent-designs/d1/fixtures": cases.answer });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Tests" }));
  fireEvent.click(await view.findByRole("button", { name: "Save test cases" }));
  await waitFor(() => assert.equal(cases.asked.length, 1));
  fireEvent.click(view.getByRole("tab", { name: "Settings" }));
  cases.asked[0](refused("Too many test cases"));
  await view.findByText(LATE + "Too many test cases");
});

/** Reviews a case of evaluation e1, and opens e2 before the answer arrives. */
async function reviewAndLeave() {
  const review = held();
  const row = (id: string) => ({ id, status: "completed", completed: 1, case_count: 1, cases: [{ id: "case-1", passed: true }] });
  const { view, shown } = designs({
    "GET /api/v1/agent-designs/d1/evaluations": { items: [row("e1"), row("e2")] },
    "GET /api/v1/agent-evaluations/e1": row("e1"),
    "GET /api/v1/agent-evaluations/e2": row("e2"),
    "POST /api/v1/agent-evaluations/e1/cases/case-1/review": review.answer,
  });
  await shown("d1");
  window.prompt = () => "";
  fireEvent.click(view.getByRole("tab", { name: "Evaluations" }));
  const views = await view.findAllByRole("button", { name: "View" });
  fireEvent.click(views[0]);
  fireEvent.change(await view.findByLabelText("Review case case-1"), { target: { value: "accepted" } });
  await waitFor(() => assert.equal(review.asked.length, 1));
  fireEvent.click(views[1]);
  await view.findByRole("heading", { name: "Evaluation e2" });
  return { view, answer: async (value: unknown) => { review.asked[0](value); await settle(); }, row };
}
test("a late review of one evaluation does not replace the one that is open", async () => {
  const { view, answer, row } = await reviewAndLeave();
  await answer(row("e1"));
  assert.equal(view.queryAllByRole("heading", { name: "Evaluation e2" }).length, 1);
});
test("a refused review is not shown at the same case of another evaluation", async () => {
  const { view, answer } = await reviewAndLeave();
  await answer(refused("The review is closed", 409));
  assert.deepEqual(alerts(view), [LATE + "The review is closedDismiss"]);
});

test("the result of saving one design is not shown on the next", async () => {
  const { view, shown, choose } = designs({ "PUT /api/v1/agent-designs/d1": { ...DESIGNS[0], revision: 2 } });
  await shown("d1");
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  await view.findByText("Saved revision 2.");
  await choose("d2");
  assert.equal(view.queryAllByText("Saved revision 2.").length, 0);
});

test("a new design stays on screen while the list does not know it yet", async () => {
  const design = { project_id: "p1", name: "Fresh", description: "", revision: 1, nodes: [], edges: [] };
  const list = held();
  let first = true;
  gateway({
    "GET /api/v1/agent-designs": () => (first ? ((first = false), { items: [] }) : list.answer()),
    "GET /api/v1/agent-designs/components": { components: [] },
    "POST /api/v1/agent-designs": (body: any) => ({ ...design, ...body, id: "n1", revision: 1 }),
  });
  const at = (resource: string) => <AgentDesigner view="agent-designer" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at(""));
  const name = () => view.getByLabelText("Name") as HTMLInputElement;
  await waitFor(() => name());
  fireEvent.change(name(), { target: { value: "Fresh" } });
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  await view.findByText("Saved revision 1.");
  view.rerender(at("n1"));
  await settle();
  assert.equal(name().value, "Fresh");
  assert.equal(view.queryAllByText("Saved revision 1.").length, 1);
});

/** A page whose form sends its request through the page's own action. */
function FormOverAction({ task, open = true }: { task: () => Promise<unknown>; open?: boolean }) {
  const action = useAction();
  return <>{action.feedback}{open && <Form fields={[]} submit="Go" onSubmit={() => action.run(task)} />}</>;
}
for (const open of [true, false])
  test(`a page action inside a form reports a refusal once, with the form ${open ? "open" : "closed"}`, async () => {
    let refuse = (_: Error) => {};
    const task = () => new Promise((_, reject) => { refuse = reject; });
    const at = (shown: boolean) => <><LateFailures /><FormOverAction task={task} open={shown} /></>;
    const view = render(at(true));
    fireEvent.click(view.getByRole("button", { name: "Go" }));
    await settle();
    view.rerender(at(open));
    refuse(new Error("Refused by the gateway"));
    await settle();
    assert.deepEqual(alerts(view), ["Refused by the gateway"]);
    if (open) assert.ok(view.getByRole("alert").closest("form"), "it stands in the form, which covers the page");
  });

test("a refused model deployment is reported once, in its dialog", async () => {
  gateway({
    "GET /api/v1/models": { items: [{ id: "a", name: "a", version: "1", project_id: "p1" }] },
    "POST /api/v1/models/a/deploy": refused("No capacity is left"),
  });
  const view = page("models");
  fireEvent.click(await view.findByRole("button", { name: "Deploy" }));
  fireEvent.submit(view.container.querySelector("dialog form")!);
  const message = await view.findByText("No capacity is left");
  await settle();
  assert.equal(view.getAllByText("No capacity is left").length, 1);
  assert.ok(message.closest("dialog"));
});

/** The part that asked stays on screen, but the place of its message can go. */
function Panels({ task, onRefused }: { task: () => Promise<unknown>; onRefused?: "leave" | "again" | "hide" }) {
  const action = useAction(), [tab, setTab] = useState("one");
  const start = () => void action.run(task, "Done.", "row").catch(() => {
    if (onRefused === "leave") setTab("two");
    if (onRefused === "again") void action.run(() => new Promise(() => {}), "Done.", "row");
  });
  return <>
    <button onClick={start}>Go</button><button onClick={() => setTab("two")}>Leave</button>
    {tab === "one" && <div hidden={onRefused === "hide"}>{action.feedbackAt("row")}</div>}
  </>;
}
for (const [name, onRefused] of [
  ["its place is gone", undefined],
  ["its place goes before it could show", "leave"],
  ["the action runs again before it could show", "again"],
  ["its place is hidden", "hide"],
] as const)
  test(`a refusal goes to the notice when ${name}`, async () => {
    let refuse = (_: Error) => {};
    const task = () => new Promise((_, reject) => { refuse = reject; });
    const view = render(<><LateFailures /><Panels task={task} onRefused={onRefused} /></>);
    fireEvent.click(view.getByRole("button", { name: "Go" }));
    await settle();
    if (!onRefused) fireEvent.click(view.getByRole("button", { name: "Leave" }));
    refuse(new Error("Refused by the gateway"));
    await settle();
    assert.deepEqual(alerts(view), [LATE + "Refused by the gatewayDismiss"]);
  });

test("a refusal that arrives while no notice is on screen waits for one", async () => {
  let refuse = (_: Error) => {};
  const task = () => new Promise((_, reject) => { refuse = reject; });
  const view = render(<Actor kind="Form" task={task} />);
  fireEvent.click(view.getByRole("button", { name: "Go" }));
  await settle();
  view.rerender(<></>);
  refuse(new Error("Refused by the gateway"));
  await settle();
  view.rerender(<LateFailures />);
  assert.deepEqual(alerts(view), [LATE + "Refused by the gatewayDismiss"]);
});

const RAG = {
  id: "r1", name: "Help", project_id: "p1", knowledge_base_ids: ["kb"], revision: 1, chunks: 0, sources: [], status: "empty",
  settings: { mode: "extractive", chunk_size: 120, overlap: 20, min_score: 0.1, top_k: 4, blocked_terms: [], system_prompt: "", user_prompt: "{question}" },
};
for (const [name, path, part] of [
  ["knowledge base search", "PUT /api/v1/rags/r1", <RagsView view="rags" identity={admin} project="p1" resource="r1" onNavigate={() => {}} />],
  ["agent", "POST /api/v1/agent-definitions", <AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource="new" onNavigate={() => {}} />],
  ["team", "POST /api/v1/agent-teams", <TeamForm initial={{ ...blankTeam("p1"), name: "crew", coordinator: { instructions: "Coordinate", model: "llm" }, members: ["a1"] }} writable notice="" onNotice={() => {}} onBack={() => {}} onStarted={() => {}} />],
] as const)
  test(`a late save of one ${name} leaves the address of the next page alone`, async () => {
    const save = held();
    gateway({
      "GET /api/v1/rags": { items: [RAG], bases: [{ id: "kb", name: "Docs", project_id: "p1", backend: "local" }], defaults: RAG.settings },
      "GET /api/v1/agent-definitions": { items: [{ ...blankDefinition("p1"), id: "a1", name: "Helper" }] },
      [path]: save.answer,
    });
    const view = render(<main>{part}</main>);
    if (name === "knowledge base search") {
      fireEvent.change(await view.findByLabelText("RAG name"), { target: { value: "Helpdesk" } });
      fireEvent.click(view.getByRole("button", { name: "Save & reindex" }));
    } else {
      if (name === "agent") {
        fireEvent.change(await view.findByLabelText(/^Name/), { target: { value: "helper" } });
        fireEvent.change(view.getByLabelText(/^When to use/), { target: { value: "Answers questions" } });
        fireEvent.change(view.getByLabelText(/^Instructions/), { target: { value: "Help" } });
      }
      fireEvent.submit(view.container.querySelector("form")!);
    }
    await waitFor(() => assert.equal(save.asked.length, 1));
    view.rerender(<main />);
    history.replaceState(null, "", "/console/logs");
    save.asked[0]({ ...RAG, id: "r1" });
    await settle();
    assert.equal(window.location.search, "");
  });
