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
const names = [...new Set(advisories.map(({ name }) => name))];

function compare(left: string, right: string) {
  const a = left.split(".").map(Number);
  const b = right.split(".").map(Number);
  for (let part = 0; part < 3; part++) if (a[part] !== b[part]) return a[part] - b[part];
  return 0;
}

// A missing version or a prerelease cannot be compared with these ranges, so it
// is reported instead of being taken as safe.
function findings(packages: Record<string, { version?: string }>) {
  return Object.entries(packages).flatMap(([path, { version }]) => {
    const name = names.find(candidate => path.endsWith(`node_modules/${candidate}`));
    if (!name) return [];
    if (!version || !/^\d+\.\d+\.\d+$/.test(version)) return [`${path} ${version}: not a release version`];
    return advisories
      .filter(entry => entry.name === name && compare(version, entry.from) >= 0 && compare(version, entry.fixed) < 0)
      .map(({ id, fixed }) => `${path} ${version}: ${id}, fixed in ${fixed}`);
  });
}

test("the lock file holds no version with a fixed advisory in the API reference packages", () => {
  const lock = JSON.parse(readFileSync(new URL("../package-lock.json", import.meta.url), "utf8"));
  assert.ok(lock.packages["node_modules/swagger-ui-react"], "swagger-ui-react is locked");
  assert.deepEqual(findings(lock.packages), []);
});

test("the version check reports the first and last affected version of each range", () => {
  for (const { id, name, from, fixed } of advisories) {
    const [major, minor, patch] = fixed.split(".").map(Number);
    for (const version of [from, `${major}.${minor}.${patch - 1}`]) {
      const path = `node_modules/parent/node_modules/${name}`;
      assert.deepEqual(findings({ [path]: { version } }), [`${path} ${version}: ${id}, fixed in ${fixed}`]);
    }
    assert.deepEqual(findings({ [`node_modules/${name}`]: { version: fixed } }), []);
  }
});

test("the version check reports versions it cannot compare and ignores other packages", () => {
  assert.deepEqual(findings({
    "node_modules/minimatch": { version: "11.0.25-rc.1" },
    "node_modules/js-yaml": {},
  }), [
    "node_modules/minimatch 11.0.25-rc.1: not a release version",
    "node_modules/js-yaml undefined: not a release version",
  ]);
  assert.deepEqual(findings({
    "": {},
    "node_modules/minimatch": { version: "10.2.6" },
    "node_modules/not-js-yaml": { version: "4.3.2" },
  }), []);
});
