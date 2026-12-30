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
let posts: number, saved: Record<string, unknown>[], listed: Promise<unknown> | undefined;
async function designer(projects: string[], { filter = "", resource = "", wait = undefined as Promise<unknown> | undefined } = {}) {
  posts = 0;
  saved = [];
  listed = wait;
  window.confirm = () => true;
  globalThis.fetch = async (input, init) => {
    const path = String(input).split("?")[0];
    if (init?.method === "POST") posts++;
    if (init?.method === "POST" && path === "/api/v1/agent-designs") {
      saved.push({ ...JSON.parse(String(init.body)), id: `new-${saved.length + 1}`, revision: 1 });
      return Response.json(saved.at(-1), { status: 201 });
    }
    if (path.endsWith("/project-options")) return Response.json({ items: projects.map((id) => ({ id, name: `Project ${id}` })) });
    if (path.endsWith("/templates")) return Response.json({ items: [{ id: "human-approval", name: "Human approval", graph }] });
    if (path === "/api/v1/agent-designs") await listed;
    if (path === "/api/v1/agent-designs") return Response.json({ items: [{ ...graph, id: "d1", project_id: "p2", name: "Saved", description: "", revision: 1 }, ...saved] });
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const page = (project: string) => <AgentDesigner identity={identity} view="agent-designer" project={project} resource={resource} onNavigate={() => {}} />;
  const view = render(page(filter));
  const filterBy = (project: string) => view.rerender(page(project));
  if (!wait) {
    await view.findByRole("option", { name: "Human approval" });
    await view.findByRole("option", { name: `Project ${projects[0]}` });
  }
  const project = () => view.container.querySelector<HTMLSelectElement>("#design-project")!;
  const starter = async () => {
    fireEvent.change(view.container.querySelector("#design-template")!, { target: { value: "human-approval" } });
    await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  };
  const save = async () => {
    fireEvent.click(view.getByRole("button", { name: "Save revision" }));
    await view.findByText("Saved revision 1.");
    return saved.at(-1)!.project_id;
  };
  return { view, project, starter, save, filterBy };
}

test("a starter does not pick one of several projects", async () => {
  const { view, project, starter, save } = await designer(["p1", "p2"]);
  assert.equal(project().value, "");
  await starter();
  assert.equal(project().value, "");
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  assert.equal((await view.findAllByText(/Choose a project\./)).length, 2);
  assert.equal(posts, 0);
  fireEvent.change(project(), { target: { value: "p2" } });
  await starter();
  assert.equal(project().value, "p2", "the choice for this draft was lost");
  assert.equal(await save(), "p2");
});

test("a starter uses the only project and the project of the page filter", async () => {
  const only = await designer(["p1"]);
  await only.starter();
  assert.equal(only.project().value, "p1");
  assert.equal(await only.save(), "p1");
  cleanup();
  const filtered = await designer(["p1", "p2"], { filter: "p2" });
  await filtered.starter();
  assert.equal(filtered.project().value, "p2");
  assert.equal(await filtered.save(), "p2");
});

test("a starter does not take over the project of a saved design that was open", async () => {
  const { project, starter } = await designer(["p1", "p2"], { resource: "d1" });
  await waitFor(() => assert.equal(project().value, "p2"));
  await starter();
  assert.equal(project().value, "");
});

test("the project a person chose wins over the page filter, and the saved design stays open", async () => {
  const { view, project, starter, save } = await designer(["p1", "p2"], { filter: "p1" });
  await waitFor(() => assert.equal(project().value, "p1"));
  fireEvent.change(project(), { target: { value: "p2" } });
  await starter();
  assert.equal(project().value, "p2", "the page filter replaced the choice");
  assert.equal(await save(), "p2");
  const list = view.container.querySelector<HTMLSelectElement>("#design-list")!;
  await waitFor(() => assert.equal(list.value, "new-1", "the list does not show the open design"));
  assert.equal(view.container.querySelectorAll(".design-node").length, 2, "the design closed when it was saved");
  assert.equal(project().value, "p2");
  // A new design starts from the filter again.
  fireEvent.click(view.getByRole("button", { name: "Start from scratch" }));
  assert.equal(project().value, "p1");
});

test("a refresh keeps a project other than the page filter, and a new filter replaces it", async () => {
  const { view, project, filterBy } = await designer(["p1", "p2", "p3"], { filter: "p1" });
  await waitFor(() => assert.equal(project().value, "p1"));
  fireEvent.change(project(), { target: { value: "p2" } });
  window.dispatchEvent(new window.Event("kionga:refresh"));
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.equal(project().value, "p2", "a refresh went back to the page filter");
  filterBy("p3");
  await waitFor(() => assert.equal(project().value, "p3"));
  assert.equal(view.container.querySelector("#design-revision")!.textContent, "New design");
});

test("a project chosen for an empty design stays, and is no work that could be lost", async () => {
  const { view, project } = await designer(["p1", "p2"]);
  const status = () => view.container.querySelector("#design-revision")!.textContent;
  fireEvent.change(project(), { target: { value: "p2" } });
  assert.equal(status(), "New design");
  const asked = window.confirm;
  let questions = 0;
  window.confirm = () => { questions++; return true; };
  try {
    // Fresh lists do not take the choice back.
    const before = posts;
    window.dispatchEvent(new window.Event("kionga:refresh"));
    await new Promise((resolve) => setTimeout(resolve, 50));
    assert.equal(project().value, "p2", "a refresh took the choice back");
    assert.equal(posts, before);
    fireEvent.change(view.container.querySelector("#design-list")!, { target: { value: "d1" } });
    await waitFor(() => assert.equal(status(), "Revision 1"));
    assert.equal(questions, 0, "nothing was done yet, but the page asked");
    fireEvent.change(view.container.querySelector("#design-list")!, { target: { value: "" } });
    await waitFor(() => assert.equal(status(), "New design"));
    fireEvent.change(view.container.querySelector("#design-name")!, { target: { value: "Mine" } });
    assert.equal(status(), "New design, unsaved changes");
    fireEvent.click(view.getByRole("button", { name: "Start from scratch" }));
    assert.equal(questions, 1);
  } finally {
    window.confirm = asked;
  }
});

test("a page filter that changes while the designs still load is the one that counts", async () => {
  let arrive = (_: unknown) => {};
  const { project, filterBy, starter, save } = await designer(["p1", "p2"], { filter: "p1", wait: new Promise((resolve) => { arrive = resolve; }) });
  filterBy("p2");
  await new Promise((resolve) => setTimeout(resolve, 20));
  arrive(null);
  await waitFor(() => assert.equal(project().value, "p2"));
  await starter();
  assert.equal(await save(), "p2");
});

test("an import that takes long asks before it replaces what was done meanwhile", async () => {
  const { view, project } = await designer(["p1", "p2"]);
  const name = () => view.container.querySelector<HTMLInputElement>("#design-name")!;
  const choose = () => {
    let read = (_: string) => {};
    const text = new Promise<string>((resolve) => { read = resolve; });
    fireEvent.change(view.container.querySelector("input[type=file]")!, { target: { files: [{ name: "graph.json", size: 10, text: () => text }] } });
    return () => { read(JSON.stringify({ name: "Imported", graph, ...graph })); return new Promise((resolve) => setTimeout(resolve, 20)); };
  };
  let questions = 0, answer = false;
  window.confirm = () => { questions++; return answer; };
  fireEvent.change(project(), { target: { value: "p1" } });
  let finish = choose();
  fireEvent.change(name(), { target: { value: "Mine" } });
  fireEvent.change(project(), { target: { value: "p2" } });
  await finish();
  assert.equal(questions, 1);
  assert.equal(name().value, "Mine", "the import replaced the work");
  assert.equal(view.container.querySelectorAll(".design-node").length, 0);
  answer = true;
  finish = choose();
  fireEvent.change(project(), { target: { value: "p1" } });
  await finish();
  assert.equal(questions, 2);
  // The canvas draws its nodes in a later render.
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  assert.equal(project().value, "p1", "the import went to the project chosen before");
  // A file that is read after the person left changes no address.
  finish = choose();
  const address = location.href;
  cleanup();
  history.replaceState(null, "", "/console/agents?resource=a1");
  await finish();
  assert.match(location.href, /resource=a1$/);
  history.replaceState(null, "", address);
});
