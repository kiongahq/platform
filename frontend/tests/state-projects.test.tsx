import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, fireEvent, render, waitFor } from "@testing-library/react";
import { LateFailures } from "../components/layout/LateFailures";
import { OperationsView } from "../features/operations/OperationsView";
import { admin, freshPage, gateway, held, settle, type View } from "./console.gateway";

freshPage();
const at = (view: string, resource = "") => (
  <><LateFailures /><OperationsView view={view} identity={admin} project="" resource={resource} onNavigate={() => {}} /></>
);
const count = (view: View, text: string | RegExp) => view.queryAllByText(text).length;
const refresh = () => act(() => { window.dispatchEvent(new window.Event("kionga:refresh")); });
const project = (id: string) => ({ id, name: `Project ${id}`, scaffold_command: `kionga scaffold ${id}`, repository: {} });

test("the scaffold plan of one project leaves with it, and Run never starts another", async () => {
  const posted: string[] = [];
  const answers: Record<string, unknown> = {};
  for (const id of ["a", "b"]) {
    answers[`GET /api/v1/projects/${id}`] = project(id);
    answers[`GET /api/v1/projects/${id}/scaffold-plan`] = { command: `plan-of-${id}`, workspace: "w1", output_dir: "/work" };
    answers[`POST /api/v1/projects/${id}/scaffold-jobs`] = () => { posted.push(id); return { id: "j1", status: "succeeded" }; };
  }
  gateway(answers);
  const view = render(at("projects", "a"));
  await view.findByText(/kionga scaffold a/);
  fireEvent.click(view.getByRole("button", { name: "Run in workspace" }));
  await waitFor(() => assert.equal(view.queryAllByRole("dialog", { hidden: true }).length, 1));
  view.rerender(at("projects", "b"));
  await view.findByText(/kionga scaffold b/);
  assert.equal(view.queryAllByRole("dialog", { hidden: true }).length, 0, "the plan of project a is gone");
  assert.equal(count(view, /plan-of-a/), 0);
  assert.deepEqual(posted, []);
});

test("a scaffold plan that arrives late opens nothing in another project", async () => {
  const plan = held();
  gateway({
    "GET /api/v1/projects/a": project("a"), "GET /api/v1/projects/b": project("b"),
    "GET /api/v1/projects/a/scaffold-plan": plan.answer,
  });
  const view = render(at("projects", "a"));
  await view.findByText(/kionga scaffold a/);
  fireEvent.click(view.getByRole("button", { name: "Run in workspace" }));
  await waitFor(() => assert.equal(plan.asked.length, 1));
  view.rerender(at("projects", "b"));
  await view.findByText(/kionga scaffold b/);
  plan.asked[0]({ command: "plan-of-a", workspace: "w1", output_dir: "/work" });
  await settle();
  assert.equal(view.queryAllByRole("dialog", { hidden: true }).length, 0);
});

test("a page keeps its content while its data loads again", async () => {
  const users = held();
  let first = true;
  gateway({
    "GET /api/v1/projects/a": () => (first ? ((first = false), project("a")) : users.answer()),
  });
  const view = render(at("projects", "a"));
  const command = await view.findByText(/kionga scaffold a/);
  refresh();
  await waitFor(() => assert.equal(users.asked.length, 1));
  assert.ok(command.isConnected, "the content is not replaced by a loading line");
});
