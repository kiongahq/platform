import "./setup-dom";
import { readFileSync } from "node:fs";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";

Object.assign(globalThis, { FormData: window.FormData });
const originalFetch = globalThis.fetch;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});
const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
const pixels = (rule: RegExp) => Number(css.match(rule)?.[1]);

test("a card without output ports keeps a row for its In label", () => {
  assert.match(css, /\.design-node-card \{[^}]*padding: var\(--space-3\)/);
  assert.match(css, /\.design-node-card \.graph-input \{[^}]*bottom: var\(--space-2\)/);
  const space = (step: number) => pixels(new RegExp(`--space-${step}: *(\\d+)px`));
  const row = pixels(/\.design-node-card \.graph-ports \{[^}]*min-height: (\d+)px/);
  // 11px text at 1.55, its padding and two borders.
  const label = 11 * 1.55 + 2 * space(1) + 2;
  assert.ok(row + space(3) >= space(2) + label, `a row of ${row}px leaves the label over the node ID`);
});

test("node settings stand under the canvas on a tablet, and a short panel keeps the tabs in place", () => {
  const tablet = css.match(/@media \(width > 640px\) and \(width <= 1200px\) \{(.*)\}/)?.[1] || "";
  assert.match(tablet, /\.graph-palette \{ grid-row: 1 \/ span 2; \}/);
  assert.match(tablet, /\.graph-inspector \{ grid-column: 2; \}/);
  assert.doesNotMatch(css, /\.graph-inspector \{ grid-column: 1 \/ -1/);
  assert.match(css, /\.designer-studio > \[role=tabpanel\] \{ min-height: calc\(100dvh - 80px\); \}/);
});

test("long component names stay inside the list", () => {
  assert.match(css, /\.component-picker \{[^}]*grid-template-columns: minmax\(0,1fr\)/);
  const wraps = css.search(/\.component-picker button \{[^}]*white-space: normal/);
  assert.ok(wraps > css.indexOf("button, .button, .button-link { white-space: nowrap; }"), "names are kept on one line");
});

const design = {
  id: "d1", project_id: "p1", name: "Support", description: "", revision: 1,
  nodes: [
    { id: "input", kind: "input", name: "Question", x: 40, y: 100, config: {} },
    { id: "output", kind: "output", name: "Reply", x: 460, y: 100, config: {} },
  ],
  edges: [{ from: "input", to: "output" }],
};
let result: unknown;
async function openDesign() {
  globalThis.fetch = async (input) => {
    const path = String(input).split("?")[0];
    if (path === "/api/v1/agent-designs") return Response.json({ items: [design] });
    if (path.endsWith("/project-options")) return Response.json({ items: [{ id: "p1", name: "Project" }] });
    if (path.endsWith("/validate")) return result instanceof Response ? result : Response.json(result);
    return Response.json({ items: [] });
  };
  const identity: any = { subject: "admin", roles: ["admin"], services: [], permissions: { agents_write: true } };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={() => {}} />);
  await waitFor(() => assert.equal(view.container.querySelector("#design-revision")?.textContent, "Revision 1"));
  return view;
}

test("the summary says what can be saved and only claims what validation found for this graph", async () => {
  const view = await openDesign();
  const summary = () => view.container.querySelector("#design-graph-summary")!.textContent || "";
  const validate = () => fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
  assert.match(summary(), /^Saved 2 nodes, 1 connection Validate it to see whether it can run\.$/);

  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  result = { runnable: false, issues: [{ severity: "error", message: "Connect the output." }, { severity: "warning", message: "Unused." }] };
  validate();
  await waitFor(() => assert.match(summary(), /^Saved 2 nodes, 1 connection It cannot run yet: 1 problem listed under Validation\.$/));

  fireEvent.click(view.container.querySelector('[data-design-select="input"]')!);
  fireEvent.change(view.container.querySelector("#design-node-name")!, { target: { value: "Asked" } });
  assert.match(summary(), /^Can be saved 2 nodes, 1 connection It changed since the last validation\./);

  // An answer that never arrived says nothing about the edited graph.
  result = Response.json({ message: "Unavailable" }, { status: 503 });
  validate();
  await view.findAllByText(/Unavailable/);
  assert.match(summary(), /It changed since the last validation\./);

  result = { runnable: true, issues: [] };
  validate();
  await waitFor(() => assert.match(summary(), /^Can be saved 2 nodes, 1 connection It can run\.$/));
});

test("Show node brings the canvas back into view with the node, and is left out for a node that is gone", async () => {
  const view = await openDesign();
  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  result = { runnable: false, issues: [{ severity: "error", message: "Connect the output.", node_id: "output" }, { severity: "error", message: "Removed since.", node_id: "gone" }] };
  fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
  const [show, ...others] = await view.findAllByRole("button", { name: "Show node" });
  assert.equal(others.length, 0, "a node that is not in the graph cannot be shown");
  const canvas = view.getByLabelText("Agent graph canvas");
  let shown = 0;
  canvas.scrollIntoView = () => { shown++; };
  const position = () => view.container.querySelector<HTMLElement>(".react-flow__viewport")!.style.transform;
  const before = position();
  fireEvent.click(show);
  assert.equal(shown, 1);
  await waitFor(() => assert.notEqual(position(), before, "the graph did not move to the node"));
  assert.ok(document.activeElement === canvas, "the keys do not work on the canvas");
  assert.equal(view.container.querySelector<HTMLInputElement>("#design-node-name")?.value, "Reply");
});
