import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { blankGraph, connectionIssue, connectionLabels, exportGraph, graphIssues, graphPayload, importGraph, mostFileBytes, nodeLabels } from "../features/designer/graph";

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
    if (path.endsWith("/components")) return Response.json({ components: ["input", "output", "condition"].map((kind) => ({ kind, label: kind, config: [] })) });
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

const file = (content: unknown) => new File([typeof content === "string" ? content : JSON.stringify(content)], "graph.json", { type: "application/json" });
const edges = [{ from: "input", to: "output" }];

test("a file that the canvas cannot open is refused in plain words and leaves the design alone", async () => {
  const { view, starter } = await designer(["p1"]);
  await starter();
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  const node = nodes[0], bad = (change: object) => ({ nodes: [{ ...node, ...change }, nodes[1]], edges });
  const long = Array.from({ length: 301 }, () => edges[0]);
  const huge = (content: object) => JSON.stringify(content).replace("12345", "1e999"); // more than a number can hold
  for (const [content, issue] of [
    ["this is not a graph", "it is not a JSON file"],
    ["", "it is not a JSON file"],
    ["null", "it has no list of nodes"],
    [[], "it has no list of nodes"],
    ["7", "it has no list of nodes"],
    [{ graph: "text" }, "it has no list of nodes"],
    [{ graph: { graph } }, "it has no list of nodes"],
    [{ nodes: "three" }, "it has no list of nodes"],
    [{ nodes, edges: "one" }, "its connections are not a list"],
    [{ nodes, edges: { from: "input" } }, "its connections are not a list"],
    [{ nodes: Array.from({ length: 101 }, (_, i) => ({ ...node, id: `n${i}` })) }, "it has more than 100 nodes"],
    [{ nodes, edges: long }, "it has more than 300 connections"],
    [{ nodes: [null], edges: [] }, "node 1 has no ID"],
    [bad({ id: 7 }), "node 1 has no ID"],
    [bad({ kind: undefined }), "node 1 does not say which component it is"],
    [bad({ id: "output" }), "two nodes have the ID output"],
    [bad({ name: 7 }), "the name or group of node 1 is not text"],
    [bad({ group: {} }), "the name or group of node 1 is not text"],
    [bad({ x: "left" }), "the position of node 1 is not a usable number"],
    [huge(bad({ x: 12345 })), "the position of node 1 is not a usable number"],
    [bad({ config: ["a"] }), "the configuration of node 1 has a value that is not text, a usable number, or true or false"],
    [bad({ config: { template: { a: 1 } } }), "the configuration of node 1 has a value that is not text, a usable number, or true or false"],
    [{ nodes, edges: [edges[0], { from: "input" }] }, "connection 2 does not join two nodes of the graph"],
    [{ nodes, edges: [null] }, "connection 1 does not join two nodes of the graph"],
    [{ nodes, edges: [{ ...edges[0], from_port: {} }] }, "the ports of connection 1 are not text"],
    [{ nodes, edges, description: {} }, "its name or description is not text"],
    [{ nodes, edges, schema_version: [[1]] }, "its schema version is not a whole number"],
    [{ nodes, edges, schema_version: 1.5 }, "its schema version is not a whole number"],
    [{ nodes, edges, schema_version: 1e20 }, "its schema version is out of range"],
    [{ nodes, edges, settings: { max_tokens: 1e20 } }, "its maximum tokens is out of range"],
    [huge({ nodes, edges, settings: { max_tokens: 12345 } }), "its maximum tokens is out of range"],
    [huge({ nodes, edges, settings: { max_tokens: -12345 } }), "its maximum tokens is out of range"],
    [huge(bad({ config: { limit: 12345 } })), "the configuration of node 1 has a value that is not text, a usable number, or true or false"],
    [{ nodes, edges, settings: { max_steps: "many" } }, "its maximum execution steps is not a whole number"],
    [{ nodes, edges, settings: { max_steps: 1.5 } }, "its maximum execution steps is not a whole number"],
    [{ nodes, edges, settings: "fast" }, "its settings or reply format cannot be read"],
    [{ nodes, edges, output: { format: "json", required_keys: false } }, "its settings or reply format cannot be read"],
    [{ nodes, edges, output: { format: "json", required_keys: ["\u0085"] } }, "its settings or reply format cannot be read"],
    [{ nodes, edges, output: { required_keys: ["a"] } }, "its settings or reply format cannot be read"],
    [{ nodes, edges, output: "json" }, "its settings or reply format cannot be read"],
    [{ nodes, edges, output: { format: "json", required_keys: "a" } }, "its settings or reply format cannot be read"],
  ] as [unknown, string][]) {
    // The page may still show the same words about the file before, so each file is read here as well.
    const text = await file(content).text();
    assert.throws(() => importGraph(text, "p1"), (failure: Error) => failure.message.includes(`${issue}.`), text.slice(0, 200));
    fireEvent.change(input, { target: { files: [file(content)] } });
    await view.findByText(`This file cannot be imported: ${issue}. The open design is unchanged.`);
    assert.equal(view.container.querySelectorAll(".design-node").length, 2, issue);
    assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Human approval", issue);
  }
});

test("a graph file opens with its name, and a node without a name gets its ID", async () => {
  const { view, project } = await designer(["p1", "p2"]);
  fireEvent.change(project(), { target: { value: "p2" } });
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  const own = { id: "later", kind: "not_known_here", config: { limit: 4 } };
  fireEvent.change(input, { target: { files: [file({ graph: { name: "Echo", description: "Repeats", nodes: [...nodes, own], edges } })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 3));
  assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Echo");
  assert.equal(project().value, "p2");
  fireEvent.click([...view.container.querySelectorAll(".design-node")].find((item) => item.textContent!.includes("later"))!);
  await waitFor(() => assert.equal(view.container.querySelector<HTMLInputElement>("#design-node-name")?.value, "later"));
  fireEvent.change(input, { target: { files: [file({ nodes })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Imported agent");
});

test("the graph that was checked is the one that opens, and an empty reply rule asks for nothing", async () => {
  const { view, save } = await designer(["p1"]);
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  for (const [index, extra] of [{ graph: { nodes: 1 } }, { graph: { edges: {} } }, { output: {} }, { output: null }, { output: { format: "", required_keys: [] } }].entries()) {
    fireEvent.change(input, { target: { files: [file({ graph: { name: `File ${index}`, nodes, edges, ...extra } })] } });
    await waitFor(() => assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, `File ${index}`));
    await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2)); // the canvas draws after the name
  }
  await save();
  assert.equal(saved.at(-1)!.output ?? null, null);
  assert.deepEqual((saved.at(-1)!.edges as unknown[]).length, 1);
});

test("pasting stops at the number of connections that a file may have", async () => {
  const { view } = await designer(["p1"]);
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  const pair = [{ id: "c1", kind: "condition", name: "First" }, { id: "c2", kind: "condition", name: "Second" }];
  const many = Array.from({ length: 150 }, () => ({ from: "c1", to: "c2", from_port: "true" }));
  fireEvent.change(input, { target: { files: [file({ nodes: pair, edges: many })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  const [first, second] = view.container.querySelectorAll("[data-design-select]");
  fireEvent.click(first);
  fireEvent.click(second);
  fireEvent.click(view.getByRole("button", { name: "Copy nodes" }));
  await view.findByText("Copied 1 node.");
  fireEvent.click(first, { shiftKey: true });
  fireEvent.click(view.getByRole("button", { name: "Copy nodes" }));
  await view.findByText("Copied 2 nodes.");
  fireEvent.click(view.getByRole("button", { name: "Paste nodes" }));
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 4)); // 300 connections
  fireEvent.click(view.getByRole("button", { name: "Paste nodes" }));
  await view.findByText("A design can have at most 300 connections.");
  assert.equal(view.container.querySelectorAll(".design-node").length, 4);
});

test("only the fields of a graph are taken from a file, and a value without content is an empty text", async () => {
  const { view, save } = await designer(["p1"]);
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  // So deep that writing it out again would end the page.
  const deep = "[".repeat(50_000) + "]".repeat(50_000);
  const text = JSON.stringify({
    name: "Deep", note: "deep",
    nodes: [{ ...nodes[0], note: "deep", config: { optional: null, limit: 4 } }, nodes[1]],
    edges: [{ ...edges[0], from_port: "out", to_port: null, note: "deep" }],
    settings: { max_steps: 7, timeout_seconds: null, note: "deep", hint: "hi" },
    output: { format: "json", required_keys: ["answer", "\ufeff"], note: "deep" },
  }).replaceAll('"note":"deep"', `"note":${deep}`);
  fireEvent.change(input, { target: { files: [file(text)] } });
  await waitFor(() => assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Deep"));
  await save();
  const graph = saved.at(-1)!;
  assert.deepEqual(graph.edges, [{ from: "input", to: "output", from_port: "out" }]);
  assert.deepEqual((graph.nodes as { config: object }[])[0].config, { optional: "", limit: "4" });
  assert.deepEqual(graph.settings, { max_steps: 7 });
  assert.deepEqual(graph.output, { format: "json", required_keys: ["answer", "\ufeff"] });
  assert.ok(!JSON.stringify(graph).includes("note"));
  assert.ok(!JSON.stringify(importGraph(text, "p1")).includes("note")); // not in the open design either
});

test("an exported file is never too large to import", () => {
  const sized = (bytes: number) => {
    const draft = { ...blankGraph("p1"), description: "" };
    // An accented letter takes two bytes in a file.
    const room = bytes - Buffer.byteLength(JSON.stringify(JSON.parse(exportGraph(draft))));
    return { ...draft, description: "é".repeat(Math.floor(room / 2)) + "e".repeat(room % 2) };
  };
  const small = exportGraph(sized(1000));
  assert.ok(small.includes("\n"));
  const full = exportGraph(sized(mostFileBytes));
  assert.equal(Buffer.byteLength(full), mostFileBytes);
  assert.equal(importGraph(full, "p1").nodes.length, 2);
  assert.throws(() => exportGraph(sized(mostFileBytes + 1)), /larger than 3 MiB/);
});

test("a design that an import would refuse is not exported, and the message says why", async () => {
  const draft = blankGraph("p1");
  for (const [settings, part] of [[{ max_steps: 1.5 }, "maximum execution steps is not a whole number"], [{ timeout_seconds: 0.5 }, "timeout is not a whole number"], [{ max_tokens: 1e20 }, "maximum tokens is out of range"]] as const)
    assert.throws(() => exportGraph({ ...draft, settings }), new RegExp(`cannot be exported: its ${part}\\.`));
  assert.equal(importGraph(exportGraph({ ...draft, settings: { max_steps: 2 } }), "p1").settings!.max_steps, 2);
  const { view, starter } = await designer(["p1"]);
  await starter();
  fireEvent.click(view.getByRole("tab", { name: "Settings" }));
  fireEvent.change(view.getByLabelText(/^Maximum execution steps/), { target: { value: "1.5" } });
  const { createObjectURL, revokeObjectURL } = URL, anchor = Object.getPrototypeOf(document.createElement("a")), click = anchor.click;
  let written = 0;
  URL.createObjectURL = () => { written++; return "blob:x"; };
  URL.revokeObjectURL = () => {};
  anchor.click = () => {};
  try {
    fireEvent.click(view.getByRole("button", { name: "Export graph" }));
    await view.findByText(/This design cannot be exported: its maximum execution steps is not a whole number\./);
    assert.equal(written, 0);
    fireEvent.change(view.getByLabelText(/^Maximum execution steps/), { target: { value: "2" } });
    fireEvent.click(view.getByRole("button", { name: "Export graph" }));
    assert.equal(written, 1);
    assert.equal(view.queryByText(/cannot be exported/), null, "the message is about the export before");
  } finally {
    Object.assign(URL, { createObjectURL, revokeObjectURL });
    anchor.click = click;
  }
});

test("an exported design comes back with its name and description", async () => {
  const { view, starter } = await designer(["p1"]);
  await starter();
  fireEvent.change(view.container.querySelector("#design-name")!, { target: { value: "Harbor desk" } });
  fireEvent.change(view.container.querySelector("#design-description")!, { target: { value: "Answers customers" } });
  const { createObjectURL, revokeObjectURL } = URL, anchor = Object.getPrototypeOf(document.createElement("a")), click = anchor.click;
  let written: Blob | undefined, name = "";
  URL.createObjectURL = (blob) => { written = blob as Blob; return "blob:x"; };
  URL.revokeObjectURL = () => {};
  anchor.click = function (this: HTMLAnchorElement) { name = this.download; };
  try {
    fireEvent.click(view.getByRole("button", { name: "Export graph" }));
  } finally {
    Object.assign(URL, { createObjectURL, revokeObjectURL });
    anchor.click = click;
  }
  assert.equal(name, "Harbor desk.json");
  const text = await written!.text();
  fireEvent.click(view.getByRole("button", { name: "Start from scratch" }));
  await waitFor(() => assert.notEqual(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Harbor desk"));
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file(text)] } });
  await waitFor(() => assert.equal(view.container.querySelector<HTMLInputElement>("#design-name")!.value, "Harbor desk"));
  assert.equal(view.container.querySelector<HTMLTextAreaElement>("#design-description")!.value, "Answers customers");
});

test("node settings name what is connected and say when this Kionga lacks the component", async () => {
  const { view } = await designer(["p1"]);
  const input = view.container.querySelector<HTMLInputElement>('input[type="file"]')!;
  const middle = [{ id: "c1", kind: "condition", name: "Is it open?" }, { id: "x1", kind: "crystal_ball", name: "Oracle" }];
  const joined = [{ from: "input", to: "c1" }, { from: "c1", to: "x1", from_port: "true" }, { from: "c1", to: "x1", from_port: "false" }, { from: "x1", to: "output" }];
  fireEvent.change(input, { target: { files: [file({ nodes: [nodes[0], ...middle, nodes[1]], edges: joined })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 4));
  const settings = () => view.container.querySelector(".graph-inspector")!.textContent!;
  const select = (name: string) => fireEvent.click([...view.container.querySelectorAll(".design-node")].find((node) => node.textContent!.includes(name))!);
  select("Is it open?");
  await waitFor(() => assert.match(settings(), /Question → Is it open\?Remove/));
  assert.match(settings(), /Is it open\? \(true\) → Oracle/);
  assert.doesNotMatch(settings(), /has no component/);
  for (const port of ["true", "false"]) view.getByRole("button", { name: `Remove connection Is it open? (${port}) to Oracle` });
  select("Oracle");
  await waitFor(() => assert.match(settings(), /This Kionga has no component crystal_ball\. Remove the node, or the design cannot run\./));
  fireEvent.click(view.getByRole("button", { name: "Remove connection Oracle to Reply" }));
  await waitFor(() => assert.doesNotMatch(settings(), /Oracle → Reply/));
});

test("two nodes with one name are told apart where one of them is meant", async () => {
  const { view } = await designer(["p1"]);
  const search = ["s1", "s2"].map((id) => ({ id, kind: "condition", name: id === "s1" ? "Search" : " Search" }));
  const joined = [{ from: "input", to: "s1" }, { from: "input", to: "s2" }, { from: "s1", to: "output" }];
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file({ nodes: [nodes[0], ...search, nodes[1]], edges: joined })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 4));
  fireEvent.click([...view.container.querySelectorAll(".design-node")].find((node) => node.textContent!.includes("Question"))!);
  const rows = () => [...view.container.querySelectorAll(".connection-row > span")].map((row) => row.textContent);
  await waitFor(() => assert.deepEqual(rows(), ["Question → Search (s1)", "Question → Search (s2)"]));
  for (const id of ["s1", "s2"]) {
    assert.equal(view.container.querySelector(`[data-design-in="${id}"]`)!.getAttribute("aria-label"), `Connect to Search (${id})`);
    assert.ok(view.container.querySelector(`[data-design-out="${id}"]`)!.getAttribute("aria-label")!.startsWith(`Connect Search (${id}) `));
  }
  fireEvent.click(view.getByRole("button", { name: "Remove connection Question to Search (s2)" }));
  await waitFor(() => assert.deepEqual(rows(), ["Question → Search (s1)"]));
  assert.equal(nodeLabels([{ id: "c" }] as any)("c"), "c");
});

test("no two connections get the same label", async () => {
  const { view } = await designer(["p1"]);
  const middle = [{ id: "c1", kind: "condition", name: "Route" }, { id: "p1", kind: "prompt", name: "Route (true)" }];
  const joined = [{ from: "input", to: "c1" }, { from: "input", to: "p1" }, { from: "c1", to: "output", from_port: "true" }, { from: "p1", to: "output" }];
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file({ nodes: [nodes[0], ...middle, nodes[1]], edges: joined })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 4));
  fireEvent.click(view.container.querySelector('[data-design-node="output"]')!);
  const rows = () => [...view.container.querySelectorAll(".connection-row > span")].map((row) => row.textContent);
  await waitFor(() => assert.deepEqual(rows(), ["Route (true) → Reply (c1 true output)", "Route (true) → Reply (p1 out output)"]));
  fireEvent.click(view.getByRole("button", { name: "Remove connection Route (true) to Reply (p1 out output)" }));
  await waitFor(() => assert.deepEqual(rows(), ["Route (true) → Reply"]));

  // A connection from a file without a port uses the first output of its component.
  const routes = [{ id: "a", kind: "condition", name: "Route (true)" }, { id: "b", kind: "condition", name: "Route" }];
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file({ nodes: [nodes[0], ...routes, nodes[1]], edges: [{ from: "input", to: "a" }, { from: "input", to: "b" }, { from: "a", to: "output" }, { from: "b", to: "output", from_port: "true" }, { from: "b", to: "output", to_port: "in" }] })] } });
  await waitFor(() => assert.ok(view.container.querySelector('[data-design-node="b"]'), "not yet"));
  fireEvent.click(view.container.querySelector('[data-design-node="output"]')!);
  await waitFor(() => assert.deepEqual(rows(), ["Route (true) (true) → Reply", "Route (true) → Reply (b true output)", "Route (true) → Reply (b true output, connection 5)"]));
  fireEvent.click(view.container.querySelector('[data-design-out="a"]')!); // the first of its outputs
  fireEvent.click(view.container.querySelector('[data-design-in="output"]')!);
  await waitFor(() => view.getByText("These ports are already connected."));

  // One to an input that does not exist does not stand in for the real one.
  const start = { ...blankGraph("p1"), edges: [{ from: "input", to: "output", to_port: "old" }] };
  assert.equal(connectionIssue(start, "input", "output"), "");
  for (const to_port of [undefined, "", "in"])
    assert.match(connectionIssue({ ...start, edges: [...start.edges, { from: "input", to: "output", to_port }] }, "input", "output"), /already connected/);

  // Two names that a page and a screen reader cannot tell apart.
  const alike = [{ id: "p1", kind: "prompt", name: "Route A" }, { id: "p2", kind: "prompt", name: "Route\ufeff  A" }];
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file({ nodes: [nodes[0], ...alike, nodes[1]], edges: ["p1", "p2"].flatMap((id) => [{ from: "input", to: id }, { from: id, to: "output" }]) })] } });
  await waitFor(() => assert.ok(view.container.querySelector('[data-design-node="p2"]'), "not yet"));
  fireEvent.click(view.container.querySelector('[data-design-node="output"]')!);
  for (const id of ["p1", "p2"]) await waitFor(() => view.getByRole("button", { name: `Remove connection Route A (${id}) to Reply` }));

  // One connection twice, once with its port written out.
  fireEvent.change(view.container.querySelector('input[type="file"]')!, { target: { files: [file({ nodes: [nodes[0], nodes[1]], edges: [{ from: "input", to: "output" }, { from: "input", from_port: "out", to: "output" }] })] } });
  await waitFor(() => assert.equal(view.container.querySelectorAll(".design-node").length, 2));
  fireEvent.click(view.container.querySelector('[data-design-node="output"]')!);
  await waitFor(() => assert.deepEqual(rows(), ["Question → Reply (input out output)", "Question → Reply (input out output, connection 2)"]));
  fireEvent.click(view.getByRole("button", { name: "Remove connection Question to Reply (input out output, connection 2)" }));
  await waitFor(() => assert.deepEqual(rows(), ["Question → Reply"]));

  const labels = (names: Record<string, string>, edges: any[]) => edges.map(connectionLabels(edges, (id) => names[id] || id, "to"));
  assert.deepEqual(labels({}, [{ from: "a", to: "b", from_port: "out" }, { from: "a", to: "c", from_port: "false" }]), ["a to b", "a (false) to c"]);
  // The word between two names can be part of one of them.
  assert.deepEqual(labels({ a: "A", b: "B to C", c: "A to B", d: "C" }, [{ from: "a", to: "b" }, { from: "c", to: "d" }]),
    ["A to B to C (a out b)", "A to B to C (c out d)"]);
  assert.deepEqual(labels({}, [{ from: "a", to: "b", to_port: "x" }, { from: "a", to: "b", to_port: "y" }]), ["a to b (a out b x)", "a to b (a out b y)"]);
  // Ports from a file that look alike, and ports that look like the end of another label.
  for (const [names, edges, want] of [
    [{ a: "Route", b: "Reply" }, [["a", "b", "true"], ["a", "b", "true\u200b"]], ["Route (true) to Reply (a true b)", "Route (true\u200b) to Reply (a true\u200b b, connection 2)"]],
    [{}, [["a", "b", "", "x"], ["a", "b", "", "x\u00ad"], ["a", "b", "", "\u200b"], ["a", "b"]],
      ["a to b (a out b x)", "a to b (a out b x\u00ad, connection 2)", "a to b (a out b \u200b)", "a to b (a out b, connection 4)"]],
    [{ a: "R", b: "S", c: "R", d: "S (a out b)" }, [["a", "b"], ["a", "b", "", "z"], ["c", "d"], ["c", "d", "", "z"], ["a", "b", "", ") (c out d"]], null],
    [{}, [["a", "b", "", "x"], ["a", "b", "", "x"], ["a", "b", "", "x, connection 2"]],
      ["a to b (a out b x)", "a to b (a out b x, connection 2) (2)", "a to b (a out b x, connection 2) (3)"]],
    [{ b: "B (a out b x)" }, [["a", "b", "", "y"], ["a", "b"]], null],
    [{ a: "A", b: "B", c: "A", d: "B (a out b x)" }, [["a", "b", "", "x) (c out d"], ["a", "b", "", "q"], ["c", "d"], ["c", "d", "", "r"]],
      ["A to B (a out b x) (c out d) (1)", "A to B (a out b q)", "A to B (a out b x) (c out d) (3)", "A to B (a out b x) (c out d r)"]],
  ] as [Record<string, string>, string[][], string[] | null][]) {
    const got = labels(names, edges.map(([from, to, from_port, to_port]) => ({ from, to, from_port, to_port })));
    if (want) assert.deepEqual(got, want);
    const seen = got.map((label) => label.normalize("NFC").replace(/[\u200b\u00ad]/g, "").replace(/\s+/g, " ").trim());
    assert.equal(new Set(seen).size, seen.length, JSON.stringify(got));
  }
});

test("whatever names and ports a file has, every connection gets a label of its own", () => {
  let seed = 7;
  const next = (below: number) => ((seed = (Math.imul(seed, 1103515245) + 12345) >>> 0) >>> 16) % below;
  const parts = ["", "x", "y", ") (", ", connection 2", " (2)", "\u200b", " ", "a out b", "a", "b", " to "];
  const text = () => Array.from({ length: next(4) }, () => parts[next(parts.length)]).join("");
  let named = 0;
  for (let round = 0; round < 3000; round++) {
    const names: Record<string, string> = { a: text() || "a", b: text() || "b", c: text() || "c" };
    const edges = Array.from({ length: 2 + next(6) }, () => ({ from: "abc"[next(3)], to: "abc"[next(3)], from_port: text(), to_port: text() }));
    const seen = edges.map(connectionLabels(edges, (id) => names[id], "to")).map((label) => label.replace(/\u200b/g, "").replace(/\s+/g, " ").trim());
    assert.equal(new Set(seen).size, seen.length, JSON.stringify([names, edges, seen]));
    named += edges.filter((edge) => edge.from_port && edge.to_port).length;
  }
  assert.ok(named > 5000, `only ${named} connections had two ports`);
});

// The same table is in go/internal/agentgraph/labels_test.go.
test("no two nodes get the same label", () => {
  for (const [names, want] of [
    [[["a", ""], ["b", "\u0085"], ["c", " "], ["d", "One"]], ["a", "b", "c", "One"]],
    [[["s1", "Search"], ["s2", " Search"], ["s3", "Search (s1)"]], ["Search (s1)", "Search (s2)", "Search (s1) (s3)"]],
    [[["s3", "Search (s1)"], ["s1", "Search"], ["s2", "Search"]], ["Search (s1) (s3)", "Search (s1)", "Search (s2)"]],
    [[["a", "Route A"], ["b", "Route \t\n A"], ["c", "Route\u00a0A"], ["d", " Route  B "]], ["Route A (a)", "Route \t\n A (b)", "Route\u00a0A (c)", "Route  B"]],
    [[["a", "Route A"], ["b", "Route\ufeff A"], ["c", "Route \u200b\u00ad A"], ["d", "\u200b"], ["e", "\u{1f469}\u200d\u{1f4bb}"]], ["Route A (a)", "Route\ufeff A (b)", "Route \u200b\u00ad A (c)", "d", "\u{1f469}\u200d\u{1f4bb}"]],
    [[["a", "Caf\u00e9"], ["b", "Cafe\u0301"], ["c", "Cafe\u200b\u0301"], ["d", "Cafe"]], ["Caf\u00e9 (a)", "Cafe\u0301 (b)", "Cafe\u200b\u0301 (c)", "Cafe"]],
    [[["a", ""], ["b", "a"]], ["a (a)", "a (b)"]],
    [[["x", "A"], ["y", "A"], ["v", "A (x)"], ["w", "A (x) (v)"]], ["A (x)", "A (y)", "A (x) (v)", "A (x) (v) (w)"]],
  ] as [[string, string][], string[]][]) {
    const label = nodeLabels(names.map(([id, name]) => ({ id, name })) as any);
    assert.deepEqual(names.map(([id]) => label(id)), want);
    assert.equal(label("gone"), "gone");
  }
});

test("a node name counts as empty exactly where the gateway says so", () => {
  const named = (name: string) => graphIssues({ project_id: "p1", name: "Support", nodes: [{ id: "a", kind: "input", name, x: 0, y: 0, config: {} }], edges: [] } as any);
  for (const name of ["a", "\ufeff"]) assert.deepEqual(named(name), [], JSON.stringify(name));
  for (const name of ["", " \n", "\u0085", "\u00a0"]) assert.deepEqual(named(name), ["Give every node a name."], JSON.stringify(name));
});

test("a design without a name for itself or a node is not exported, because it would come back with another", () => {
  const draft = { ...blankGraph("p1"), name: "Helper" };
  const [first, ...others] = draft.nodes;
  for (const blank of ["", "  ", "\u0085"]) {
    assert.throws(() => exportGraph({ ...draft, name: blank }), /cannot be exported: it has no name\./);
    assert.throws(() => exportGraph({ ...draft, nodes: [{ ...first, name: blank }, ...others] }),
      new RegExp(`cannot be exported: the node ${first.id} has no name\\.`));
  }
  // The server accepts this name, so the file keeps it.
  const name = "\ufeff";
  const back = importGraph(exportGraph({ ...draft, name, nodes: [{ ...first, name }, ...others] }), "p1");
  assert.deepEqual([back.name, back.nodes[0].name], [name, name]);
  assert.deepEqual(graphIssues(back), []);
  // A name with many spaces in it takes no longer than any other.
  const spaced = `a${" ".repeat(200000)}b`, start = performance.now();
  assert.equal(graphPayload(importGraph(exportGraph({ ...draft, name: spaced }), "p1")).name, spaced);
  assert.ok(performance.now() - start < 2000, `${performance.now() - start} ms`);
  // It is saved as the server would keep it: only what the server calls a space goes.
  for (const [given, saved] of [["\ufeffDesk\ufeff", "\ufeffDesk\ufeff"], ["\u0085 Desk\u00a0\n", "Desk"], ["a  b", "a  b"]]) {
    const payload = graphPayload(importGraph(exportGraph({ ...draft, name: given, description: given }), "p1"));
    assert.deepEqual([payload.name, payload.description], [saved, saved]);
  }
  assert.equal(importGraph(JSON.stringify({ name: "\u0085", nodes: [] }), "p1").name, "Imported agent");
});
