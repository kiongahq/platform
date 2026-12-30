import "./setup-dom";
import assert from "node:assert/strict";
import { afterEach, beforeEach, test } from "node:test";
import React from "react";
import {
  render,
  fireEvent,
  waitFor,
  cleanup,
  within,
} from "@testing-library/react";
import { Platform } from "../features/operations/Platform";
import {
  connectionBody,
  connectionFormValues,
} from "../features/operations/InfrastructureConnectionDialog";

Object.assign(globalThis, { FormData: window.FormData, self: window });
beforeEach(() => {
  Object.assign(window.HTMLDialogElement.prototype, {
    showModal(this: HTMLDialogElement) {
      this.setAttribute("open", "");
    },
    close(this: HTMLDialogElement) {
      this.removeAttribute("open");
    },
  });
});
afterEach(cleanup);

const operator: any = {
  subject: "ops",
  roles: ["operator"],
  permissions: { connections_write: true },
  services: [],
};
const engineer: any = {
  subject: "eng",
  roles: ["engineer"],
  permissions: { connections_write: false },
  services: [],
};
const tracking = {
  id: "conn-1",
  name: "tracking",
  type: "mlflow",
  endpoint: "http://mlflow:5000/health",
  secret_ref: "env:KIONGA_PLATFORM_SECRET_MLFLOW",
  status: "healthy",
  message: "Connection succeeded",
  created_at: "2026-11-01T00:00:00Z",
  checked_at: "2026-11-02T00:00:00Z",
  version: "v-tracking",
};
const runtime = {
  id: "conn-2",
  name: "pipelines",
  type: "prefect",
  endpoint: "http://prefect-server:4200/api",
  secret_ref: "none",
  status: "healthy",
  activated_at: "2026-11-03T00:00:00Z",
  created_at: "2026-11-01T00:00:00Z",
  version: "v-runtime",
};

const shell = (identity: any) => ({ identity, view: "platform", project: "", resource: "", onNavigate: () => {} });
type Call = { url: string; method: string; body: any };
type Failure = { status: number; error: string; message: string; latest?: any };
function api(routes: Record<string, any> = {}, failures: Record<string, Failure[]> = {}) {
  const calls: Call[] = [];
  globalThis.fetch = (async (input: any, init: any) => {
    const call = {
      url: String(input),
      method: init?.method || "GET",
      body: init?.body ? JSON.parse(String(init.body)) : undefined,
    };
    calls.push(call);
    const key = `${call.method} ${call.url}`;
    const failure = failures[key]?.shift();
    if (failure)
      return {
        ok: false,
        status: failure.status,
        text: async () => JSON.stringify(failure),
      } as Response;
    const value = routes[key] ?? routes[call.url];
    return {
      ok: true,
      status: 200,
      text: async () => JSON.stringify(value ?? { items: [] }),
    } as Response;
  }) as typeof fetch;
  return calls;
}
const list = { "/api/v1/connections": { items: [tracking, runtime] } };
const writes = (calls: Call[]) => calls.filter((c) => c.method !== "GET");
const row = (view: ReturnType<typeof render>, name: string) =>
  within(view.getByText(name).closest("tr") as HTMLElement);

test("connectionFormValues and connectionBody carry the reference name and nothing the gateway owns", () => {
  const values = connectionFormValues(runtime);
  assert.deepEqual(values, {
    type: "prefect",
    name: "pipelines",
    endpoint: "http://prefect-server:4200/api",
    secret_ref: "none",
  });
  // PUT rejects unknown fields: status, activation and timestamps are not sent.
  assert.deepEqual(connectionBody({ ...runtime, secret_ref: "  env:X  " }), {
    type: "prefect",
    name: "pipelines",
    endpoint: "http://prefect-server:4200/api",
    secret_ref: "env:X",
  });
});

test("Edit opens the dialog prefilled, saves through PUT and then re-runs the test", async () => {
  const calls = api({
    ...list,
    "PUT /api/v1/connections/conn-1?version=v-tracking": { ...tracking, endpoint: "http://mlflow-2:5000/health", status: "pending" },
    "POST /api/v1/connections/conn-1/test": { ...tracking, endpoint: "http://mlflow-2:5000/health", message: "Connection succeeded again" },
  });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  fireEvent.click(row(view, "tracking").getByRole("button", { name: "Edit" }));
  const dialog = await view.findByRole("dialog", { name: "Edit connection", hidden: true });
  const form = within(dialog);
  const service = form.getByLabelText(/^Service(?! address)/) as HTMLSelectElement;
  assert.equal(service.value, "mlflow");
  assert.equal(service.disabled, false);
  assert.equal((form.getByLabelText("Connection name") as HTMLInputElement).value, "tracking");
  assert.equal((form.getByLabelText("Service address") as HTMLInputElement).value, "http://mlflow:5000/health");
  const reference = form.getByLabelText(/^Credential reference/) as HTMLInputElement;
  assert.equal(reference.value, "env:KIONGA_PLATFORM_SECRET_MLFLOW");
  assert.equal(reference.type, "text");
  assert.equal(dialog.querySelector('input[type="password"]'), null);
  fireEvent.change(form.getByLabelText("Service address"), { target: { value: "http://mlflow-2:5000/health" } });
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(calls.some((c) => c.url.endsWith("/conn-1/test"))));
  const sent = writes(calls);
  assert.deepEqual(sent.map((c) => `${c.method} ${c.url}`), [
    "PUT /api/v1/connections/conn-1?version=v-tracking",
    "POST /api/v1/connections/conn-1/test",
  ]);
  assert.deepEqual(sent[0].body, {
    type: "mlflow",
    name: "tracking",
    endpoint: "http://mlflow-2:5000/health",
    secret_ref: "env:KIONGA_PLATFORM_SECRET_MLFLOW",
  });
  await waitFor(() => assert.ok(view.getByText("tracking: Connection succeeded again")));
  assert.equal(view.queryByRole("dialog", { name: "Edit connection", hidden: true }), null);
  // The table is read again after the save.
  await waitFor(() => assert.ok(calls.filter((c) => c.method === "GET" && c.url === "/api/v1/connections").length > 1, "the table is read again"));
});

test("an active runtime keeps its service in the dialog and a refusal keeps the dialog open", async () => {
  const calls = api(list, {
    "PUT /api/v1/connections/conn-2?version=v-runtime": [
      { status: 422, error: "connection_failed", message: "Service could not be reached" },
    ],
  });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("pipelines")));
  fireEvent.click(row(view, "pipelines").getByRole("button", { name: "Edit" }));
  const form = within(await view.findByRole("dialog", { name: "Edit connection", hidden: true }));
  const service = form.getByLabelText(/^Service(?! address)/) as HTMLSelectElement;
  assert.equal(service.value, "prefect");
  assert.equal(service.disabled, true);
  assert.ok(form.getByText(/active runtime, so its service cannot change/));
  fireEvent.change(form.getByLabelText("Service address"), { target: { value: "http://prefect-2:4200/api" } });
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(form.getByText("Service could not be reached")));
  assert.equal(calls.filter((c) => c.url.endsWith("/test")).length, 0);
  assert.equal(writes(calls)[0].body.type, "prefect");
  assert.ok(view.getByRole("dialog", { name: "Edit connection", hidden: true }));
});

const refusedSave = (latest: any) => ({ status: 409, error: "connection_changed", message: "This connection changed after you opened it. Nothing was saved.", latest });

test("an edit of a connection that somebody changed keeps what was typed, shows what changed and saves only on a new click", async () => {
  const repaired = { ...tracking, endpoint: "http://repaired:5000/health", secret_ref: "env:KIONGA_PLATFORM_SECRET_NEW", status: "unhealthy", version: "v-repaired" };
  const routes: Record<string, any> = {
    ...list,
    "PUT /api/v1/connections/conn-1?version=v-repaired": { ...tracking, name: "tracking-main", version: "v-mine" },
    "POST /api/v1/connections/conn-1/test": { ...tracking, name: "tracking-main", message: "Connection succeeded again" },
  };
  const calls = api(routes, { "PUT /api/v1/connections/conn-1?version=v-tracking": [refusedSave(repaired)] });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  fireEvent.click(row(view, "tracking").getByRole("button", { name: "Edit" }));
  const form = within(await view.findByRole("dialog", { name: "Edit connection", hidden: true }));
  const value = (label: string | RegExp) => (form.getByLabelText(label) as HTMLInputElement).value;
  fireEvent.change(form.getByLabelText("Connection name"), { target: { value: "tracking-main" } });
  fireEvent.change(form.getByLabelText("Service address"), { target: { value: "http://mine:5000/health" } });
  // The other administrator saves, and the table behind the dialog reads it.
  routes["/api/v1/connections"] = { items: [repaired, runtime] };
  window.dispatchEvent(new window.Event("kionga:refresh"));
  await waitFor(() => assert.ok(row(view, "tracking").getByText(repaired.endpoint)));
  const reads = calls.filter((c) => c.url === "/api/v1/connections").length;
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(form.getByText(/Nothing was saved/)));
  const changes = within(form.getByRole("region", { name: "What changed", hidden: true }));
  assert.ok(changes.getByText("Address: http://mlflow:5000/health, now http://repaired:5000/health"));
  assert.ok(changes.getByText("Status: healthy, now unhealthy"));
  assert.ok(changes.getByText("The credential reference is a different one."));
  // The new reference is not shown, and what the person typed is still there.
  assert.equal(view.container.ownerDocument.body.innerHTML.includes("SECRET_NEW"), false);
  assert.equal(value("Connection name"), "tracking-main");
  assert.equal(value("Service address"), "http://mine:5000/health");
  assert.equal(value(/^Credential reference/), "env:KIONGA_PLATFORM_SECRET_MLFLOW");
  await waitFor(() => assert.ok(calls.filter((c) => c.url === "/api/v1/connections").length > reads));
  // Nothing is sent again, and nothing is tested, until the person decides.
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.deepEqual(writes(calls).map((c) => `${c.method} ${c.url}`), ["PUT /api/v1/connections/conn-1?version=v-tracking"]);
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(view.getByText("tracking-main: Connection succeeded again")));
  assert.deepEqual(writes(calls).map((c) => `${c.method} ${c.url}`), [
    "PUT /api/v1/connections/conn-1?version=v-tracking",
    "PUT /api/v1/connections/conn-1?version=v-repaired",
    "POST /api/v1/connections/conn-1/test",
  ]);
  assert.deepEqual(writes(calls)[1].body, writes(calls)[0].body);
});

test("a service chosen before somebody activated the connection can be set back", async () => {
  const waiting = { ...runtime, activated_at: undefined, version: "v-waiting" };
  const calls = api({ "/api/v1/connections": { items: [waiting] } }, { "PUT /api/v1/connections/conn-2?version=v-waiting": [refusedSave(runtime)] });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("pipelines")));
  fireEvent.click(row(view, "pipelines").getByRole("button", { name: "Edit" }));
  const form = within(await view.findByRole("dialog", { name: "Edit connection", hidden: true }));
  const service = form.getByLabelText(/^Service(?! address)/) as HTMLSelectElement;
  fireEvent.change(service, { target: { value: "openfaas" } });
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(form.getByText("It was selected for new operations.")));
  assert.ok(form.getByText(/active runtime, so its service cannot change/));
  assert.equal(service.value, "openfaas");
  assert.equal(service.disabled, false);
  fireEvent.change(service, { target: { value: "prefect" } });
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.equal(writes(calls).filter((c) => c.method === "PUT").length, 2));
  const again = writes(calls).filter((c) => c.method === "PUT")[1];
  assert.equal(again.url, "/api/v1/connections/conn-2?version=v-runtime");
  assert.equal(again.body.type, "prefect");
});

test("Add connection still creates through POST, and a failed test retries through PUT", async () => {
  const calls = api(
    {
      ...list,
      "POST /api/v1/connections": { ...tracking, id: "conn-9", name: "events", version: "v-created" },
      "PUT /api/v1/connections/conn-9?version=v-created": { ...tracking, id: "conn-9", name: "events" },
      "POST /api/v1/connections/conn-9/test": { ...tracking, id: "conn-9", name: "events" },
    },
    { "POST /api/v1/connections/conn-9/test": [{ status: 500, error: "boom", message: "gateway is down" }] },
  );
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  fireEvent.click(view.getByRole("button", { name: "Add connection" }));
  const form = within(await view.findByRole("dialog", { name: "Connect infrastructure", hidden: true }));
  assert.equal((form.getByLabelText(/^Service(?! address)/) as HTMLSelectElement).value, "prefect");
  assert.equal((form.getByLabelText(/^Credential reference/) as HTMLInputElement).value, "none");
  fireEvent.change(form.getByLabelText("Connection name"), { target: { value: "events" } });
  fireEvent.change(form.getByLabelText("Service address"), { target: { value: "http://prefect:4200/api" } });
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.ok(form.getByText("gateway is down")));
  fireEvent.click(form.getByRole("button", { name: "Save and test" }));
  await waitFor(() => assert.equal(writes(calls).length, 4));
  assert.deepEqual(writes(calls).map((c) => `${c.method} ${c.url}`), [
    "POST /api/v1/connections",
    "POST /api/v1/connections/conn-9/test",
    "PUT /api/v1/connections/conn-9?version=v-created",
    "POST /api/v1/connections/conn-9/test",
  ]);
  assert.deepEqual(writes(calls)[0].body, {
    type: "prefect",
    name: "events",
    endpoint: "http://prefect:4200/api",
    secret_ref: "none",
  });
});

test("people who cannot manage connections see no controls for them", async () => {
  const calls = api(list);
  const view = render(<Platform {...shell(engineer)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  for (const name of ["Edit", "Test", "Use for new operations", "Remove", "Add connection"])
    assert.equal(view.queryAllByRole("button", { name }).length, 0, name);
  assert.equal(writes(calls).length, 0);
});

test("a failed connection is removed only after the person confirms", async () => {
  const failed = { ...tracking, id: "conn-3", name: "mistyped", type: "prefect", endpoint: "http://typo:4200/api", status: "unhealthy" };
  const calls = api({ "/api/v1/connections": { items: [failed, runtime] } });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("mistyped")));
  const open = async () => {
    fireEvent.click(row(view, "mistyped").getByRole("button", { name: "Remove" }));
    return within(await view.findByRole("dialog", { name: "Remove mistyped", hidden: true }));
  };
  let dialog = await open();
  assert.ok(dialog.getByText(/http:\/\/typo:4200\/api/));
  assert.ok(dialog.getByText(/credential stays on the gateway/));
  assert.equal(dialog.queryByText(/KIONGA_PLATFORM_SECRET/), null);
  fireEvent.click(dialog.getByRole("button", { name: "Keep" }));
  assert.equal(writes(calls).length, 0);
  dialog = await open();
  const reads = calls.filter((c) => c.url === "/api/v1/connections").length;
  fireEvent.click(dialog.getByRole("button", { name: "Remove connection" }));
  await waitFor(() => assert.ok(view.getByText("Removed mistyped.")));
  assert.deepEqual(writes(calls).map((c) => `${c.method} ${c.url}`), ["DELETE /api/v1/connections/conn-3?version=v-tracking"]);
  // The message can stand on the page a moment before the new read starts.
  await waitFor(() => assert.ok(calls.filter((c) => c.url === "/api/v1/connections").length > reads, "the table is read again"));
});

test("a connection that somebody repaired meanwhile is shown again and removed only after a new confirmation", async () => {
  const broken = { ...tracking, status: "unhealthy", version: "v-broken" };
  const repaired = { ...tracking, endpoint: "http://repaired:5000/health", secret_ref: "env:KIONGA_PLATFORM_SECRET_NEW", version: "v-repaired" };
  const routes: Record<string, any> = { "/api/v1/connections": { items: [broken, runtime] } };
  const refusal = { status: 409, error: "connection_changed", message: "This connection changed after you opened it. Nothing was removed.", latest: repaired };
  const calls = api(routes, { "DELETE /api/v1/connections/conn-1?version=v-broken": [refusal] });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  fireEvent.click(row(view, "tracking").getByRole("button", { name: "Remove" }));
  const dialog = within(await view.findByRole("dialog", { name: "Remove tracking", hidden: true }));
  // The other administrator saves, and the table behind the dialog reads it.
  routes["/api/v1/connections"] = { items: [repaired, runtime] };
  window.dispatchEvent(new window.Event("kionga:refresh"));
  await waitFor(() => assert.ok(row(view, "tracking").getByText(repaired.endpoint)));
  const reads = calls.filter((c) => c.url === "/api/v1/connections").length;
  fireEvent.click(dialog.getByRole("button", { name: "Remove connection" }));
  await waitFor(() => assert.ok(dialog.getByText(refusal.message)));
  const changes = within(dialog.getByRole("region", { name: "What changed", hidden: true }));
  assert.ok(changes.getByText("Address: http://mlflow:5000/health, now http://repaired:5000/health"));
  assert.ok(changes.getByText("Status: unhealthy, now healthy"));
  assert.ok(changes.getByText("The credential reference is a different one."));
  assert.equal(dialog.queryByText(/KIONGA_PLATFORM_SECRET/), null);
  assert.ok(dialog.getByText(/connection to http:\/\/repaired:5000\/health/));
  await waitFor(() => assert.ok(calls.filter((c) => c.url === "/api/v1/connections").length > reads));
  // Nothing is sent again until the person decides.
  await new Promise((resolve) => setTimeout(resolve, 50));
  assert.deepEqual(writes(calls).map((c) => c.url), ["/api/v1/connections/conn-1?version=v-broken"]);
  fireEvent.click(dialog.getByRole("button", { name: "Remove connection" }));
  await waitFor(() => assert.ok(view.getByText("Removed tracking.")));
  assert.deepEqual(writes(calls).map((c) => c.url), ["/api/v1/connections/conn-1?version=v-broken", "/api/v1/connections/conn-1?version=v-repaired"]);
});

test("a refused removal keeps the dialog open with the reason", async () => {
  api(list, {
    "DELETE /api/v1/connections/conn-1?version=v-tracking": [{ status: 409, error: "active_runtime", message: "This connection is the active runtime." }],
  });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  fireEvent.click(row(view, "tracking").getByRole("button", { name: "Remove" }));
  const dialog = within(await view.findByRole("dialog", { name: "Remove tracking", hidden: true }));
  fireEvent.click(dialog.getByRole("button", { name: "Remove connection" }));
  await waitFor(() => assert.ok(dialog.getByText("This connection is the active runtime.")));
});

test("only the connection activated last is the active runtime, and it offers no removal", async () => {
  const replaced = { ...runtime, id: "conn-4", name: "older-runtime", activated_at: "2026-11-02T00:00:00Z" };
  api({ "/api/v1/connections": { items: [replaced, runtime] } });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("older-runtime")));
  const current = row(view, "pipelines"), older = row(view, "older-runtime");
  assert.ok(current.getByText("Used for new operations"));
  assert.ok(!current.queryByRole("button", { name: "Use for new operations" }), "it is in use already");
  assert.equal(current.queryByRole("button", { name: "Remove" }), null);
  assert.ok(current.getByText(/New operations use this connection/));
  assert.ok(!older.queryByText("Used for new operations"));
  assert.ok(older.getByRole("button", { name: "Use for new operations" }));
  assert.ok(older.getByRole("button", { name: "Remove" }));
});

test("a failed check is an error with its reason, and the tables are read again", async () => {
  const message = "Service could not be reached. Nothing accepts connections at prefect:4200.";
  const calls = api({
    ...list,
    "POST /api/v1/connections/conn-1/test": { ...tracking, status: "unhealthy", message },
  });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("tracking")));
  const reads = calls.filter((c) => c.url === "/api/v1/connections").length;
  fireEvent.click(row(view, "tracking").getByRole("button", { name: "Test" }));
  const alert = await view.findByRole("alert");
  assert.equal(alert.textContent, `tracking failed its check. ${message}`);
  assert.equal(view.queryByText("Connection checked."), null);
  await waitFor(() => assert.ok(calls.filter((c) => c.url === "/api/v1/connections").length > reads));
});

test("a connection is one short row, and log export says its state in words", async () => {
  api({
    ...list,
    "/api/v1/observability/log-export": { state: "not_deployed", detail: "No log exporter is configured." },
  });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("pipelines")));
  const active = view.getByText("pipelines").closest("tr") as HTMLTableRowElement;
  assert.equal(active.cells.length, 3, "the buttons are out of sight on a tablet when there are more columns");
  for (const text of ["prefect", "http://prefect-server:4200/api", "healthy", "Used for new operations"])
    assert.ok(within(active).getByText(text), text);
  assert.ok(!row(view, "tracking").queryByText("Used for new operations"));
  const panel = within(view.getByRole("heading", { name: "Log export" }).closest("section") as HTMLElement);
  await waitFor(() => assert.ok(panel.getByText("not deployed")));
  assert.ok(panel.getByText("No log exporter is configured."));
  for (const raw of ["not_deployed", "state", "detail"]) assert.ok(!panel.queryByText(raw), raw);
});

test("a running log exporter still shows the other things it reports", async () => {
  api({ ...list, "/api/v1/observability/log-export": { state: "running", last_error: "none so far" } });
  const view = render(<Platform {...shell(operator)} />);
  await waitFor(() => assert.ok(view.getByText("none so far")));
  assert.ok(view.getByText("last error"));
});
