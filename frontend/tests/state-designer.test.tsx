import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { act, fireEvent, waitFor, within } from "@testing-library/react";
import { designs, freshPage, held, loseFocus, settle, type View } from "./console.gateway";

freshPage();
const refresh = () => act(() => { window.dispatchEvent(new window.Event("kionga:refresh")); });
const CASES = "GET /api/v1/agent-designs/d1/fixtures";
const saved = () => ({
  revision: 4,
  cases: ["one", "two"].map((id) => ({ id, input: `input ${id}`, expected: { judge: { criteria: `judge ${id}` } } })),
});
async function tests(extra: Record<string, unknown> = {}) {
  const { view, shown, choose } = designs({ [CASES]: saved(), ...extra });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Tests" }));
  await waitFor(() => assert.equal(editors(view).length, 2));
  return { view, choose };
}
const editors = (view: View) => [...view.container.querySelectorAll<HTMLElement>("fieldset.test-case")];
const judge = (item: HTMLElement) => within(item).getByLabelText("Judge criteria (JSON)") as HTMLTextAreaElement;
const input = (item: HTMLElement) => within(item).getByLabelText("Input") as HTMLTextAreaElement;

test("removing a test case does not give its judge criteria to the next one", async () => {
  let sent: any;
  const { view } = await tests({ "PUT /api/v1/agent-designs/d1/fixtures": (body: any) => { sent = body; return { ...body, revision: 5 }; } });
  const [one, two] = editors(view);
  fireEvent.change(judge(one), { target: { value: '{"criteria": "edited one"}' } });
  fireEvent.blur(judge(one));
  fireEvent.click(within(one).getByRole("button", { name: /Remove/ }));
  assert.equal(editors(view).length, 1);
  assert.ok(editors(view)[0] === two, "the second case keeps its own editor");
  assert.match(judge(two).value, /judge two/);
  fireEvent.blur(judge(two));
  fireEvent.click(view.getByRole("button", { name: "Save test cases" }));
  await waitFor(() => assert.ok(sent, "the cases are sent"));
  assert.deepEqual(sent.cases.map((item: any) => [item.id, item.expected.judge.criteria]), [["two", "judge two"]]);
});

test("unsaved test cases stay when the page refreshes, and can be discarded", async () => {
  const { view } = await tests();
  fireEvent.change(input(editors(view)[0]), { target: { value: "typed" } });
  refresh();
  await settle();
  assert.equal(input(editors(view)[0]).value, "typed");
  fireEvent.click(view.getByRole("button", { name: "Discard case changes" }));
  await waitFor(() => assert.equal(input(editors(view)[0]).value, "input one"));
});

test("a test case edited while the cases are saved stays unsaved, and Save keeps the focus", async () => {
  const save = held();
  const { view } = await tests({ "PUT /api/v1/agent-designs/d1/fixtures": save.answer });
  const button = view.getByRole("button", { name: "Save test cases" }) as HTMLButtonElement;
  button.focus();
  fireEvent.click(button);
  await loseFocus(button);
  fireEvent.change(input(editors(view)[1]), { target: { value: "typed later" } });
  save.asked[0]({ ...saved(), revision: 5 });
  await waitFor(() => assert.equal(button.matches(":disabled"), false));
  assert.equal(input(editors(view)[1]).value, "typed later");
  assert.ok(document.activeElement === button, "the keyboard stays on Save");
});

test("a check of the graph says when the design changed after it", async () => {
  const { view, shown } = designs({ "POST /api/v1/agent-designs/d1/validate": { runnable: true, issues: [] } });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  fireEvent.click(view.getByRole("button", { name: "Validate graph" }));
  await view.findByText("Runnable");
  const outdated = "The graph changed after this validation. Validate it again.";
  assert.equal(view.queryAllByText(outdated).length, 0);
  fireEvent.click(view.getByRole("tab", { name: "Settings" }));
  fireEvent.change(view.getByLabelText(/^Maximum tokens/), { target: { value: "500" } });
  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  assert.equal(view.queryAllByText(outdated).length, 1);
});

test("an imported graph does not replace what was typed while its file was read", async () => {
  const read = held();
  const { view, shown } = designs({});
  await shown("d1");
  const name = view.getByLabelText("Name") as HTMLInputElement;
  fireEvent.change(view.container.querySelector('input[accept="application/json"]')!, { target: { files: [{ size: 10, text: read.answer }] } });
  fireEvent.change(name, { target: { value: "typed" } });
  const confirm = window.confirm;
  let questions = 0;
  window.confirm = () => { questions++; return false; };
  try {
    read.asked[0](JSON.stringify({ nodes: [], edges: [] }));
    await waitFor(() => assert.equal(questions, 1));
  } finally { window.confirm = confirm; }
  assert.equal(name.value, "typed");
});

test("what was said about one deployment does not stand under the next", async () => {
  const { view, shown } = designs({ "GET /api/v1/agents": { items: ["a1", "a2"].map((id) => ({ id, name: id, version: "1", design_id: "d1", canary_weight: 0 })) } });
  await shown("d1");
  fireEvent.click(view.getByRole("tab", { name: "Operations" }));
  await view.findByRole("option", { name: "a2 1" });
  const choose = (id: string) => fireEvent.change(view.getByLabelText("Deployment"), { target: { value: id } });
  const refusal = "Canary weight must be a whole percentage from 0 to 100.";
  choose("a1");
  const weight = view.getByLabelText("Canary weight (%)");
  fireEvent.change(weight, { target: { value: "400" } });
  fireEvent.submit(weight.closest("form")!);
  await view.findByText(refusal);
  choose("a2");
  assert.equal(view.queryAllByText(refusal).length, 0);
});
