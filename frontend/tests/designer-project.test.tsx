import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";

const originalFetch = globalThis.fetch, originalConfirm = window.confirm;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
  window.confirm = originalConfirm;
});
const nodes = [
  { id: "input", kind: "input", name: "Question", x: 40, y: 100, config: {} },
  { id: "output", kind: "output", name: "Reply", x: 460, y: 100, config: {} },
];
const graph = { nodes, edges: [{ from: "input", to: "output" }] };
let posts: number;
async function designer(projects: string[], { filter = "", resource = "" } = {}) {
  posts = 0;
  window.confirm = () => true;
  globalThis.fetch = async (input, init) => {
    const path = String(input).split("?")[0];
    if (init?.method === "POST") posts++;
    if (path.endsWith("/project-options")) return Response.json({ items: projects.map((id) => ({ id, name: `Project ${id}` })) });
    if (path.endsWith("/templates")) return Response.json({ items: [{ id: "human-approval", name: "Human approval", graph }] });
    if (path === "/api/v1/agent-designs") return Response.json({ items: [{ ...graph, id: "d1", project_id: "p2", name: "Saved", description: "", revision: 1 }] });
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project={filter} resource={resource} onNavigate={() => {}} />);
  await view.findByRole("option", { name: "Human approval" });
  await view.findByRole("option", { name: `Project ${projects[0]}` });
  const project = () => view.container.querySelector<HTMLSelectElement>("#design-project")!;
  const starter = async () => {
    fireEvent.change(view.container.querySelector("#design-template")!, { target: { value: "human-approval" } });
    await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  };
  return { view, project, starter };
}

test("a starter does not pick one of several projects", async () => {
  const { view, project, starter } = await designer(["p1", "p2"]);
  assert.equal(project().value, "");
  await starter();
  assert.equal(project().value, "");
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  assert.equal((await view.findAllByText(/Choose a project\./)).length, 2);
  assert.equal(posts, 0);
  fireEvent.change(project(), { target: { value: "p2" } });
  await starter();
  assert.equal(project().value, "p2", "the choice for this draft was lost");
});

test("a starter uses the only project and the project of the page filter", async () => {
  const only = await designer(["p1"]);
  await only.starter();
  assert.equal(only.project().value, "p1");
  cleanup();
  const filtered = await designer(["p1", "p2"], { filter: "p2" });
  await filtered.starter();
  assert.equal(filtered.project().value, "p2");
});

test("a starter does not take over the project of a saved design that was open", async () => {
  const { project, starter } = await designer(["p1", "p2"], { resource: "d1" });
  await waitFor(() => assert.equal(project().value, "p2"));
  await starter();
  assert.equal(project().value, "");
});
