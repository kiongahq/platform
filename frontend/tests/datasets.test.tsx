import "./setup-dom";
import assert from "node:assert/strict";
import { afterEach, beforeEach, test } from "node:test";
import React from "react";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { LangflowView } from "../features/langflow/LangflowView";

Object.assign(globalThis, { FormData: window.FormData, self: window });
beforeEach(() => {
  Object.assign(window.HTMLDialogElement.prototype, {
    showModal(this: HTMLDialogElement) { this.setAttribute("open", ""); },
    close(this: HTMLDialogElement) { this.removeAttribute("open"); },
  });
});
const original = globalThis.fetch;
afterEach(() => { cleanup(); globalThis.fetch = original; });

const engineer: any = { subject: "eng", roles: ["engineer"], permissions: {}, services: ["langflow"] };
const orders = { id: "ds-1", name: "orders", project_id: "p1", bucket: "team-data", prefix: "orders/" };
const file = (key: string, size = 10) => ({ key: "orders/" + key, size });
const table = (columns: any[], rows: string[][], partial = false) => ({ columns, rows, rows_read: rows.length, partial });
type Answer = { status?: number; body: any };

function open(routes: Record<string, any | (() => any)>, project = "p1") {
  const urls: string[] = [];
  globalThis.fetch = (async (input: any, init: any) => {
    const url = String(input);
    assert.equal(init?.method || "GET", "GET");
    urls.push(url);
    const route = routes[url];
    const answer: Answer = await (typeof route === "function" ? route() : { body: route ?? { items: [] } });
    return new Response(JSON.stringify(answer.body), { status: answer.status || 200 });
  }) as any;
  const view = render(<LangflowView view="langflow" identity={engineer} project={project} resource="datasets" onNavigate={() => {}} />);
  return { view, urls };
}
const list = { "/api/v1/datasets": { items: [orders] } };

test("each location state reads differently and only a file that opened counts as readable", async () => {
  let state = "";
  const { view, urls } = open({ ...list, "/api/v1/datasets/ds-1/location": () => ({ body: { state } }) });
  const check = await view.findByRole("button", { name: "Check location" }) as HTMLButtonElement;
  assert.equal(document.activeElement?.id, "project-datasets");
  assert.equal(urls.some(url => url.endsWith("/location")), false);
  const seen = new Set<string>();
  for (const [next, text] of Object.entries({
    readable: /one was opened/, listed: /no file was opened/, empty: /nothing is under this prefix/,
    missing_bucket: /no bucket with this name/, access_denied: /refused access/, unverified: /could not be asked/, something_new: /could not be asked/,
  })) {
    state = next;
    fireEvent.click(check);
    seen.add((await view.findByText(text)).textContent!);
    await waitFor(() => assert.equal(check.disabled, false));
  }
  assert.equal(seen.size, 6);
});

test("a refused check shows the gateway's reason", async () => {
  const { view } = open({ ...list, "/api/v1/datasets/ds-1/location": () => ({ status: 403, body: { error: "access_denied", message: "A policy denies storage:List." } }) });
  fireEvent.click(await view.findByRole("button", { name: "Check location" }));
  await view.findByText(/A policy denies storage:List/);
});

test("files can be browsed by folder and a CSV previewed with its types", async () => {
  const base = "/api/v1/datasets/ds-1";
  const { view } = open({
    ...list,
    [`${base}/objects?prefix=`]: { objects: [file(""), file("a.csv"), file("notes.txt")], prefixes: ["orders/2026/"] },
    [`${base}/objects?prefix=2026%2F`]: { objects: [file("2026/jan.CSV")], prefixes: [] },
    [`${base}/preview?key=orders%2Fa.csv`]: table([{ name: "id", type: "integer", empty: 0 }, { name: "note", type: "text", empty: 2 }], [["1", "<b>x</b>"]], true),
    [`${base}/preview?key=orders%2F2026%2Fjan.CSV`]: () => ({ status: 422, body: { error: "invalid_csv", message: "Cannot preview this file: columns 1 and 2 have the same name" } }),
  });
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  fireEvent.click(await view.findByRole("button", { name: "Preview a.csv" }));
  const preview = within(await view.findByRole("region", { name: "File preview" }));
  await preview.findByText("integer");
  preview.getByText("text, 2 empty");
  preview.getByText("<b>x</b>");
  preview.getByText(/later rows may differ/);
  assert.equal(view.queryByRole("button", { name: "Preview notes.txt" }), null);
  view.getByText("No table preview");
  fireEvent.click(view.getByRole("button", { name: "2026/" }));
  assert.equal(view.queryByRole("region", { name: "File preview" }), null);
  fireEvent.click(await view.findByRole("button", { name: "Preview 2026/jan.CSV" }));
  await view.findByText(/columns 1 and 2 have the same name/);
  fireEvent.click(view.getByRole("button", { name: "Up one folder" }));
  await view.findByRole("button", { name: "Preview a.csv" });
});

test("a slow preview never replaces the file opened after it", async () => {
  const base = "/api/v1/datasets/ds-1";
  let finish = (_: Answer) => {};
  const { view } = open({
    ...list,
    [`${base}/objects?prefix=`]: { objects: [file("slow.csv"), file("fast.csv")], prefixes: [] },
    [`${base}/preview?key=orders%2Fslow.csv`]: () => new Promise<Answer>(resolve => { finish = resolve; }),
    [`${base}/preview?key=orders%2Ffast.csv`]: table([{ name: "fast", type: "text", empty: 0 }], [["x"]]),
  });
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  fireEvent.click(await view.findByRole("button", { name: "Preview slow.csv" }));
  fireEvent.click(view.getByRole("button", { name: "Preview fast.csv" }));
  await view.findByRole("columnheader", { name: /fast/ });
  finish({ body: table([{ name: "slow", type: "text", empty: 0 }], [["y"]]) });
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.equal(view.queryByRole("columnheader", { name: /slow/ }), null);
});

test("datasets without storage access are counted for the chosen project, with the reason", async () => {
  for (const [project, reason, text] of [
    ["p1", "bucket_not_assigned", /2 more datasets are registered here, but in a bucket you were not given/],
    ["p2", "no_storage_allocation", /1 more dataset is registered here, but your account has no storage allocation/],
    ["", "bucket_not_assigned", /3 more datasets are/],
  ] as const) {
    const { view } = open({ "/api/v1/datasets": { items: [], withheld: { by_project: { p1: 2, p2: 1 }, reason } } }, project);
    await view.findByText(text);
    cleanup();
  }
  const { view } = open({ "/api/v1/datasets": { items: [], withheld: { by_project: { p1: 2 }, reason: "bucket_not_assigned" } } }, "p3");
  await waitFor(() => assert.ok(view.getByRole("heading", { name: "Project datasets" })));
  assert.equal(view.queryByRole("note"), null);
});
