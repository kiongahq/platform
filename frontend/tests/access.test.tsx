import { dom } from "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, waitFor, fireEvent, within } from "@testing-library/react";
import { OperationsView } from "../features/operations/OperationsView";
import type { Identity } from "../lib/types";

const identity: Identity = {
  subject: "admin",
  email: "admin@example.com",
  roles: ["admin"],
  services: [],
  mode: "local",
  permissions: {},
  provisioned: true,
};
const calls: { path: string; method: string; body: any }[] = [];

function page(tab: string, answers: Record<string, any>) {
  history.replaceState(null, "", `http://localhost/console/access?tab=${tab}`);
  calls.length = 0;
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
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
    const key = `${method} ${path.split("?")[0]}`;
    const [status, value] = answers[key] ?? [200, method === "GET" ? { items: [] } : {}];
    return new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
  };
  return render(
    <OperationsView view="access" identity={identity} project="p1" resource="" onNavigate={() => {}} />,
  );
}
afterEach(cleanup);

async function explain(answer: any) {
  const view = page("simulator", {
    "GET /api/v1/iam/catalog": [200, { actions: [{ action: "storage:Read" }], profiles: [] }],
    "GET /api/v1/iam/explain": [200, answer],
    "GET /api/v1/iam/effective": [200, { policies: [] }],
  });
  await waitFor(() => assert.ok(view.getByRole("option", { name: "storage:Read" })));
  fireEvent.change(view.getByLabelText("Resource"), { target: { value: "kionga:storage/bucket/finance-private" } });
  fireEvent.click(view.getByRole("button", { name: "Explain access" }));
  await waitFor(() => assert.ok(view.getByRole("heading", { name: /^Decision for / })));
  return view;
}

test("the simulator does not say Allowed when a limit outside the policies refuses", async () => {
  const view = await explain({
    principal: { subject: "pat" },
    decision: { allowed: true, reason: "Allowed by statement Storage in policy Role baseline: user" },
    access: {
      outcome: "limited",
      summary: "Refused. The storage service is not assigned.",
      routes: [
        {
          name: "Storage page",
          route: "GET /api/v1/storage/object",
          allowed: false,
          limits: [
            { name: "Role and assigned services", passed: false, reason: "The storage service is not assigned." },
            { name: "Granted buckets", passed: true, reason: "The bucket is within the storage grant." },
          ],
        },
      ],
    },
  });
  assert.ok(!view.queryByText("Allowed"));
  assert.ok(view.getByText("Refused by a limit"));
  assert.ok(view.getByText("Refused. The storage service is not assigned."));
  const limits = view.getByRole("list", { name: "Limits outside the policies" }).textContent || "";
  assert.match(limits, /Storage page: refused/);
  assert.match(limits, /Refuses: Role and assigned services\. The storage service is not assigned\./);
  assert.match(limits, /Passes: Granted buckets\./);
});

test("the simulator tells apart the places where an action is allowed", async () => {
  const view = await explain({
    decision: { allowed: true },
    access: {
      outcome: "partly",
      summary: "It depends on where.",
      routes: [
        { name: "Storage page", route: "GET /a", allowed: false, limits: [] },
        { name: "Registered store Lake", route: "GET /b", allowed: true, limits: [], on_request: "Something else." },
      ],
    },
  });
  assert.ok(!view.queryByText("Allowed"));
  assert.ok(view.getByText("Depends on where"));
  const limits = view.getByRole("list", { name: "Limits outside the policies" }).textContent || "";
  assert.match(limits, /Registered store Lake: allowed/);
  assert.match(limits, /Checked on the request: Something else\./);
});

test("the simulator shows how to write the resource of the chosen action", async () => {
  const view = page("simulator", {
    "GET /api/v1/iam/catalog": [200, { actions: [
      { action: "model:Read", description: "Read model versions.", resource: "kionga:project/<project>/model/<id>" },
      { action: "storage:Read", description: "Fetch object content.", resource: "kionga:storage/bucket/<bucket>" },
    ], profiles: [] }],
  });
  assert.ok(await view.findByText("Written as kionga:project/<project>/model/<id>"));
  assert.ok(view.getByText("Read model versions."));
  fireEvent.change(view.getByLabelText(/^Resource(?! profile)/), { target: { value: "kionga:storage/bucket/finance" } });
  fireEvent.change(view.getByLabelText(/^Action/), { target: { value: "storage:Read" } });
  assert.ok(view.getByText("Written as kionga:storage/bucket/<bucket>"));
  assert.ok(view.getByText("Fetch object content."));
  assert.equal(view.queryByText(/model\/<id>/), null);
  assert.equal((view.getByLabelText(/^Resource(?! profile)/) as HTMLInputElement).value, "kionga:storage/bucket/finance", "what was typed stays");
});

test("the simulator says so when the gateway reports the policies only", async () => {
  const view = await explain({ decision: { allowed: true } });
  assert.ok(!view.queryByText("Allowed"));
  assert.ok(view.getByText("Allowed by policies"));
});

async function save(answers: Record<string, any>, fill: Record<string, string>) {
  const view = page("users", answers);
  await waitFor(() => assert.ok(view.getByRole("button", { name: "Provision user" })));
  fireEvent.click(view.getByRole("button", { name: "Provision user" }));
  for (const [label, value] of Object.entries(fill))
    fireEvent.change(view.getByLabelText(new RegExp(`^${label}`)), { target: { value } });
  fireEvent.click(view.getByRole("button", { name: "Save access" }));
  return view;
}

test("saving access says what was saved and for whom", async () => {
  const view = await save({}, { "Account subject": "eve", Email: "eve@example.com", Role: "engineer", "Local password": "a long enough password" });
  const status = await waitFor(() => view.getByText(/^Access saved for/));
  assert.equal(status.getAttribute("role"), "status");
  assert.equal(status.textContent, "Access saved for eve@example.com (eve): role engineer, no services, active. Password set.");
  assert.ok(!view.queryByRole("button", { name: "Save access" }));
  // The next dialog starts without the old message.
  fireEvent.click(view.getByRole("button", { name: "Provision user" }));
  assert.ok(!view.queryByText(/^Access saved for/));
});

test("a password that was refused does not hide that the access was saved", async () => {
  const view = await save(
    { "PUT /api/v1/admin/users/eve/local-password": [400, { error: "invalid_password", message: "password must be at least 12 characters" }] },
    { "Account subject": "eve", "Local password": "short" },
  );
  const alert = await waitFor(() => view.getByRole("alert"));
  assert.match(alert.textContent || "", /^Access saved for eve: .* The password was not set: .*at least 12 characters/);
  assert.ok(view.getByRole("button", { name: "Save access" }));
});

test("nothing is reported as saved when the access was refused", async () => {
  const view = await save(
    { "PUT /api/v1/admin/users/eve": [409, { error: "last_admin", message: "this is the last enabled administrator" }] },
    { "Account subject": "eve" },
  );
  const alert = await waitFor(() => view.getByRole("alert"));
  assert.match(alert.textContent || "", /last enabled administrator/);
  assert.ok(!view.queryByText(/Access saved/));
});

test("an active account without a password is shown as unable to sign in", async () => {
  const view = page("users", {
    "GET /api/v1/admin/users": [
      200,
      {
        items: [
          { subject: "nopass", role: "user", sign_in: "no_password" },
          { subject: "fine", role: "user" },
          { subject: "gone", role: "user", disabled: true, sign_in: "no_password" },
        ],
      },
    ],
  });
  const row = async (subject: string) =>
    (await waitFor(() => view.getAllByText(subject)[0])).closest("tr") as HTMLElement;
  assert.ok(within(await row("nopass")).getByText("No password set, so nobody can sign in"));
  assert.ok(!within(await row("fine")).queryByText(/No password/));
  assert.ok(!within(await row("gone")).queryByText(/No password/));
});
