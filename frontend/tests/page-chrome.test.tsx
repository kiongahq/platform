import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { AgentDesigner } from "../features/designer/AgentDesigner";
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
const designer = () => {
  ready();
  return render(<AgentDesigner view="agent-designer" identity={admin} project="" resource="" onNavigate={() => {}} />);
};
afterEach(() => { cleanup(); answer = () => ({ items: [] }); });

test("the tabs on Logs, Access and the designer show the selected one and follow the arrow keys", async () => {
  for (const [name, first, second, last] of [
    ["logs", "Service logs", "Agent team events", "Agent team events"],
    ["access", "Users", "Groups", "Simulator"],
    ["agent-designer", "Playground", "Validation", "Settings"],
  ]) {
    const view = name === "agent-designer" ? designer() : page(name);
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

test("the keyboard reaches a tab panel that holds only text", async () => {
  const view = page("logs");
  fireEvent.click(await view.findByRole("tab", { name: "Agent team events" }));
  await view.findByText("No team runs in this project.");
  const panel = view.getByRole("tabpanel");
  assert.equal(panel.querySelectorAll("a, button, input, select, textarea, [tabindex]").length, 0, "nothing inside takes the focus");
  assert.equal(panel.tabIndex, 0, "the Tab key stops at the panel");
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

// This DOM has no layout. The next two tests prove that the markup and a rule for it
// exist, not how the page looks: another rule could still win. The browser spec
// tests/e2e/console-usability.spec.cjs measures the rendered pages.
test("the feature view search is a field above a card, and the stylesheet has a gap for that", async () => {
  const view = page("features");
  const field = (await view.findByLabelText("Search feature views")).closest("label")!;
  assert.ok(field.classList.contains("field"));
  assert.ok(field.nextElementSibling?.classList.contains("panel"));
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /\.field \+ \.panel[^{]*\{ margin-top: var\(--space-5\); \}/);
});

test("a model name opens the model, and the stylesheet lets such names wrap", async () => {
  const name = "distilbert-base-uncased-finetuned-sst-2-english";
  answer = (path) => path === "/api/v1/models"
    ? { items: [{ id: "m1", name, version: "1", stage: "staging", gate_status: "passed", deployment_status: "not_deployed", artifact_uri: "s3://m/1" }] }
    : { items: [] };
  ready();
  // As in the console, the address decides which model is open.
  function Models() {
    const [resource, setResource] = React.useState("");
    return <OperationsView view="models" identity={admin} project="" resource={resource} onNavigate={(_view, id = "") => setResource(id)} />;
  }
  const view = render(<Models />);
  const link = await view.findByRole("button", { name: `${name} v1` });
  assert.ok(link.classList.contains("text-button") && link.parentElement?.tagName === "TD");
  assert.ok(link.closest("tr")!.lastElementChild!.classList.contains("actions-column"));
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /\.table-wrap td > \.text-button \{[^}]*white-space: normal; overflow-wrap: anywhere;/);
  fireEvent.click(link);
  assert.match((await view.findByRole("dialog", { hidden: true })).textContent!, new RegExp(name));
});
