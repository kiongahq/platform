import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { activeEdge } from "../features/designer/graph";
import { AgentDesigner } from "../features/designer/AgentDesigner";
import { PROFILES } from "../features/persona/profiles";

Object.assign(globalThis, { FormData: window.FormData });
const originalFetch = globalThis.fetch;
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});

function designer(system: string, model = "llm", writable = true) {
  let draft = {
    id: "design", project_id: "project", revision: 1, name: "Guide",
    nodes: [
      { id: "input", kind: "input", name: "Input", x: 0, y: 0, config: {} },
      { id: "chat", kind: "model", name: "Chat", x: 200, y: 0, config: { system, model } },
      { id: "output", kind: "output", name: "Output", x: 400, y: 0, config: {} },
    ],
    edges: [{ from: "input", to: "chat" }, { from: "chat", to: "output" }],
  };
  const registry = { components: [{ kind: "model", label: "Model", config: [
    { key: "model", label: "Model", type: "resource", resource: "model", default: "llm" },
    { key: "system", label: "System instructions", type: "template", max_length: 8000 },
  ] }] };
  globalThis.fetch = async (url, options) => {
    const path = String(url);
    if (options?.method === "PUT") {
      draft = { ...draft, ...JSON.parse(String(options.body)), revision: 2 };
      return Response.json(draft);
    }
    if (path.endsWith("/runs") && options?.method === "POST") return Response.json({ id: "run-1" });
    if (path.includes("/runs/run-1/events")) return Response.json({
      events: [{ type: "run.completed", seq: 1, output: "Check the proposal against the handbook." }], done: true,
    });
    if (path === "/api/v1/agent-designs") return Response.json({ items: [draft] });
    if (path.endsWith("/components")) return Response.json(registry);
    if (path.endsWith("/project-options")) return Response.json({ items: [{ id: "project", name: "Project" }] });
    return Response.json({ items: [] });
  };
  async function open() {
    const identity = { subject: "tester", mode: "local", roles: [], services: [], permissions: { agents_write: writable } };
    const view = render(<AgentDesigner identity={identity} view="agent-designer" project="project" resource="design" onNavigate={() => {}} />);
    await waitFor(() => assert.ok(view.container.querySelector('[data-design-select="chat"]')));
    fireEvent.click(view.container.querySelector('[data-design-select="chat"]')!);
    const editor = await view.findByRole("textbox", { name: "System instructions" }) as HTMLTextAreaElement;
    return { view, editor };
  }
  return { open, current: () => draft };
}

test("personality previews are explicit and edits round-trip in the chat model system prompt", async () => {
  const original = "Use the current handbook.\nKeep citations.";
  const fixture = designer(original);
  const { view, editor } = await fixture.open();
  const profile = PROFILES[1];
  const picker = view.getByRole("combobox", { name: "Personality" });
  fireEvent.change(picker, { target: { value: profile.name } });
  assert.ok(view.getByText(profile.sample));
  assert.equal(editor.value, original);
  fireEvent.click(view.getByRole("button", { name: "Add style" }));
  assert.equal(editor.value, original + "\n\n" + profile.style);
  fireEvent.click(view.getByRole("button", { name: "Undo" }));
  assert.equal(editor.value, original);
  fireEvent.click(view.getByRole("button", { name: "Redo" }));
  const custom = editor.value + " Use one example.";
  fireEvent.change(editor, { target: { value: custom } });
  fireEvent.click(view.getByRole("button", { name: "Save revision" }));
  await view.findByText("Saved revision 2.");
  assert.deepEqual(fixture.current().nodes[1].config, { model: "llm", system: custom });
  view.unmount();
  assert.equal((await fixture.open()).editor.value, custom);
});

test("the chooser preserves custom text, avoids duplicates and respects the registry length limit", async () => {
  const prefix = "Keep my custom rules.\n\n";
  const { view, editor } = await designer(prefix + PROFILES[0].style).open();
  const picker = view.getByRole("combobox", { name: "Personality" });
  assert.equal((picker as HTMLSelectElement).value, PROFILES[0].name);
  assert.equal(view.queryByRole("button", { name: "Add style" }), null);
  fireEvent.change(picker, { target: { value: PROFILES[2].name } });
  fireEvent.click(view.getByRole("button", { name: "Replace style" }));
  assert.equal(editor.value, prefix + PROFILES[2].style);
  fireEvent.change(editor, { target: { value: "x".repeat(7999) } });
  assert.equal((view.getByRole("button", { name: "Add style" }) as HTMLButtonElement).disabled, true);
  assert.ok(view.getByText(/8,000-character limit/));
});

test("deployed prediction nodes and read-only designs cannot apply a personality", async () => {
  for (const [model, writable] of [["model-id", true], ["llm", false]] as const) {
    const { view, editor } = await designer("Preserve me", model, writable).open();
    assert.equal(view.queryByRole("combobox", { name: "Personality" }), null);
    assert.equal(editor.value, "Preserve me");
    if (!writable) assert.equal(editor.disabled, true);
    view.unmount();
  }
});

test("the playground offers on-demand voice only for the agent's completed response", async () => {
  const { view } = await designer("Prefer clear examples.").open();
  const input = view.getByRole("textbox", { name: "Message" });
  assert.equal(view.queryByRole("button", { name: "Listen to reply" }), null);
  fireEvent.change(input, { target: { value: "How can I verify this?" } });
  fireEvent.submit(input.closest("form")!);
  const button = await view.findByRole("button", { name: "Listen to reply" });
  assert.equal(button.getAttribute("aria-pressed"), "false");
  assert.ok(button.parentElement?.parentElement?.textContent?.includes("Check the proposal"));
  const voice = view.getByRole("combobox", { name: "Playback voice" });
  fireEvent.change(voice, { target: { value: "off" } });
  assert.equal(view.queryByRole("button", { name: "Listen to reply" }), null);
  assert.ok(view.getByText("Check the proposal against the handbook."));
});

/** Answers the reads of a run's events one at a time, only when the test says so.
 * Each state then stays on the page until the test has looked at it. */
function heldEvents() {
  const fixture = globalThis.fetch;
  const waiting: ((response: Response) => void)[] = [];
  globalThis.fetch = (url, options) => String(url).includes("/runs/run-1/events")
    ? new Promise((give) => waiting.push(give)) : fixture(url, options);
  return async (events: object[], done = false) => {
    await waitFor(() => assert.equal(waiting.length, 1, "the page asks for the next events"), {timeout:5000});
    waiting.pop()!(Response.json({events, done}));
  };
}

test("node activity follows the event stream and stops on cancellation", async () => {
  const {view} = await designer("Hello").open();
  const send = heldEvents();
  const input = view.getByRole("textbox", {name:"Message"});
  fireEvent.change(input, {target:{value:"Test"}});
  fireEvent.submit(input.closest("form")!);
  const activity = () => view.container.querySelector('[data-design-node="chat"] .node-activity')?.textContent;
  await send([{type:"node.completed",seq:1,node_id:"input"}, {type:"node.started",seq:2,node_id:"chat"}]);
  await waitFor(() => assert.equal(activity(), "running"));
  view.getByText("Working…");
  await send([{type:"run.cancelled",seq:3}], true);
  await waitFor(() => assert.equal(activity(), undefined));
  assert.equal(view.queryByText("Working…"), null);
  assert.equal(view.container.querySelector('[data-design-node="input"] .node-activity')?.textContent,"succeeded");
});

test("only the selected output feeds an active edge, including error and branch ports", () => {
  const edge = {from:"source", to:"target"};
  const target = {status:"running"};
  for (const port of ["true", "false", "error", "out"]) {
    const source = {status:port === "error" ? "failed" : "succeeded", port};
    assert.equal(activeEdge(edge, {source, target}), port === "out");
    for (const from_port of ["true", "false", "error", "out"]) {
      assert.equal(activeEdge({...edge, from_port}, {source, target}), from_port === port);
    }
    assert.equal(activeEdge({...edge, from_port:port}, {source, target:{status:"waiting"}}), false);
  }
});

test("the designer pauses activity during approval and resumes on resolution", async () => {
  const {view} = await designer("Hello").open();
  const send = heldEvents();
  const input = view.getByRole("textbox", {name:"Message"});
  fireEvent.change(input, {target:{value:"Test"}});
  fireEvent.submit(input.closest("form")!);
  const status = () => view.container.querySelector('[data-design-node="chat"] .node-activity')?.textContent;
  await send([{type:"approval.requested", seq:1, approval_id:"check", node_id:"chat"}]);
  await view.findByText("Waiting for approval");
  await waitFor(() => assert.equal(status(), "waiting"));
  assert.equal(view.queryByText("Working…")?.textContent, undefined);
  await send([{type:"approval.resolved", seq:2, approval_id:"check", node_id:"chat"}]);
  await view.findByText("Working…");
  await waitFor(() => assert.equal(status(), "running"));
  await send([{type:"run.cancelled", seq:3}], true);
  await waitFor(() => assert.equal(status(), undefined));
});
