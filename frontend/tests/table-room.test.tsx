import "./setup-dom";
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fireEvent, waitFor } from "@testing-library/react";
import { freshPage, gateway, page } from "./console.gateway";

freshPage();
const COMMIT = "8d1f0a6c2b7e4935a1c0d9e8f7a6b5c4d3e2f1a0", OTHER = "f".repeat(40);
const css = (name: string) => readFileSync(join(import.meta.dirname, `../app/${name}`), "utf8");
const model = (id: string, extra = {}) => ({ id, name: id, version: "1", stage: "staging", project_id: "p1", ...extra });
const heads = (view: ReturnType<typeof page>) => view.queryAllByRole("columnheader").map((head) => head.textContent);

test("the catalog marks the chosen kind and writes kinds with a capital letter", async () => {
  gateway({ "GET /api/v1/catalog": { items: [model("a", { kind: "model" })] }, "GET /api/v1/catalog?kind=tool": { items: [] } });
  const view = page("catalog");
  await view.findByRole("cell", { name: "Model" });
  const chosen = () => view.getAllByRole("button", { pressed: true }).map((tab) => tab.textContent);
  assert.deepEqual(chosen(), ["All kinds"]);
  fireEvent.click(view.getByRole("button", { name: "Tool" }));
  assert.deepEqual(chosen(), ["Tool"]);
  assert.match(css("globals.css"), /\.tabs \[aria-pressed="true"\][^{]*\{ background:/, "the stylesheet marks it");
});

test("the catalog shows a short revision, and its button copies all of it", async () => {
  const copied: string[] = [];
  let allowed = true;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: {
    writeText: async (text: string) => { if (!allowed) throw new Error("denied"); copied.push(text); },
  } });
  gateway({ "GET /api/v1/catalog": { items: [model("a", { kind: "model", version: COMMIT }), model("b", { kind: "model", version: OTHER }), model("c", { kind: "model", version: "1.2" })] } });
  const view = page("catalog");
  const copy = await view.findByRole("button", { name: `Copy revision ${COMMIT}` });
  assert.equal(copy.textContent?.includes(COMMIT), false);
  assert.ok(copy.textContent?.startsWith(COMMIT.slice(0, 12)));
  assert.equal(copy.title, COMMIT);
  fireEvent.click(copy);
  await view.findByText("Copied");
  assert.deepEqual(copied, [COMMIT]);
  allowed = false;
  fireEvent.click(view.getByRole("button", { name: `Copy revision ${OTHER}` }));
  await view.findByText(OTHER);
  assert.ok(view.getByRole("cell", { name: "1.2" }));
});

test("the registry has a metrics column only when a model has metrics", async () => {
  gateway({ "GET /api/v1/models": { items: [model("a"), model("b", { metrics: {} })] } });
  const view = page("models");
  await view.findByRole("button", { name: /^a v1/ });
  assert.equal(heads(view).includes("Metrics"), false);
  gateway({ "GET /api/v1/models": { items: [model("a"), model("b", { metrics: { accuracy: 0.9 } })] } });
  window.dispatchEvent(new window.Event("kionga:refresh"));
  await waitFor(() => assert.ok(heads(view).includes("Metrics")));
  view.getByText("accuracy");
});

test("model discovery says what to do before a search, and what a search found", async () => {
  gateway({ "GET /api/v1/models": { items: [model("a")] }, "GET /api/v1/models/huggingface?search=bert&task=": { items: [] } });
  const view = page("models");
  await view.findByText(/Enter a repository or a phrase, or choose a task/);
  assert.equal(view.queryAllByText("No records found.").length, 0);
  fireEvent.change(view.getByLabelText("Repository or search phrase"), { target: { value: "bert" } });
  fireEvent.click(view.getByRole("button", { name: "Search models" }));
  await view.findByText(/0 repositories for/);
  assert.equal(view.queryAllByText(/Enter a repository or a phrase/).length, 0);
});

test("the stylesheet leaves room for metadata and agent names", () => {
  assert.match(css("globals.css"), /\.record-metadata \{[^}]*min-width: 140px;/);
  assert.match(css("persona.css"), /@media \(min-width: 641px\) \{ #agent-definitions \.persona-identity \{ min-width: 220px; \} \}/);
});
