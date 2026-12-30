import { test } from "node:test";
import assert from "node:assert/strict";
import { PHASE_DEVELOPMENT_SERVER, PHASE_PRODUCTION_BUILD } from "next/constants.js";
import config from "../next.config.mjs";

test("the development server passes event streams on as they come", () => {
  const development = config(PHASE_DEVELOPMENT_SERVER) as { compress?: boolean; rewrites?: unknown };
  assert.ok(development.rewrites, "the development server reaches the gateway through rewrites");
  assert.equal(development.compress, false, "compression holds an event stream back");
  assert.equal((config(PHASE_PRODUCTION_BUILD) as { output?: string }).output, "export");
});
