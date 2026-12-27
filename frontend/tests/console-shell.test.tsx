import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { render, cleanup, waitFor, within } from "@testing-library/react";
import { AppRouterContext } from "next/dist/shared/lib/app-router-context.shared-runtime";
import { PathnameContext, SearchParamsContext } from "next/dist/shared/lib/hooks-client-context.shared-runtime";
import ConsolePage from "../components/pages/ConsolePage";

const ADMIN = {
  subject: "admin", email: "admin@example.com", roles: ["admin"], services: [], mode: "local",
  permissions: { agents_write: true },
};
const pushed: string[] = [];
const router: any = { push: (url: string) => pushed.push(url), replace: () => {}, prefetch: () => {}, back: () => {}, forward: () => {}, refresh: () => {} };

/** Media features the page asks about. A desktop with a mouse unless told otherwise. */
let media: Record<string, boolean> = {};
class QuietEvents { onmessage: unknown = null; close() {} addEventListener() {} removeEventListener() {} }

function shell(view: string, { me = ADMIN as any, fixtures = {} as Record<string, unknown>, width }: { me?: any; fixtures?: Record<string, unknown>; width?: number } = {}) {
  pushed.length = 0;
  history.replaceState(null, "", view === "overview" ? "/console" : `/console/${view}`);
  Object.assign(globalThis, { localStorage: dom.window.localStorage, EventSource: QuietEvents, self: window });
  localStorage.clear();
  if (width) localStorage.setItem("kionga.sidebar.width", String(width));
  (window as any).matchMedia = (query: string) => ({
    matches: media[query] ?? query.includes("hover: hover"), media: query,
    addEventListener() {}, removeEventListener() {},
  });
  globalThis.fetch = async (input) => {
    const path = String(input).split("?")[0];
    const body = path === "/api/v1/me" ? me : fixtures[path] ?? { items: [] };
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  };
  return render(
    <AppRouterContext.Provider value={router}>
      <PathnameContext.Provider value={location.pathname}>
        <SearchParamsContext.Provider value={new URLSearchParams(location.search)}>
          <ConsolePage view={view} />
        </SearchParamsContext.Provider>
      </PathnameContext.Provider>
    </AppRouterContext.Provider>,
  );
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
