import { dom } from "./setup-dom";
import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { AgentsView, DeployAgentForm } from "../features/agents/AgentsView";
import { stepTime } from "../features/operations/Pipelines";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import { lateFailures } from "../lib/lateFailure";

const identity: any = {
  subject: "admin", roles: ["admin"], services: [], mode: "local", provisioned: true,
  permissions: { agents_write: true, pipelines_write: true },
};
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
beforeEach(() => {
  history.replaceState(null, "", "/console");
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  lateFailures.dismiss();
});
afterEach(cleanup);

test("a step without a time says why", () => {
  const at = "2026-12-27T10:00:00Z", never = "0001-01-01T00:00:00Z";
  for (const [step, started, ended] of [
    [{ status: "pending" }, "Not started yet", "—"],
    [{ status: "queued", started_at: never, ended_at: never }, "Not started yet", "—"],
    [{}, "Not started yet", "—"],
    [{ status: "running", started_at: at }, new Date(at).toLocaleString(), "Not ended yet"],
    [{ status: "running" }, "Not recorded", "Not ended yet"],
    [{ status: "succeeded", started_at: at, ended_at: at }, new Date(at).toLocaleString(), new Date(at).toLocaleString()],
    [{ status: "failed" }, "Not recorded", "Not recorded"],
  ] as const)
    assert.deepEqual([stepTime(step, "started_at"), stepTime(step, "ended_at")], [started, ended], JSON.stringify(step));
});

test("each empty table of the container agents says what is missing", async () => {
  globalThis.fetch = async () => reply({ items: [] });
  for (const [writes, agents] of [[true, "No agent is deployed yet. Use Deploy agent to add one."], [false, "No agent is deployed yet."]] as const) {
    const view = render(<AgentsView view="agents" identity={{ ...identity, permissions: { agents_write: writes } }} project="" resource="" onNavigate={() => {}} />);
    await waitFor(() => {
      const empty = [...view.container.querySelectorAll("td.empty-state")].map((cell) => cell.textContent);
      assert.deepEqual(empty, [agents, "No conversation has been recorded yet.", "No request has been traced yet."]);
    });
    assert.equal(!!view.queryByRole("button", { name: "Deploy agent" }), writes);
    view.unmount();
  }
});

test("a deployment that is refused after its form was closed is still reported", async () => {
  for (const closed of [false, true]) {
    let refuse: (() => void) | undefined;
    globalThis.fetch = async (_, options) =>
      options?.method === "POST"
        ? new Promise<Response>((done) => { refuse = () => done(reply({ message: "The compute quota is used up." }, 409)); })
        : reply({ items: [] });
    const view = render(<DeployAgentForm identity={identity} project="p1" projects={[{ id: "p1", name: "One" }]} tools={[]} existing={[]} onDeployed={() => assert.fail("it was refused")} />);
    const type = (name: string, value: string) => fireEvent.change(view.container.querySelector(`[name="${name}"]`)!, { target: { value } });
    type("name", "helper"); type("image", "registry.example/helper:1"); type("graph_module", "helper.graph:graph");
    fireEvent.submit(view.container.querySelector("#deploy-agent-form")!);
    await waitFor(() => assert.ok(refuse, "the deployment is on its way"));
    await waitFor(() => assert.equal(view.container.querySelector("#deploy-agent-form")!.getAttribute("aria-busy"), "true"));
    if (closed) view.unmount();
    refuse!();
    if (closed) await waitFor(() => assert.deepEqual(lateFailures.current().map((item) => item.text), ["The compute quota is used up."]));
    else {
      await view.findByText("The compute quota is used up.");
      assert.deepEqual(lateFailures.current(), [], "the open form shows it");
      view.unmount();
    }
  }
});

test("a new flow does not pick one of several projects by itself", async () => {
  const one = { id: "p1", name: "One" }, two = { id: "p2", name: "Two" };
  for (const [projects, filter, chosen] of [
    [[one, two], "", ""],
    [[one, two], "p2", "p2"],
    [[one], "", "p1"],
  ] as const) {
    const issues = [{ path: "metadata.project", message: "project is required" }];
    globalThis.fetch = async (input, options) => {
      if (String(input).endsWith("/pipelines/validate")) {
        const valid = !!JSON.parse(String(options?.body)).request.project_id;
        return reply({ valid, issues: valid ? [] : issues, stages: [["extract"], ["train"]], node_count: 2 });
      }
      return reply(String(input).includes("project") ? { items: projects } : { items: [] });
    };
    const view = render(<PipelineEditor view="pipeline-editor" identity={identity} project={filter} resource="" onNavigate={() => {}} />);
    const select = await waitFor(() => {
      const found = view.container.querySelector<HTMLSelectElement>('select[name="project_id"]')!;
      assert.equal(found.options.length, projects.length + 1);
      return found;
    });
    await waitFor(() => assert.equal(select.value, chosen));
    assert.ok(select.required);
    assert.ok(within(select).getByText("Choose a project"));
    if (!chosen) await view.findByText("Choose a project for this flow.", {}, { timeout: 5000 });
    view.unmount();
  }
});
