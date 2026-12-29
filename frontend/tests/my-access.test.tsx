import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import { GitHubConnection } from "../components/console/GitHubConnection";
import { OperationsView } from "../features/operations/OperationsView";
import { services } from "../features/operations/shared";
import { groups, pagesOf, serviceLabel } from "../lib/navigation";
import type { Identity } from "../lib/types";

const grant = {
  subject: "dana", email: "dana@example.com", role: "user", services: ["agents", "storage"], project_ids: ["prj-1", "prj-gone"],
  storage: { size_gb: 25, buckets: ["reports"] },
  compute: { profile: "custom", vcpus: 2, memory_gb: 4, max_vms: 1, max_projects: 0, max_concurrent_runs: 3, max_functions: 0 },
  disabled: false,
};
const dana: Identity = {
  subject: "dana", email: "dana@example.com", roles: ["user"], services: ["agents", "storage", "workbench", "ide", "git"],
  mode: "local", permissions: {}, provisioned: true, entitlements: grant,
};
const opened: string[] = [];
function screen(view: string, identity: Identity) {
  opened.length = 0;
  Object.assign(globalThis, { localStorage: dom.window.localStorage });
  localStorage.clear();
  const answers: Record<string, unknown> = {
    "/api/v1/project-options": { items: [{ id: "prj-1", name: "Churn prediction" }] },
    "/api/v1/observability/log-export": { state: "not_deployed", detail: "No log exporter is configured." },
    "/api/v1/settings/huggingface": { configured: false, connected: false },
    "/api/v1/settings/github": { configured: false, connected: false },
  };
  globalThis.fetch = async (input) =>
    new Response(JSON.stringify(answers[String(input)] ?? { items: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
  return render(<OperationsView view={view} identity={identity} project="" resource="" onNavigate={(page: string) => opened.push(page)} />);
}
const section = (view: ReturnType<typeof render>, name: string) => view.getByRole("heading", { name }).closest("section") as HTMLElement;
const factsOf = (element: HTMLElement) =>
  Object.fromEntries(Array.from(element.querySelectorAll("dt")).map((term) => [term.textContent, term.nextElementSibling?.textContent?.trim()]));
afterEach(cleanup);

test("My access shows the allocation as facts, with projects by name and 0 as none", async () => {
  const view = screen("profile", dana);
  const allocation = section(view, "Resource allocation");
  await within(allocation).findByText(/Churn prediction/);
  assert.deepEqual(factsOf(allocation), {
    Storage: "25 GB", "Storage buckets": "reports", CPU: "2 cores", Memory: "4 GB", GPU: "None",
    "Langflow workspaces": "1", "Agent copies you can reserve": "1, counting each agent at its maximum copies", "Projects you can own": "None",
    "Pipeline runs at the same time": "3", Functions: "None",
    "Assigned projects": "Churn prediction prj-1Name not available prj-gone",
  });
  assert.equal(allocation.querySelectorAll("pre, .code-frame").length, 0);
  assert.doesNotMatch(allocation.textContent!, /project_ids|max_concurrent_runs|[{}]/);
});

test("limits that the server applies only to the user role are not claimed for other roles", async () => {
  const view = screen("profile", { ...dana, roles: ["engineer"], entitlements: { ...grant, role: "engineer", project_ids: [] } });
  const facts = factsOf(section(view, "Resource allocation"));
  assert.equal(facts["Pipeline runs at the same time"], "Not limited for your role");
  assert.equal(facts["Storage buckets"], "Not limited for your role");
  assert.equal(facts["Assigned projects"], "Every project");
  assert.equal(facts.CPU, "2 cores");
});

test("My access uses the menu's page names and plain sentences", async () => {
  const view = screen("profile", dana);
  const pages = Array.from(section(view, "Assigned services").querySelectorAll("button, a, span")).map((item) => item.textContent);
  assert.deepEqual(pages, ["Reusable agents", "Agent teams", "Team runs", "Agent designer", "Container agents", "Storage", "Git repositories", "JupyterLab", "Browser IDE"]);
  view.getByRole("button", { name: "Reusable agents" }).click();
  assert.deepEqual(opened, ["agent-definitions"]);
  view.getByRole("button", { name: "Git repositories" }).click();
  assert.deepEqual(opened, ["agent-definitions", "settings"]);
  for (const item of section(view, "Assigned services").querySelector(".button-row")!.children)
    assert.ok(item.matches("button, a.button-link"), `${item.textContent} looks different from the others`);
  assert.match(readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8"), /(^|[\s,])\.button-link[^{}]*\{[^}]*min-height: 40px/m, "the links are smaller than the buttons");
  assert.deepEqual(factsOf(section(view, "Your account")), { account: "dana@example.com", "signed in with": "Local account", role: "User", access: "active" });
});

test("Git repositories is offered to a viewer and not to a service identity, which has no account settings", async () => {
  for (const [role, offered] of [["viewer", 1], ["service", 0]] as const) {
    const view = screen("profile", { ...dana, roles: [role], services: [], provisioned: false, entitlements: null });
    const assigned = within(section(view, "Assigned services"));
    assert.ok(assigned.getAllByRole("button").length > 3, role);
    assert.equal(assigned.queryAllByRole("button", { name: "Git repositories" }).length, offered, role);
    cleanup();
  }
});

test("every service grant has a name, and every page it opens is in the menu", () => {
  const menu = groups.flatMap((group) => group.views.map(([page]) => page));
  for (const service of services) {
    assert.match(serviceLabel(service), /^[A-Z]/, service);
    if (!["git", "workbench", "ide"].includes(service)) assert.ok(pagesOf(service).length > 0, service);
    for (const page of pagesOf(service)) assert.ok(menu.includes(page), page);
  }
});

test("only people who manage the platform see the name of the credential setting", async () => {
  const user = screen("settings", dana);
  await waitFor(() => assert.equal(user.getAllByText("Ask an administrator to turn on private account connections.").length, 2));
  assert.doesNotMatch(user.container.textContent!, /KIONGA_/);
  cleanup();
  const operator = screen("settings", { ...dana, roles: ["operator"], entitlements: null });
  await waitFor(() => assert.equal(operator.getAllByText(/Set KIONGA_CREDENTIAL_KEY on the gateway/).length, 2));
  cleanup();
  const unknown = render(<GitHubConnection canImport />);
  await unknown.findByText("Ask an administrator to turn on private account connections.");
});

test("links that stand alone in Settings have a 24px target", async () => {
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /\.button-row > a:not\(\[class\]\), \.standalone-link \{[^}]*min-height: 24px/);
  const view = screen("settings", dana);
  await waitFor(() => assert.equal(view.getAllByText(/Ask an administrator to turn on/).length, 2));
  const names = ["Sign out", "GitHub account settings", "Create a fine-grained token", "Create a Hugging Face account", "Manage access tokens", "API reference"];
  for (const name of names) assert.ok(view.getByRole("link", { name }).matches(".button-row > a:not([class]), .standalone-link"), name);
});

test("the Platform page shows the log export state in words", async () => {
  const view = screen("platform", { ...dana, roles: ["admin"], entitlements: null });
  await view.findByText("not deployed");
  assert.doesNotMatch(view.container.textContent!, /not_deployed/);
});

test("a role that works without a stored profile is not told that access is missing", () => {
  const arrived = { ...dana, services: [], provisioned: false, entitlements: null };
  for (const [role, capacity, tools] of [
    ["engineer", "No workspace capacity has been assigned. Your role works without it, except for starting a Langflow workspace.", ["JupyterLab", "Browser IDE"]],
    ["viewer", "Your role is read-only. It does not open workspaces, so it needs no capacity.", []],
  ] as const) {
    const view = screen("profile", { ...arrived, roles: [role] });
    assert.equal(factsOf(section(view, "Your account")).access, "active");
    view.getByText(capacity);
    assert.deepEqual(within(section(view, "Assigned services")).queryAllByRole("link").map((link) => link.textContent), tools);
    cleanup();
  }
  for (const roles of [["user"], []]) {
    const view = screen("profile", { ...arrived, roles });
    assert.equal(factsOf(section(view, "Your account")).access, "not set up");
    view.getByText("Your access has not been set up yet. Request access below.");
    view.getByText("No workspace capacity has been assigned. Request access below.");
    cleanup();
  }
});
