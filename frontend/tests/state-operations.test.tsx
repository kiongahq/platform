import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { ModelPredictForm } from "../features/operations/Resources";
import { FLOWS, button, flow, freshPage, gateway, held, page, settle, type View } from "./console.gateway";

freshPage();
const count = (view: View, text: string | RegExp) => view.queryAllByText(text).length;

test("the lines of one filter never stand under another", async () => {
  const errors = held();
  const line = (sequence: number, message: string) => ({ sequence, ts: "2026-12-27T08:00:00Z", severity: "info", source: "runner", message });
  const answer = globalThis.fetch;
  gateway({});
  const base = globalThis.fetch;
  globalThis.fetch = async (input, options) => {
    const path = String(input);
    if (!path.startsWith("/api/v1/logs?")) return base(input, options);
    const value = path.includes("severity=error") ? await errors.answer() : { items: [line(1, "an info line")] };
    return new Response(JSON.stringify(value), { status: 200 });
  };
  const view = page("logs");
  await view.findByText("an info line");
  fireEvent.change(view.getByLabelText("Severity"), { target: { value: "error" } });
  await waitFor(() => assert.equal(errors.asked.length, 1));
  assert.equal(count(view, "an info line"), 0);
  fireEvent.change(view.getByLabelText("Severity"), { target: { value: "" } });
  await view.findByText("an info line");
  errors.asked[0]({ items: [line(2, "an error line")] });
  await settle();
  assert.equal(count(view, "an error line"), 0, "the answer for the other filter came too late");
  globalThis.fetch = answer;
});

test("an earlier prediction never stands beside a new payload", async () => {
  const predict = held();
  let result: unknown = "nothing yet";
  gateway({
    "GET /api/v1/models/m1/input-example": { source: "input_example", payload: { inputs: [[1]] } },
    "POST /api/v1/models/m1/predict": predict.answer,
  });
  const view = render(<ModelPredictForm model={{ id: "m1", name: "risk" }} onResult={(value) => { result = value; }} />);
  const example = await view.findByRole("button", { name: "Use example" });
  fireEvent.change(view.getByLabelText("Request payload"), { target: { value: '{"inputs": [[3]]}' } });
  fireEvent.click(view.getByRole("button", { name: "Predict" }));
  await waitFor(() => assert.equal(predict.asked.length, 1));
  assert.equal(result, undefined, "the result before it is cleared");
  fireEvent.click(example);
  predict.asked[0]({ predictions: [3] });
  await settle();
  assert.equal(result, undefined, "the answer belongs to a payload that is no longer in the form");
  fireEvent.click(view.getByRole("button", { name: "Predict" }));
  await waitFor(() => assert.equal(predict.asked.length, 2));
  predict.asked[1]({ predictions: [1] });
  await waitFor(() => assert.deepEqual(result, { predictions: [1] }));
  fireEvent.change(view.getByLabelText("Request payload"), { target: { value: '{"inputs": [[4]]}' } });
  assert.equal(result, undefined, "the prediction leaves with its payload");
});

test("the result of an invocation leaves with its payload", async () => {
  const invoke = held();
  gateway({ "GET /api/v1/functions": { items: [{ name: "resize", image: "resize:1", status: "ready" }] }, "POST /api/v1/functions/resize/invoke": invoke.answer });
  const view = page("functions");
  fireEvent.click(await view.findByRole("button", { name: "Invoke" }));
  const dialog = within(await view.findByRole("dialog", { hidden: true }));
  const send = () => fireEvent.submit(button(dialog, "Invoke").closest("form")!);
  send();
  await waitFor(() => assert.equal(invoke.asked.length, 1));
  invoke.asked[0]({ output: "first-output" });
  await dialog.findByText(/first-output/);
  send();
  await waitFor(() => assert.equal(invoke.asked.length, 2));
  assert.equal(dialog.queryAllByText(/first-output/).length, 0);
  invoke.asked[1]({ output: "second-output" });
  await dialog.findByText(/second-output/);
  fireEvent.change(dialog.getByLabelText("JSON payload"), { target: { value: "{}" } });
  assert.equal(dialog.queryAllByText(/second-output/).length, 0, "the result leaves with its payload");
});

test("two new API keys are shown one after the other, each by name", async () => {
  const create = held();
  gateway({ "POST /api/v1/settings/tokens": create.answer });
  const view = page("settings");
  const ask = async (name: string, asked: number) => {
    fireEvent.click(await view.findByRole("button", { name: "Create API key" }));
    const dialog = within(await view.findByRole("dialog", { name: "Create personal API key", hidden: true }));
    fireEvent.change(dialog.getByLabelText(/^Key name/), { target: { value: name } });
    fireEvent.click(dialog.getAllByRole("checkbox", { hidden: true })[0]);
    fireEvent.submit(dialog.getByLabelText(/^Key name/).closest("form")!);
    await waitFor(() => assert.equal(create.asked.length, asked));
    fireEvent.click(dialog.getByRole("button", { name: /^Close/, hidden: true }));
  };
  await ask("laptop", 1);
  await ask("server", 2);
  create.asked[0]({ secret: "secret-laptop" });
  await view.findByText("secret-laptop");
  create.asked[1]({ secret: "secret-server" });
  await settle();
  assert.equal(count(view, "secret-laptop"), 1, "a key that is shown once is not replaced");
  view.getByText("laptop");
  fireEvent.click(button(view, "Close Copy your API key"));
  await view.findByText("secret-server");
  view.getByText("server");
});

test("repositories are listed with the search they answer", async () => {
  const found = held();
  gateway({
    "GET /api/v1/models/huggingface?search=bert&task=": { items: [{ id: "org/bert" }] },
    "GET /api/v1/models/huggingface?search=llama&task=": found.answer,
  });
  const view = page("models");
  const search = async (text: string) => {
    fireEvent.change(await view.findByLabelText("Repository or search phrase"), { target: { value: text } });
    fireEvent.submit(view.getByLabelText("Repository or search phrase").closest("form")!);
  };
  await search("bert");
  await view.findByText("org/bert");
  view.getByText("1 repository for “bert”");
  await search("llama");
  await waitFor(() => assert.equal(found.asked.length, 1));
  assert.equal(count(view, "org/bert"), 0, "the repositories of the earlier search are gone");
});

test("a check that ends after its dialog was closed names its connection", async () => {
  const check = held();
  gateway({
    "GET /api/v1/connections": { items: [{ id: "c1", name: "Tracking", type: "mlflow", endpoint: "http://mlflow:5000", status: "ready" }] },
    "PUT /api/v1/connections/c1?version=": { id: "c1" },
    "POST /api/v1/connections/c1/test": check.answer,
  });
  const view = page("platform");
  const row = (await view.findByText("Tracking")).closest("tr")!;
  fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
  const dialog = await view.findByRole("dialog", { name: "Edit connection", hidden: true });
  fireEvent.submit(dialog.querySelector("form")!);
  await waitFor(() => assert.equal(check.asked.length, 1));
  check.asked[0]({ id: "c1", name: "Tracking", message: "Connected" });
  await view.findByText("Tracking: Connected");
});

test("a job chosen in a flow is not replaced by a revision asked for before", async () => {
  const revision = held();
  gateway({
    ...FLOWS,
    "GET /api/v1/pipelines/definitions": { items: [{ ...flow("a", "Flow A"), jobs: [{ name: "train", image: "train:1" }] }] },
    "GET /api/v1/pipelines/definitions/a/revisions/1": revision.answer,
  });
  const view = page("pipelines");
  fireEvent.click(await view.findByRole("button", { name: "Details" }));
  const dialog = within(await view.findByRole("dialog", { name: "Flow A", hidden: true }));
  fireEvent.click((await dialog.findAllByRole("button", { name: "View revision", hidden: true }))[0]);
  await waitFor(() => assert.equal(revision.asked.length, 1));
  const node = document.querySelector('dialog [data-node="train"], dialog [aria-label*="train"]') as HTMLElement;
  fireEvent.click(node);
  await dialog.findAllByText(/train:1/);
  revision.asked[0]({ revision: 1, note: "late-revision" });
  await settle();
  assert.equal(dialog.queryAllByText(/late-revision/).length, 0);
});

test("the values of a run take no input while it is checked and started", async () => {
  const check = held();
  gateway({ ...FLOWS, "GET /api/v1/project-options": { items: [{ id: "p1", name: "Project" }] }, "POST /api/v1/pipelines/preflight": check.answer });
  const view = page("pipelines");
  fireEvent.click(await view.findByRole("button", { name: "Run pipeline" }));
  const dialog = await view.findByRole("dialog", { name: "Run pipeline", hidden: true });
  const project = within(dialog).getByLabelText("Project");
  fireEvent.submit(dialog.querySelector("form")!);
  await waitFor(() => assert.equal(check.asked.length, 1));
  assert.ok(project.matches(":disabled"), "the values stay those that are checked");
  check.asked[0]({ allowed: false });
  await waitFor(() => assert.equal(project.matches(":disabled"), false));
});
