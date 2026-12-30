import { dom } from "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, waitFor, fireEvent, within } from "@testing-library/react";
import { OperationsView } from "../features/operations/OperationsView";
import { buildDuration, DOCKERFILE_STARTERS, imageFormValues, imageRequest, parseBuildArgs, shortDigest } from "../features/operations/Images";
import { DeployAgentForm } from "../features/agents/AgentsView";
import { PipelineEditor } from "../features/pipelines/PipelineEditor";
import type { Identity } from "../lib/types";

const DIGEST = "sha256:" + "0123456789ab".padEnd(64, "c");
const ADDRESS = `registry.example.com/kionga/ns.images.p1.trainer@${DIGEST}`;
const writer: Identity = {
  subject: "ada", roles: ["admin"], services: [], mode: "local", provisioned: true,
  permissions: { images_write: true, applications_write: true, functions_write: true, pipelines_write: true, agents_write: true, connections_write: true },
};
const reader: Identity = { ...writer, roles: ["user"], services: ["images", "pipelines"], permissions: {} };
const calls: { path: string; method: string; body: any }[] = [];
const copied: string[] = [];
const realFetch = globalThis.fetch, realConfirm = dom.window.confirm;

function setup(fixtures: Record<string, any>) {
  calls.length = copied.length = 0;
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  dom.window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  Object.defineProperty(globalThis.navigator, "clipboard", { configurable: true, value: { writeText: async (text: string) => { copied.push(text); } } });
  const all: Record<string, any> = { "/api/v1/project-options": { items: [{ id: "p1", name: "Churn" }, { id: "p2", name: "Fraud" }] }, ...fixtures };
  globalThis.fetch = async (input, options) => {
    const path = String(input), method = options?.method || "GET";
    calls.push({ path, method, body: options?.body ? JSON.parse(String(options.body)) : undefined });
    const fixture = all[`${method} ${path}`] ?? (method === "GET" ? all[path] : undefined);
    if (fixture === undefined) return new Response(JSON.stringify({ error: "not_found", message: `no fixture for ${method} ${path}` }), { status: 404 });
    const value = typeof fixture === "function" ? await fixture() : fixture;
    return new Response(JSON.stringify(value?.__status ? value.body : value), { status: value?.__status || 200, headers: { "Content-Type": "application/json" } });
  };
}
afterEach(() => {
  cleanup();
  globalThis.fetch = realFetch;
  dom.window.confirm = realConfirm;
});
function app(view: string, extra = {}) {
  return render(<OperationsView view={view} identity={writer} project="p1" resource="" onNavigate={() => {}} {...extra} />);
}
const build = (number: number, status: string, more = {}) => ({ id: `trainer-b${number}`, number, status, started_by: "ada", created_at: "2026-01-02T03:04:05Z", ...more });
const image = (more = {}) => ({
  id: "trainer-1", name: "trainer", project_id: "p1", kind: "dockerfile", inline_dockerfile: "FROM python:3.12-slim\n", build_args: [{ name: "A", value: "x=y" }],
  updated_at: "2026-01-02T03:04:05Z", created_by: "ada", updated_by: "ada", builds: [], ...more,
});
const list = (...items: any[]) => ({ configured: true, items, total: items.length });

test("the images page says what is missing when builds are not configured", async () => {
  setup({ "/api/v1/images": { __status: 409, body: { error: "not_configured", message: "Image builds need a container registry to push to.", steps: ["Create a push Secret.", "Set applications.registry.url."] } } });
  const view = app("images");
  await waitFor(() => view.getByRole("heading", { name: "Image builds are not enabled on this install" }));
  assert.equal(view.getAllByRole("listitem").length, 2);
  assert.equal(view.queryByRole("button", { name: "New image" }), null);
  cleanup();
  const other = app("images", { identity: reader });
  await waitFor(() => other.getByText("Ask an administrator to set this up."));
  assert.equal(other.queryByRole("listitem"), null);
});

test("the images page tells loading, an error and an empty project apart", async () => {
  let answer: (value: any) => void = () => {};
  setup({ "/api/v1/images": () => new Promise((resolve) => { answer = resolve; }) });
  const view = app("images");
  assert.ok(view.getByText("Loading…"));
  assert.equal(view.queryByText(/no images yet/), null);
  await waitFor(() => assert.ok(calls.some((call) => call.path === "/api/v1/images")));
  answer({ __status: 502, body: { message: "Reading build status failed." } });
  await waitFor(() => assert.match(view.getByRole("alert").textContent || "", /Reading build status failed/));
  assert.equal(view.queryByText(/no images yet/), null);
  fireEvent.click(view.getByRole("button", { name: "Retry" }));
  await waitFor(() => assert.equal(calls.filter((call) => call.path === "/api/v1/images").length, 2));
  answer(list(image({ project_id: "p2" })));
  await waitFor(() => view.getByText(/This project has no images yet/));
});

test("somebody who may only read sees images and no way to change them", async () => {
  setup({ "/api/v1/images": list(image({ last_build: build(1, "succeeded"), latest_image: ADDRESS })) });
  const view = app("images", { identity: reader });
  await waitFor(() => view.getByText(/Your role does not allow you/));
  assert.equal((view.getByRole("button", { name: "New image" }) as HTMLButtonElement).disabled, true);
  assert.equal((view.getByRole("button", { name: "Build trainer now" }) as HTMLButtonElement).disabled, true);
});

test("the list shows the project, the last build and a digest that copies the full address", async () => {
  setup({ "/api/v1/images": list(image({ last_build: build(2, "failed"), latest_image: ADDRESS })) });
  const view = app("images");
  const row = (await waitFor(() => view.getByRole("button", { name: "trainer" }))).closest("tr")!;
  await waitFor(() => within(row).getByText("Churn"));
  assert.ok(within(row).getByText("failed"));
  assert.ok(within(row).getByText("0123456789ab"));
  fireEvent.click(within(row).getByRole("button", { name: "Copy the full address of trainer" }));
  await waitFor(() => assert.deepEqual(copied, [ADDRESS]));
  await waitFor(() => within(row).getByText("Copied."));
});

test("an image is written as a Dockerfile, from a starter", async () => {
  setup({ "/api/v1/images": list(), "POST /api/v1/images": { __status: 201, body: { id: "web-1" } } });
  const navigations: string[][] = [];
  const view = app("images", { onNavigate: (...args: string[]) => navigations.push(args) });
  await waitFor(() => view.getByText(/no images yet/));
  fireEvent.click(view.getByRole("button", { name: "New image" }));
  const text = () => view.getByRole("textbox", { name: "Dockerfile" }) as HTMLTextAreaElement;
  assert.equal(text().value, DOCKERFILE_STARTERS[0].value);
  // One starter replaces another without a question; own work is asked about.
  let asked = 0;
  dom.window.confirm = () => { asked++; return false; };
  fireEvent.click(view.getByRole("button", { name: "Web service" }));
  assert.equal(text().value, DOCKERFILE_STARTERS[1].value);
  assert.equal(asked, 0);
  fireEvent.change(text(), { target: { value: "FROM scratch\n" } });
  fireEvent.click(view.getByRole("button", { name: "Python training step" }));
  assert.equal(asked, 1);
  assert.equal(text().value, "FROM scratch\n");
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "web" } });
  fireEvent.change(view.getByLabelText(/^Build arguments/), { target: { value: "A=1\n\nB=x=y z\n" } });
  fireEvent.click(view.getByRole("button", { name: "Create image" }));
  await waitFor(() => assert.deepEqual(navigations.at(-1), ["images", "web-1"]));
  assert.deepEqual(calls.find((call) => call.method === "POST")!.body, {
    name: "web", project_id: "p1", description: "", inline_dockerfile: "FROM scratch\n", build_args: [{ name: "A", value: "1" }, { name: "B", value: "x=y z" }],
  });
});

test("an image is built from a Git repository, and a refusal names the field", async () => {
  setup({ "/api/v1/images": list(), "POST /api/v1/images": { __status: 422, body: { message: "The request is not valid.", details: [{ field: "git_secret_ref", message: "no such Secret" }] } } });
  const view = app("images");
  await waitFor(() => view.getByText(/no images yet/));
  fireEvent.click(view.getByRole("button", { name: "New image" }));
  fireEvent.change(view.getByRole("combobox", { name: /^Build/ }), { target: { value: "git" } });
  assert.equal(view.queryByRole("button", { name: "Web service" }), null);
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "private" } });
  fireEvent.change(view.getByLabelText(/^Git repository/), { target: { value: "https://github.com/acme/x.git" } });
  fireEvent.change(view.getByLabelText(/^Git credentials Secret/), { target: { value: "github-read" } });
  fireEvent.click(view.getByRole("button", { name: "Create image" }));
  await waitFor(() => assert.match(view.getByRole("alert").textContent || "", /git_secret_ref no such Secret/));
  const body = calls.find((call) => call.method === "POST")!.body;
  assert.deepEqual(body.source, { git: "https://github.com/acme/x.git", dockerfile: "Dockerfile" });
  assert.equal(body.git_secret_ref, "github-read");
  assert.equal("inline_dockerfile" in body, false);
  assert.ok(view.getByRole("dialog", { name: "New image" }), "the form stays open with what was typed");
});

test("a running build shows its log and can be cancelled", async () => {
  let cancelled = false;
  const current = () => image({ builds: [build(3, "running", { started_at: new Date().toISOString(), message: "building", cancel_requested: cancelled })] });
  setup({
    "/api/v1/images": list(image({ last_build: build(3, "running") })),
    "/api/v1/images/trainer-1": current,
    "/api/v1/images/trainer-1/builds/trainer-b3/logs?tail=500": { lines: "#5 RUN pip install", status: "running" },
    "POST /api/v1/images/trainer-1/builds/trainer-b3/cancel": () => { cancelled = true; return { __status: 202, body: {} }; },
  });
  const view = app("images", { resource: "trainer-1" });
  const dialog = await waitFor(() => view.getByRole("dialog", { name: "trainer" }));
  await waitFor(() => within(dialog).getByText("#5 RUN pip install"));
  assert.equal((within(dialog).getByRole("button", { name: "Build now" }) as HTMLButtonElement).disabled, true);
  assert.ok(within(dialog).getByText("No build has succeeded yet, so there is nothing to run."));
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel build" }));
  await waitFor(() => assert.equal((within(dialog).getByRole("button", { name: "Stopping…" }) as HTMLButtonElement).disabled, true));
  // It has not stopped until the platform says so.
  assert.ok(within(dialog).getAllByText("stopping").length > 0);
  assert.equal(within(dialog).queryByText("cancelled"), null);
  assert.equal(view.getAllByRole("dialog").length, 1);
});

test("the history says why a build failed, and offers the last good image", async () => {
  setup({
    "/api/v1/images": list(image()),
    "/api/v1/images/trainer-1": image({
      latest_image: ADDRESS,
      builds: [
        build(2, "failed", { message: "the build ran out of memory; it may use 4 GiB", started_at: "2026-01-02T03:04:05Z", completed_at: "2026-01-02T03:06:07Z" }),
        build(1, "succeeded", { image: ADDRESS, message: "pushed", started_at: "2026-01-02T02:04:05Z", completed_at: "2026-01-02T02:04:45Z" }),
      ],
    }),
    "/api/v1/images/trainer-1/builds/trainer-b2/logs?tail=500": { lines: "log of two" },
    "/api/v1/images/trainer-1/builds/trainer-b1/logs?tail=500": { lines: "", message: "This build's log is gone." },
  });
  const navigations: string[][] = [];
  const view = app("images", { resource: "trainer-1", onNavigate: (...args: string[]) => navigations.push(args) });
  await waitFor(() => view.getByText("the build ran out of memory; it may use 4 GiB"));
  assert.ok(view.getByText("2 min 2 s"));
  assert.ok(view.getByText("40 s"));
  await waitFor(() => view.getByText("log of two"));
  fireEvent.click(view.getByRole("button", { name: "Show build 1" }));
  await waitFor(() => view.getByText("This build's log is gone."));
  assert.equal(view.queryByText("log of two"), null);
  assert.ok(view.getByText(ADDRESS));
  const uses = view.getByRole("group", { name: "Use it" });
  for (const [label, target] of [["Applications", "applications"], ["Functions", "functions"], ["Container agents", "agents"], ["Pipelines", "pipelines"]]) {
    fireEvent.click(within(uses).getByRole("button", { name: label }));
    assert.deepEqual(navigations.at(-1), [target, ""]);
  }
});

test("use it offers only the pages somebody can open", async () => {
  setup({
    "/api/v1/images": list(image()),
    "/api/v1/images/trainer-1": image({ latest_image: ADDRESS }),
  });
  const view = app("images", { resource: "trainer-1", identity: reader });
  const uses = await waitFor(() => view.getByRole("group", { name: "Use it" }));
  assert.deepEqual(within(uses).getAllByRole("button").map((button) => button.textContent), ["Pipelines"]);
});

test("deleting an image in use says what uses it", async () => {
  setup({
    "/api/v1/images": list(image()),
    "/api/v1/images/trainer-1": image(),
    "DELETE /api/v1/images/trainer-1": { __status: 409, body: { error: "image_in_use", message: "this image is in use by application billing. Change what runs it first." } },
  });
  dom.window.confirm = () => true;
  const navigations: string[][] = [];
  const view = app("images", { resource: "trainer-1", onNavigate: (...args: string[]) => navigations.push(args) });
  fireEvent.click(await waitFor(() => view.getByRole("button", { name: "Delete" })));
  await waitFor(() => view.getByText(/in use by application billing/));
  assert.deepEqual(navigations, []);
});

test("an image whose deletion did not finish can only be deleted again", async () => {
  setup({ "/api/v1/images": list(image({ deleting: true })), "/api/v1/images/trainer-1": image({ deleting: true }) });
  const view = app("images", { resource: "trainer-1" });
  await waitFor(() => view.getByText(/choose Delete again/));
  const disabled = (name: string) => (view.getByRole("button", { name }) as HTMLButtonElement).disabled;
  assert.deepEqual(["Build trainer now", "Build now", "Edit", "Delete"].map(disabled), [true, true, true, false]);
});

test("image helpers", () => {
  assert.throws(() => parseBuildArgs("A=1\nnonsense"), /"nonsense" needs the form NAME=value/);
  assert.throws(() => parseBuildArgs("=x"), /NAME=value/);
  assert.equal(shortDigest(ADDRESS), "0123456789ab");
  assert.equal(shortDigest("ghcr.io/x:latest"), "");
  assert.equal(buildDuration({ status: "pending" }), "—");
  assert.equal(buildDuration({ status: "running", started_at: "2026-01-02T03:04:05Z" }, Date.parse("2026-01-02T03:04:35Z")), "30 s");
  assert.equal(buildDuration({ status: "failed", started_at: "2026-01-02T03:04:05Z" }), "—");
  const saved = image();
  const { source_type, ...values } = imageFormValues(saved);
  assert.equal(source_type, "dockerfile");
  assert.deepEqual(imageRequest({ source_type, ...values }), { name: "trainer", project_id: "p1", description: "", build_args: saved.build_args, inline_dockerfile: saved.inline_dockerfile });
  for (const starter of DOCKERFILE_STARTERS) assert.match(starter.value, /^USER \d+$/m, "restricted pods need a numeric user");
});

const suggested = (input: HTMLElement) => {
  const id = input.getAttribute("list");
  return id ? Array.from(dom.window.document.getElementById(id)!.querySelectorAll("option")).map((option) => option.getAttribute("value")) : [];
};
const builtImages = {
  "/api/v1/images?project_id=p1": list(image({ latest_image: ADDRESS }), image({ id: "x", name: "never-built" }), image({ id: "y", name: "tagged", latest_image: "r/x:latest" })),
};

test("application and function forms suggest built images by digest and keep free text", async () => {
  for (const [view, open, extra] of [
    ["applications", "Deploy application", { "/api/v1/applications": { configured: true, base_domain: "apps.example.com", items: [] } }],
    ["functions", "Deploy function", { "/api/v1/functions": { configured: true, triggers: ["http"], items: [] } }],
  ] as const) {
    setup({ ...builtImages, ...extra, "/api/v1/images?project_id=p2": list() });
    const page = app(view);
    const button = await waitFor(() => page.getByRole("button", { name: open }) as HTMLButtonElement);
    await waitFor(() => assert.equal(button.disabled, false));
    assert.equal(calls.some((call) => call.path.startsWith("/api/v1/images")), false, "nothing is asked for before the form opens");
    fireEvent.click(button);
    const input = page.getByLabelText(/^OCI image/) as HTMLInputElement;
    await waitFor(() => assert.deepEqual(suggested(input), [ADDRESS]));
    fireEvent.change(input, { target: { value: "ghcr.io/acme/own:1" } });
    assert.equal(input.value, "ghcr.io/acme/own:1");
    fireEvent.change(page.getByRole("combobox", { name: /^Project/ }), { target: { value: "p2" } });
    assert.deepEqual(suggested(input), [], "another project's images are not offered");
    cleanup();
  }
});

test("without the images service nothing is asked for", async () => {
  setup({ ...builtImages, "/api/v1/applications": { configured: true, items: [] } });
  const view = app("applications", { identity: { ...writer, roles: ["user"], services: ["applications"] } });
  fireEvent.click(await waitFor(() => view.getByRole("button", { name: "Deploy application" })));
  assert.deepEqual(suggested(view.getByLabelText(/^OCI image/)), []);
  assert.equal(calls.some((call) => call.path.startsWith("/api/v1/images")), false);
});

test("the container agent form suggests built images", async () => {
  setup(builtImages);
  const view = render(<DeployAgentForm identity={writer} project="p1" projects={[{ id: "p1", name: "Churn" }]} tools={[]} existing={[]} onDeployed={() => {}} />);
  await waitFor(() => assert.deepEqual(suggested(view.getByRole("combobox", { name: /^Image/ })), [ADDRESS]));
});

test("a pipeline container step suggests built images", async () => {
  setup({ ...builtImages, "/api/v1/functions": { items: [] } });
  const view = render(<PipelineEditor view="pipelines" identity={writer} project="p1" resource="" onNavigate={() => {}} />);
  await waitFor(() => {
    const inputs = Array.from(view.container.querySelectorAll<HTMLInputElement>('input[data-field="image"]'));
    assert.ok(inputs.length > 0);
    for (const input of inputs) assert.deepEqual(suggested(input), [ADDRESS]);
  });
});
