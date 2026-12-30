import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { APIError } from "../lib/api";
import { fieldLabel, shortRevision, statusText, valueLabel } from "../lib/labels";
import { Facts, Form, Status as OperationsStatus } from "../features/operations/shared";
import { ActionForm, Status } from "../features/shared/View";

Object.assign(globalThis, { FormData: window.FormData });
afterEach(cleanup);

test("internal values read as words and unknown ones stay readable", () => {
  assert.equal(valueLabel("not_configured"), "Not configured");
  assert.equal(valueLabel("tool_no_function"), "Tool has no function to run");
  assert.equal(valueLabel("some_new_state"), "Some new state");
  assert.equal(valueLabel("v1.2-rc"), "V1.2-rc");
  assert.equal(valueLabel(""), "Unknown");
  assert.equal(valueLabel(undefined), "Unknown");
  assert.equal(valueLabel("constructor"), "Constructor");
  assert.equal(statusText("tool_no_function"), "tool has no function to run");
  assert.equal(statusText("some_new_state"), "some new state");
  assert.equal(statusText("running"), "running");
  assert.equal(statusText(undefined), "Unknown");
});

test("both status badges use the shared words and keep the original code", () => {
  for (const Badge of [Status, OperationsStatus]) {
    const view = render(<Badge value="tool_no_function" />);
    const badge = view.getByText("tool has no function to run");
    assert.equal(badge.dataset.state, "tool_no_function");
    view.rerender(<Badge value="brand_new_state" />);
    view.getByText("brand new state");
    cleanup();
  }
});

test("record fields read as labels, with states in words and other values untouched", () => {
  assert.equal(fieldLabel("owner_subject"), "Owner");
  assert.equal(fieldLabel("project_id"), "Project ID");
  assert.equal(fieldLabel("artifact_uri"), "artifact URI");
  const view = render(<Facts value={{ requested_profile: "gpu_small", deployment_status: "not_deployed", repository_id: "" }} />);
  const facts = Object.fromEntries(Array.from(view.container.querySelectorAll("dt")).map((term) => [term.textContent, term.nextElementSibling?.textContent]));
  assert.deepEqual(facts, { "Requested allocation": "gpu_small", "deployment status": "not deployed", "repository ID": "—" });
});

test("only a full commit is shortened", () => {
  assert.equal(shortRevision("0123456789abcdef0123456789abcdef01234567"), "0123456789ab");
  assert.equal(shortRevision("2026.10-long-version-name"), "2026.10-long-version-name");
});

test("a failed save's message goes away once the person edits the form", async () => {
  const view = render(<Form fields={[{ name: "name", label: "Name" }]} onSubmit={async () => { throw new Error("Name is taken"); }} />);
  fireEvent.submit(view.container.querySelector("form")!);
  await view.findByText("Name is taken");
  fireEvent.change(view.getByLabelText("Name"), { target: { value: "other" } });
  assert.equal(view.queryAllByText("Name is taken").length, 0);
});

test("editing one field clears its own error and keeps the others", async () => {
  const failure = new APIError(422, { message: "Check the form", fields: { name: "Name is taken", team: "Team is closed" } });
  const view = render(
    <ActionForm id="sample" fields={[{ name: "name", label: "Name" }, { name: "team", label: "Team" }]} onSubmit={async () => { throw failure; }} />,
  );
  fireEvent.submit(view.container.querySelector("form")!);
  await view.findByText("Name is taken");
  const name = view.container.querySelector<HTMLInputElement>("#sample-name")!;
  fireEvent.input(name, { target: { value: "other" } });
  await waitFor(() => assert.equal(view.queryAllByText("Name is taken").length, 0));
  assert.equal(view.queryAllByText("Check the form").length, 0);
  assert.equal(name.getAttribute("aria-invalid"), "false");
  view.getByText("Team is closed");
});
