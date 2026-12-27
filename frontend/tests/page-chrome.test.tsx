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
