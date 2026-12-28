import { test } from "node:test";
import assert from "node:assert/strict";
import { APIError, errorMessage, request } from "../lib/api";

/** What a person reads after the gateway refused a request with this answer. */
async function read(status: number, body: unknown) {
  const { fetch } = globalThis;
  globalThis.fetch = async () => new Response(JSON.stringify(body), { status });
  try {
    await request("/api/v1/agent-designs/d1/runs", { method: "POST", body: {} });
    assert.fail("the request was not refused");
  } catch (error) {
    assert.ok(error instanceof APIError);
    assert.equal(error.status, status);
    return errorMessage(error);
  } finally {
    globalThis.fetch = fetch;
  }
}
const problem = (message: string, severity = "error") => ({ severity, code: "missing_setting", node_id: "retrieve", message });

test("a refusal says what has to be corrected, not only that something has", async () => {
  assert.equal(
    await read(422, { error: "graph_not_runnable", message: "Fix the validation errors before running.", issues: [problem("Search knowledge needs a knowledge base.")] }),
    "Fix the validation errors before running. Search knowledge needs a knowledge base.",
  );
  // Without a message of its own, the problems are the message.
  assert.equal(await read(422, { error: "validation_error", issues: ["name is required", "at least one case is required"] }), "name is required. at least one case is required.");
});

test("a warning is not given as the reason, and nothing is said twice", async () => {
  assert.equal(await read(422, { message: "Not possible.", issues: [problem("Not connected.", "warning"), problem("No model.")] }), "Not possible. No model.");
  assert.equal(await read(422, { message: "name is required", issues: ["name is required", "add a member"] }), "name is required. add a member.");
});

test("a long list is cut and counted", async () => {
  const issues = ["One.", "Two.", "Three.", "Four."];
  assert.equal(await read(422, { message: "Not possible.", issues }), "Not possible. One. Two. Three. There is 1 more problem.");
  assert.equal(await read(422, { message: "Not possible.", issues: [...issues, "Five."] }), "Not possible. One. Two. Three. There are 2 more problems.");
});

test("the same problem of several cases is said once and hides no other", async () => {
  const issues = ["each case needs an id", "each case needs an id", problem("each case needs an id"), "add an input"];
  assert.equal(await read(422, { message: "Not possible.", issues }), "Not possible. each case needs an id. add an input.");
  assert.equal(await read(422, { message: "Not possible.", issues: [...issues, "Three.", "Four.", "Four."] }),
    "Not possible. each case needs an id. add an input. Three. There is 1 more problem.");
});

test("an answer without problems reads as before", async () => {
  assert.equal(await read(403, { message: "Access denied." }), "Access denied.");
  assert.equal(await read(400, { error_description: "The code has expired." }), "The code has expired.");
  for (const body of [{}, null, { issues: [] }, { issues: "none" }, { issues: [null, {}, 4] }]) assert.equal(await read(500, body), "Request failed (500)");
});
