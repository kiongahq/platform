import "./setup-dom";
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { DesignStudio, telling } from "../features/designer/DesignStudio";
import type { GraphDraft } from "../features/designer/graph";

Object.assign(globalThis, { FormData: window.FormData });
const originalFetch = globalThis.fetch;
const design: GraphDraft = {
  id: "d1", project_id: "p1", name: "Support", description: "", revision: 1,
  nodes: [
    { id: "input", kind: "input", name: "Question", x: 40, y: 100, config: {} },
    { id: "approve", kind: "approval", name: "Approve reply", x: 300, y: 100, config: {} },
    { id: "output", kind: "output", name: "Reply", x: 600, y: 100, config: {} },
  ],
  edges: [{ from: "input", to: "approve" }, { from: "approve", to: "output", from_port: "approved" }],
};
const reply = 'Thank you for your patience!\n<img src="x" onerror="alert(1)">Your refund is on its way.';
let events: Record<string, unknown>[], decisions: { path: string; body: unknown }[];
beforeEach(() => {
  decisions = [];
  events = [
    { type: "node.started", seq: 1, node_id: "approve", input_preview: reply },
    { type: "approval.requested", seq: 2, node_id: "approve", approval_id: "apr-1", output_preview: `Send this reply to the customer?\n\n${reply}` },
  ];
  globalThis.fetch = async (input, init) => {
    const path = String(input);
    if (path.endsWith("/decision")) {
      decisions.push({ path, body: JSON.parse(String(init?.body)) });
      return Response.json({ status: "rejected" });
    }
    if (path.endsWith("/runs") && init?.method === "POST") return Response.json({ id: "r1" });
    if (path.includes("/runs/r1/events")) {
      const after = Number(new URL(path, "http://localhost").searchParams.get("after"));
      return Response.json({ events: events.filter((event) => Number(event.seq) > after), done: false });
    }
    return Response.json({ items: [] });
  };
});
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
});
function start(send = true) {
  const view = render(
    <>
      <input aria-label="Elsewhere" />
      <DesignStudio draft={design} dirty={false} writable validation={null} onValidate={async () => {}} onIssueNode={() => {}}
        onSettingsChange={() => {}} onOutputChange={() => {}} onNodeStatus={() => {}} />
    </>,
  );
  if (!send) return view;
  const input = view.getByRole("textbox", { name: "Message" });
  fireEvent.change(input, { target: { value: "Where is my refund?" } });
  fireEvent.submit(input.closest("form")!);
  return view;
}
const box = async (view: ReturnType<typeof render>) =>
  (await view.findByRole("heading", { name: /^Approval/ })).closest("section")!;

test("an approval shows the step and the whole text as plain text, beside the waiting message", async () => {
  const view = start();
  const request = await box(view);
  within(request).getByRole("heading", { name: "Approval needed: Approve reply" });
  const details = request.querySelector("details")!;
  assert.equal(details.open, false);
  const readable = [...request.querySelectorAll("*")].filter((element) =>
    !details.contains(element) && element.textContent === `Send this reply to the customer?\n\n${reply}`);
  assert.equal(readable.length, 1, "the text is only in Details");
  assert.equal(within(request).getByText("Text this step passes on").nextElementSibling!.textContent, reply);
  assert.equal(request.querySelector("img"), null, "model output became markup");
  assert.ok(!request.textContent?.includes("shortened"));
  const log = view.container.querySelector("#design-chat-log")!;
  assert.match(log.lastElementChild!.textContent || "", /Waiting for approval/);
  assert.equal(log.nextElementSibling, request);
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  assert.match(css, /\.approval-text \{[^}]*white-space: pre-wrap/);
  assert.match(css, /\.approval-request \{[^}]*overflow-wrap: anywhere/);
  assert.match(css, /\.resource-detail \{[^}]*grid-template-columns: minmax\(0,1fr\)/, "a long JSON line widens the page");
});

test("a talk that has not begun leaves no gap above the form, and is still announced", () => {
  const log = start(false).container.querySelector("#design-chat-log")!;
  assert.ok(log.matches(".playground-chat > .chat-log:empty"), log.outerHTML);
  assert.equal(log.getAttribute("role"), "log");
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  // display: none would take it from a screen reader, which then misses the first message.
  assert.match(css, /\.playground-chat > \.chat-log:empty \{ position: absolute; \}/);
});

test("the talk, the request and the buttons of a run keep one distance", async () => {
  const view = start();
  const request = await box(view);
  const chat = request.parentElement!;
  assert.equal(chat.className, "playground-chat");
  for (const part of [view.container.querySelector("#design-chat-log"), view.getByRole("button", { name: "Run agent" }).closest("form")])
    assert.equal(part!.parentElement, chat, "a part has a distance of its own");
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  assert.match(css, /\.playground-chat \{ display: grid; gap: var\(--space-4\)/);
  assert.match(css, /\.playground-chat > \* \{ margin-block: 0; \}/);
  // The form has a gap of its own, so its row of buttons adds none.
  assert.match(css, /\.action-form > \.button-row \{ margin-top: 0; \}/);
  // Nor does the last paragraph of a message add its margin below the talk.
  assert.match(css, /\.chat-log > \* > p:last-child \{ margin-bottom: 0; \}/);
  const last = [...view.container.querySelectorAll("#design-chat-log > div")].at(-1)!.lastElementChild!;
  assert.ok(last.matches(".chat-log > * > p:last-child"), last.outerHTML);
  assert.match(css, /\.approval-request fieldset > label \{ margin: 0; \}/, "Approve and Reject are on different lines");
});

test("no decision is preselected and a rejection takes the same steps as an approval", async () => {
  const view = start();
  const request = await box(view);
  const choices = within(request).getAllByRole("radio") as HTMLInputElement[];
  assert.deepEqual(choices.map((choice) => [choice.value, choice.checked]), [["approve", false], ["reject", false]]);
  const submit = within(request).getByRole("button", { name: "Submit decision" }) as HTMLButtonElement;
  assert.equal(submit.disabled, true);
  fireEvent.submit(submit.closest("form")!);
  assert.deepEqual(decisions, []);
  fireEvent.click(within(request).getByRole("radio", { name: "Reject" }));
  assert.equal(submit.disabled, false);
  fireEvent.click(submit);
  await waitFor(() => assert.deepEqual(decisions, [{ path: "/api/v1/agent-approvals/apr-1/decision", body: { decision: "reject", comment: "" } }]));
  await view.findByText("Working…");
  assert.ok(!view.queryByRole("heading", { name: /^Approval/ }));
  assert.ok(!view.queryByText("Saved."), "the person saved nothing");
});

test("a pending approval is announced on every tab without moving the focus", async () => {
  const view = start();
  const notice = () => view.container.querySelector("#design-approval-notice");
  assert.equal(notice()?.getAttribute("role"), "status");
  assert.equal(notice()!.textContent, "");
  const elsewhere = view.getByRole("textbox", { name: "Elsewhere" });
  elsewhere.focus();
  fireEvent.click(view.getByRole("tab", { name: "Settings" }));
  await waitFor(() => assert.match(notice()!.textContent || "", /^Approval needed: Approve reply\./));
  assert.equal(document.activeElement, elsewhere);
  fireEvent.click(view.getByRole("button", { name: "Review the request" }));
  await box(view);
  assert.equal(document.activeElement, elsewhere);
});

test("an approval says when text is missing and shows what the question leaves out", async () => {
  events[1].output_preview = "Send the reply?";
  events[0].input_preview = `${"a".repeat(1999)}…`;
  const request = await box(start());
  within(request).getByText("Text this step passes on");
  within(request).getByText(`${"a".repeat(1999)}…`);
  within(request).getByText(/reached the limit of 2,000 characters/);
  cleanup();

  events[1].output_preview = `Send it? token=[REDACTED]`;
  events[0].input_preview = "token=[REDACTED]";
  within(await box(start())).getByText(/Parts that look like secrets were replaced/);
});

test("with several approvals each box shows its own text and decides its own request", async () => {
  events = [
    { type: "node.started", seq: 1, node_id: "approve", input_preview: "$100" },
    { type: "node.started", seq: 2, node_id: "input", input_preview: "$7" },
    { type: "approval.requested", seq: 3, node_id: "approve", approval_id: "apr-1", output_preview: "Pay the first?" },
    { type: "approval.requested", seq: 4, node_id: "input", approval_id: "apr/2", output_preview: "Pay the second?" },
  ];
  const view = start();
  const second = (await view.findByRole("heading", { name: "Approval needed: Question" })).closest("section")!;
  within(second).getByText("$7");
  assert.ok(!within(second).queryByText("$100"));
  fireEvent.click(within(second).getByRole("radio", { name: "Approve" }));
  fireEvent.click(within(second).getByRole("button", { name: "Submit decision" }));
  await waitFor(() => assert.deepEqual(decisions, [{ path: "/api/v1/agent-approvals/apr%2F2/decision", body: { decision: "approve", comment: "" } }]));
  await waitFor(() => assert.ok(!view.queryByRole("heading", { name: "Approval needed: Question" })));
  view.getByRole("heading", { name: "Approval needed: Approve reply" });
});

test("the text a step passes on is shown unless the question is exactly that text", async () => {
  const passedOn = async (question: string, text?: string) => {
    events[1].output_preview = question;
    events[0].input_preview = text;
    const request = await box(start());
    const shown = within(request).queryByText("Text this step passes on")?.nextElementSibling?.textContent;
    const unknown = !!within(request).queryByText("The text this step passes on is not available here.");
    cleanup();
    return { shown, unknown };
  };
  assert.deepEqual(await passedOn("Approve a refund of $1000?", "$100"), { shown: "$100", unknown: false });
  assert.deepEqual(await passedOn("Refund $100", "Refund $100 "), { shown: "Refund $100 ", unknown: false });
  assert.deepEqual(await passedOn("Approve a refund of $1000?", ""), { shown: "The text is empty.", unknown: false });
  assert.deepEqual(await passedOn("Refund $100", "Refund $100"), { shown: undefined, unknown: false });
  assert.deepEqual(await passedOn("Refund $100"), { shown: undefined, unknown: true });
});

test("the credit on the canvas has the colours of the theme", () => {
  const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
  assert.match(css, /\.react-flow__attribution \{ background: transparent; \}/);
  assert.match(css, /\.react-flow__attribution a \{ color: var\(--color-muted\); \}/);
});

test("the words suggested for a test case carry no punctuation and no repeats", () => {
  assert.deepEqual(telling('Juma missed Thursday. (Thursday!) Please call "Mother", soon.'), ["missed", "Thursday", "Please"]);
  assert.deepEqual(telling("Élodie's refund-number: 12345, ok"), ["Élodie's", "refund-number", "12345"]);
  assert.deepEqual(telling("It is ok."), []);
});

test("saving the last run as a test case suggests words of its reply", async () => {
  const view = start();
  await box(view);
  events.push({ type: "run.completed", seq: 3, output: "Your refund arrives Thursday." });
  const save = await view.findByRole("button", { name: "Save last run as test case" }, { timeout: 5000 });
  await waitFor(() => assert.equal((save as HTMLButtonElement).disabled, false));
  fireEvent.click(save);
  assert.equal((await view.findByLabelText("Contains") as HTMLInputElement).value, "refund, arrives, Thursday");
  assert.equal((view.getByLabelText("Input") as HTMLTextAreaElement).value, "Where is my refund?");
});

test("the buttons of a run stand in one row", async () => {
  const view = start();
  await box(view);
  const row = view.getByRole("button", { name: "Run agent" }).parentElement!;
  assert.equal(row.className, "button-row");
  const cancel = view.getByRole("button", { name: "Cancel run" }) as HTMLButtonElement;
  assert.equal(cancel.parentElement, row);
  assert.equal(cancel.type, "button", "Cancel run would also send the form");
  events.push({ type: "run.completed", seq: 3, output: "Your refund arrives Thursday." });
  const save = await view.findByRole("button", { name: "Save last run as test case" }, { timeout: 5000 }) as HTMLButtonElement;
  assert.equal(save.parentElement, view.getByRole("button", { name: "Run agent" }).parentElement);
  assert.equal(save.type, "button");
});
