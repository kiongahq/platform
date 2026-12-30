import { dom } from "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { act, render, cleanup, waitFor, fireEvent, within } from "@testing-library/react";
import { OperationsView } from "../features/operations/OperationsView";
import { applicationFormValues, applicationRequest } from "../features/operations/Applications";
import { functionTriggerOptions, modelReadiness } from "../features/operations/Resources";
import { ownerLabel, slowStart } from "../features/operations/Pipelines";
import { SetupGuide } from "../features/operations/Platform";
import { addressHelp, InfrastructureConnectionDialog } from "../features/operations/InfrastructureConnectionDialog";
import type { Identity } from "../lib/types";
const identity: Identity = {
  subject: "admin",
  email: "admin@example.com",
  roles: ["admin"],
  services: [],
  mode: "local",
  permissions: {
    functions_write: true,
    pipelines_write: true,
    models_write: true,
  },
  provisioned: true,
};
const calls: { path: string; method: string; body: any }[] = [];
function setup(
  fixtures: Record<string, any>,
  url = "http://localhost/console/functions",
) {
  history.replaceState(null, "", url);
  calls.length = 0;
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  localStorage.clear();
  dom.window.HTMLDialogElement.prototype.showModal = function () {
    this.open = true;
  };
  dom.window.HTMLDialogElement.prototype.close = function () {
    this.open = false;
  };
  globalThis.fetch = async (input, options) => {
    const path = String(input),
      method = options?.method || "GET",
      body = options?.body ? JSON.parse(String(options.body)) : undefined;
    calls.push({ path, method, body });
    const canonical = (path: string) => {
      const url = new URL(path, "http://localhost");
      url.searchParams.sort();
      return url.pathname + url.search;
    };
    const fixture =
      fixtures[`${method} ${path}`] ??
      fixtures[path] ??
      (method === "GET"
        ? Object.entries(fixtures).find(
            ([key]) =>
              key.startsWith("/") && canonical(key) === canonical(path),
          )?.[1]
        : undefined);
    if (fixture === undefined)
      throw new Error(`Unexpected request ${method} ${path}`);
    const value = typeof fixture === "function" ? await fixture(body) : fixture;
    return new Response(JSON.stringify(value?.__status ? value.body : value), {
      status: value?.__status || 200,
      headers: { "Content-Type": "application/json" },
    });
  };
}
afterEach(cleanup);
test("projects can start without templates even when the catalog is unavailable", async () => {
  setup({
    "/api/v1/projects": { items: [] },
    "/api/v1/project-templates": { __status: 503, body: { message: "Catalog unavailable" } },
    "/api/v1/workspaces": { items: [] },
    "POST /api/v1/projects": { id: "custom" },
  }, "http://localhost/console/projects");
  const view = app("projects", { identity: { ...identity, permissions: { projects_write: true } } });
  fireEvent.click(view.getByRole("button", { name: "New project" }));
  fireEvent.change(view.getByLabelText(/Project name/), { target: { value: "My custom service" } });
  fireEvent.change(view.getByLabelText(/Framework or language/), { target: { value: "Rust" } });
  fireEvent.click(view.getByRole("button", { name: "Create project" }));
  await waitFor(() => assert.ok(calls.some(call => call.method === "POST" && call.path === "/api/v1/projects")));
  const request = calls.find(call => call.method === "POST" && call.path === "/api/v1/projects")!;
  assert.equal(request.body.template, "none");
  assert.equal(request.body.framework, "Rust");
  assert.equal(request.body.template_version, undefined);
});
function app(view: string, extra = {}) {
  return render(
    <OperationsView
      view={view}
      identity={identity}
      project="p1"
      resource=""
      onNavigate={() => {}}
      {...extra}
    />,
  );
}
test("function deployment maps Kafka trigger and environment into the existing API request", async () => {
  setup({
    "/api/v1/functions": {
      configured: true,
      triggers: ["http", "async", "cron", "kafka"],
      items: [],
    },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/functions": { name: "score" },
  });
  const view = app("functions");
  await waitFor(() =>
    assert.equal(
      (
        view.getByRole("button", {
          name: "Deploy function",
        }) as HTMLButtonElement
      ).disabled,
      false,
    ),
  );
  fireEvent.click(view.getByRole("button", { name: "Deploy function" }));
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "score" } });
  fireEvent.change(view.getByLabelText("OCI image"), {
    target: { value: "registry.example/score:1" },
  });
  fireEvent.change(view.getByLabelText("Trigger"), {
    target: { value: "kafka" },
  });
  fireEvent.change(view.getByLabelText(/Cron expression or Kafka topic/), {
    target: { value: "events.scored" },
  });
  fireEvent.change(view.getByLabelText("Environment variables"), {
    target: { value: '{"MODEL":"score-v1"}' },
  });
  fireEvent.submit(view.getByLabelText("OCI image").closest("form")!);
  await waitFor(() => assert.ok(calls.find((call) => call.method === "POST")));
  const body = calls.find((call) => call.method === "POST")!.body;
  assert.equal(body.project_id, "p1");
  assert.deepEqual(body.env_vars, { MODEL: "score-v1" });
  assert.deepEqual(body.annotations, {
    "io.kionga.invocation": "sync",
    topic: "events.scored",
  });
  assert.equal("trigger_type" in body, false);
  assert.equal("trigger_source" in body, false);
});
test("function triggers the gateway does not report are disabled with a reason", async () => {
  setup({
    "/api/v1/functions": {
      configured: true,
      runtime: "kubernetes",
      triggers: ["http", "async", "cron"],
      items: [],
    },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/functions": { name: "score" },
  });
  const view = app("functions");
  await waitFor(() =>
    assert.equal(
      (view.getByRole("button", { name: "Deploy function" }) as HTMLButtonElement)
        .disabled,
      false,
    ),
  );
  fireEvent.click(view.getByRole("button", { name: "Deploy function" }));
  const trigger = view.getByLabelText(/^Trigger/) as HTMLSelectElement;
  const states = Object.fromEntries(
    Array.from(trigger.options).map((item) => [item.value, item.disabled]),
  );
  assert.deepEqual(states, { http: false, async: false, cron: false, kafka: true });
  assert.ok(
    view.getByText(
      "Kafka triggers are not available on Kubernetes: nothing consumes topics there.",
    ),
  );
  // A disabled trigger is refused at submit as well, before any request.
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "score" } });
  fireEvent.change(view.getByLabelText("OCI image"), {
    target: { value: "registry.example/score:1" },
  });
  fireEvent.change(trigger, { target: { value: "kafka" } });
  fireEvent.change(view.getByLabelText(/Cron expression or Kafka topic/), {
    target: { value: "events.scored" },
  });
  fireEvent.submit(view.getByLabelText("OCI image").closest("form")!);
  await waitFor(() =>
    assert.ok(view.getByText(/kafka trigger is not available on this install/)),
  );
  assert.equal(calls.find((call) => call.method === "POST"), undefined);
});
test("a schedule trigger on Kubernetes still reaches the API", async () => {
  setup({
    "/api/v1/functions": {
      configured: true,
      runtime: "kubernetes",
      triggers: ["http", "async", "cron"],
      items: [],
    },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/functions": { name: "nightly" },
  });
  const view = app("functions");
  await waitFor(() =>
    assert.equal(
      (view.getByRole("button", { name: "Deploy function" }) as HTMLButtonElement)
        .disabled,
      false,
    ),
  );
  fireEvent.click(view.getByRole("button", { name: "Deploy function" }));
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "nightly" } });
  fireEvent.change(view.getByLabelText("OCI image"), {
    target: { value: "registry.example/nightly:1" },
  });
  fireEvent.change(view.getByLabelText(/^Trigger/), { target: { value: "cron" } });
  fireEvent.change(view.getByLabelText(/Cron expression or Kafka topic/), {
    target: { value: "0 3 * * *" },
  });
  fireEvent.submit(view.getByLabelText("OCI image").closest("form")!);
  await waitFor(() => assert.ok(calls.find((call) => call.method === "POST")));
  assert.deepEqual(calls.find((call) => call.method === "POST")!.body.annotations, {
    "io.kionga.invocation": "sync",
    topic: "cron-function",
    schedule: "0 3 * * *",
  });
});
test("a gateway that reports no triggers gets only http and async", () => {
  assert.deepEqual(
    functionTriggerOptions({ configured: true }).map((item: any) => [
      item.value,
      Boolean(item.disabled),
    ]),
    [
      ["http", false],
      ["async", false],
      ["cron", true],
      ["kafka", true],
    ],
  );
});
test("read-only identity cannot deploy or invoke functions", async () => {
  setup({
    "/api/v1/functions": {
      configured: true,
      items: [
        {
          name: "score",
          project_id: "p1",
          image: "score:1",
          status: "deployed",
          replicas: 1,
        },
      ],
    },
    "/api/v1/project-options": { items: [] },
  });
  const view = app("functions", {
    identity: { ...identity, roles: ["viewer"], permissions: {} },
  });
  await waitFor(() => assert.ok(view.getByText("score")));
  assert.equal(
    (view.getByRole("button", { name: "Deploy function" }) as HTMLButtonElement)
      .disabled,
    true,
  );
  assert.equal(
    (view.getByRole("button", { name: "Invoke" }) as HTMLButtonElement)
      .disabled,
    true,
  );
});
test("pipeline submission remains disabled when preflight rejects the run", async () => {
  setup({
    "/api/v1/pipelines/runs": [],
    "/api/v1/pipelines/definitions": { items: [] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/pipelines/preflight": {
      allowed: false,
      checks: [{ status: "fail", message: "Project capacity exceeded" }],
      fields: [{field: "parameters.window", default: "daily", effective: "weekly", overridden: true, locked: false, reason: "Parameter override is permitted"}],
      policy_decision: "pipeline:OverrideParameters=allow",
    },
  });
  const view = app("pipelines");
  fireEvent.click(view.getByRole("button", { name: "Run pipeline" }));
  fireEvent.change(view.getByLabelText("Run name"), {
    target: { value: "Capacity test" },
  });
  fireEvent.click(view.getByRole("button", { name: "Check run" }));
  await waitFor(() => assert.ok(view.getByText("Project capacity exceeded")));
  assert.ok(view.getByRole("region", {name: "Effective run fields"}));
  assert.ok(view.getByText("parameters.window"));
  assert.ok(view.getByText("weekly"));
  assert.ok(view.getByText("Parameter override is permitted"));
  assert.ok(view.getByText("pipeline:OverrideParameters=allow"));
  assert.equal(
    (view.getByRole("button", { name: "Submit run" }) as HTMLButtonElement)
      .disabled,
    true,
  );
  assert.equal(
    calls.some((call) => call.path === "/api/v1/pipelines/submit"),
    false,
  );
  assert.equal(
    calls.find((call) => call.path === "/api/v1/pipelines/preflight")!.body
      .name,
    "Capacity test",
  );
});
test("Hub token is cleared before the account request and is never persisted in browser storage", async () => {
  let finish!: (value: unknown) => void;
  setup(
    {
      "/api/v1/settings/tokens": { items: [] },
      "/api/v1/settings/huggingface": { configured: true, connected: false },
      "/api/v1/workspaces": { items: [] },
      "PUT /api/v1/settings/huggingface": () =>
        new Promise((resolve) => {
          finish = resolve;
        }),
    },
    "http://localhost/console/settings",
  );
  const view = app("settings");
  await waitFor(() =>
    assert.equal(
      (
        view.getByRole("button", {
          name: "Connect account",
        }) as HTMLButtonElement
      ).disabled,
      false,
    ),
  );
  fireEvent.change(view.getByLabelText("Access token"), {
    target: { value: "hf_private_token" },
  });
  fireEvent.submit(view.getByLabelText("Access token").closest("form")!);
  await waitFor(() => assert.ok(finish));
  assert.equal(
    (view.getByLabelText("Access token") as HTMLInputElement).value,
    "",
  );
  assert.equal(
    JSON.stringify({ ...localStorage }).includes("hf_private_token"),
    false,
  );
  assert.equal(
    calls.find((call) => call.method === "PUT")!.body.token,
    "hf_private_token",
  );
  finish({ connected: true, username: "test" });
});

test("policy editor preserves UTC condition semantics across form and JSON modes", async () => {
  setup(
    {
      "/api/v1/admin/users": { items: [] },
      "/api/v1/admin/access-requests": { items: [] },
      "/api/v1/admin/resource-profiles": { items: [] },
      "/api/v1/admin/iam/groups": { items: [] },
      "/api/v1/admin/iam/policies": { items: [] },
      "/api/v1/admin/iam/attachments": { items: [] },
      "/api/v1/iam/catalog": { actions: [], profiles: [] },
      "POST /api/v1/admin/iam/policies": { id: "office-hours", version: 1 },
    },
    "http://localhost/console/access?tab=policies",
  );
  const view = app("access");
  await waitFor(() =>
    assert.ok(view.getByRole("button", { name: "New policy" })),
  );
  fireEvent.click(view.getByRole("button", { name: "New policy" }));
  fireEvent.change(view.getByLabelText("Policy ID"), {
    target: { value: "office-hours" },
  });
  fireEvent.change(view.getByLabelText(/^Name/), {
    target: { value: "Office hours" },
  });
  fireEvent.click(view.getByRole("button", { name: "Add statement" }));
  fireEvent.change(view.getByLabelText(/Actions/), {
    target: { value: "pipeline:Run" },
  });
  fireEvent.change(view.getByLabelText(/Resources/), {
    target: { value: "kionga:project/p1/pipeline/*" },
  });
  fireEvent.click(view.getByText("Conditions"));
  fireEvent.change(view.getByLabelText("UTC start hour"), {
    target: { value: "9" },
  });
  fireEvent.change(view.getByLabelText("UTC end hour"), {
    target: { value: "17" },
  });
  fireEvent.click(view.getByRole("button", { name: "JSON" }));
  const draft = JSON.parse(
    (view.getByLabelText("Policy JSON") as HTMLTextAreaElement).value,
  );
  assert.deepEqual(draft.statements[0].conditions.utc_hours, {
    start: 9,
    end: 17,
  });
  fireEvent.click(view.getByRole("button", { name: "Form" }));
  fireEvent.submit(view.getByLabelText("Policy ID").closest("form")!);
  await waitFor(() =>
    assert.ok(
      calls.find(
        (call) =>
          call.path === "/api/v1/admin/iam/policies" && call.method === "POST",
      ),
    ),
  );
  const body = calls.find(
    (call) =>
      call.path === "/api/v1/admin/iam/policies" && call.method === "POST",
  )!.body;
  assert.equal(body.id, "office-hours");
  assert.deepEqual(body.statements[0].actions, ["pipeline:Run"]);
  assert.deepEqual(body.statements[0].conditions, {
    utc_hours: { start: 9, end: 17 },
  });
});

test("project deep links preserve the resource and scaffold sends only server-approved workspace options", async () => {
  const project = {
    id: "p1",
    name: "Churn project",
    namespace: "churn",
    template: "production-ml",
    template_version: "1.0.0",
    scaffold_command:
      "kionga scaffold churn --template production-ml --framework xgboost --accelerator cpu --profile team",
  };
  const plan = {
    project_id: "p1",
    workspace: "workbench",
    working_dir: "/workspace/projects",
    output_dir: "/workspace/projects/churn",
    command: project.scaffold_command,
    argv: project.scaffold_command.split(" "),
    available: true,
  };
  setup(
    {
      "/api/v1/projects": [project],
      "/api/v1/projects/p1": project,
      "/api/v1/project-templates": { items: [] },
      "/api/v1/workspaces": {
        items: [{ id: "workbench", available: true, name: "JupyterLab" }],
      },
      "/api/v1/projects/p1/scaffold-jobs": { items: [] },
      "/api/v1/projects/p1/scaffold-plan": plan,
      "POST /api/v1/projects/p1/scaffold-jobs": {
        id: "scf-1",
        project_id: "p1",
        workspace: "workbench",
        status: "succeeded",
        files: ["main.py"],
        output_dir: plan.output_dir,
      },
    },
    "http://localhost/console/projects?resource=p1",
  );
  const navigate: { view: string; resource?: string }[] = [];
  const view = render(
    <OperationsView
      view="projects"
      identity={{
        ...identity,
        permissions: { projects_write: true, git_write: true },
      }}
      project=""
      resource="p1"
      onNavigate={(view, resource) => navigate.push({ view, resource })}
    />,
  );
  await waitFor(() =>
    assert.ok(view.getByRole("heading", { name: "Churn project" })),
  );
  assert.equal(
    view.getByRole("link", { name: "Open JupyterLab" }).getAttribute("href"),
    "/workspace?tool=workbench&project=p1",
  );
  assert.equal(
    view.getByRole("link", { name: "Pipelines" }).getAttribute("href"),
    "/console/pipelines?project=p1",
  );
  fireEvent.click(view.getByRole("button", { name: "Run in workspace" }));
  await waitFor(() =>
    assert.ok(view.getByRole("heading", { name: "Run scaffold in workspace" })),
  );
  assert.ok(view.getAllByText(project.scaffold_command).length >= 1);
  fireEvent.click(view.getByRole("button", { name: "Run command" }));
  await waitFor(() =>
    assert.ok(
      calls.find(
        (call) =>
          call.method === "POST" && call.path.endsWith("/scaffold-jobs"),
      ),
    ),
  );
  const body = calls.find(
    (call) => call.method === "POST" && call.path.endsWith("/scaffold-jobs"),
  )!.body;
  assert.deepEqual(body, { options: { workspace: "workbench" } });
  assert.equal("command" in body, false);
  assert.equal("argv" in body, false);
  await waitFor(() => assert.ok(view.getByText("main.py")));
  fireEvent.click(view.getByRole("button", { name: "All projects" }));
  assert.deepEqual(navigate.at(-1), { view: "projects", resource: "" });
});

test("an imported Hugging Face model says why it has no Deploy action", async () => {
  setup({
    "/api/v1/models": { items: [
      { id: "m1", project_id: "p1", name: "Imported", version: "abc", artifact_uri: "hf://org/repo@abc" },
      { id: "m2", project_id: "p1", name: "Trained", version: "1", artifact_uri: "models:/churn/1" },
    ] },
    "/api/v1/project-options": { items: [] },
  }, "http://localhost/console/models");
  const view = app("models", { identity: appWriter });
  await waitFor(() => assert.ok(view.getByText(/loads MLflow models, not Hugging\s+Face repositories/)));
  const deploy = (name: string) => within(view.getAllByRole("row").find((item) => item.textContent?.includes(name))!).queryByRole("button", { name: "Deploy" });
  assert.equal(deploy("Imported"), null);
  assert.ok(deploy("Trained"));
});

test("setup steps match the runtime, and only administrators and operators see them", async () => {
  const compose = render(<SetupGuide runtime="compose" />);
  assert.ok(compose.getByText("make local-start"));
  assert.match(compose.container.textContent || "", /Prefect, also select Use for new operations/);
  compose.unmount();
  const kubernetes = render(<SetupGuide runtime="kubernetes" />);
  assert.equal(kubernetes.queryByText(/make /), null);
  assert.ok(kubernetes.getByText(/Helm chart/));
  assert.match(kubernetes.container.textContent || "", /Prefect, also select Use for new operations/);
  kubernetes.unmount();
  // A gateway that does not report its runtime gets no guess.
  const unknown = render(<SetupGuide />);
  assert.equal(unknown.container.textContent, "");
  unknown.unmount();
  for (const role of ["admin", "operator", "engineer"]) {
    setup({
      "/api/v1/components": { items: [] },
      "/api/v1/connections": { items: [] },
      "/api/v1/onboarding/readiness": { percent: 20, ready: false, runtime: "compose", items: [{ key: "prefect", label: "Connect Prefect", status: "unhealthy", description: "" }] },
      "/api/v1/observability/log-export": {},
      "/api/v1/admin/feature-stores": { items: [] },
      "/api/v1/admin/storage-connections": { items: [] },
      "/api/v1/admin/feature-store-providers": { items: [] },
    });
    const view = app("platform", { identity: { ...identity, roles: [role] } });
    await waitFor(() => assert.ok(view.getByText("unhealthy")));
    assert.equal(!!view.queryByText("Start the missing services"), role !== "engineer");
    view.unmount();
  }
});

test("the connection form suggests addresses only for services that have a known one", () => {
  assert.match(addressHelp("prefect"), /prefect-server:4200\/api.*localhost:4200\/api/);
  assert.match(addressHelp("mlflow"), /mlflow:5000.*localhost:15000/);
  assert.doesNotMatch(addressHelp("s3"), /http/);
  const view = render(<InfrastructureConnectionDialog onClose={() => {}} onSaved={() => {}} />);
  const address = view.getByRole("textbox", { name: "Service address", hidden: true });
  const described = () => document.getElementById(address.getAttribute("aria-describedby")!)!.textContent;
  for (const type of ["prefect", "s3", "mlflow"]) {
    fireEvent.change(view.getByLabelText("Service"), { target: { value: type } });
    assert.equal(described(), addressHelp(type));
  }
});

test("the seeded sample run is never shown as a success", async () => {
  const sample = { id: "run-demo", name: "training-pipeline", project_id: "p1", status: "succeeded", trigger: "sample", progress: 100, steps: ["prepare", "train"].map((name) => ({ name, status: "succeeded", progress: 100, attempt: 1, started_at: "2026-12-27T00:00:00Z" })) };
  const real = { ...sample, id: "run-1", name: "real run", trigger: "manual" };
  setup({
    "/api/v1/pipelines/runs": [sample, real],
    "/api/v1/pipelines/definitions": { items: [] },
    "/api/v1/project-options": { items: [] },
    "/api/v1/pipelines/runs/run-demo": sample,
  });
  const view = app("pipelines", { resource: "run-demo" });
  await waitFor(() => assert.match(view.getByRole("note").textContent || "", /sample record[^]*Nothing was executed/));
  const row = (name: string) => view.getAllByRole("row", { hidden: true }).find((item) => item.textContent?.includes(name))!;
  assert.match(row("training-pipeline").textContent || "", /Sample/);
  assert.doesNotMatch(row("training-pipeline").textContent || "", /succeeded|100/i);
  const detail = view.getByRole("dialog", { hidden: true });
  assert.match(detail.textContent || "", /prepare[^]*train/);
  assert.doesNotMatch(detail.textContent || "", /succeeded|100/i);
  fireEvent.click(within(detail).getAllByRole("button", { name: "Inspect node", hidden: true })[0]);
  assert.doesNotMatch(detail.textContent || "", /succeeded|100/i);
  assert.match(row("real run").textContent || "", /succeeded/i);
});

test("the built-in training pipeline offers no inputs that it would ignore", async () => {
  setup({
    "/api/v1/pipelines/runs": [],
    "/api/v1/pipelines/definitions": { items: [{ id: "d1", name: "Own flow", version: "1", project_id: "p1", jobs: [], overridable: { parallelism: true } }] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/pipelines/preflight": { allowed: true, checks: [] },
  });
  const view = app("pipelines");
  fireEvent.click(view.getByRole("button", { name: "Run pipeline" }));
  assert.match(view.getByRole("note").textContent || "", /sample data.*does not\s+read your project datasets/);
  assert.equal(view.queryByText("Parameters JSON"), null);
  assert.equal(view.queryByText("Additional permitted overrides"), null);
  fireEvent.change(view.getByLabelText("Run name"), { target: { value: "Sample" } });
  fireEvent.click(view.getByRole("button", { name: "Check run" }));
  await waitFor(() => assert.ok(calls.some((call) => call.path === "/api/v1/pipelines/preflight")));
  const sent = calls.find((call) => call.path === "/api/v1/pipelines/preflight")!.body;
  assert.deepEqual(Object.keys(sent).sort(), ["name", "project_id"]);
  // A flow of your own keeps both inputs.
  await waitFor(() => assert.ok(view.getByRole("option", { name: "Own flow v1" })));
  fireEvent.change(view.getByLabelText("Flow definition"), { target: { value: "d1" } });
  await waitFor(() => assert.ok(view.getByText("Parameters JSON")));
  assert.ok(view.getByText("Additional permitted overrides"));
  assert.equal(view.queryByRole("note"), null);
});

test("a rerun starts with the parameters of the run that it continues", async () => {
  const jobs = [{ name: "extract" }, { name: "train", depends_on: ["extract"] }];
  const flow = (id: string, more: object) => ({ id, name: id, version: "1", project_id: "p1", jobs, overridable: { nodes: true, parameters: ["day", "size", "tag", "note"] }, ...more });
  const run = (id: string, parameters?: object) => ({
    id, name: id, definition_id: id, project_id: "p1", status: "failed", parameters, created_at: "2026-12-28T09:00:00Z", updated_at: "2026-12-28T09:05:00Z",
    steps: [{ name: "extract", status: "succeeded" }, { name: "train", status: "failed", depends_on: ["extract"] }],
  });
  const runs = [run("declared", { day: "monday", size: 9, tag: "7", note: "", region: "north" }), run("open", { any: 1 }), run("older")];
  const definitions = [flow("declared", { parameters: { day: "monday", size: 7, tag: "x", note: "y", region: "south" } }), flow("open", {}), flow("older", { parameters: { day: "monday" } })];
  setup({
    "/api/v1/pipelines/runs": { items: runs },
    "/api/v1/pipelines/definitions": { items: definitions },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    ...Object.fromEntries(runs.map((item) => [`/api/v1/pipelines/runs/${item.id}`, item])),
    "POST /api/v1/pipelines/preflight": { allowed: true, checks: [{ status: "pass", message: "Capacity available" }] },
  });
  const asked = async (id: string) => {
    const view = app("pipelines", { resource: id });
    fireEvent.click(await view.findByRole("button", { name: "Rerun from failure" }));
    fireEvent.click(await view.findByRole("button", { name: "Check run" }));
    await view.findByText("Capacity available");
    const body = calls.filter((call) => call.path === "/api/v1/pipelines/preflight").at(-1)!.body;
    view.unmount();
    return body;
  };
  const declared = await asked("declared");
  // region cannot be changed for one run, and day is the default.
  assert.deepEqual(declared.overrides, { parameters: { size: 9, tag: "7", note: "" }, rerun_from_run_id: "declared" });
  assert.deepEqual((await asked("open")).parameters, { any: 1 });
  assert.deepEqual((await asked("older")).overrides, { rerun_from_run_id: "older" });
});

test("successful preflight is invalidated when run inputs change", async () => {
  setup({
    "/api/v1/pipelines/runs": [],
    "/api/v1/pipelines/definitions": { items: [] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    "POST /api/v1/pipelines/preflight": {
      allowed: true,
      checks: [{ status: "pass", message: "Capacity available" }],
    },
  });
  const view = app("pipelines");
  fireEvent.click(view.getByRole("button", { name: "Run pipeline" }));
  fireEvent.change(view.getByLabelText("Run name"), {
    target: { value: "Checked run" },
  });
  fireEvent.click(view.getByRole("button", { name: "Check run" }));
  await waitFor(() =>
    assert.equal(
      (view.getByRole("button", { name: "Submit run" }) as HTMLButtonElement)
        .disabled,
      false,
    ),
  );
  fireEvent.change(view.getByLabelText("Run name"), {
    target: { value: "Changed run" },
  });
  assert.equal(
    (view.getByRole("button", { name: "Submit run" }) as HTMLButtonElement)
      .disabled,
    true,
  );
  assert.equal(
    calls.some((call) => call.path === "/api/v1/pipelines/submit"),
    false,
  );
});

test("access simulator uses catalog actions and shows the deciding policy without changing grants", async () => {
  const explain =
    "/api/v1/iam/explain?" +
    new URLSearchParams({
      action: "pipeline:Run",
      resource: "kionga:project/p1/pipeline/train",
      principal: "alice",
      ip: "10.0.0.5",
      resource_profile: "starter",
    });
  setup(
    {
      "/api/v1/admin/users": { items: [] },
      "/api/v1/admin/access-requests": { items: [] },
      "/api/v1/admin/resource-profiles": { items: [] },
      "/api/v1/admin/iam/groups": { items: [] },
      "/api/v1/admin/iam/policies": { items: [] },
      "/api/v1/admin/iam/attachments": { items: [] },
      "/api/v1/iam/catalog": {
        actions: [{ action: "pipeline:Run" }],
        profiles: ["starter"],
      },
      [explain]: {
        principal: { subject: "alice", roles: ["user"], groups: ["analysts"] },
        decision: {
          allowed: false,
          policy_id: "business-hours",
          sid: "OfficeHours",
          reason: "Request is outside the allowed UTC window",
        },
      },
      "/api/v1/iam/effective?principal=alice": {
        policies: [
          {
            source: "group:analysts",
            policy: {
              id: "business-hours",
              name: "Business hours",
              version: 2,
              statements: [],
            },
          },
        ],
      },
    },
    "http://localhost/console/access?tab=simulator",
  );
  const view = app("access");
  await waitFor(() =>
    assert.ok(view.getByRole("option", { name: "pipeline:Run" })),
  );
  fireEvent.change(view.getByLabelText("Resource"), {
    target: { value: "kionga:project/p1/pipeline/train" },
  });
  fireEvent.change(view.getByLabelText(/Account subject/), {
    target: { value: "alice" },
  });
  fireEvent.change(view.getByLabelText("Source IP address"), {
    target: { value: "10.0.0.5" },
  });
  fireEvent.change(view.getByLabelText("Resource profile"), {
    target: { value: "starter" },
  });
  fireEvent.click(view.getByRole("button", { name: "Explain access" }));
  await waitFor(() => assert.ok(view.getByText("Denied")));
  assert.match(view.container.textContent || "", /business-hours/);
  assert.match(view.container.textContent || "", /OfficeHours/);
  assert.match(view.container.textContent || "", /Business hours/);
  assert.equal(
    calls.some((call) => call.method !== "GET"),
    false,
  );
});


test("model resource deep links open the registered model and clear the resource on close", async () => {
  setup({
    "/api/v1/models": [{id: "model-1", project_id: "p1", name: "Classifier", version: "2", stage: "staging"}],
    "/api/v1/project-options": {items: [{id: "p1", name: "Project one"}]},
  });
  const navigations: string[][] = [];
  const view = app("models", {resource: "model-1", onNavigate: (...args: string[]) => navigations.push(args)});
  await waitFor(() => assert.ok(view.getByRole("dialog", {name: "Classifier v2"})));
  fireEvent.click(view.getByRole("button", {name: "Close Classifier v2"}));
  assert.deepEqual(navigations.at(-1), ["models", ""]);
});

test("schedule changes refresh revision history while retaining the open definition", async () => {
  let revision = 1;
  const definition = {id: "flow-1", project_id: "p1", name: "Daily training", jobs: [], triggers: [{type: "schedule", cron: "30 2 * * *", timezone: "Africa/Nairobi", paused: false}]};
  setup({
    "/api/v1/pipelines/runs": [],
    "/api/v1/pipelines/definitions": [definition],
    "/api/v1/project-options": {items: [{id: "p1", name: "Project one"}]},
    "/api/v1/pipelines/definitions/flow-1/revisions": () => ({items: Array.from({length: revision}, (_, index) => ({revision: index + 1, message: `Revision ${index + 1}`}))}),
    "POST /api/v1/pipelines/definitions/flow-1/triggers/0/pause": () => { revision += 1; return {...definition, triggers: [{...definition.triggers[0], paused: true}]}; },
  });
  const view = app("pipelines");
  await waitFor(() => assert.ok(view.getByRole("button", {name: "Details"})));
  fireEvent.click(view.getByRole("button", {name: "Details"}));
  await waitFor(() => assert.ok(view.getByText("Revision 1")));
  fireEvent.click(view.getByRole("button", {name: "Pause"}));
  await waitFor(() => assert.ok(view.getByText("Revision 2")));
  assert.ok(view.getByRole("dialog", {name: "Daily training"}));
  assert.ok(view.getByRole("button", {name: "Resume"}));
});

const appWriter = { ...identity, permissions: { applications_write: true, models_write: true, connections_write: true } };
const ordinary = { ...identity, roles: ["user"], permissions: { applications_write: true } };
test("applications show the not-configured state with enablement steps on Compose", async () => {
  setup({
    "/api/v1/applications": { __status: 409, body: { error: "not_configured", message: "Applications run only on Kubernetes. This install runs on Compose.", steps: ["Install Kionga on Kubernetes with the Helm chart.", "Set applications.baseDomain."] } },
    "/api/v1/project-options": { items: [] },
  }, "http://localhost/console/applications");
  const view = app("applications", { identity: appWriter });
  await waitFor(() => view.getByRole("heading", { name: "Applications are not enabled on this install" }));
  assert.ok(view.getByText(/runs on Compose/));
  assert.equal(view.getAllByRole("listitem").length, 2);
  assert.equal(view.queryByRole("button", { name: "Deploy application" }), null);
  cleanup();
  const user = app("applications", { identity: { ...ordinary, services: ["applications"] } });
  await user.findByText("Ask an administrator to set this up.");
  assert.ok(user.getByText(/runs on Compose/));
  assert.equal(user.queryAllByRole("listitem").length, 0);
});

test("applications list status, address and replicas, and create maps the form to the API", async () => {
  setup({
    "/api/v1/applications": { configured: true, base_domain: "apps.example.com", items: [{ name: "billing", project_id: "p1", status: "ready", url: "https://billing.apps.example.com", ready_replicas: 2, replicas: { min: 0, max: 4 }, scaling: { metric: "requests", target: 50 } }] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Payments" }] },
    "POST /api/v1/applications": { name: "docs-site", status: "pending" },
  }, "http://localhost/console/applications");
  const navigations: string[][] = [];
  const view = app("applications", { identity: appWriter, onNavigate: (...args: string[]) => navigations.push(args) });
  await waitFor(() => view.getByRole("link", { name: "billing.apps.example.com" }));
  assert.equal(view.getByRole("link", { name: "billing.apps.example.com" }).getAttribute("href"), "https://billing.apps.example.com");
  assert.ok(view.getByText("2 ready (0–4)"));
  assert.ok(view.getByText("50 requests"));
  fireEvent.click(view.getByRole("button", { name: "Deploy application" }));
  fireEvent.change(view.getByLabelText(/^Source/), { target: { value: "git" } });
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "docs-site" } });
  fireEvent.change(view.getByLabelText(/^Git repository/), { target: { value: "https://github.com/acme/docs.git" } });
  fireEvent.change(view.getByLabelText(/^Minimum replicas/), { target: { value: "0" } });
  fireEvent.change(view.getByLabelText(/^Secrets/), { target: { value: "docs-db, docs-api" } });
  fireEvent.click(view.getAllByRole("button", { name: "Deploy application" }).at(-1)!);
  await waitFor(() => assert.ok(calls.some((call) => call.method === "POST")));
  const body = calls.find((call) => call.method === "POST")!.body;
  assert.deepEqual(body, {
    name: "docs-site", project_id: "p1", port: 8080, env: {}, secret_refs: ["docs-db", "docs-api"],
    resources: { cpu: "250m", memory: "256Mi" }, replicas: { min: 0, max: 3 }, scaling: { metric: "requests", target: 100 },
    health_path: "/", visibility: "sso", source: { git: "https://github.com/acme/docs.git", ref: "main", dockerfile: "Dockerfile" },
  });
  assert.equal("image" in body, false);
  await waitFor(() => assert.deepEqual(navigations.at(-1), ["applications", "docs-site"]));
});

test("application create sends the numeric user only when one is entered", async () => {
  setup({
    "/api/v1/applications": { configured: true, base_domain: "apps.example.com", items: [] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Payments" }] },
    "POST /api/v1/applications": { name: "legacy", status: "pending" },
  }, "http://localhost/console/applications");
  const view = app("applications", { identity: appWriter, onNavigate: () => {} });
  await waitFor(() => view.getByRole("button", { name: "Deploy application" }));
  fireEvent.click(view.getByRole("button", { name: "Deploy application" }));
  const user = view.getByLabelText(/^Run as user ID/) as HTMLInputElement;
  assert.equal(user.value, "");
  assert.ok(view.getByText(/Needed when the image runs as root or names its user/));
  fireEvent.change(view.getByLabelText(/^Name/), { target: { value: "legacy" } });
  fireEvent.change(view.getByLabelText(/^OCI image/), { target: { value: "ghcr.io/acme/legacy:1" } });
  fireEvent.change(user, { target: { value: "1000" } });
  fireEvent.click(view.getAllByRole("button", { name: "Deploy application" }).at(-1)!);
  await waitFor(() => assert.ok(calls.some((call) => call.method === "POST")));
  const body = calls.find((call) => call.method === "POST")!.body;
  assert.equal(body.run_as_user, 1000);
  assert.equal(body.image, "ghcr.io/acme/legacy:1");
});

test("application edit loads the configuration and replaces it with the numeric user", async () => {
  const billing = {
    name: "billing", project_id: "p1", status: "failed", image: "ghcr.io/acme/billing:1.4", port: 3000, health_path: "/healthz", visibility: "public",
    message: "The pods cannot start: image ghcr.io/acme/billing:1.4 runs as root, which is not allowed. Set a numeric non-root user (runAsUser, for example 1000) or rebuild the image with a numeric non-root USER.",
    env: { LOG_LEVEL: "info" }, secret_refs: ["billing-db"], resources: { cpu: "500m", memory: "512Mi" }, replicas: { min: 0, max: 4 }, scaling: { metric: "requests", target: 50 },
    conditions: [{ type: "Ready", status: "False", reason: "ImageRunsAsRoot", message: "The pods cannot start" }],
  };
  setup({
    "/api/v1/applications": { configured: true, items: [billing] },
    "/api/v1/project-options": { items: [] },
    "/api/v1/applications/billing": billing,
    "/api/v1/applications/billing/logs?tail=200": { items: [] },
    "/api/v1/applications/billing/events": { items: [] },
    "PUT /api/v1/applications/billing": { ...billing, status: "pending", run_as_user: 1000 },
  }, "http://localhost/console/applications?resource=billing");
  const view = app("applications", { identity: appWriter, resource: "billing" });
  await waitFor(() => view.getByText(/runs as root, which is not allowed/));
  assert.ok(view.getByText("ImageRunsAsRoot"));
  await waitFor(() => assert.equal((view.getByRole("button", { name: "Edit" }) as HTMLButtonElement).disabled, false));
  fireEvent.click(view.getByRole("button", { name: "Edit" }));
  assert.equal((view.getByLabelText(/^Name/) as HTMLInputElement).readOnly, true);
  assert.equal((view.getByLabelText(/^OCI image/) as HTMLInputElement).value, "ghcr.io/acme/billing:1.4");
  assert.equal((view.getByLabelText(/^Run as user ID/) as HTMLInputElement).value, "");
  fireEvent.change(view.getByLabelText(/^Run as user ID/), { target: { value: "1000" } });
  fireEvent.click(view.getByRole("button", { name: "Save and roll out" }));
  await waitFor(() => assert.ok(calls.some((call) => call.method === "PUT")));
  assert.deepEqual(calls.find((call) => call.method === "PUT")!.body, {
    name: "billing", project_id: "p1", port: 3000, env: { LOG_LEVEL: "info" }, secret_refs: ["billing-db"],
    resources: { cpu: "500m", memory: "512Mi" }, replicas: { min: 0, max: 4 }, scaling: { metric: "requests", target: 50 },
    health_path: "/healthz", visibility: "public", run_as_user: 1000, image: "ghcr.io/acme/billing:1.4",
  });
  await waitFor(() => assert.equal(view.queryByRole("button", { name: "Save and roll out" }), null));
});

test("application form refuses root and other bad user IDs instead of clearing the user", async () => {
  for (const bad of ["0", "-5", "1.5", "abc", "2147483648"])
    assert.throws(() => applicationRequest({ name: "a", run_as_user: bad }), /whole number from 1 to 2147483647/, bad);
  assert.equal("run_as_user" in applicationRequest({ name: "a", run_as_user: "" }), false);
  assert.equal("run_as_user" in applicationRequest({ name: "a" }), false);
  assert.equal(applicationRequest({ name: "a", run_as_user: " 1000 " }).run_as_user, 1000);
  assert.equal(applicationRequest({ name: "a", run_as_user: 2147483647 }).run_as_user, 2147483647);

  const billing = { name: "billing", project_id: "p1", status: "ready", image: "ghcr.io/acme/billing:1.4", port: 3000, run_as_user: 1000, replicas: { min: 1, max: 1 }, scaling: { metric: "requests", target: 100 } };
  setup({
    "/api/v1/applications": { configured: true, items: [billing] },
    "/api/v1/project-options": { items: [] },
    "/api/v1/applications/billing": billing,
    "/api/v1/applications/billing/logs?tail=200": { items: [] },
    "/api/v1/applications/billing/events": { items: [] },
  }, "http://localhost/console/applications?resource=billing");
  const view = app("applications", { identity: appWriter, resource: "billing" });
  await waitFor(() => assert.equal((view.getByRole("button", { name: "Edit" }) as HTMLButtonElement).disabled, false));
  fireEvent.click(view.getByRole("button", { name: "Edit" }));
  assert.equal((view.getByLabelText(/^Run as user ID/) as HTMLInputElement).value, "1000");
  fireEvent.change(view.getByLabelText(/^Run as user ID/), { target: { value: "0" } });
  fireEvent.click(view.getByRole("button", { name: "Save and roll out" }));
  await waitFor(() => view.getByText(/Root \(0\) is never allowed\.$/));
  assert.equal(calls.some((call) => call.method === "PUT"), false);
});

test("application form values round-trip a git source and an existing user", () => {
  const values = applicationFormValues({
    name: "docs", project_id: "p1", port: 8080, health_path: "/", visibility: "sso", run_as_user: 10001,
    source: { git: "https://github.com/acme/docs.git", ref: "main", context_dir: "site", dockerfile: "Dockerfile" },
    resources: { cpu: "250m", memory: "256Mi" }, replicas: { min: 1, max: 3 }, scaling: { metric: "cpu", target: 80 },
  });
  assert.equal(values.source_type, "git");
  assert.equal(values.run_as_user, 10001);
  assert.deepEqual(applicationRequest({ ...values, env: {} }), {
    name: "docs", project_id: "p1", port: 8080, env: {}, secret_refs: [],
    resources: { cpu: "250m", memory: "256Mi" }, replicas: { min: 1, max: 3 }, scaling: { metric: "cpu", target: 80 },
    health_path: "/", visibility: "sso", run_as_user: 10001,
    source: { git: "https://github.com/acme/docs.git", ref: "main", context_dir: "site", dockerfile: "Dockerfile" },
  });
});

test("application detail shows conditions, logs and events and redeploys", async () => {
  setup({
    "/api/v1/applications": { configured: true, items: [{ name: "billing", project_id: "p1", status: "ready" }] },
    "/api/v1/project-options": { items: [] },
    "/api/v1/applications/billing": { name: "billing", status: "failed", message: "image pull failed", url: "https://billing.apps.example.com", replicas: { min: 1, max: 3 }, conditions: [{ type: "Ready", status: "False", reason: "Failed", message: "image pull failed" }] },
    "/api/v1/applications/billing/logs?tail=200": { items: [{ pod: "billing-7d9-abcde", phase: "Running", lines: "listening on :3000\n" }] },
    "/api/v1/applications/billing/events": { items: [{ type: "Warning", reason: "BackOff", object: "Pod/billing-7d9-abcde", message: "Back-off pulling image", last_seen: "2026-11-19T10:00:00Z" }] },
    "POST /api/v1/applications/billing/redeploy": { name: "billing", status: "pending" },
  }, "http://localhost/console/applications?resource=billing");
  const view = app("applications", { identity: appWriter, resource: "billing" });
  await waitFor(() => view.getByText(/listening on :3000/));
  assert.ok(view.getAllByText("image pull failed").length >= 1);
  assert.ok(view.getByText("BackOff"));
  fireEvent.click(view.getAllByRole("button", { name: "Redeploy" }).at(-1)!);
  await waitFor(() => assert.ok(calls.some((call) => call.method === "POST" && call.path === "/api/v1/applications/billing/redeploy")));
});

for (const capability of [false, undefined]) {
  test(`model deployment warns about replacement without split support (${capability})`, async () => {
    setup({
      "/api/v1/models": { canary_split: capability, items: [
        { id: "m1", project_id: "p1", name: "Churn", version: "4", deployment_status: "serving", canary_weight: 20 },
      ] },
      "/api/v1/project-options": { items: [] },
      "POST /api/v1/models/m1/deploy": { id: "m1", deployment_status: "serving" },
    }, "http://localhost/console/models");
    const view = app("models", { identity: appWriter });
    await waitFor(() => view.getByText(capability === false ? /20% recorded only/ : /20% requested, routing unknown/));
    fireEvent.click(view.getByRole("button", { name: "Deploy" }));
    assert.ok(view.getByText(/replaces.*does not split traffic/i));
    assert.ok(view.getByText(capability === false ? /stops the previous server/ : /did not confirm canary support/));
    assert.equal(view.queryByLabelText(/^Canary weight/), null);
    fireEvent.click(view.getAllByRole("button", { name: "Deploy" }).at(-1)!);
    await waitFor(() => assert.deepEqual(calls.find((call) => call.method === "POST")?.body, { canary_weight: 0 }));
  });
}

test("Kubernetes model deploy asks for a canary weight and shows the deployment reason", async () => {
  setup({
    "/api/v1/models": { canary_split: true, items: [{ id: "m1", project_id: "p1", name: "Churn", version: "4", stage: "production", gate_status: "passed", deployment_status: "failed", deployment_message: "artifact not found", artifact_uri: "models:/churn/4" }] },
    "/api/v1/project-options": { items: [] },
    "POST /api/v1/models/m1/deploy": { id: "m1", deployment_status: "pending" },
  }, "http://localhost/console/models");
  const view = app("models", { identity: appWriter });
  await waitFor(() => view.getByText(/artifact not found/));
  fireEvent.click(view.getByRole("button", { name: "Deploy" }));
  fireEvent.change(view.getByLabelText(/^Canary weight/), { target: { value: "20" } });
  fireEvent.click(view.getAllByRole("button", { name: "Deploy" }).at(-1)!);
  await waitFor(() => assert.ok(calls.some((call) => call.method === "POST")));
  assert.deepEqual(calls.find((call) => call.method === "POST")!.body, { canary_weight: 20 });
});

function fact(dialog: HTMLElement, label: string) {
  const term = Array.from(dialog.querySelectorAll("dt")).find(
    (item) => item.textContent === label,
  );
  return term?.parentElement?.querySelector("dd")?.textContent;
}
const baseRun = { id: "run-1", project_id: "p1", name: "Nightly", status: "succeeded", progress: 100, steps: [] };
function openRun(run: Record<string, unknown>) {
  setup(
    {
      "/api/v1/pipelines/runs": [run],
      "/api/v1/pipelines/runs/run-1": run,
      "/api/v1/pipelines/definitions": { items: [] },
      "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
      "/api/v1/pipelines/runs/run-1/logs": { items: [] },
    },
    "http://localhost/console/pipelines",
  );
  return app("pipelines", { resource: "run-1" });
}

test("run dialog shows the signed-in owner as an email and a manual trigger", async () => {
  const view = openRun({ ...baseRun, owner_subject: "admin", trigger: "manual" });
  const dialog = await waitFor(() => view.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "admin@example.com"));
  assert.equal(fact(dialog, "trigger"), "Manual");
});

test("run dialog prefers the gateway's owner label over the subject", async () => {
  const view = openRun({ ...baseRun, owner_subject: "svc-trainer", owner_label: "trainer@example.com", trigger: "schedule" });
  let dialog = await waitFor(() => view.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "trainer@example.com"));
  cleanup();
  // A label equal to the subject (the caller may not see the email) shows as is.
  const hidden = openRun({ ...baseRun, owner_subject: "svc-trainer", owner_label: "svc-trainer", trigger: "schedule" });
  dialog = await waitFor(() => hidden.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "svc-trainer"));
  cleanup();
  // A blank label falls back to today's behaviour.
  const blank = openRun({ ...baseRun, owner_subject: "admin", owner_label: " ", trigger: "manual" });
  dialog = await waitFor(() => blank.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "admin@example.com"));
});

test("run dialog shows another owner's subject and a schedule or API trigger", async () => {
  const scheduled = openRun({ ...baseRun, owner_subject: "svc-trainer", trigger: "schedule" });
  let dialog = await waitFor(() => scheduled.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "svc-trainer"));
  assert.equal(fact(dialog, "trigger"), "Schedule");
  cleanup();
  const api = openRun({ ...baseRun, owner_subject: "svc-trainer", trigger: "api" });
  dialog = await waitFor(() => api.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "trigger"), "API"));
});

test("run dialog counts a run stored under the signed-in email as theirs", async () => {
  // Older gateways stored the submitter's token email as owner_subject and
  // send no owner_label.
  const view = openRun({ ...baseRun, owner_subject: "Admin@Example.com", trigger: "manual" });
  const dialog = await waitFor(() => view.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "admin@example.com"));
});

test("ownerLabel matches the owner by subject or email only", () => {
  const me = { subject: "u-1", email: "me@example.com" };
  assert.equal(ownerLabel("u-1", me), "me@example.com");
  assert.equal(ownerLabel("ME@example.com", me), "me@example.com");
  assert.equal(ownerLabel("other@example.com", me), "other@example.com");
  assert.equal(ownerLabel("u-2", me), "u-2");
  // Without an email on the identity nothing matches by email.
  assert.equal(ownerLabel("u-1", { subject: "u-1", email: "" }), "u-1");
  assert.equal(ownerLabel("", { subject: "", email: "" }), "Unknown");
  // The gateway's label wins.
  assert.equal(ownerLabel("u-1", me, "u-1"), "u-1");
});

test("run dialog shows Unknown for runs recorded without an owner or trigger", async () => {
  const view = openRun({ ...baseRun });
  const dialog = await waitFor(() => view.getByRole("dialog", { name: "Nightly" }));
  await waitFor(() => assert.equal(fact(dialog, "owner"), "Unknown"));
  assert.equal(fact(dialog, "trigger"), "Unknown");
});

test("a rerun from failure keeps its flow", async () => {
  // Without the flow, the form drops every override, including the run to reuse.
  const failed = { ...baseRun, status: "failed", definition_id: "f1", steps: [{ name: "extract", status: "failed" }] };
  setup(
    {
      "/api/v1/pipelines/runs": [failed],
      "/api/v1/pipelines/runs/run-1": failed,
      "/api/v1/pipelines/runs/run-1/logs": { items: [] },
      "/api/v1/pipelines/definitions": { items: [{ id: "f1", name: "Own flow", project_id: "p1", jobs: [{ name: "extract" }] }] },
      "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
      "POST /api/v1/pipelines/preflight": { allowed: true, checks: [] },
    },
    "http://localhost/console/pipelines",
  );
  const view = app("pipelines", { resource: "run-1" });
  fireEvent.click(await waitFor(() => view.getByRole("button", { name: "Rerun from failure" })));
  const form = await waitFor(() => view.getByRole("dialog", { name: "Run pipeline" }));
  const flow = [...form.querySelectorAll("label")].find((label) => label.textContent!.includes("Flow definition"))!;
  assert.equal(flow.querySelector<HTMLSelectElement | HTMLButtonElement>("select, button")!.disabled, true);
  assert.match(form.textContent!, /A rerun keeps its flow/);
  fireEvent.change(view.getByLabelText("Run name"), { target: { value: "again" } });
  fireEvent.click(view.getByRole("button", { name: "Check run" }));
  await waitFor(() => assert.ok(calls.some((call) => call.path === "/api/v1/pipelines/preflight")));
  const sent = calls.find((call) => call.path === "/api/v1/pipelines/preflight")!.body;
  assert.equal(sent.definition_id, "f1");
  assert.equal(sent.overrides.rerun_from_run_id, "run-1");
});

const engineRun = {
  ...baseRun,
  status: "queued",
  progress: 0,
  engine_run_id: "flow-1",
  execution_mode: "prefect",
  steps: [{ name: "validate-data", status: "pending" }],
};
const settle = (ms: number) => act(() => new Promise<void>((done) => setTimeout(done, ms)));
/** A busy machine may take long; a passing test does not wait for this. */
const patient = { timeout: 15000 };
/** Opens run-1 with answers that change per request, and a fast clock for the
 * page's own timers. */
function openChangingRun(answers: any[], logs: any[] = []) {
  let asked = 0;
  const next = () => {
    const answer = answers[Math.min(asked++, answers.length - 1)];
    return typeof answer === "function" ? answer() : answer;
  };
  setup(
    {
      "/api/v1/pipelines/runs": () => [engineRun],
      "/api/v1/pipelines/runs/run-1": next,
      "/api/v1/pipelines/definitions": { items: [] },
      "/api/v1/project-options": { items: [] },
    },
    "http://localhost/console/pipelines",
  );
  const fixtures = globalThis.fetch;
  globalThis.fetch = async (input, options) =>
    String(input).startsWith("/api/v1/logs?")
      ? new Response(JSON.stringify({ items: [...logs].reverse() }), { status: 200 })
      : fixtures(input, options);
  const real = globalThis.setTimeout;
  globalThis.setTimeout = ((run: () => void, ms = 0, ...rest: unknown[]) =>
    real(run, [2000, 5000, 10000].includes(ms) ? ms / 100 : ms, ...rest)) as typeof setTimeout;
  return {
    view: app("pipelines", { resource: "run-1" }),
    asked: () => asked,
    restore: () => {
      cleanup();
      globalThis.setTimeout = real;
    },
  };
}

test("an open run keeps refreshing after a failed refresh and shows why it ended", async () => {
  const reason = "The pipeline engine reported that this run failed. <b>boom</b>";
  const logs: any[] = [{ sequence: 1, message: "accepted", ts: "2026-12-01T00:00:00Z" }];
  const page = openChangingRun(
    [
      engineRun,
      { __status: 502, body: { message: "Bad gateway" } },
      () => {
        throw new Error("offline");
      },
      engineRun,
      {
        ...engineRun,
        status: "failed",
        ended_at: "2026-12-01T00:01:00Z",
        end_reason: reason,
        steps: [{ name: "validate-data", status: "skipped" }],
        logs: [
          { step: "", level: "info", message: "Run accepted by control plane" },
          { step: "", level: "error", message: "some other line" },
        ],
      },
    ],
    logs,
  );
  try {
    const dialog = await page.view.findByRole("dialog", { name: "Nightly" }, patient);
    await within(dialog).findByText("accepted", {}, patient);
    logs.push({ sequence: 2, message: "engine line", ts: "2026-12-01T00:00:01Z" });
    await within(dialog).findByText(reason, {}, patient);
    // The log inside the page follows along without being asked.
    await within(dialog).findByText("engine line", {}, patient);
    assert.equal(dialog.querySelector("b"), null);
    assert.notEqual(fact(dialog, "ended"), "Not recorded");
    // A finished run is not asked about again.
    const asked = page.asked();
    await settle(150);
    assert.equal(page.asked(), asked);
  } finally {
    page.restore();
  }
});

test("a run says when it ended, or that it has not", async () => {
  for (const [run, shown] of [
    [{ status: "queued" }, /^Not ended yet$/],
    [{ status: "running" }, /^Not ended yet$/],
    [{ status: "succeeded", ended_at: "2026-12-01T00:01:00Z" }, /2026/],
    // Runs from before the end was stored.
    [{ status: "failed" }, /^Not recorded$/],
  ] as const) {
    const page = openChangingRun([{ ...engineRun, ...run }]);
    try {
      const dialog = await page.view.findByRole("dialog", { name: "Nightly" }, patient);
      await waitFor(() => assert.match(fact(dialog, "ended") ?? "", shown, run.status), patient);
    } finally {
      page.restore();
    }
  }
});

test("the reason a run ended does not depend on its log lines", async () => {
  const ended = { ...engineRun, status: "cancelled", end_reason: "The run was cancelled in Kionga." };
  for (const logs of [undefined, [], [{ step: "", level: "warning", message: "a later warning" }]]) {
    const page = openChangingRun([{ ...ended, logs }]);
    try {
      const dialog = await page.view.findByRole("dialog", { name: "Nightly" }, patient);
      await within(dialog).findByText("The run was cancelled in Kionga.", {}, patient);
      assert.equal(within(dialog).queryByText("a later warning"), null);
    } finally {
      page.restore();
    }
  }
});

test("refreshing an open run keeps the page and the reader's log filter in place", async () => {
  const page = openChangingRun([engineRun]);
  try {
    const dialog = await page.view.findByRole("dialog", { name: "Nightly" }, patient);
    const search = (await within(dialog).findByLabelText("Search", {}, patient)) as HTMLInputElement;
    fireEvent.change(search, { target: { value: "epoch" } });
    const seen = page.asked();
    // The message is given because building one from the source takes seconds.
    await waitFor(() => assert.ok(page.asked() > seen + 2, "still waiting"), patient);
    assert.ok(search.isConnected);
    assert.equal(search.value, "epoch");
  } finally {
    page.restore();
  }
});

test("an open run disappears once access to it is refused", async () => {
  const page = openChangingRun([engineRun, { __status: 404, body: { message: "run not found" } }]);
  try {
    await page.view.findByText("run not found", {}, patient);
    assert.equal(page.view.queryByRole("button", { name: "Cancel run" }), null);
    const asked = page.asked();
    await settle(150);
    assert.equal(page.asked(), asked);
  } finally {
    page.restore();
  }
});

test("a run that has not started for a while says what to check", async () => {
  const at = Date.parse("2026-12-01T00:10:00Z");
  const waiting = { ...engineRun, created_at: "2026-12-01T00:05:00Z" };
  assert.match(slowStart(waiting, at), /5 minutes.*KIONGA_TOKEN/);
  assert.doesNotMatch(slowStart({ ...waiting, engine_run_id: "" }, at), /KIONGA_TOKEN/);
  assert.match(slowStart({ ...waiting, engine_run_id: "" }, at), /capacity/);
  assert.equal(slowStart({ ...waiting, created_at: "2026-12-01T00:09:30Z" }, at), "");
  // Minutes up to two hours, then whole hours.
  for (const [minutes, time] of [[1, "1 minute"], [119, "119 minutes"], [120, "2 hours"], [179, "2 hours"], [600, "10 hours"]] as const) {
    const created_at = new Date(at - minutes * 60_000).toISOString();
    assert.ok(slowStart({ ...waiting, created_at }, at).startsWith(`No step has started in ${time}. `), `${minutes} minutes`);
  }
  assert.equal(slowStart({ ...waiting, status: "running" }, at), "");
  assert.equal(slowStart({ ...waiting, created_at: undefined }, at), "");
  const page = openChangingRun([waiting]);
  try {
    await page.view.findByText(/No step has started in/, {}, patient);
  } finally {
    page.restore();
  }
});

test("run history labels the trigger and shows Unknown for old runs", async () => {
  setup(
    {
      "/api/v1/pipelines/runs": [
        { ...baseRun, id: "a", name: "Scheduled one", trigger: "schedule" },
        { ...baseRun, id: "b", name: "Old one" },
      ],
      "/api/v1/pipelines/definitions": { items: [] },
      "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
    },
    "http://localhost/console/pipelines",
  );
  const view = app("pipelines");
  await waitFor(() => assert.ok(view.getByText("Scheduled one")));
  const row = (name: string) => view.getByText(name).closest("tr")!;
  assert.ok(row("Scheduled one").textContent!.includes("Schedule"));
  assert.ok(row("Old one").textContent!.includes("Unknown"));
});

test("overview omits system health and platform actions for a restricted project user", async () => {
  setup({ "/api/v1/dashboard?project_id=p1": { projects: 1, missing_connections: ["Pipeline Engine"] } });
  const view = app("overview", { identity: { ...identity, roles: ["user"], services: ["overview"] } });
  await view.findByText("Pipeline training needs setup");
  assert.equal(view.queryByText("System health"), null);
  assert.equal(view.queryByText("Review connections"), null);
  assert.equal(calls.some(c => c.path.includes("/components/health")), false);
});

const failedPipelines = { projects: 1, pipeline_status: "unhealthy", missing_connections: ["Experiment Tracker", "Object Store"] };
test("overview offers the reusable agent starter only to accounts that can create agents", async () => {
  const fixtures = { "/api/v1/dashboard?project_id=p1": { projects: 1 }, "/api/v1/team-runs": { items: [] } };
  setup(fixtures);
  const opened: string[][] = [];
  const builder = { ...identity, permissions: { agents_write: true } };
  const view = app("overview", { identity: builder, onNavigate: (...target: string[]) => opened.push(target) });
  fireEvent.click(await view.findByRole("button", { name: "Create an agent" }));
  assert.deepEqual(opened, [["agent-definitions", "start"]]);
  cleanup();
  setup(fixtures);
  const reader = app("overview");
  await reader.findByText("Recent team runs");
  assert.equal(reader.queryAllByRole("button", { name: "Create an agent" }).length, 0);
});

test("failed pipeline connections retain actionable setup guidance", async () => {
  setup({ "/api/v1/dashboard?project_id=p1": failedPipelines });
  const view = app("overview", { identity: { ...identity, permissions: { connections_write: true }, services: ["overview", "platform"] } });
  await view.findByText(/pipeline engine has not passed a check/);
  view.getByText(/Connect Prefect or Kubernetes before starting a training pipeline/);
  view.getByText(/Missing platform connections · Experiment Tracker, Object Store/);
  view.getByText(/Agent trials and checked plans use a separate runner/);
  view.getByRole("button", {name:"Review connections"});
});

for (const role of ["viewer", "user"])
  test(`the training setup card gives a ${role} no administrator steps`, async () => {
    setup({ "/api/v1/dashboard?project_id=p1": failedPipelines });
    const view = app("overview", { identity: { ...identity, roles: [role], permissions: { connections_write: false }, services: ["overview", "platform"] } });
    await view.findByText(/not available yet. Ask an administrator to connect an engine. Agent trials and checked plans use a separate runner/);
    for (const text of [/Connect Prefect/, /Missing platform connections/, /has not passed a check/])
      assert.equal(view.queryByText(text), null);
    assert.equal(view.queryByRole("button", { name: "Review connections" }), null);
  });

test("agent log source uses authorized project runs and shows metadata only", async () => {
  setup({
    "/api/v1/team-runs?project_id=p1": {items:[{id:"a",project_id:"p2"},{id:"b",project_id:"p1",team_id:"test-team",created_at:"2026-01-01T00:00:00Z"}]},
    "/api/v1/team-runs/b/events?after=-1": {events:[{seq:1,type:"step.started",input_preview:"private input"}]},
  });
  const view = app("logs");
  fireEvent.click(view.getByText("Agent team events"));
  await view.findByText("step.started");
  assert.equal(view.queryByText("private input"), null);
  assert.equal(calls.some(c=>c.path.includes("/a/events")),false);
});

const manager = { ...identity, permissions: { connections_write: true } };

test("a connected engine that is not in use says to activate it", async () => {
  setup({ "/api/v1/dashboard?project_id=p1": { projects: 1, pipeline_status: "inactive" } });
  const view = app("overview", { identity: { ...manager, services: ["overview", "platform"] } });
  await view.findByText(/passed its check but is not in use/);
  assert.equal(view.queryByText(/has not passed a check/), null);
});

test("storage that was never set up is not shown as a fault", async () => {
  const answer = { __status: 409, body: { error: "not_configured", message: "No storage address is set, and nothing answers at the default one.", steps: ["Start the storage proxy."] } };
  setup({ "/api/v1/storage/buckets": answer, "/api/v1/models": { items: [] }, "/api/v1/functions": { items: [] } }, "http://localhost/console/storage");
  const view = app("storage", { identity: { ...manager, services: ["storage"] } });
  await view.findByRole("heading", { name: "Object storage is not set up" });
  view.getByText("Start the storage proxy.");
  assert.equal(view.queryByRole("alert"), null);
  cleanup();
  const user = app("storage", { identity: { ...ordinary, services: ["storage"] } });
  await user.findByText("Ask an administrator to set this up.");
  assert.equal(user.queryByText("Start the storage proxy."), null);
  cleanup();
  setup({ "/api/v1/storage/buckets": { __status: 502, body: { error: "storage_unreachable", message: "Storage does not answer." } } }, "http://localhost/console/storage");
  const fault = app("storage", { identity: { ...ordinary, services: ["storage"] } });
  assert.match((await fault.findByRole("alert")).textContent!, /Storage does not answer/);
});

const terminals = (available: boolean) => ({ items: [
  { id: "workbench", name: "JupyterLab", available, message: "This workspace is not set up." },
  { id: "ide", name: "Browser IDE", available: false, message: "This workspace is not set up." },
] });
const events = (status: string) => ({ items: [{ key: "events", status }] });
test("the demo commands appear only when Kafka and a terminal are ready", async () => {
  const gone: string[] = [];
  const nav = { onNavigate: (view: string) => gone.push(view) };
  for (const [kafka, terminal] of [["pending", true], ["unhealthy", true], ["ready", false]] as const) {
    setup({ "/api/v1/realtime": { demos: {} }, "/api/v1/onboarding/readiness": events(kafka), "/api/v1/workspaces": terminals(terminal) });
    const view = app("realtime", { identity: { ...manager, services: ["overview", "realtime"] }, ...nav });
    fireEvent.click(await view.findByRole("button", { name: "Set up connections" }));
    view.getByText(kafka);
    assert.equal(view.queryByText(/realtime\.produce/), null);
    assert.equal(view.queryByText(/workspace terminal/), null);
    cleanup();
  }
  assert.deepEqual(gone, ["platform", "platform", "platform"]);
  const refused = { __status: 503, body: { error: "unavailable", message: "Could not be read." } };
  for (const answers of [
    { "/api/v1/onboarding/readiness": refused, "/api/v1/workspaces": terminals(true) },
    { "/api/v1/onboarding/readiness": { items: [] }, "/api/v1/workspaces": terminals(true) },
    { "/api/v1/onboarding/readiness": events("ready"), "/api/v1/workspaces": refused },
  ]) {
    setup({ "/api/v1/realtime": { demos: {} }, ...answers });
    const view = app("realtime", { identity: { ...manager, services: ["overview", "realtime"] } });
    await view.findByRole("button", { name: "Set up connections" });
    assert.equal(view.queryByText(/realtime\.produce/), null);
    cleanup();
  }
  // Somebody who may not read the state of Kafka gets no commands either.
  setup({ "/api/v1/realtime": { demos: {} }, "/api/v1/workspaces": terminals(true) });
  const unseen = app("realtime", { identity: { ...ordinary, services: ["realtime"] } });
  await unseen.findByText("Ask an administrator for what is missing.");
  assert.equal(unseen.queryByText(/realtime\.produce/), null);
  cleanup();
  // A state that was read once does not count after a later read fails.
  const answers: Record<string, any> = { "/api/v1/realtime": { demos: {} }, "/api/v1/onboarding/readiness": events("ready"), "/api/v1/workspaces": terminals(true) };
  setup(answers);
  const later = app("realtime", { identity: { ...manager, services: ["overview", "realtime"] } });
  await later.findByRole("button", { name: "Copy fraud command" });
  answers["/api/v1/onboarding/readiness"] = refused;
  dom.window.dispatchEvent(new dom.window.Event("kionga:refresh"));
  await later.findByText("Could not be read.");
  await waitFor(() => assert.equal(later.queryByText(/realtime\.produce/), null));
  cleanup();
  setup({ "/api/v1/realtime": { demos: {} }, "/api/v1/onboarding/readiness": events("ready"), "/api/v1/workspaces": terminals(true) });
  const ready = app("realtime", { identity: { ...manager, services: ["overview", "realtime"] } });
  await ready.findByRole("button", { name: "Copy fraud command" });
  ready.getByText(/does not check the processor/);
  cleanup();
  setup({ "/api/v1/realtime": { demos: {} }, "/api/v1/workspaces": terminals(false) });
  const user = app("realtime", { identity: { ...ordinary, services: ["realtime"] } });
  await user.findByText("Ask an administrator for what is missing.");
  user.getByText("Its state is not shown to your account.");
  assert.equal(user.queryByRole("button", { name: "Set up connections" }), null);
});

test("functions without a runtime give each person their next step", async () => {
  const fixtures = { "/api/v1/functions": { configured: false, items: [] }, "/api/v1/project-options": { items: [] } };
  setup(fixtures);
  const gone: string[] = [];
  const view = app("functions", { identity: manager, onNavigate: (name: string) => gone.push(name) });
  const connect = await view.findByRole("button", { name: "Connect OpenFaaS" });
  assert.equal(connect.closest("p"), null, "the button is a part of the sentence");
  assert.equal(connect.parentElement!.className, "button-row");
  fireEvent.click(connect);
  assert.deepEqual(gone, ["platform"]);
  cleanup();
  setup(fixtures);
  const user = app("functions", { identity: { ...ordinary, services: ["functions"] } });
  await user.findByText(/Ask an administrator to connect OpenFaaS/);
  assert.equal(user.queryByRole("button", { name: "Connect OpenFaaS" }), null);
});

test("a project shows the real state of the services its template needs", async () => {
  const template = { id: "production-ml", version: "1", name: "Production ML", description: "Train.", frameworks: ["xgboost"], accelerators: ["cpu"], recommended_profile: "starter",
    required_services: ["pipelines", "models", "functions", "git", "workbench"] };
  const project = { id: "p1", name: "Dropout risk", template: "production-ml", status: "ready" };
  const fixtures = {
    "/api/v1/projects": [project], "/api/v1/projects/p1": project, "/api/v1/projects/p1/scaffold-jobs": { items: [] },
    "/api/v1/project-templates": { items: [template] }, "/api/v1/workspaces": terminals(false),
    "/api/v1/components": [{ name: "Pipeline Engine", status: "unhealthy" }, { name: "Experiment Tracker", status: "healthy" }],
    "/api/v1/functions": { configured: false, items: [] },
  };
  const state = (view: ReturnType<typeof app>, name: string) =>
    view.getAllByText(name, { selector: "dt" })[0].parentElement!.querySelector("dd")!.textContent;
  setup(fixtures);
  const admin = { ...manager, permissions: { connections_write: true, projects_write: true }, services: ["projects", "platform", "functions"] };
  const view = app("projects", { identity: admin, resource: "p1" });
  await waitFor(() => assert.equal(state(view, "pipelines"), "unhealthy"));
  assert.equal(state(view, "models"), "healthy");
  await waitFor(() => assert.equal(state(view, "functions"), "not configured"));
  assert.equal(state(view, "git"), "Kionga does not check this service here.");
  assert.equal(state(view, "JupyterLab"), "This workspace is not set up.");
  view.getByText("Status ready means that this record was saved.");
  cleanup();
  setup(fixtures);
  const user = app("projects", { identity: { ...ordinary, services: ["projects"] }, resource: "p1" });
  await waitFor(() => assert.equal(state(user, "pipelines"), "Not shown to your account. Ask an administrator."));
  assert.equal(calls.some((c) => c.path === "/api/v1/components"), false);
  cleanup();
  setup(fixtures);
  const list = app("projects", { identity: admin });
  fireEvent.click(await list.findByRole("button", { name: "New project" }));
  await list.findByRole("option", { name: /Production ML/ });
  fireEvent.change(list.getByLabelText("Starting point"), { target: { value: "production-ml" } });
  await waitFor(() => assert.equal(state(list, "pipelines"), "unhealthy"));
  cleanup();
  // An engine that passed its check and is not in use starts no training.
  const engine = (status: string) => ({ ...fixtures, "/api/v1/components": [{ name: "Pipeline Engine", status }] });
  setup(engine("inactive"));
  const unused = app("projects", { identity: admin, resource: "p1" });
  await waitFor(() => assert.match(state(unused, "pipelines")!, /not in use, so training cannot start. On Platform, select Use for new operations/));
  cleanup();
  setup(engine("inactive"));
  const reader = app("projects", { identity: { ...ordinary, services: ["projects", "platform"] }, resource: "p1" });
  await waitFor(() => assert.equal(state(reader, "pipelines"), "Connected, but not in use, so training cannot start. Ask an administrator."));
  cleanup();
  setup(engine("configured"));
  const unchecked = app("projects", { identity: admin, resource: "p1" });
  await waitFor(() => assert.equal(state(unchecked, "pipelines"), "In use. Kionga has not checked it."));
  cleanup();
  setup({ ...fixtures, "/api/v1/components": { __status: 503, body: { error: "unavailable", message: "Could not be read." } } });
  const failed = app("projects", { identity: admin, resource: "p1" });
  await waitFor(() => assert.equal(state(failed, "pipelines"), "Its state could not be read. Try again."));
});

const HUB_COMMIT = "0123456789abcdef0123456789abcdef01234567";
test("the register dialog names the model and says that nothing is downloaded or served", async () => {
  setup({
    "/api/v1/models": { items: [] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
  });
  const search = globalThis.fetch;
  globalThis.fetch = async (input, options) => String(input).includes("huggingface")
    ? new Response(JSON.stringify({ items: [{ id: "org/tiny-model", tags: [] }] }), { status: 200, headers: { "Content-Type": "application/json" } })
    : search(input, options);
  const view = app("models");
  fireEvent.click(view.getByRole("button", { name: "Search models" }));
  fireEvent.click(await view.findByRole("button", { name: "Register in project" }));
  const dialog = view.getByRole("dialog", { name: "Register org/tiny-model" });
  assert.match(dialog.textContent!, /downloads no weights and starts no model server/);
  assert.match(dialog.textContent!, /saves the exact commit/i);
});

test("the registry shortens a commit and separates registration, weights and serving", async () => {
  setup({
    "/api/v1/models": { items: [
      { id: "hub", project_id: "p1", name: "org/tiny-model", version: HUB_COMMIT, stage: "candidate", artifact_uri: `hf://org/tiny-model@${HUB_COMMIT}`, gate_status: "needs_evaluation", deployment_status: "not_deployed" },
      { id: "own", project_id: "p1", name: "churn", version: "3", stage: "production", artifact_uri: "s3://models/churn", gate_status: "passed", deployment_status: "serving" },
    ] },
    "/api/v1/project-options": { items: [{ id: "p1", name: "Project one" }] },
  });
  // As in the console, the address decides which model is open. Without it, a click
  // that comes before the effect for the loaded list is undone by that effect.
  function Routed() {
    const [resource, setResource] = React.useState("");
    return <OperationsView view="models" identity={identity} project="p1" resource={resource} onNavigate={(_view, id = "") => setResource(id)} />;
  }
  const view = render(<Routed />);
  const name = await view.findByRole("button", { name: "org/tiny-model v0123456789ab" });
  assert.equal(name.title, `org/tiny-model v${HUB_COMMIT}`);
  const row = name.closest("tr")!.textContent!;
  assert.match(row, /On Hugging Face, not downloaded by Kionga/);
  assert.match(row, /not deployed/);
  assert.match(row, /needs evaluation/);
  fireEvent.click(name);
  const text = (await view.findByRole("dialog", { name: "org/tiny-model v0123456789ab" })).textContent!;
  assert.match(text, /Registering did not download them/);
  assert.match(text, /No model server runs for this version/);
  assert.ok(text.includes(HUB_COMMIT), "the full commit stays available");
  assert.match(modelReadiness({ artifact_uri: "s3://models/churn", deployment_status: "serving" }).serving, /Reported ready/);
  assert.equal(modelReadiness({ deployment_status: "rolled_back" }).serving, "Rolled back");
});

test("the project record uses plain labels and shows the owner by name", async () => {
  const project = { id: "p1", name: "Churn", namespace: "churn", owner_subject: "admin", requested_profile: "team", status: "active", scaffold_command: "kionga scaffold churn" };
  setup({
    "/api/v1/projects": [project],
    "/api/v1/projects/p1": project,
    "/api/v1/project-templates": { items: [] },
    "/api/v1/workspaces": { items: [] },
    "/api/v1/projects/p1/scaffold-jobs": { items: [] },
  });
  const view = app("projects", { resource: "p1" });
  const record = (await view.findByRole("heading", { name: "Project record" })).closest("section")!;
  const facts = Object.fromEntries(Array.from(record.querySelectorAll("dt")).map((term) => [term.textContent, term.nextElementSibling?.textContent]));
  assert.equal(facts.Owner, "admin@example.com");
  assert.equal(facts["Requested allocation"], "team");
  assert.equal(facts.status, "active");
  assert.doesNotMatch(Object.keys(facts).join(" "), /_|owner subject|requested profile/);
});
