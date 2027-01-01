import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// The API reference loads these packages through swagger-ui-react, which pins
// older versions. The overrides in package.json replace them. Each entry is
// the affected range of an advisory: from is affected, fixed is not.
const advisories = [
  { id: "GHSA-2xrw-5p2q-h55j", name: "js-yaml", from: "3.0.0", fixed: "3.15.3" },
  { id: "GHSA-2xrw-5p2q-h55j", name: "js-yaml", from: "4.0.0", fixed: "4.3.3" },
  { id: "GHSA-p9q2-3w37-w9wr", name: "minimatch", from: "11.0.0", fixed: "11.0.25" },
  { id: "GHSA-69rp-mmxg-f33g", name: "@isaacs/nonrecursive-glob-match", from: "1.0.1", fixed: "1.1.11" },
];

function compare(left: string, right: string) {
  const a = left.split("-")[0].split(".").map(Number);
  const b = right.split("-")[0].split(".").map(Number);
  for (let part = 0; part < 3; part++) if (a[part] !== b[part]) return a[part] - b[part];
  return 0;
}

function affected(packages: Record<string, { version?: string }>) {
  return Object.entries(packages).flatMap(([path, { version }]) =>
    advisories
      .filter(({ name, from, fixed }) => version && path.endsWith(`node_modules/${name}`) &&
        compare(version, from) >= 0 && compare(version, fixed) < 0)
      .map(({ id, name, fixed }) => `${name} ${version} at ${path}: ${id}, fixed in ${fixed}`));
}

test("the lock file holds no version with a fixed advisory in the API reference packages", () => {
  const lock = JSON.parse(readFileSync(new URL("../package-lock.json", import.meta.url), "utf8"));
  assert.ok(lock.packages["node_modules/swagger-ui-react"], "swagger-ui-react is locked");
  assert.deepEqual(affected(lock.packages), []);
});

test("the version check reports affected copies at any depth and accepts fixed ones", () => {
  assert.equal(affected({
    "node_modules/js-yaml": { version: "4.3.2" },
    "node_modules/a/node_modules/js-yaml": { version: "3.14.0" },
    "node_modules/minimatch": { version: "11.0.13" },
    "node_modules/@isaacs/nonrecursive-glob-match": { version: "1.1.10" },
  }).length, 4);
  assert.deepEqual(affected({
    "": {},
    "node_modules/js-yaml": { version: "4.3.3" },
    "node_modules/a/node_modules/js-yaml": { version: "3.15.3" },
    "node_modules/minimatch": { version: "11.0.25" },
    "node_modules/b/node_modules/minimatch": { version: "10.2.6" },
    "node_modules/@isaacs/nonrecursive-glob-match": { version: "1.1.11" },
    "node_modules/not-js-yaml": { version: "4.3.2" },
  }), []);
});
