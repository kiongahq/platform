import "./setup-dom";
import React from "react";
import test, { afterEach } from "node:test";
import assert from "node:assert/strict";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { StartRunDialog, TeamForm } from "../features/teams/TeamsView";
import { AgentDefinitionsView } from "../features/teams/AgentDefinitionsView";
import { CheckProgress } from "../features/teams/CheckedSteps";
import { blocked, delegationBlocked } from "../features/teams/capabilities";
import { blankDefinition, blankTeam } from "../features/teams/validation";

Object.assign(window.HTMLDialogElement.prototype, {
  showModal(this: HTMLDialogElement) { this.open = true; },
  close(this: HTMLDialogElement) { this.open = false; },
});
const original = globalThis.fetch;
afterEach(() => { cleanup(); globalThis.fetch = original; });
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const configured = { status: "configured" }, unknown = { status: "unknown" };
const off = (reason: string) => ({ status: "unavailable", reason });
const everything = { trials: configured, delegation: unknown, checked_plans: configured, judge: configured };
const member = { ...blankDefinition("p1"), id: "m", name: "writer", description: "Writes", revision: 1 };
const team: any = { ...blankTeam("p1"), id: "t", name: "crew", revision: 1, members: ["m"] };
let posts: string[] = [];
function gateway(capabilities: Response | object) {
  posts = [];
  globalThis.fetch = (async (input: any, init: any = {}) => {
    const path = String(input);
    if (init.method === "POST") { posts.push(path); return json({ id: "atr-1" }, 202); }
    if (path === "/api/v1/team-runs/capabilities") return capabilities instanceof Response ? capabilities : json(capabilities);
    if (path === "/api/v1/agent-definitions/m") return json(member);
    if (path.startsWith("/api/v1/agent-definitions")) return json({ items: [member] });
    return json({ items: [] });
  }) as any;
}
const dialog = () => render(<StartRunDialog team={team} onClose={() => {}} onStarted={() => {}} />);
const start = (view: ReturnType<typeof render>) => view.getByRole("button", { name: "Start run" }) as HTMLButtonElement;
const plan = (view: ReturnType<typeof render>) => view.getByLabelText("Checked plan with automatic healing") as HTMLInputElement;

test("a runner that cannot delegate is explained before a task is sent, and a checked plan still works", async () => {
  gateway({ ...everything, delegation: off("finish_only") });
  const view = dialog();
  await view.findByText(/cannot start team members on its own. Use a checked plan/);
  assert.equal(start(view).disabled, true);
  fireEvent.change(view.getByLabelText("Task"), { target: { value: "Do it" } });
  fireEvent.submit(view.container.ownerDocument.getElementById("start-team-run")!);
  assert.deepEqual(posts, []);
  fireEvent.click(plan(view));
  await view.findByLabelText("Step instructions");
  assert.equal(view.queryByText(/cannot start team members/), null);
  await waitFor(() => assert.equal(start(view).disabled, false));
});

test("an unknown or unreadable capability never blocks a run or claims support", async () => {
  for (const reply of [everything, json({ message: "Unavailable" }, 503)]) {
    gateway(reply);
    const view = dialog();
    fireEvent.change(view.getByLabelText("Task"), { target: { value: "Do it" } });
    await new Promise(resolve => setTimeout(resolve, 20));
    assert.equal(view.container.ownerDocument.querySelector(".team-banner"), null);
    fireEvent.click(start(view));
    await waitFor(() => assert.deepEqual(posts, ["/api/v1/team-runs"]));
    cleanup();
  }
});

test("checked plans say what is missing and stay off, while ordinary runs remain available", async () => {
  gateway({ ...everything, checked_plans: off("profile_required") });
  const view = dialog();
  await view.findByText(/need an access profile for your account/);
  assert.equal(plan(view).disabled, true);
  assert.equal(start(view).disabled, false);
});

test("a missing judge turns off judging and the judged example, not the format check", async () => {
  gateway({ ...everything, judge: off("judge_missing") });
  const view = dialog();
  await waitFor(() => assert.equal(plan(view).disabled, false));
  await new Promise(resolve => setTimeout(resolve, 20));
  fireEvent.click(plan(view));
  await view.findByLabelText("Step instructions");
  await view.findByText(/No judge model is set up/);
  assert.equal((view.getByLabelText("Judge this report") as HTMLInputElement).disabled, true);
  assert.equal(view.queryByText("Use example steps and criteria"), null);
  assert.equal(start(view).disabled, false);
});

test("judging chosen before the answer arrives blocks the start until it is turned off", async () => {
  let answer: (value: Response) => void = () => {};
  gateway(everything);
  const routed = globalThis.fetch;
  globalThis.fetch = ((input: any, init: any) => String(input) === "/api/v1/team-runs/capabilities"
    ? new Promise<Response>(resolve => { answer = resolve; }) : routed(input, init)) as any;
  const view = dialog();
  fireEvent.click(plan(view));
  const judge = await view.findByLabelText("Judge this report") as HTMLInputElement;
  fireEvent.click(judge);
  await waitFor(() => assert.equal(start(view).disabled, false));
  answer(json({ ...everything, judge: off("judge_credential_missing") }));
  await view.findByText(/runner has no credential.*Turn off judging in each step to start/);
  assert.equal(start(view).disabled, true);
  assert.equal(judge.disabled, false);
  fireEvent.click(judge);
  await waitFor(() => assert.equal(start(view).disabled, false));
});

test("starting without a team asks for one, even when the runner cannot delegate", async () => {
  gateway({ ...everything, delegation: off("finish_only") });
  const view = render(<StartRunDialog teams={[team]} onClose={() => {}} onStarted={() => {}} />);
  // The notice for a chosen team proves the runner's limits have arrived.
  const choice = view.getByLabelText("Team");
  fireEvent.change(choice, { target: { value: "t" } });
  await view.findByText(/cannot start team members on its own/);
  fireEvent.change(choice, { target: { value: "" } });
  fireEvent.click(start(view));
  await view.findByText("Select a team.");
  assert.deepEqual(posts, []);
});

test("the team editor warns before saving and the trial box explains a missing runner", async () => {
  gateway({ trials: off("runner_missing"), delegation: off("runner_missing"), checked_plans: off("runner_missing"), judge: off("judge_missing") });
  const editor = render(<TeamForm initial={team} writable notice="" onNotice={() => {}} onBack={() => {}} onStarted={() => {}} />);
  await editor.findByText(/You can save this team. No agent runner is connected/);
  cleanup();
  const props: any = { identity: { subject: "ada", roles: ["user"], services: ["agents"], mode: "local", permissions: { agents_write: true } }, project: "p1", resource: "m", onNavigate: () => {}, projectOptions: [] };
  const view = render(<AgentDefinitionsView {...props} />);
  await view.findByText(/No agent runner is connected/);
  fireEvent.change(view.getByLabelText("Test question"), { target: { value: "Hello" } });
  assert.equal((view.getByRole("button", { name: "Ask agent" }) as HTMLButtonElement).disabled, true);
});

test("unrecognized reasons get plain text, never an internal code", () => {
  const text = blocked({ status: "unavailable", reason: "new_reason" });
  assert.ok(text.length > 0 && !text.includes("_"), text);
  assert.equal(blocked({ status: "unknown" }), "");
  assert.equal(delegationBlocked(undefined), "");
});

test("a judge outage reads differently from a rejected answer", () => {
  const failed: any = { seq: 1, type: "step.failed", step_id: "a", attempt: 1, error: { code: "verification_failed", message: "Report verification did not pass." } };
  const view = render(<CheckProgress status="failed" events={[failed]} failures={[{ step: "a", attempt: 1, check: "judge", outcome: "judge_unavailable", reason: "judge_no_score" }]} />);
  assert.ok(view.getByText("The judge replied without a usable score. The answer was not scored."), "outage explained");
  assert.equal(view.queryByText(/verification_failed/), null);
  view.rerender(<CheckProgress status="failed" events={[failed]} failures={[{ step: "a", attempt: 1, check: "judge", outcome: "check_failed", reason: "below_threshold" }]} />);
  assert.ok(view.getByText("The judge scored this report below the passing score."), "rejection explained");
  assert.equal(view.queryByText(/not scored/), null);
  view.rerender(<CheckProgress status="failed" events={[]} failures={[{ step: "b", attempt: 2, check: "worker", outcome: "provider_unavailable" }]} />);
  assert.ok(view.getByText("The agent's model returned no usable reply."), "worker failure explained");
  assert.ok(view.getByText("b · Attempt 2"), "listed without events");
});
