import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { Logs } from "../features/operations/Logs";
import { OperationsView } from "../features/operations/OperationsView";
import { accountViews, groups, pageTitle } from "../lib/navigation";
import type { Identity } from "../lib/types";

const admin: Identity = { subject: "admin", roles: ["admin"], services: [], mode: "local", provisioned: true, permissions: {} };
const asked: string[] = [];
let answer: (path: string) => unknown = () => ({ items: [] });
function ready() {
  asked.length = 0;
  history.replaceState(null, "", "/console");
  dom.window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  dom.window.HTMLDialogElement.prototype.close = function () { this.open = false; };
  Object.assign(globalThis, { localStorage: dom.window.localStorage, location: window.location, history: window.history });
  globalThis.fetch = async (input) => {
    asked.push(String(input));
    return new Response(JSON.stringify(answer(String(input))));
  };
}
const page = (view: string) => {
  ready();
  return render(<OperationsView view={view} identity={admin} project="" resource="" onNavigate={() => {}} />);
};
afterEach(() => { cleanup(); answer = () => ({ items: [] }); });

test("the tabs on Logs and Access show the selected one and follow the arrow keys", async () => {
  for (const [name, first, second, last] of [
    ["logs", "Service logs", "Agent team events", "Agent team events"],
    ["access", "Users", "Groups", "Simulator"],
  ]) {
    const view = page(name);
    const list = await view.findByRole("tablist");
    const selected = () => {
      const tabs = within(list).getAllByRole("tab");
      const [chosen, ...others] = tabs.filter((tab) => tab.getAttribute("aria-selected") === "true");
      assert.equal(others.length, 0);
      assert.deepEqual(tabs.filter((tab) => tab.tabIndex === 0), [chosen], "only the selected tab is in the Tab order");
      const panel = view.getByRole("tabpanel");
      assert.equal(chosen.getAttribute("aria-controls"), panel.id);
      assert.equal(panel.getAttribute("aria-labelledby"), chosen.id);
      return chosen.textContent;
    };
    const press = (key: string) => {
      fireEvent.keyDown(document.activeElement!, { key });
      assert.equal(document.activeElement?.textContent, selected(), "the keyboard moves with the selection");
    };
    assert.equal(selected(), first);
    within(list).getByRole("tab", { name: first }).focus();
    press("ArrowRight"); assert.equal(selected(), second);
    press("ArrowLeft"); assert.equal(selected(), first);
    press("ArrowLeft"); assert.equal(selected(), last);
    press("ArrowRight"); assert.equal(selected(), first);
    press("End"); assert.equal(selected(), last);
    press("Home"); assert.equal(selected(), first);
    fireEvent.click(within(list).getByRole("tab", { name: second }));
    assert.equal(selected(), second);
    cleanup();
  }
});

test("the Refresh button in the header reloads the lines on Logs, which has none of its own", async () => {
  let message = "first line";
  answer = (path) => path.startsWith("/api/v1/logs")
    ? { items: [{ sequence: 1, ts: "2026-12-27T08:00:00Z", severity: "info", source: "runner", message }] }
    : { items: [] };
  const view = page("logs");
  await view.findByText("first line");
  message = "second line";
  fireEvent(window, new window.Event("kionga:refresh"));
  await view.findByText("second line");
  assert.equal(view.queryByRole("button", { name: /Refresh/ })?.textContent, undefined);
});

test("run logs inside a dialog, which covers the header, name what their button reloads", async () => {
  ready();
  const view = render(<Logs run="r1" />);
  const button = await view.findByRole("button", { name: "Refresh logs" });
  const before = asked.length;
  fireEvent.click(button);
  await waitFor(() => assert.ok(asked.length > before));
});

const CONSOLE = join(import.meta.dirname, "../app/(app)/console");
test("the browser tab of every console page has the name the menu uses", async () => {
  const menu = [...groups.flatMap((group) => group.views), ...accountViews];
  const pages = readdirSync(CONSOLE).filter((name) => existsSync(join(CONSOLE, name, "page.tsx")));
  const names = Object.fromEntries(menu);
  for (const view of new Set([...menu.map(([id]) => id), ...pages])) {
    const { metadata } = await import(join(CONSOLE, view === "overview" ? "" : view, "page.tsx"));
    assert.equal(metadata.title, names[view] ?? pageTitle(view), view);
    assert.notEqual(metadata.title, "Console", view);
  }
  // The root layout adds the product name, once.
  assert.match(readFileSync(join(CONSOLE, "../../layout.tsx"), "utf8"), /template: "%s \| Kionga"/);
});
