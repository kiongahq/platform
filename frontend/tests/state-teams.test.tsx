import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor } from "@testing-library/react";
import { LateFailures } from "../components/layout/LateFailures";
import { AgentDefinitionsView } from "../features/teams/AgentDefinitionsView";
import { StartRunDialog, TeamsView } from "../features/teams/TeamsView";
import { ConfirmDialog } from "../features/teams/shared";
import { blankDefinition, blankTeam } from "../features/teams/validation";
import { LATE, PROJECT, admin, button, freshPage, gateway, held, refused, settle } from "./console.gateway";

freshPage();
const agent = (id: string) => ({ ...blankDefinition("p1"), id, revision: 1, name: `agent-${id}`, description: "Fixes bugs", instructions: "Fix it" });
const team = (id: string) => ({ ...blankTeam("p1"), id, revision: 1, name: `team-${id}`, description: "A team", coordinator: { instructions: "Coordinate", model: "llm" }, members: ["a"] });

test("what was said about one agent does not stand in the editor of another, or in the list", async () => {
  gateway({
    ...PROJECT, "GET /api/v1/agent-definitions": { items: [agent("a"), agent("b")] },
    "GET /api/v1/agent-definitions/a": agent("a"), "GET /api/v1/agent-definitions/b": agent("b"),
    "PUT /api/v1/agent-definitions/a": { ...agent("a"), revision: 2 },
  });
  const at = (resource: string) => <AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at("a"));
  fireEvent.click(await view.findByRole("button", { name: "Save revision" }));
  await view.findByText("Saved agent-a, revision 2.");
  view.rerender(at("b"));
  await waitFor(() => assert.equal((view.getByLabelText(/^Name/) as HTMLInputElement).value, "agent-b"));
  assert.equal(view.queryAllByText("Saved agent-a, revision 2.").length, 0);
  view.rerender(at(""));
  await view.findByText("agent-b");
  assert.equal(view.queryAllByText("Saved agent-a, revision 2.").length, 0);
});

test("a new agent keeps its message when the save gives it an address", async () => {
  gateway({
    ...PROJECT, "GET /api/v1/agent-definitions/n1": { ...agent("n1"), revision: 1 },
    "POST /api/v1/agent-definitions": { ...agent("n1"), revision: 1 },
  });
  const at = (resource: string) => <AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at("new"));
  const type = (label: RegExp, value: string) => fireEvent.change(view.getByLabelText(label), { target: { value } });
  type(/^Name/, "agent-n1"); type(/^When to use/, "Always"); type(/^Instructions/, "Fix it");
  fireEvent.click(view.getByRole("button", { name: "Create agent" }));
  await view.findByText("Saved agent-n1, revision 1.");
  view.rerender(at("n1"));
  await settle();
  assert.equal(view.queryAllByText("Saved agent-n1, revision 1.").length, 1);
  view.rerender(at(""));
  view.rerender(at("new"));
  await settle();
  assert.equal(view.queryAllByText("Saved agent-n1, revision 1.").length, 0, "the next new agent starts empty");
});

test("what was said about one team does not stand in the editor of another", async () => {
  gateway({
    ...PROJECT, "GET /api/v1/agent-definitions": { items: [agent("a")] },
    "GET /api/v1/agent-teams/x": team("x"), "GET /api/v1/agent-teams/y": team("y"),
    "PUT /api/v1/agent-teams/x": { ...team("x"), revision: 2 },
  });
  const at = (resource: string) => <TeamsView view="agent-teams" identity={admin} project="p1" resource={resource} onNavigate={() => {}} />;
  const view = render(at("x"));
  fireEvent.click(await view.findByRole("button", { name: /^Save/ }));
  await view.findByText("Saved team-x, revision 2.");
  view.rerender(at("y"));
  await waitFor(() => assert.equal((view.getByLabelText(/^Name/) as HTMLInputElement).value, "team-y"));
  assert.equal(view.queryAllByText("Saved team-x, revision 2.").length, 0);
});

test("the error of a removed repository does not move to the next one", async () => {
  gateway({ ...PROJECT, "GET /api/v1/agent-definitions/a": { ...agent("a"), workspace: "sandbox", tools: [{ kind: "git", repository: "not an address" }, { kind: "git", repository: "https://github.com/org/good" }] } });
  const view = render(<AgentDefinitionsView view="agent-definitions" identity={admin} project="p1" resource="a" onNavigate={() => {}} />);
  fireEvent.click(await view.findByRole("button", { name: "Save revision" }));
  const invalid = () => view.getAllByLabelText("Repository URL").map((field) => field.getAttribute("aria-invalid"));
  await waitFor(() => assert.deepEqual(invalid(), ["true", "false"]));
  fireEvent.click(view.getByRole("button", { name: "Remove repository 1" }));
  assert.deepEqual(invalid(), ["false"]);
});

test("a run that starts after its dialog was closed does not take the person away", async () => {
  const start = held();
  let opened = 0;
  gateway({ "POST /api/v1/team-runs": start.answer });
  const props = { team: team("x"), onClose: () => {}, onStarted: () => { opened++; } };
  for (const answer of [{ id: "r1" }, refused("The engine is offline", 503)]) {
    const asked = start.asked.length;
    const view = render(<><LateFailures /><StartRunDialog {...props} /></>);
    fireEvent.change(view.getByLabelText("Task"), { target: { value: "Do it" } });
    fireEvent.submit(view.container.ownerDocument.querySelector("#start-team-run")!);
    await waitFor(() => assert.equal(start.asked.length, asked + 1));
    view.rerender(<LateFailures />);
    start.asked[asked](answer);
    await settle();
    if ("id" in answer) { assert.equal(opened, 0); view.unmount(); }
    else await view.findByText(LATE + "The engine is offline");
  }
});

test("an answer to one confirmation does not close the next, and its failure is reported", async () => {
  const remove = held();
  let closed = 0;
  gateway({ "DELETE /api/v1/a": remove.answer });
  const dialog = (name: string) => (
    <ConfirmDialog key={name} title={`Delete ${name}`} confirm="Delete" danger onClose={() => { closed++; }}
      onConfirm={() => fetch("/api/v1/a", { method: "DELETE" }).then(async (response) => { if (!response.ok) throw new Error((await response.json()).message); })}>
      <p>Sure?</p>
    </ConfirmDialog>
  );
  const view = render(<><LateFailures />{dialog("a")}</>);
  fireEvent.click(button(view, "Delete"));
  await waitFor(() => assert.equal(remove.asked.length, 1));
  view.rerender(<><LateFailures />{dialog("b")}</>);
  remove.asked[0]({});
  await settle();
  assert.equal(closed, 0, "the dialog of b stays open");
  fireEvent.click(button(view, "Delete"));
  await waitFor(() => assert.equal(remove.asked.length, 2));
  view.rerender(<><LateFailures />{dialog("c")}</>);
  remove.asked[1](refused("Still in use", 409));
  await view.findByText(LATE + "Still in use");
});

test("a team template that is ready after its dialog was closed opens nothing", async () => {
  const create = held();
  const visited: string[] = [];
  gateway({ ...PROJECT, "POST /api/v1/agent-definitions": create.answer });
  const view = render(<><LateFailures /><TeamsView view="agent-teams" identity={admin} project="p1" resource="" onNavigate={(...to) => { visited.push(to.join("/")); }} /></>);
  const start = async (asked: number) => {
    fireEvent.click(await view.findByRole("button", { name: "Use template" }));
    fireEvent.submit(button(view, "Create agents and open team").closest("form")!);
    await waitFor(() => assert.equal(create.asked.length, asked));
    fireEvent.click(button(view, "Close Use a team template"));
  };
  await start(1);
  for (let given = 0; given < create.asked.length; given++) {
    create.asked[given]({ id: `n${given}` });
    await settle();
  }
  assert.deepEqual(visited, [], "the person is doing something else by now");
  await start(create.asked.length + 1);
  create.asked.at(-1)!(refused("The registry is offline", 503));
  await view.findByText(LATE + "The registry is offline");
});
