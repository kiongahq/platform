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
  const outdated = "You changed the design after this check. Validate it again.";
  assert.equal(view.queryAllByText(outdated).length, 0);
  fireEvent.click(view.getByRole("tab", { name: "Settings" }));
  fireEvent.change(view.getByLabelText(/^Maximum tokens/), { target: { value: "500" } });
  fireEvent.click(view.getByRole("tab", { name: "Validation" }));
  assert.equal(view.queryAllByText(outdated).length, 1);
});
