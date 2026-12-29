import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import { AgentDefinitionsView } from "../features/teams/AgentDefinitionsView";
import { blankDefinition } from "../features/teams/validation";
import { PROJECT, admin, checked, flow, freshPage, gateway, page, refused } from "./console.gateway";

freshPage();
const engine = { id: "c1", name: "old-engine", type: "prefect", endpoint: "http://old-engine.example", status: "active" };
const ACTIVATE = "POST /api/v1/connections/c1/activate";
const floating = (message: HTMLElement) => message.closest(".page-notice");
const css = () => readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");

test("the message of a row action floats in view, keeps the focus and can be dismissed", async () => {
  gateway({ "GET /api/v1/connections": { items: [engine] }, [ACTIVATE]: {} });
  const moved: string[] = [];
  window.scrollTo = () => { moved.push("page"); };
  Object.assign(window.HTMLElement.prototype, { scrollIntoView() { moved.push("element"); } });
  const view = page("platform");
  const row = within((await view.findByText("old-engine")).closest("tr")!);
  const press = row.getByRole("button", { name: "Use for new operations" });
  press.focus();
  fireEvent.click(press);
  const message = await view.findByText("Runtime activated for new operations.");
  assert.ok(floating(message));
  await waitFor(() => assert.ok(document.activeElement === press, "the focus stays on the button"));
  assert.deepEqual(moved, []);
  const dismiss = within(floating(message) as HTMLElement).getByRole("button", { name: "Dismiss" });
  dismiss.focus();
  fireEvent.click(dismiss);
  assert.equal(view.container.querySelectorAll(".page-notice").length, 0);
  assert.ok(document.activeElement === press, "the keyboard returns to where it was");
});

test("an error of a row action stays with its row", async () => {
  gateway({ "GET /api/v1/connections": { items: [engine] }, [ACTIVATE]: refused("Not reachable", 502) });
  const view = page("platform");
  const row = within((await view.findByText("old-engine")).closest("tr")!);
  fireEvent.click(row.getByRole("button", { name: "Use for new operations" }));
  assert.equal(floating(await view.findByText(/Not reachable/)), null);
});

test("saving a new agent says so in view", async () => {
  gateway({
    ...PROJECT, "GET /api/v1/agent-definitions": { items: [] },
    "POST /api/v1/agent-definitions": { ...blankDefinition("p1"), id: "a1", name: "helper", revision: 1 },
  });
  const view = render(<AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource="new" onNavigate={() => {}} />);
  fireEvent.change(await view.findByLabelText(/^Name/), { target: { value: "helper" } });
  fireEvent.change(view.getByLabelText(/^When to use/), { target: { value: "Answers questions" } });
  fireEvent.change(view.getByLabelText(/^Instructions/), { target: { value: "Help" } });
  fireEvent.submit(view.container.querySelector("form")!);
  assert.ok(floating(await view.findByText("Saved helper, revision 1.")));
});

test("the first save of a flow says so in view, also when the flow has its address", async () => {
  gateway({
    ...PROJECT, "POST /api/v1/pipelines/validate": checked,
    "POST /api/v1/pipelines/definitions/yaml": { id: "a", revision: 1 },
    "GET /api/v1/pipelines/definitions/a": { ...flow("a", "new-flow"), revision: 1 },
  });
  const at = (resource: string) => <PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at(""));
  await view.findByRole("option", { name: "Project" });
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  assert.ok(floating(await view.findByText("Saved as revision 1.")));
  view.rerender(at("a"));
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "new-flow"));
  assert.ok(floating(view.getByText("Saved as revision 1.")));
});

test("the stylesheet fixes the notice to the foot of the window", () => {
  assert.match(css(), /\.page-notice \{ position: fixed; z-index: 70; inset: auto /);
  assert.match(css(), /html:has\(\.page-notice\) \{ scroll-padding-bottom: 120px; \}/);
});
