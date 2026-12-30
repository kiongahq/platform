import "./setup-dom";
import assert from "node:assert/strict";
import { afterEach, beforeEach, test } from "node:test";
import React from "react";
import { render, fireEvent, waitFor, cleanup, within } from "@testing-library/react";
import { AgentsView } from "../features/agents/AgentsView";

Object.assign(globalThis, { FormData: window.FormData, self: window });
beforeEach(() => {
  Object.assign(window.HTMLDialogElement.prototype, {
    showModal(this: HTMLDialogElement) { this.setAttribute("open", ""); },
    close(this: HTMLDialogElement) { this.removeAttribute("open"); },
  });
});
afterEach(cleanup);

const person = (permissions: Record<string, boolean>): any => ({ subject: "someone", roles: ["engineer"], permissions, services: ["agents"] });
const administrator = person({ agents_write: true, connections_write: true });
const engineer = person({ agents_write: true, connections_write: false });
const viewer = person({ agents_write: false, connections_write: false });
const message = "This install cannot deploy agents.";
const steps = ["Install Kionga on Kubernetes with the Helm chart."];

function api(answer: { deployment?: any }, agents: any[] = []) {
  const calls: string[] = [];
  globalThis.fetch = (async (input: any, init: any) => {
    const url = String(input);
    calls.push(`${init?.method || "GET"} ${url}`);
    const body = url === "/api/v1/agents" ? { items: agents, total: agents.length, ...answer } : { items: [{ id: "p1", name: "Project one" }] };
    return { ok: true, status: 200, text: async () => JSON.stringify(body) } as Response;
  }) as typeof fetch;
  return calls;
}
const show = (identity: any) => render(<AgentsView identity={identity} view="agents" project="" resource="" onNavigate={() => {}} />);

test("an install that cannot deploy agents explains it by role and offers no form", async () => {
  for (const [identity, given, expected] of [
    [administrator, steps, steps[0]],
    [engineer, [], "Ask an administrator to set this up."],
  ] as const) {
    const answer: { deployment?: any } = { deployment: { mode: "none", message, steps: given } };
    api(answer);
    const view = show(identity);
    const panel = within(await view.findByRole("region", { name: "Agents cannot be deployed on this install" }));
    assert.ok(panel.getByText(message));
    assert.ok(panel.getByText(expected));
    assert.equal(view.queryByRole("button", { name: "Deploy agent" }), null);
    assert.equal(view.queryByRole("alert"), null);
    // Once it is set up, checking again brings the button back.
    answer.deployment = { mode: "kubernetes" };
    fireEvent.click(panel.getByRole("button", { name: "Check again" }));
    await view.findByRole("button", { name: "Deploy agent" });
    assert.equal(view.queryByRole("region", { name: "Agents cannot be deployed on this install" }), null);
    cleanup();
  }
});

test("a person who may not deploy agents is not told how to set them up", async () => {
  api({ deployment: { mode: "none", message, steps: [] } }, [{ id: "a1", name: "Support bot", version: "1", status: "running" }]);
  const view = show(viewer);
  // The list and the deployment state come in one answer: once the agent is on
  // screen, instructions would be too.
  await view.findAllByText("Support bot");
  assert.equal(view.queryByText(message), null);
  assert.equal(view.queryByRole("button", { name: "Deploy agent" }), null);
});

test("the form opens where agents run, and says when no container is started", async () => {
  const shared = "This install starts no container for an agent.";
  for (const [deployment, note] of [
    [{ mode: "kubernetes" }, false],
    [{ mode: "shared", message: shared }, true],
    [undefined, false],
  ] as const) {
    api({ deployment });
    const view = show(engineer);
    const open = await view.findByRole("button", { name: "Deploy agent" });
    await waitFor(() => assert.equal((open as HTMLButtonElement).disabled, false));
    fireEvent.click(open);
    const dialog = within(await view.findByRole("dialog", { name: "Deploy agent", hidden: true }));
    assert.ok(dialog.getByLabelText("Image"));
    assert.equal(dialog.queryByText(shared) !== null, note);
    cleanup();
  }
});

test("the form cannot be opened before the state of the install is known", async () => {
  let answer = () => {};
  const waiting = new Promise<void>((resolve) => (answer = resolve));
  api({ deployment: { mode: "none", message, steps: [] } });
  const reply = globalThis.fetch;
  globalThis.fetch = (async (input: any, init: any) => {
    if (String(input) === "/api/v1/agents") await waiting;
    return reply(input, init);
  }) as typeof fetch;
  const view = show(engineer);
  const open = view.getByRole("button", { name: "Deploy agent" });
  assert.equal((open as HTMLButtonElement).disabled, true);
  answer();
  await view.findByText(message);
  assert.equal(view.queryByRole("button", { name: "Deploy agent" }), null);
});
