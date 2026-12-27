import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React, { createRef } from "react";
import { act, cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { GraphCanvas, type GraphCanvasHandle } from "../components/ui/GraphCanvas";

// Give the canvas and its cards a size, and report sizes after the frame
// callbacks of the same frame, in the order a browser does.
const pane = { width: 600, height: 400 }, card = { width: 200, height: 100 };
const isCard = (element: Element) => element.classList.contains("react-flow__node");
const size = (axis: "width" | "height") => ({
  configurable: true,
  get(this: HTMLElement) { return (isCard(this) ? card : pane)[axis]; },
});
Object.defineProperties(window.HTMLElement.prototype, { offsetWidth: size("width"), offsetHeight: size("height") });
class Observer {
  constructor(private report: (entries: { target: Element; contentRect: typeof pane }[]) => void) {}
  private targets: Element[] = [];
  observe(target: Element) {
    this.targets.push(target);
    if (this.targets.length > 1) return;
    setTimeout(() => {
      const targets = this.targets;
      this.targets = [];
      act(() => this.report(targets.map((element) => ({ target: element, contentRect: isCard(element) ? card : pane }))));
    }, 40);
  }
  unobserve() {}
  disconnect() {}
}
Object.assign(globalThis, { ResizeObserver: Observer, FormData: window.FormData });
Object.assign(window, { ResizeObserver: Observer, requestAnimationFrame: globalThis.requestAnimationFrame });
const originalFetch = globalThis.fetch;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});

const row = (prefix: string, step: number) => [0, 1, 2, 3].map((index) => ({
  id: `${prefix}-${index}`, x: 40 + index * step, y: 100, content: <b>{index}</b>,
}));
function outside(container: HTMLElement, nodes: ReturnType<typeof row>) {
  const style = container.querySelector<HTMLElement>(".react-flow__viewport")!.style.transform;
  const [, x, y, scale] = style.match(/translate\(([-\d.]+)px, ?([-\d.]+)px\) scale\(([\d.]+)\)/)!.map(Number);
  return nodes.filter((node) => {
    const left = x + node.x * scale, top = y + node.y * scale;
    return left < 0 || top < 0 || left + card.width * scale > pane.width || top + card.height * scale > pane.height;
  }).map((node) => node.id);
}

test("a graph opens with every node inside the canvas, and so does the next one", async () => {
  const flow = createRef<GraphCanvasHandle>();
  const canvas = (nodes: ReturnType<typeof row>) => <GraphCanvas ref={flow} label="Graph" nodes={nodes} edges={[]} />;
  const first = row("first", 240), second = row("second", 400);
  const view = render(canvas([]));
  view.rerender(canvas(first));
  await waitFor(() => assert.deepEqual(outside(view.container, first), []));
  view.rerender(canvas(second));
  act(() => flow.current!.fit());
  await waitFor(() => assert.deepEqual(outside(view.container, second), []));
});

test("one card can be shown on its own, large enough to read", async () => {
  const flow = createRef<GraphCanvasHandle>();
  const far = row("far", 3000);
  const view = render(<GraphCanvas ref={flow} label="Graph" nodes={far} edges={[]} />);
  const scale = () => Number(view.container.querySelector<HTMLElement>(".react-flow__viewport")!.style.transform.match(/scale\(([\d.]+)\)/)![1]);
  await waitFor(() => assert.ok(scale() < 0.6, "the whole graph is small"));
  act(() => flow.current!.show("far-3"));
  await waitFor(() => assert.ok(!outside(view.container, far).includes("far-3") && scale() >= 0.8, `far-3 is outside or small: ${scale()}`));
  act(() => flow.current!.show("gone"));
});

test("every starter opens with its whole graph in view, also when it reuses node IDs", async () => {
  const starter = (id: string, step: number) => ({
    id, name: id,
    graph: { nodes: row("node", step).map(({ content, ...node }, index) => ({ ...node, name: node.id, kind: ["input", "prompt", "model", "output"][index], config: {} })), edges: [] },
  });
  const starters = [starter("narrow", 240), starter("wide", 420)];
  globalThis.fetch = async (input) => {
    const path = String(input);
    if (path.endsWith("/templates")) return Response.json({ items: starters });
    if (path.endsWith("/project-options")) return Response.json({ items: [{ id: "p1", name: "Project" }] });
    if (path.endsWith("/components")) return Response.json({ components: [] });
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="" onNavigate={() => {}} />);
  await view.findByRole("option", { name: "narrow" });
  window.confirm = () => true; // Discard the first starter for the second.
  for (const [id, step] of [["narrow", 240], ["wide", 420]] as const) {
    fireEvent.change(view.container.querySelector("#design-template")!, { target: { value: id } });
    await waitFor(() => {
      assert.equal(view.container.querySelectorAll(".react-flow__node").length, 4);
      assert.deepEqual(outside(view.container, row("node", step)), []);
    });
  }
});

// The designer on an empty canvas, with a canvas the browser reports at its size.
async function emptyDesigner() {
  globalThis.fetch = async (input) => {
    const path = String(input);
    if (path.endsWith("/project-options")) return Response.json({ items: [{ id: "p1", name: "Project" }] });
    if (path.endsWith("/components")) return Response.json({ components: [{ kind: "model", label: "Model", config: [] }] });
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="" onNavigate={() => {}} />);
  await view.findByRole("button", { name: "Model" });
  for (const element of view.container.querySelectorAll<HTMLElement>(".flow-surface, .flow-surface .react-flow"))
    element.getBoundingClientRect = () => new window.DOMRect(0, 0, pane.width, pane.height);
  return view;
}
function cards(view: { container: HTMLElement }) {
  return [...view.container.querySelectorAll<HTMLElement>(".react-flow__node")].map((element) => {
    const [, x, y] = element.style.transform.match(/translate\(([-\d.]+)px, ?([-\d.]+)px\)/)!.map(Number);
    return { id: element.dataset.id!, x, y, content: null };
  });
}
function overlapping(nodes: ReturnType<typeof cards>) {
  return nodes.flatMap((a, i) => nodes.slice(i + 1)
    .filter((b) => Math.abs(a.x - b.x) < card.width && Math.abs(a.y - b.y) < card.height)
    .map((b) => `${a.id} and ${b.id}`));
}
const shown = (view: { container: HTMLElement }, count: number) => waitFor(() => {
  const nodes = cards(view);
  assert.equal(nodes.length, count);
  assert.deepEqual(outside(view.container, nodes as any), []);
  assert.deepEqual(overlapping(nodes), []);
});

test("Add input and output shows both nodes whole", async () => {
  const view = await emptyDesigner();
  fireEvent.click(view.getByRole("button", { name: "Add input and output" }));
  await shown(view, 2);
});

test("the graph is whole in the expanded workspace and after leaving it", async () => {
  const view = await emptyDesigner(), before = { ...pane };
  const resized = (width: number, height: number) => {
    Object.assign(pane, { width, height });
    fireEvent(window, new window.Event("resize"));
  };
  try {
    fireEvent.click(view.getByRole("button", { name: "Add input and output" }));
    await shown(view, 2);
    fireEvent.click(view.getByRole("button", { name: "Expand workspace" }));
    resized(420, 300);
    await shown(view, 2);
    fireEvent.click(view.getByRole("button", { name: "Exit expanded view" }));
    resized(340, 300);
    await shown(view, 2);
  } finally {
    Object.assign(pane, before);
  }
});

test("an empty design starts at 100%, whatever the zoom was before", async () => {
  const view = await emptyDesigner();
  const label = () => view.getByRole("button", { name: "Zoom out" }).nextElementSibling!.textContent;
  const scale = () => view.container.querySelector<HTMLElement>(".react-flow__viewport")!.style.transform.replaceAll(" ", "");
  window.confirm = () => true;
  fireEvent.click(view.getByRole("button", { name: "Add input and output" }));
  await shown(view, 2);
  for (let step = 0; step < 3; step++) fireEvent.click(view.getByRole("button", { name: "Zoom out" }));
  await waitFor(() => assert.notEqual(label(), "100%"));
  fireEvent.click(view.getByRole("button", { name: "Start from scratch" }));
  await waitFor(() => assert.deepEqual([label(), scale()], ["100%", "translate(0px,0px)scale(1)"]));
});

test("a clicked component lands in free space in view, also when the view is full", async () => {
  const view = await emptyDesigner();
  fireEvent.click(view.getByRole("button", { name: "Add input and output" }));
  await shown(view, 2);
  for (let count = 3; count <= 12; count++) {
    fireEvent.click(view.getByRole("button", { name: "Model" }));
    await shown(view, count);
  }
});

test("a selected connection is removed with the button and the Delete key, and undo restores it", async () => {
  const view = await emptyDesigner();
  fireEvent.click(view.getByRole("button", { name: "Add input and output" }));
  const canvas = view.getByLabelText("Agent graph canvas");
  const button = view.getByRole("button", { name: "Delete selection" }) as HTMLButtonElement;
  const summary = () => view.container.querySelector("#design-graph-summary")!.textContent;
  const line = () => waitFor(() => {
    const edge = view.container.querySelector(".react-flow__edge");
    assert.ok(edge, "the connection is not drawn");
    return edge;
  });
  assert.equal(button.disabled, true);

  fireEvent.click(await line());
  await waitFor(() => assert.equal(button.disabled, false));
  assert.ok((await line()).classList.contains("selected"));
  fireEvent.click(button);
  assert.match(summary()!, /2 nodes \/ 0 connections/);
  assert.equal(button.disabled, true);
  assert.equal(document.activeElement, canvas, "the canvas lost its keyboard shortcuts");
  fireEvent.keyDown(canvas, { key: "z", ctrlKey: true });
  assert.match(summary()!, /2 nodes \/ 1 connections/);

  fireEvent.keyDown(await line(), { key: "Enter" });
  await waitFor(() => assert.equal(button.disabled, false));
  fireEvent.keyDown(await line(), { key: "Delete" });
  assert.match(summary()!, /2 nodes \/ 0 connections/);
  fireEvent.click(view.getByRole("button", { name: "Undo" }));

  // Selecting a node drops the connection, so Delete never removes both.
  fireEvent.click(await line());
  await waitFor(() => assert.equal(button.disabled, false));
  fireEvent.click(view.container.querySelector('[data-design-select="input"]')!);
  await waitFor(async () => assert.ok(!(await line()).classList.contains("selected")));
});

test("the minimap is drawn at the size of its frame", () => {
  const view = render(<GraphCanvas label="Graph" nodes={row("map", 240)} edges={[]} />);
  const frame = view.container.querySelector<HTMLElement>(".react-flow__minimap")!, drawing = frame.querySelector("svg")!;
  assert.deepEqual([drawing.getAttribute("width"), drawing.getAttribute("height")], ["140", "90"]);
  assert.deepEqual([frame.style.width, frame.style.height], ["140px", "90px"]);
});

test("the connection that is deleted is the selected one, and the next design starts with none selected", async () => {
  const nodes = ["input", "prompt", "model", "output"].map((kind, index) => ({ id: kind, kind, name: kind, x: 40 + index * 240, y: 100, config: {} }));
  const edges = [["input", "prompt"], ["prompt", "model"], ["model", "output"], ["input", "model"]].map(([from, to]) => ({ from, to }));
  const saved = (id: string) => ({ id, name: id, project_id: "p1", description: "", revision: 1, nodes, edges });
  globalThis.fetch = async (input) => {
    const path = String(input).split("?")[0];
    if (path === "/api/v1/agent-designs") return Response.json({ items: [saved("d1"), saved("d2")] });
    if (path.endsWith("/project-options")) return Response.json({ items: [{ id: "p1", name: "Project" }] });
    if (path.endsWith("/components")) return Response.json({ components: [] });
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const page = (resource: string) => <AgentDesigner identity={identity} view="agent-designer" project="" resource={resource} onNavigate={() => {}} />;
  const view = render(page("d1"));
  const lines = () => [...view.container.querySelectorAll<HTMLElement>(".react-flow__edge")];
  const drawn = () => lines().map((line) => line.dataset.id!.split("-").slice(0, 2).join(" to ")).sort();
  const line = (from: string, to: string) => lines().find((item) => item.dataset.id!.startsWith(`${from}-${to}-`))!;
  const button = await view.findByRole("button", { name: "Delete selection" }) as HTMLButtonElement;
  const all = ["input to model", "input to prompt", "model to output", "prompt to model"];
  await waitFor(() => assert.deepEqual(drawn(), all));

  fireEvent.click(line("prompt", "model"));
  await waitFor(() => assert.equal(button.disabled, false));
  fireEvent.click(button);
  await waitFor(() => assert.deepEqual(drawn(), ["input to model", "input to prompt", "model to output"]));
  fireEvent.click(line("input", "model"));
  await waitFor(() => assert.equal(button.disabled, false));
  fireEvent.keyDown(line("input", "model"), { key: "Delete" });
  await waitFor(() => assert.deepEqual(drawn(), ["input to prompt", "model to output"]));
  fireEvent.click(view.getByRole("button", { name: "Undo" }));
  fireEvent.click(view.getByRole("button", { name: "Undo" }));
  await waitFor(() => assert.deepEqual(drawn(), all));

  // The browser's Back button changes the resource without open().
  fireEvent.click(line("prompt", "model"));
  await waitFor(() => assert.equal(button.disabled, false));
  view.rerender(page("d2"));
  await waitFor(() => assert.equal(view.container.querySelector<HTMLSelectElement>("#design-list")!.value, "d2"));
  await waitFor(() => assert.deepEqual(drawn(), all));
  assert.equal(button.disabled, true, "a connection of the design before is still selected");
  assert.deepEqual(lines().filter((item) => item.classList.contains("selected")), []);
});
