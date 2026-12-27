import "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor } from "@testing-library/react";
import { ConsoleLogs } from "../features/operations/Logs";

const realFetch = globalThis.fetch;
afterEach(() => { cleanup(); globalThis.fetch = realFetch; });

type Reply = { status?: number; body: unknown };
function open(replies: Record<string, unknown>, { project = "p1", services = ["pipelines", "agents", "langflow"] } = {}) {
  history.replaceState(null, "", "http://localhost/console/logs");
  const calls: string[] = [];
  const opened: string[] = [];
  globalThis.fetch = async input => {
    const path = String(input);
    calls.push(path);
    const key = Object.keys(replies).filter(item => path.startsWith(item)).sort((a, b) => b.length - a.length)[0];
    if (!key) throw new Error("Unexpected request " + path);
    const value = replies[key];
    const { status = 200, body } = (typeof value === "function" ? await value(path) : { body: value }) as Reply;
    return new Response(JSON.stringify(body), { status });
  };
  const element = (granted: string[]) => <ConsoleLogs view="logs" project={project} resource=""
    identity={{ subject: "u", roles: ["user"], services: granted, mode: "local", permissions: {}, provisioned: true }}
    onNavigate={(view, id) => opened.push(view + ":" + id)}/>;
  const view = render(element(services));
  const tab = (name: string) => fireEvent.click(view.getByRole("button", { name }));
  return { view, calls, opened, tab, grant: (granted: string[]) => view.rerender(element(granted)) };
}
const event = (seq: number) => ({ seq, type: "tool.finished", agent: "worker", ts: "2026-01-01T00:00:00Z", status: "succeeded",
  input_preview: "PRIVATE PROMPT", output_preview: "PRIVATE SOURCE", message_preview: "PRIVATE MESSAGE" });
const teamRun = (id: string, project_id = "p1") => ({ id, project_id, team_id: "t", status: "succeeded", created_at: "2026-01-01T00:00:00Z", input: "PRIVATE PROMPT" });
const noLogs = { "/api/v1/logs": { items: [] } };

test("team events load page by page without previews and clear when access ends", async () => {
  let denied = false;
  const { view, tab, calls, opened } = open({
    ...noLogs,
    "/api/v1/team-runs": { items: [teamRun("run-a"), teamRun("run-other", "p2")] },
    "/api/v1/team-runs/run-a/events": (path: string) => denied ? { status: 404, body: { message: "run not found" } }
      : { body: path.endsWith("after=-1") ? { events: [event(1), event(2)], done: false } : { events: [event(3)], done: false } },
  });
  tab("Agent team events");
  await view.findByText(/2 events shown/);
  assert.ok(!view.queryByText(/run-other/));
  fireEvent.click(view.getByRole("button", { name: "Load later events" }));
  await view.findByText(/3 events shown/);
  assert.ok(calls.includes("/api/v1/team-runs/run-a/events?after=2"));
  assert.equal(view.getAllByText("tool.finished").length, 3);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE/);
  fireEvent.click(view.getByRole("button", { name: "Open team run" }));
  assert.deepEqual(opened, ["team-runs:run-a"]);
  denied = true;
  fireEvent.click(view.getByRole("button", { name: "Load later events" }));
  await view.findByText("run not found");
  assert.ok(!view.queryByText("tool.finished"));
});

test("designer activity lists runs and judge scores of the selected project without prompts or replies", async () => {
  const { view, tab, calls, opened } = open({
    ...noLogs,
    "/api/v1/agent-designs": { items: [{ id: "d-other", name: "Elsewhere", project_id: "p2" }, { id: "d1", name: "Helper", project_id: "p1", graph: "PRIVATE PROMPT" }] },
    "/api/v1/agent-designs/d1/runs": { items: [{ id: "agr-1", status: "succeeded", revision: 3, created_at: "2026-01-01T00:00:00Z", duration_ms: 1500,
      usage: { input_tokens: 12, output_tokens: 34, cost_usd: 0.002 }, input: "PRIVATE PROMPT", output: "PRIVATE REPLY", error: "PRIVATE ERROR" }] },
    "/api/v1/agent-designs/d1/evaluations": { items: [{ id: "age-1", status: "completed", revision: 3, case_count: 2, completed: 2, pass_rate: 0.5,
      judge: { model: "judge-model" }, judge_scores: { task_completion: 0.82 }, created_at: "2026-01-01T00:00:00Z", failure_reasons: { "PRIVATE REASON": 1 } }] },
  });
  tab("Designer activity");
  await view.findByText("agr-1");
  await view.findByText("task completion 82%");
  for (const text of ["12 / 34", "1.5 s", "$0.0020", "judge-model", "50%", "2 of 2"]) view.getByText(text);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE|Elsewhere/);
  assert.equal(calls.some(path => path.includes("d-other")), false);
  fireEvent.click(view.getByRole("button", { name: "Open design" }));
  assert.deepEqual(opened, ["agent-designer:d1"]);
});

test("designer activity clears after access ends and explains a project without designs", async () => {
  let reply: Reply = { body: { items: [{ id: "d1", name: "Helper", project_id: "p1" }] } };
  const { view, tab } = open({
    ...noLogs, "/api/v1/agent-designs": () => reply,
    "/api/v1/agent-designs/d1/runs": { items: [{ id: "agr-1", status: "failed" }] }, "/api/v1/agent-designs/d1/evaluations": { items: [] },
  });
  tab("Designer activity");
  await view.findByText("agr-1");
  await view.findByText("No records found.");
  reply = { status: 403, body: { message: "Access denied" } };
  fireEvent(window, new window.Event("kionga:refresh"));
  await view.findByText("Access denied");
  assert.ok(!view.queryByText("agr-1"));
  reply = { body: { items: [] } };
  fireEvent.click(view.getByRole("button", { name: "Retry" }));
  await view.findByText("No agent designs in this project.");
});

test("RAG indexes show state only and say that questions are not recorded", async () => {
  const { view, tab, opened } = open({ ...noLogs, "/api/v1/rags": { items: [
    { id: "r1", name: "Handbook", project_id: "p1", status: "ready", revision: 4, chunks: 7, sources: [{ name: "PRIVATE SOURCE" }], settings: { system_prompt: "PRIVATE PROMPT" } },
    { id: "r2", name: "Elsewhere", project_id: "p2", status: "ready", revision: 1, chunks: 1, sources: [] },
  ] } });
  tab("RAG indexes");
  fireEvent.click(await view.findByRole("button", { name: "Open Handbook" }));
  assert.deepEqual(opened, ["rags:r1"]);
  view.getByText(/does not record the questions/);
  assert.doesNotMatch(document.body.textContent || "", /PRIVATE|Elsewhere/);
});

test("tabs follow service grants and close when a grant ends", async () => {
  const { view, tab, calls, grant } = open({ ...noLogs, "/api/v1/team-runs": { items: [] } });
  view.getByText(/Service logs cover pipeline runs/);
  tab("Agent team events");
  await view.findByText("No team runs in this project.");
  grant(["pipelines"]);
  assert.ok(!view.queryByRole("button", { name: "Agent team events" }));
  await view.findByText(/0 lines shown/);
  assert.equal(calls.some(path => path.includes("agent-designs") || path.includes("rags")), false);
});

test("a failed read removes old service log lines and earlier lines never mix with a new filter", async () => {
  let mode = "first";
  let release = (_: Reply) => {};
  const line = (sequence: number, message: string) => ({ sequence, message, ts: "2026-01-01T00:00:00Z" });
  const { view } = open({ "/api/v1/logs": (path: string) => {
    if (path.includes("before=")) return new Promise<Reply>(resolve => { release = resolve; });
    if (mode === "denied") return { status: 404, body: { message: "project not found" } };
    return { body: path.includes("q=new") ? { items: [line(9, "new line")] } : { items: [line(5, "old line")], next_before: 5 } };
  } });
  await view.findByText("old line");
  fireEvent.click(view.getByRole("button", { name: "Load earlier lines" }));
  fireEvent.change(view.getByLabelText("Search"), { target: { value: "new" } });
  await view.findByText("new line");
  release({ body: { items: [line(1, "earlier line")] } });
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.ok(!view.queryByText("earlier line"));
  mode = "denied";
  fireEvent.click(view.getByRole("button", { name: "Refresh" }));
  await view.findByText("project not found");
  await waitFor(() => view.getByText(/0 lines shown/));
});
