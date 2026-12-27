import { dom } from "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, waitFor, fireEvent } from "@testing-library/react";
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
  await waitFor(() => assert.ok(view.getByRole("heading", { name: "Decision" })));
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
  assert.equal(view.queryByText("Allowed"), null);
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
  assert.equal(view.queryByText("Allowed"), null);
  assert.ok(view.getByText("Depends on where"));
  const limits = view.getByRole("list", { name: "Limits outside the policies" }).textContent || "";
  assert.match(limits, /Registered store Lake: allowed/);
  assert.match(limits, /Checked on the request: Something else\./);
});

test("the simulator says so when the gateway reports the policies only", async () => {
  const view = await explain({ decision: { allowed: true } });
  assert.equal(view.queryByText("Allowed"), null);
  assert.ok(view.getByText("Allowed by policies"));
});

