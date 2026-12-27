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
  const check = await view.findByRole("button", { name: "Check location of orders" }) as HTMLButtonElement;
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
  fireEvent.click(await view.findByRole("button", { name: "Check location of orders" }));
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

test("opening a file again ignores its earlier, slower answer", async () => {
  const base = "/api/v1/datasets/ds-1", waiting: Array<(answer: Answer) => void> = [];
  const { view } = open({
    ...list,
    [`${base}/objects?prefix=`]: { objects: [file("a.csv")], prefixes: [] },
    [`${base}/preview?key=orders%2Fa.csv`]: () => new Promise<Answer>(resolve => { waiting.push(resolve); }),
  });
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  const again = await view.findByRole("button", { name: "Preview a.csv" });
  fireEvent.click(again);
  fireEvent.click(again);
  await waitFor(() => assert.equal(waiting.length, 2));
  waiting[1]({ body: table([{ name: "new", type: "text", empty: 0 }], [["x"]]) });
  await view.findByRole("columnheader", { name: /new/ });
  waiting[0]({ status: 502, body: { error: "storage_unreachable", message: "Old failure" } });
  await new Promise(resolve => setTimeout(resolve, 20));
  assert.equal(view.queryByText(/Old failure/), null);
  view.getByRole("columnheader", { name: /new/ });
  assert.equal(view.getByRole("region", { name: "Scrollable preview" }).tabIndex, 0);
  view.getByRole("table", { name: "First rows of a.csv" });
});

test("registering a dataset reports what the store said about it", async () => {
  const admin: any = { ...engineer, roles: ["admin"] };
  globalThis.fetch = (async (input: any, init: any) => {
    const body = init?.method === "POST" ? { ...orders, location: { state: "unverified" } }
      : String(input) === "/api/v1/project-options" ? { items: [{ id: "p1", name: "Atlas" }] } : { items: [] };
    return new Response(JSON.stringify(body), { status: init?.method === "POST" ? 201 : 200 });
  }) as any;
  const view = render(<LangflowView view="langflow" identity={admin} project="p1" resource="datasets" onNavigate={() => {}} />);
  fireEvent.click(await view.findByRole("button", { name: "Register project datasets" }));
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "orders" } });
  fireEvent.change(view.getByLabelText(/^Bucket/), { target: { value: "team-data" } });
  fireEvent.click(view.getByRole("button", { name: "Register" }));
  await view.findByText(/Registered orders. The object store could not be asked/);
});

test("datasets without storage access are counted for the chosen project, with the reason", async () => {
  const withheld = { p1: { denied_by_policy: 2 }, p2: { bucket_not_assigned: 1, no_storage_allocation: 1 } };
  for (const [project, texts] of [
    ["p1", [/2 more datasets are registered here, but an access policy/]],
    ["p2", [/1 more dataset is registered here, but in a bucket you were not given/, /1 more dataset is registered here, but your account has no storage/]],
    ["", [/2 more .* an access policy/, /1 more .* in a bucket/, /1 more .* no storage/]],
  ] as const) {
    const { view } = open({ "/api/v1/datasets": { items: [], withheld } }, project);
    for (const text of texts) await view.findByText(text);
    assert.equal(view.getAllByRole("note").length, texts.length);
    cleanup();
  }
  const { view } = open({ "/api/v1/datasets": { items: [], withheld } }, "p3");
  await waitFor(() => assert.ok(view.getByRole("heading", { name: "Project datasets" })));
  assert.equal(view.queryByRole("note"), null);
});

test("a CSV file can be imported by people with the permission, and its preview opens", async () => {
  const base = "/api/v1/datasets/ds-1";
  let stored: string[] = [], answer: Answer = { status: 409, body: { error: "already_exists", message: "Choose another name. Nothing was replaced." } };
  const { view } = open({
    "/api/v1/datasets": { items: [{ ...orders, can_import: true }] },
    [`${base}/objects?prefix=`]: () => ({ body: { objects: stored.map(key => file(key)), prefixes: [] } }),
    [`${base}/preview?key=orders%2Fjan.csv`]: table([{ name: "id", type: "integer", empty: 0 }], [["7"]]),
  });
  const read = globalThis.fetch, sent: any[] = [];
  globalThis.fetch = (async (input: any, init: any) => {
    if (init?.method !== "POST") return read(input, init);
    sent.push([String(input), await init.body.text(), init.headers["Content-Type"]]);
    return new Response(JSON.stringify(answer.body), { status: answer.status });
  }) as any;
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  const button = view.getByRole("button", { name: "Import file" }) as HTMLButtonElement;
  assert.equal(button.disabled, true);
  const choose = (chosen: any) => fireEvent.change(view.getByLabelText(/^CSV file/), { target: { files: [chosen] } });
  const big = new File(["id"], "big.csv", { type: "text/csv" });
  Object.defineProperty(big, "size", { value: 10 * 1024 * 1024 + 1 });
  choose(big);
  await view.findByText(/larger than 10 MiB/);
  assert.equal(button.disabled, true);
  choose(new File(["id\n7\n"], "a.csv", { type: "application/vnd.ms-excel" }));
  fireEvent.click(button);
  await view.findByText(/Nothing was replaced/);
  fireEvent.change(view.getByLabelText("Save as"), { target: { value: "jan.csv" } });
  answer = { status: 201, body: { rows: 1, state: "saved", key: "orders/jan.csv" } };
  stored = ["jan.csv"];
  await waitFor(() => assert.equal(button.disabled, false));
  fireEvent.click(button);
  await view.findByText("Saved jan.csv with 1 row.");
  await within(await view.findByRole("region", { name: "File preview" })).findByText("7");
  await view.findByRole("button", { name: "Preview jan.csv" });
  assert.deepEqual(sent, [[`${base}/files?name=a.csv`, "id\n7\n", "text/csv"], [`${base}/files?name=jan.csv`, "id\n7\n", "text/csv"]]);
});

test("an import with a lost or strange answer is not called saved or failed", async () => {
  const base = "/api/v1/datasets/ds-1";
  const { view } = open({
    "/api/v1/datasets": { items: [{ ...orders, can_import: true }] },
    [`${base}/objects?prefix=`]: { objects: [], prefixes: ["orders/2026/"] },
    [`${base}/objects?prefix=2026%2F`]: { objects: [], prefixes: ["orders/2026/jan/"] },
  });
  const read = globalThis.fetch;
  let reply: () => Promise<Response> = () => Promise.reject(new TypeError("Failed to fetch"));
  globalThis.fetch = (async (input: any, init: any) => init?.method === "POST" ? reply() : read(input, init)) as any;
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  fireEvent.click(await view.findByRole("button", { name: "2026/" }));
  const up = await view.findByRole("button", { name: "Up one folder" }) as HTMLButtonElement;
  fireEvent.change(view.getByLabelText(/^CSV file/), { target: { files: [new File(["id\n7\n"], "a.csv")] } });
  const button = view.getByRole("button", { name: "Import file" }) as HTMLButtonElement;
  for (const next of [
    () => Promise.reject(new TypeError("Failed to fetch")),
    async () => new Response("<html>", { status: 502 }),
    async () => new Response("{}", { status: 200 }),
    async () => new Response(JSON.stringify({ state: "started", key: "orders/2026/a.csv", rows: 1 }), { status: 201 }),
    async () => new Response(JSON.stringify({ state: "saved", key: "orders/other.csv", rows: 1 }), { status: 201 }),
  ]) {
    let release = () => {};
    const held = new Promise<void>(resolve => { release = resolve; });
    reply = async () => { await held; return next(); };
    fireEvent.click(button);
    await view.findByText("Importing 2026/a.csv…");
    assert.equal(up.disabled, true);
    assert.equal((view.getByRole("button", { name: "2026/jan/" }) as HTMLButtonElement).disabled, true);
    assert.equal(view.queryByRole("alert"), null);
    release();
    await view.findByText("The answer was lost, so 2026/a.csv may or may not be saved. Check the file list before you try again.");
    await waitFor(() => assert.equal(up.disabled, false));
    assert.equal(view.queryByText(/^Saved/), null);
  }
});

test("without the import permission the files say what to ask for", async () => {
  const { view } = open({ ...list, "/api/v1/datasets/ds-1/objects?prefix=": { objects: [], prefixes: [] } });
  fireEvent.click(await view.findByRole("button", { name: "Browse files in orders" }));
  await view.findByText(/ask an administrator for the dataset:Import permission/);
  assert.equal(view.queryByRole("button", { name: "Import file" }), null);
});
