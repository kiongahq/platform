import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, fireEvent, waitFor, within } from "@testing-library/react";
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime";
import { PathnameContext, SearchParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime";
import ConsolePage from "../components/pages/ConsolePage";

const ADMIN = {
  subject: "admin", email: "admin@example.com", roles: ["admin"], services: [], mode: "local",
  permissions: { agents_write: true },
};
const pushed: string[] = [];
const fetched: string[] = [];
const router: any = { push: (url: string) => pushed.push(url), replace: () => {}, prefetch: () => {}, back: () => {}, forward: () => {}, refresh: () => {} };

/** Media features the page asks about. A desktop with a mouse unless told otherwise. */
let media: Record<string, boolean> = {};
class QuietEvents { onmessage: unknown = null; close() {} addEventListener() {} removeEventListener() {} }

const consoleAt = (view: string) => (
  <AppRouterContext.Provider value={router}>
    <PathnameContext.Provider value={location.pathname}>
      <SearchParamsContext.Provider value={new URLSearchParams(location.search)}>
        <ConsolePage view={view} />
      </SearchParamsContext.Provider>
    </PathnameContext.Provider>
  </AppRouterContext.Provider>
);
function shell(view: string, { me = ADMIN, fixtures = {}, stored = {}, site = {}, search = "" }: { search?: string; me?: any; fixtures?: Record<string, unknown>; stored?: Record<string, string>; site?: any } = {}) {
  pushed.length = 0;
  fetched.length = 0;
  history.replaceState(null, "", (view === "overview" ? "/console" : `/console/${view}`) + search);
  Object.assign(globalThis, { localStorage: dom.window.localStorage, EventSource: QuietEvents, Element: window.Element, Event: window.Event, self: window });
  localStorage.clear();
  for (const [key, value] of Object.entries(stored)) localStorage.setItem(key, value);
  (window as any).matchMedia = (query: string) => ({
    matches: media[query] ?? query.includes("hover: hover"), media: query,
    addEventListener() {}, removeEventListener() {},
  });
  globalThis.fetch = async (input) => {
    const path = String(input).split("?")[0];
    fetched.push(path);
    const body = path === "/api/v1/me" ? me : path === "/api/v1/site" ? site : fixtures[path] ?? { items: [] };
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  };
  return render(consoleAt(view));
}
const navigation = (view: ReturnType<typeof render>) => within(view.getByRole("navigation", { name: "Platform" }));
afterEach(() => { cleanup(); media = {}; });

test("the agent pages explain which one to use and lead with reusable agents", async () => {
  const view = shell("agents");
  await view.findByText("New to agents? Start with Reusable agents");
  const guide = view.container.querySelector(".agent-guide")!;
  const pages = Array.from(guide.querySelectorAll("dt")).map((item) => item.textContent);
  assert.equal(pages[0], "Reusable agents Start here");
  assert.ok(pages.includes("Container agents (this page)"), String(pages));
  for (const name of ["Agent designer", "Langflow", "Agent teams"]) assert.ok(pages.includes(name), name);
  within(guide as HTMLElement).getByText("Reusable agents").click();
  assert.deepEqual(pushed, ["/console/agent-definitions"]);
  const menu = Array.from(view.container.querySelectorAll("#nav-agent-definitions ~ a")).map((link) => link.getAttribute("aria-label"));
  assert.deepEqual(menu, ["Reusable agents", "Agent teams", "Team runs", "RAGs", "Agent designer", "Langflow", "Container agents"]);
});

test("the agent guide lists only pages the account can already open", async () => {
  const view = shell("agent-definitions", { me: { ...ADMIN, roles: ["user"], services: ["agents"] } });
  await view.findByText("Which agent page should I use?");
  const text = view.container.querySelector(".agent-guide")!.textContent!;
  assert.match(text, /Agent designer/);
  assert.doesNotMatch(text, /Langflow|RAGs/);
  assert.equal(navigation(view).queryAllByRole("link", { name: "Langflow" }).length, 0);
});

test("pages that are not about building agents show no agent guide", async () => {
  const view = shell("projects");
  await waitFor(() => assert.ok(navigation(view).getByRole("link", { name: "Projects" })));
  assert.equal(view.container.querySelectorAll(".agent-guide").length, 0);
});

test("with a mouse the menu keeps its own column, and only an explicit choice lets it cover the page", async () => {
  const view = shell("projects");
  const root = view.container.querySelector(".app-shell") as HTMLElement;
  const pin = await view.findByRole("button", { name: "Keep menu open" });
  assert.equal(pin.getAttribute("aria-pressed"), "true");
  assert.equal(root.style.getPropertyValue("--sidebar-width"), root.style.getPropertyValue("--sidebar-panel"));
  assert.doesNotMatch(root.className, /nav-auto|nav-icons/);

  fireEvent.click(pin);
  assert.equal(pin.getAttribute("aria-pressed"), "false");
  assert.match(root.className, /nav-auto/);
  assert.equal(root.style.getPropertyValue("--sidebar-width"), "64px");
  assert.equal(localStorage.getItem("kionga.sidebar.pinned"), "false");

  fireEvent.click(pin);
  assert.doesNotMatch(root.className, /nav-auto|nav-icons/);
  assert.equal(localStorage.getItem("kionga.sidebar.pinned"), "true");
});

test("a stored choice to unpin the menu survives a reload", async () => {
  const view = shell("projects", { stored: { "kionga.sidebar.pinned": "false" } });
  const pin = await view.findByRole("button", { name: "Keep menu open" });
  assert.equal(pin.getAttribute("aria-pressed"), "false");
  assert.match(view.container.querySelector(".app-shell")!.className, /nav-auto nav-icons|nav-icons nav-auto/);
});

test("the phone drawer and a menu already narrowed to icons have no pin", async () => {
  media = { "(max-width: 960px)": true };
  const phone = shell("projects");
  await waitFor(() => assert.ok(navigation(phone).getByRole("link", { name: "Projects", hidden: true })));
  assert.equal(phone.queryAllByRole("button", { name: "Keep menu open", hidden: true }).length, 0);
  cleanup();
  media = {};
  const rail = shell("projects", { stored: { "kionga.sidebar.width": "64" } });
  await waitFor(() => assert.ok(navigation(rail).getByRole("link", { name: "Projects" })));
  assert.equal(rail.queryAllByRole("button", { name: "Keep menu open" }).length, 0);
  assert.match(rail.container.querySelector(".app-shell")!.className, /nav-icons/);
});

test("every menu entry has its own name, destination and icon", async () => {
  const view = shell("projects", { site: { website_url: "https://example.com", blog_authoring: true } });
  await view.findByRole("link", { name: "Publishing" });
  await view.findByRole("link", { name: "Kionga website" });
  const links = Array.from(view.container.querySelectorAll<HTMLAnchorElement>("#sidebar a:not(.wordmark)"));
  assert.ok(links.length > 20, String(links.length));
  for (const [what, read] of [
    ["name", (link: HTMLAnchorElement) => link.getAttribute("aria-label")],
    ["destination", (link: HTMLAnchorElement) => link.getAttribute("href")],
    ["icon", (link: HTMLAnchorElement) => link.querySelector("svg")?.innerHTML],
  ] as const) {
    const values = links.map(read);
    assert.ok(values.every(Boolean), what);
    assert.deepEqual(values.filter((value, index) => values.indexOf(value) !== index), [], `repeated ${what}`);
  }
});

test("My access and Settings sit outside the scrolling menu groups", async () => {
  const view = shell("settings");
  const account = within(await view.findByRole("navigation", { name: "Account" }));
  assert.equal(account.getByRole("link", { name: "Settings" }).getAttribute("aria-current"), "page");
  assert.ok(account.getByRole("link", { name: "My access" }));
  assert.equal(navigation(view).queryAllByRole("link", { name: /Settings|My access/ }).length, 0);
  assert.equal(view.container.querySelector("#page-title")!.textContent, "Settings");
});

test("a menu group with no pages for the account has no heading", async () => {
  const view = shell("projects", { me: { ...ADMIN, roles: ["user"], services: ["projects"] } });
  await waitFor(() => assert.ok(navigation(view).getByRole("link", { name: "Projects" })));
  const headings = Array.from(view.container.querySelectorAll(".nav-group-label")).map((heading) => heading.textContent);
  assert.deepEqual(headings, ["Build"]);
});

test("the agent and Langflow pages have one Refresh button, and it reloads their lists", async () => {
  for (const [page, lists] of [
    ["agents", ["/api/v1/agents"]],
    ["langflow", ["/api/v1/langflow-workspaces", "/api/v1/langflow-snapshots"]],
  ] as const) {
    const view = shell(page);
    await waitFor(() => { for (const path of lists) assert.ok(fetched.includes(path), path); });
    await waitFor(() => assert.equal(view.getAllByRole("button", { name: /^Refresh( this page)?$/ }).length, 1));
    fetched.length = 0;
    fireEvent.click(view.getByRole("button", { name: "Refresh this page" }));
    await waitFor(() => { for (const path of lists) assert.ok(fetched.includes(path), path); });
    cleanup();
  }
});

test("the project box gives the full name of a long project", async () => {
  const name = "Customer churn prediction for the north region";
  const view = shell("agents", { fixtures: { "/api/v1/project-options": { items: [{ id: "p1", name }] } }, search: "?project=p1" });
  const box = (await view.findByLabelText("Project")) as HTMLSelectElement;
  await waitFor(() => assert.equal(box.title, name));
});

test("the logo opens the first page that the person can use", async () => {
  const person = (services: string[]) => ({ ...ADMIN, roles: ["user"], services, permissions: {} });
  const cases: [any, string, string][] = [
    [ADMIN, "Kionga overview", "/console"],
    [person(["overview", "storage"]), "Kionga overview", "/console"],
    [person(["storage", "agents"]), "Kionga Reusable agents", "/console/agent-definitions"],
    [person(["workbench"]), "Kionga My access", "/console/profile"],
  ];
  for (const [me, name, target] of cases) {
    const view = shell("settings", { me, site: { blog_authoring: true } });
    const logo = await view.findByRole("link", { name });
    assert.equal(logo.getAttribute("href"), target);
    fireEvent.click(logo);
    assert.deepEqual(pushed, [target]);
    cleanup();
  }
});

test("a new project is in the project box without a reload", async () => {
  const projects = [{ id: "p1", name: "First" }];
  const fixtures = { "/api/v1/project-options": { items: projects }, "/api/v1/projects": { items: [] } };
  const view = shell("projects", { me: { ...ADMIN, permissions: { projects_write: true } }, fixtures });
  const names = () => Array.from(view.container.querySelectorAll("#project-context option")).map((option) => option.textContent);
  await waitFor(() => assert.deepEqual(names(), ["All assigned projects", "First"]));
  const read = globalThis.fetch;
  globalThis.fetch = async (input, options) => {
    if (options?.method !== "POST") return read(input, options);
    projects.push({ id: "p2", name: "Second" });
    return new Response(JSON.stringify({ id: "p2" }), { status: 201 });
  };
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  dom.window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  fireEvent.click(await view.findByRole("button", { name: "New project" }));
  fireEvent.change(await view.findByLabelText(/Project name/), { target: { value: "Second" } });
  fireEvent.click(view.getByRole("button", { name: "Create project", hidden: true }));
  await waitFor(() => assert.deepEqual(names(), ["All assigned projects", "First", "Second"]));
});

test("a read-only account gets no link to a workspace that the gateway refuses to open", async () => {
  for (const [roles, count, account] of [
    [["engineer"], 2, {}], [["viewer"], 0, {}], [["admin"], 2, {}], [["admin", "viewer"], 0, {}],
    // The gateway reads the user role before admin, so it asks for the grant.
    [["admin", "user"], 0, {}], [["admin", "user"], 1, { services: ["workbench"] }],
    [["admin", "user"], 0, { services: ["workbench"], provisioned: false }],
    [["user"], 1, { services: ["projects", "ide"] }],
  ] as [string[], number, object][]) {
    const view = shell("profile", { me: { ...ADMIN, provisioned: true, permissions: {}, roles, ...account } });
    await view.findByRole("heading", { level: 2, name: ADMIN.email || ADMIN.subject });
    assert.equal(view.container.querySelectorAll(".workspace-links a[href^='/workspace']").length, count, JSON.stringify([roles, account]));
    cleanup();
  }
});

test("a deletion that is refused after the person has moved on is still reported", async () => {
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  window.confirm = () => true;
  const view = shell("access", { search: "?tab=groups", fixtures: { "/api/v1/admin/iam/groups": { items: [{ id: "g1", name: "Analysts" }] } } });
  const read = globalThis.fetch;
  let refuse = (_: Response) => {};
  globalThis.fetch = (input, options) => options?.method === "DELETE" ? new Promise((give) => { refuse = give; }) : read(input, options);
  const leaves = [
    () => fireEvent.click(view.getByRole("tab", { name: "Users" })),
    () => view.rerender(consoleAt("projects")),
  ];
  for (const [index, leave] of leaves.entries()) {
    if (index) { fireEvent.click(view.getByRole("tab", { name: "Groups" })); }
    const row = (await view.findByText("Analysts")).closest("tr")!;
    fireEvent.click(within(row).getByRole("button", { name: "Delete" }));
    await waitFor(() => assert.ok(within(row).getByRole("button", { name: "Delete" }).matches(":disabled")));
    leave();
    await waitFor(() => assert.equal(view.queryByText("Analysts")?.textContent, undefined));
    refuse(new Response(JSON.stringify({ message: "Detach the policies of g1 first" }), { status: 409 }));
    const notice = await view.findByText("An action you started earlier did not succeed: Detach the policies of g1 first");
    assert.equal(notice.parentElement!.getAttribute("role"), "alert");
    fireEvent.click(view.getByRole("button", { name: "Dismiss" }));
    assert.equal(view.queryByText(/Detach the policies/)?.textContent, undefined);
  }
});

test("opening another page leaves the filters of this one behind", async () => {
  const view = shell("logs", { search: "?project=p1&q=typed&run_id=r9", fixtures: { "/api/v1/project-options": { items: [{ id: "p1", name: "One" }] } } });
  fireEvent.click(await navigation(view).findByRole("link", { name: "Pipelines" }));
  assert.deepEqual(pushed, ["/console/pipelines?project=p1"]);
});
