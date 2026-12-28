import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import React from "react";
import { act, fireEvent, render, waitFor, within } from "@testing-library/react";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import { PROJECT, admin, checked, editor, flow, freshPage, gateway, held, loseFocus, settle } from "./console.gateway";

freshPage();
const VALIDATE = "POST /api/v1/pipelines/validate", SAVE = "PUT /api/v1/pipelines/definitions/a/yaml", CREATE = "POST /api/v1/pipelines/definitions/yaml", READ = "GET /api/v1/pipelines/definitions/a";
const saved = (revision: number, name = "flow-a") => ({ ...flow("a", name), revision });

test("a check that was asked for before an edit does not switch the editor over it", async () => {
  const check = held();
  const { view, name, mode } = await editor({ [VALIDATE]: check.answer });
  fireEvent.click(view.getByRole("tab", { name: "YAML" }));
  await waitFor(() => assert.ok(check.asked.length > 0));
  fireEvent.change(name(), { target: { value: "edited" } });
  // The editor also checks by itself, so there can be more than one request.
  const earlier = check.asked.splice(0);
  for (const answer of earlier) answer(checked({ request: { ...saved(2), name: "flow-a" } }));
  await waitFor(() => assert.ok(check.asked.length > 0), { timeout: 5000 });
  await settle();
  assert.equal(mode(), "Form", "the answer was about the earlier text");
  await waitFor(() => {
    for (const answer of check.asked.splice(0)) answer(checked({ request: { ...saved(2), name: "edited" } }));
    assert.equal(mode(), "YAML");
  }, { timeout: 5000 });
  assert.match((view.getByLabelText(/YAML/, { selector: "textarea" }) as HTMLTextAreaElement).value, /name: edited/);
});

test("Save flow keeps the keyboard focus while the saved flow is read again", async () => {
  const reads = held();
  let first = true;
  const { view, name } = await editor({
    ...PROJECT, [VALIDATE]: checked, [SAVE]: { id: "a", revision: 3 },
    [READ]: () => (first ? ((first = false), saved(2)) : reads.answer()),
  });
  await view.findByRole("option", { name: "Project" });
  const save = view.getByRole("button", { name: "Save flow" }) as HTMLButtonElement;
  save.focus();
  fireEvent.click(save);
  await loseFocus(save);
  await waitFor(() => assert.ok(reads.asked.length > 0, "the flow is read again"));
  await settle();
  assert.ok(save.isConnected, "the form stays on screen");
  assert.ok(name().matches(":disabled"), "nothing can be typed that the answer would replace");
  for (const answer of reads.asked) answer(saved(3));
  await waitFor(() => assert.equal(save.matches(":disabled"), false));
  assert.ok(document.activeElement === save, "the keyboard stays on Save flow");
  await view.findByText("Saved as revision 3.");
});

test("Save flow keeps the keyboard focus when a new flow gets its address", async () => {
  gateway({ ...PROJECT, [VALIDATE]: checked, [CREATE]: { id: "a", revision: 1 }, [READ]: saved(1, "new-flow") });
  const at = (resource: string) => <PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at(""));
  await view.findByRole("option", { name: "Project" });
  const save = view.getByRole("button", { name: "Save flow" }) as HTMLButtonElement;
  save.focus();
  fireEvent.click(save);
  await loseFocus(save);
  await view.findByText("Saved as revision 1.");
  view.rerender(at("a"));
  await waitFor(() => assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, "new-flow"));
  assert.ok(save.isConnected, "the form stays on screen");
  await waitFor(() => assert.equal(save.matches(":disabled"), false));
  assert.ok(document.activeElement === save, "the keyboard stays on Save flow");
});

test("a refresh of the page leaves an unsaved flow on screen", async () => {
  const { view, name } = await editor();
  const field = name();
  fireEvent.change(field, { target: { value: "edited" } });
  act(() => { window.dispatchEvent(new window.Event("kionga:refresh")); });
  await settle();
  assert.ok(field.isConnected, "the form is not replaced");
  assert.equal(name().value, "edited");
  view.getByRole("button", { name: "Save flow" });
});

test("pausing a schedule or rolling back asks before unsaved edits are lost", async () => {
  const sent: string[] = [];
  const { view, name } = await editor({
    "GET /api/v1/pipelines/definitions/a/revisions": { items: [{ revision: 2 }, { revision: 1 }] },
    "POST /api/v1/pipelines/definitions/a/triggers/0/pause": () => { sent.push("pause"); return {}; },
    "POST /api/v1/pipelines/definitions/a/revisions/1/rollback": () => { sent.push("roll back"); return { revision: 3 }; },
  });
  fireEvent.change(name(), { target: { value: "edited" } });
  const asked: string[] = [];
  globalThis.confirm = window.confirm = (text = "") => { asked.push(text); return false; };
  fireEvent.click(view.getAllByRole("button", { name: /^Pause/ })[0]);
  fireEvent.click(await view.findByRole("button", { name: "Roll back" }));
  await settle();
  assert.equal(asked.length, 2);
  for (const text of asked) assert.match(text, /unsaved changes to this flow will be discarded/);
  assert.deepEqual(sent, []);
  assert.equal(name().value, "edited");
});

test("the schedules that can be paused are those of the saved flow", async () => {
  const { view } = await editor();
  const active = within(view.getByRole("heading", { name: "Active schedules" }).closest("section")!);
  active.getByText("0 1 * * *");
  fireEvent.change(view.getByLabelText("Schedule 1, Cron expression"), { target: { value: "5 5 * * *" } });
  active.getByText("0 1 * * *");
  assert.equal(active.queryAllByText("5 5 * * *").length, 0, "an edit that is not saved does not run yet");
});

test("the saved YAML does not replace what was typed while it was loading", async () => {
  const yaml = held();
  const { view, name, mode } = await editor({ "GET /api/v1/pipelines/definitions/a/yaml": yaml.answer });
  fireEvent.click(view.getByRole("button", { name: "View saved YAML" }));
  await waitFor(() => assert.equal(yaml.asked.length, 1));
  fireEvent.change(name(), { target: { value: "edited" } });
  yaml.asked[0]({ yaml: "name: saved" });
  await view.findByText(/You changed the flow while its saved YAML was loading/);
  assert.equal(mode(), "Form");
  assert.equal(name().value, "edited");
});

test("the status of a flow names the first of its issues", async () => {
  const issues = [{ message: "Choose an image", node: "train" }, { message: "Another" }];
  gateway({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: false, issues }) });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="" onNavigate={() => {}} />);
  await view.findByText("2 issues. The first: Node train: Choose an image");
});

test("one issue is counted as one, and says where it is", async () => {
  gateway({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: false, issues: [{ message: "Bad indent", line: 3 }] }) });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="" onNavigate={() => {}} />);
  await view.findByText("1 issue: Line 3: Bad indent");
});

test("the YAML view gives the line and the address of an issue, the form view the name of its field", async () => {
  const issues = [{ message: "is no image", path: "spec.nodes[0].image", node: "train", line: 9 }, { message: "is no value", path: "spec.parameters.foo.image" }];
  gateway({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: false, issues }) });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="" onNavigate={() => {}} />);
  const listed = () => [...view.container.querySelectorAll("#definition-issues strong")].map((place) => place.textContent);
  await waitFor(() => assert.deepEqual(listed(), ["Node train, Line 9, Image:", "Default parameters:"]));
  fireEvent.click(view.getByRole("tab", { name: "YAML" }));
  await waitFor(() => assert.deepEqual(listed(), ["Node train, Line 9, spec.nodes[0].image:", "spec.parameters.foo.image:"]));
  const jump = view.getByRole("button", { name: "Go to line" });
  assert.ok(jump.matches(".issue-list button"));
  assert.match(readFileSync(new URL("../app/globals.css", import.meta.url), "utf8"), /\.issue-list button \{ margin-inline-start: var\(--space-3\); \}/, "the button touches the message");
});

test("adding or removing a node with its button counts as an unsaved edit", async () => {
  const jobs = [{ name: "train", kind: "container", image: "train:1" }, { name: "check", kind: "container", image: "check:1" }];
  for (const act of ["Add node", "Remove"]) {
    const { view } = await editor({ "GET /api/v1/pipelines/definitions/a": { ...flow("a", "flow-a"), revision: 2, jobs } });
    const nodes = () => view.container.querySelectorAll("[data-node-index]").length;
    const asked: string[] = [];
    globalThis.confirm = window.confirm = (text = "") => { asked.push(text); return false; };
    const pause = () => fireEvent.click(view.getAllByRole("button", { name: /^Pause/ })[0]);
    assert.equal(nodes(), 2);
    fireEvent.click(act === "Remove" ? view.container.querySelector("[data-remove-node]")! : view.getByRole("button", { name: act }));
    assert.equal(nodes(), act === "Remove" ? 1 : 3);
    pause();
    await settle();
    assert.equal(asked.length, 1, act);
    assert.match(asked[0], /unsaved changes to this flow will be discarded/);
    view.unmount();
  }
});

test("a refused save names the wrong field as the form does, and marks only that one", async () => {
  const issue = (path: string, message: string, node?: string) => ({ path, message, node });
  let issues = [issue("spec.triggers[0].cron", "cron is invalid"), issue("spec.nodes[0].resources.cpu", "CPU is no quantity", "train"), issue("spec.nodes[0].retry.backoffSeconds", "retry backoff must be between 0 and 3600 seconds", "train")];
  const { view } = await editor({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: !issues.length, issues, yaml: "kind: Pipeline" }), [READ]: { ...saved(2), jobs: [{ name: "train", kind: "container", image: "train:1", depends_on: [] }] }, [SAVE]: { id: "a", revision: 3 } });
  const marked = () => [...view.container.querySelectorAll<HTMLElement>("[aria-invalid=true]")].map((field) => field.dataset.field || field.id);
  const listed = () => [...view.container.querySelectorAll("#definition-issues strong")].map((place) => place.textContent);
  await waitFor(() => assert.deepEqual(listed(), ["Schedule 1, Cron expression:", "Node train, CPU:", "Node train, Retry backoff:"]));
  assert.equal(marked().length, 0, "nobody tried to save yet");
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await view.findByText("Fix the issues listed above before saving.");
  assert.deepEqual(marked(), ["cpu", "retry_backoff_seconds", "definition-cron"]);
  issues = [];
  fireEvent.input(view.getByLabelText("Schedule 1, Cron expression"), { target: { value: "0 3 * * *" } });
  await waitFor(() => assert.equal(marked().length, 0), { timeout: 5000 });
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await view.findByText("Saved as revision 3.");
});

test("with several schedules an issue says which one, as the form numbers them", async () => {
  const cron = (cron: string) => ({ type: "schedule", cron, timezone: "UTC" });
  const triggers = [cron("0 1 * * *"), { type: "event", topic: "t" }, cron("bad")];
  const issues = [{ path: "spec.triggers[2].cron", message: "cron is invalid" }, { path: "spec.triggers[0].timezone", message: "is no timezone" }, { path: "spec.triggers[1].topic", message: "is no topic" }];
  const { view } = await editor({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: false, issues }), [READ]: { ...saved(2), triggers } });
  const listed = () => [...view.container.querySelectorAll("#definition-issues strong")].map((place) => place.textContent);
  await waitFor(() => assert.deepEqual(listed(), ["Schedule 2, Cron expression:", "Schedule 1, Timezone:", "spec.triggers[1].topic:"]));
  view.getByText("3 issues. The first: Schedule 2, Cron expression: cron is invalid");
  assert.equal((view.getByLabelText("Schedule 2, Cron expression") as HTMLInputElement).value, "bad");
  assert.equal((view.getByLabelText("Schedule 1, Timezone") as HTMLInputElement).value, "UTC");
  assert.equal(view.queryAllByLabelText("Cron expression").length, 0);
  view.unmount();
  const { view: one } = await editor({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), valid: false, issues: issues.slice(1, 2) }), [READ]: { ...saved(2), triggers: triggers.slice(0, 2) } });
  await one.findByText("1 issue: Timezone: is no timezone");
  assert.equal((one.getByLabelText("Cron expression") as HTMLInputElement).value, "0 1 * * *", "a single schedule needs no number");
});

test("a corrected field loses its mark at once, and gets it back when it is still wrong", async () => {
  let answer: (() => void) | undefined, slow = false;
  const issues = [{ path: "metadata.name", message: "is no name" }];
  const { view, name } = await editor({ ...PROJECT, [VALIDATE]: async (body: any) => {
    if (slow) await new Promise<void>((done) => { answer = done; });
    return { ...checked(body), valid: false, issues };
  } });
  const mark = () => name().getAttribute("aria-invalid");
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await view.findByText("Fix the issues listed above before saving.");
  assert.equal(mark(), "true");
  slow = true;
  fireEvent.input(name(), { target: { value: "edited" } });
  assert.equal(mark(), null, "the mark is about the old name");
  await waitFor(() => assert.ok(answer), { timeout: 5000 });
  assert.equal(mark(), null, "the new name is still being checked");
  answer!();
  await waitFor(() => assert.equal(mark(), "true"), { timeout: 5000 });
});

test("the message of a saved flow goes with the next edit", async () => {
  const { view, name } = await editor({ ...PROJECT, [VALIDATE]: checked, [SAVE]: { id: "a", revision: 3 } });
  fireEvent.click(view.getByRole("button", { name: "Save flow" }));
  await view.findByText("Saved as revision 3.");
  await waitFor(() => assert.ok(name().matches(":enabled")));
  fireEvent.input(name(), { target: { value: "edited" } });
  assert.equal(view.queryAllByText("Saved as revision 3.").length, 0, "it is no longer what is on screen");
});

test("the buttons above the editor stand together, in line with the tabs, and one node is one node", async () => {
  gateway({ ...PROJECT, [VALIDATE]: (body: any) => ({ ...checked(body), layers: [["train"]] }) });
  const view = render(<PipelineEditor view="pipeline-editor" identity={admin} project="p1" resource="" onNavigate={() => {}} />);
  const row = (await view.findByRole("button", { name: "Start from scratch" })).parentElement!;
  assert.deepEqual([...row.children].map((button) => button.textContent), ["Start from scratch", "Back to pipelines"]);
  assert.ok(row.matches(".page-header > .heading-actions:last-child"));
  await view.findByText(/^2 nodes, 1 stage, valid$/);
  fireEvent.click(view.getAllByRole("button", { name: "Remove" })[1]);
  await view.findByText(/^1 node, 1 stage, valid$/, undefined, { timeout: 5000 });
  const bar = view.getByRole("button", { name: "Validate" }).parentElement!;
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  assert.match(css, /\.toolbar > \.tabs ~ :is\(button, a\) \{ align-self: center; \}/);
  assert.equal(bar.querySelectorAll(":scope > .tabs ~ :is(button, a)").length, 2, "a button stands lower than the tabs");
});
