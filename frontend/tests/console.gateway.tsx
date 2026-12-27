import { dom } from "./setup-dom";
import { afterEach, beforeEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { LateFailures } from "../components/layout/LateFailures";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { OperationsView } from "../features/operations/OperationsView";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import { lateFailures } from "../lib/lateFailure";
import type { Identity } from "../lib/types";

export const admin: Identity = {
  subject: "admin", email: "admin@example.com", roles: ["admin"], services: [], mode: "local", provisioned: true,
  permissions: { connections_write: true, pipelines_write: true, agents_write: true, projects_write: true, models_write: true, functions_write: true },
};
export type Answer = unknown | ((body: any) => unknown);
/** An answer that the test gives when it wants to, so answers can arrive out of order. */
export function held() {
  const asked: ((value: unknown) => void)[] = [];
  return { answer: () => new Promise((give) => asked.push(give)), asked };
}
/** A browser moves focus to the page once the focused button is disabled. This DOM
 * does not, and refuses to blur a disabled button, so enable it for the blur. */
export async function loseFocus(button: HTMLButtonElement) {
  await waitFor(() => assert.ok(button.matches(":disabled"), "the button waits for the answer"));
  button.disabled = false; button.blur(); button.disabled = true;
  assert.ok(document.activeElement === document.body, "focus is lost while the request runs");
}
export const refused = (message: string, status = 422, extra = {}) => ({ __status: status, body: { message, ...extra } });
export function gateway(answers: Record<string, Answer>) {
  globalThis.fetch = async (input, options) => {
    const method = options?.method || "GET", path = String(input);
    const found = answers[`${method} ${path}`] ?? (method === "GET" ? { items: [] } : refused("Not expected", 500));
    const answer: any = typeof found === "function" ? await found(options?.body ? JSON.parse(String(options.body)) : undefined) : found;
    return new Response(JSON.stringify(answer.__status ? answer.body : answer), { status: answer.__status || 200 });
  };
}
export const page = (view: string, resource = "") =>
  render(<><LateFailures /><OperationsView view={view} identity={admin} project="" resource={resource} onNavigate={() => {}} /></>);
/** Every test starts with a fresh page. A test file calls this once. */
export function freshPage() {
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
}

export const flow = (id: string, name: string) => ({
  id, name, project_id: "p1", version: "1", jobs: [],
  triggers: [{ type: "schedule", cron: "0 1 * * *" }, { type: "schedule", cron: "0 2 * * *" }],
});
export const FLOWS = {
  "GET /api/v1/pipelines/definitions": { items: [flow("a", "Flow A"), flow("b", "Flow B")] },
  "GET /api/v1/pipelines/definitions/a/revisions": { items: [{ revision: 1 }, { revision: 2 }] },
  "GET /api/v1/pipelines/definitions/b/revisions": { items: [{ revision: 1 }, { revision: 2 }] },
};
export type View = ReturnType<typeof render>;
export const button = (scope: any, name: string, index = 0) =>
  scope.getAllByRole("button", { name, hidden: true })[index] as HTMLButtonElement;
export const settle = () => act(() => new Promise((done) => setTimeout(done, 20)));

/** The editor of flow A, which the test can turn into the editor of flow B. */
export async function editor(extra: Record<string, unknown> = {}) {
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

export const DESIGNS = ["d1", "d2"].map((id) => ({ id, project_id: "p1", name: `Design ${id}`, revision: 1, nodes: [], edges: [] }));
export function designs(extra: Record<string, unknown>) {
  gateway({ "GET /api/v1/agent-designs": { items: DESIGNS }, "GET /api/v1/agent-designs/components": { components: [] }, ...extra });
  const view = render(<><LateFailures /><AgentDesigner view="agent-designer" identity={admin} project="p1" resource="d1" onNavigate={() => {}} /></>);
  const shown = (id: string) => waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, `Design ${id}`));
  const choose = async (id: string) => {
    fireEvent.change(view.container.querySelector("#design-list")!, { target: { value: id } });
    await shown(id);
  };
  return { view, shown, choose };
}

export const LATE = "An action you started earlier did not succeed: ";
export const alerts = (view: View) => view.queryAllByRole("alert", { hidden: true }).map((item) => item.textContent);
/** A flow can only be saved into a project that the editor offers. */
export const PROJECT = { "GET /api/v1/project-options": { items: [{ id: "p1", name: "Project" }] } };
export const checked = (body: any) => ({ valid: true, issues: [], layers: [], request: body.request || flow("x", "x"), yaml: body.yaml ?? `name: ${body.request.name}` });
