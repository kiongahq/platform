import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { fireEvent, render, waitFor, within } from "@testing-library/react";
import { GitHubConnection } from "../components/console/GitHubConnection";
import { LateFailures } from "../components/layout/LateFailures";
import { AgentsView } from "../features/agents/AgentsView";
import { LangflowView } from "../features/langflow/LangflowView";
import { LATE, PROJECT, admin, freshPage, gateway, held, refused, settle } from "./console.gateway";

freshPage();
const agents = { "GET /api/v1/agents": { items: ["1", "2"].map((n) => ({ id: `a${n}`, name: `agent-${n}`, project_id: `p${n}`, status: "ready", version: "1", tools: [] })) } };
const agentsAt = (project: string) => <><LateFailures /><AgentsView view="agents" identity={admin} project={project} resource="" onNavigate={() => {}} /></>;

test("sessions of one project never stand under another", async () => {
  const sessions = held();
  gateway({ ...agents, "GET /api/v1/agents/a1/sessions": { items: [{ id: "session-of-1", agent_id: "a1", status: "running" }] }, "GET /api/v1/agents/a2/sessions": sessions.answer });
  const view = render(agentsAt("p1"));
  await view.findByText("session-of-1");
  view.rerender(agentsAt("p2"));
  await waitFor(() => assert.equal(sessions.asked.length, 1));
  assert.equal(view.queryAllByText("session-of-1").length, 0);
  sessions.asked[0]({ items: [{ id: "session-of-2", agent_id: "a2", status: "running" }] });
  await view.findByText("session-of-2");
});

test("a message that an agent refuses after its chat was closed is reported", async () => {
  const reply = held();
  gateway({ ...agents, "POST /api/v1/agents/a1/invoke": reply.answer });
  const view = render(agentsAt("p1"));
  fireEvent.click(await view.findByRole("button", { name: "Chat" }));
  const dialog = within(view.getByRole("dialog", { hidden: true }));
  fireEvent.change(dialog.getByLabelText("Message"), { target: { value: "Hello" } });
  fireEvent.submit(dialog.getByLabelText("Message").closest("form")!);
  await waitFor(() => assert.equal(reply.asked.length, 1));
  fireEvent.click(dialog.getByRole("button", { name: /^Close/, hidden: true }));
  reply.asked[0](refused("The runtime is offline", 503));
  await view.findByText(LATE + "The runtime is offline");
});

const canvas = { "GET /api/v1/langflow-workspaces": { mode: "kubernetes", items: ["1", "2"].map((n) => ({ id: `w${n}`, name: `canvas-${n}`, project_id: `p${n}`, state: "ready", cpu: 1, memory_gb: 1, storage_gb: 1 })) } };
const flowsAt = (project: string) => <><LateFailures /><LangflowView view="langflow" identity={admin} project={project} resource="" onNavigate={() => {}} /></>;

test("flows of a canvas that arrive late open nothing in another project", async () => {
  const flows = held();
  gateway({ ...canvas, "GET /api/v1/langflow-workspaces/w1/flows": flows.answer });
  const view = render(flowsAt("p1"));
  fireEvent.click(await view.findByRole("button", { name: "Capture flow" }));
  await waitFor(() => assert.equal(flows.asked.length, 1));
  view.rerender(flowsAt("p2"));
  await view.findByText("canvas-2");
  flows.asked[0]({ items: [{ id: "f1", name: "Flow of canvas 1" }] });
  await settle();
  assert.equal(view.queryAllByRole("dialog", { hidden: true }).length, 0);
});

test("a canvas that cannot be stopped says so under its own row, and leaves with the project", async () => {
  const stop = held();
  gateway({ ...canvas, "POST /api/v1/langflow-workspaces/w1/stop": stop.answer });
  const view = render(flowsAt("p1"));
  const row = (await view.findByText("canvas-1")).closest("tr")!;
  fireEvent.click(within(row).getByRole("button", { name: "Stop" }));
  await waitFor(() => assert.equal(stop.asked.length, 1));
  assert.ok(within(row).getByRole("button", { name: "Stop" }).matches(":disabled"), "a second request waits for the first");
  stop.asked[0](refused("The canvas is busy", 409));
  const message = await view.findByText("The canvas is busy");
  assert.ok(row.nextElementSibling?.contains(message), "the message stands under the row it is about");
  view.rerender(flowsAt("p2"));
  await view.findByText("canvas-2");
  assert.equal(view.queryAllByText("The canvas is busy").length, 0);
});

test("repositories chosen under one GitHub installation are not chosen under the next", async () => {
  let installation = 1;
  const list = held();
  const repository = (id: number) => ({ id, full_name: `org/repository-${id}`, html_url: `https://github.com/org/repository-${id}`, default_branch: "main" });
  gateway({
    "GET /api/v1/settings/github": () => ({ connected: true, configured: true, oauth_configured: true, username: "ada", installation_id: installation }),
    "GET /api/v1/settings/github/installations": { items: [1, 2].map((id) => ({ id, account: { login: `org-${id}` }, repository_selection: "all" })) },
    "GET /api/v1/settings/github/repositories": () => (installation === 1 ? { items: [repository(1)] } : list.answer()),
    "PUT /api/v1/settings/github": () => { installation = 2; return {}; },
  });
  const view = render(<GitHubConnection canImport />);
  const first = await view.findByRole("checkbox", { name: /repository-1/ });
  fireEvent.click(first);
  assert.equal((first as HTMLInputElement).checked, true);
  await view.findByRole("option", { name: /org-2/ });
  fireEvent.change(view.getByLabelText("GitHub App installation"), { target: { value: "2" } });
  await waitFor(() => assert.ok(list.asked.length > 0, "the other list is asked for"));
  assert.equal(view.queryAllByText(/repository-1/).length, 0, "the repositories of the first installation are gone");
  await waitFor(() => assert.equal([...view.container.querySelectorAll("dt")].find((term) => term.textContent === "installation")?.nextElementSibling?.textContent, "2"));
  await settle();
  for (const answer of list.asked) answer({ items: [repository(1), repository(2)] });
  const again = await view.findByRole("checkbox", { name: /repository-1/ });
  assert.equal((again as HTMLInputElement).checked, false, "the choice belonged to the other installation");
});

test("a flow that is not captured after its dialog was closed is reported", async () => {
  const save = held();
  gateway({ ...canvas, "GET /api/v1/langflow-workspaces/w1/flows": { items: [{ id: "f1", name: "Flow" }] }, "POST /api/v1/langflow-workspaces/w1/snapshots": save.answer });
  const view = render(flowsAt("p1"));
  fireEvent.click(await view.findByRole("button", { name: "Capture flow" }));
  const dialog = within(await view.findByRole("dialog", { hidden: true }));
  fireEvent.submit(dialog.getByLabelText("Saved flow").closest("form")!);
  await waitFor(() => assert.equal(save.asked.length, 1));
  fireEvent.click(dialog.getByRole("button", { name: /^Close/, hidden: true }));
  save.asked[0](refused("The canvas is stopped", 409));
  await view.findByText(LATE + "The canvas is stopped");
});

test("a deployment that is refused after its dialog was closed is reported", async () => {
  const deploy = held();
  gateway({ ...agents, ...PROJECT, "POST /api/v1/agents": deploy.answer });
  const view = render(agentsAt("p1"));
  fireEvent.click(await view.findByRole("button", { name: "Deploy agent" }));
  const dialog = within(view.getByRole("dialog", { hidden: true }));
  await waitFor(() => assert.ok(dialog.getByRole("option", { name: "Project", hidden: true })));
  fireEvent.change(dialog.getByLabelText("Name"), { target: { value: "helper" } });
  fireEvent.change(dialog.getByLabelText("Image"), { target: { value: "helper:1" } });
  fireEvent.submit(view.container.querySelector("#deploy-agent-form")!);
  await waitFor(() => assert.equal(deploy.asked.length, 1));
  fireEvent.click(dialog.getByRole("button", { name: /^Close/, hidden: true }));
  deploy.asked[0](refused("The project has no capacity left", 409));
  await view.findByText(LATE + "The project has no capacity left");
});
