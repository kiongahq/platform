import { test } from "node:test";
import assert from "node:assert/strict";
import { APIError } from "../lib/api";
import { EditorialError } from "../lib/editorial";
import { isRefusal } from "../lib/refusal";

test("only a refusal takes earlier data off the screen", () => {
  for (const status of [400, 401, 403, 404, 409, 422]) {
    assert.equal(isRefusal(new APIError(status, {})), true, String(status));
    assert.equal(isRefusal(new EditorialError(status, {})), true, String(status));
  }
  for (const failure of [new APIError(429, {}), new APIError(500, {}), new APIError(503, {}), new TypeError("Failed to fetch"), "text", null, undefined, { status: "403" }])
    assert.equal(isRefusal(failure), false, String(failure));
});
