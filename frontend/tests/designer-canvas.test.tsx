import { readFileSync } from "node:fs";
import { test } from "node:test";
import assert from "node:assert/strict";

const css = readFileSync(new URL("../app/globals.css", import.meta.url), "utf8");
const pixels = (rule: RegExp) => Number(css.match(rule)?.[1]);

test("a card without output ports keeps a row for its In label", () => {
  assert.match(css, /\.design-node-card \{[^}]*padding: var\(--space-3\)/);
  assert.match(css, /\.design-node-card \.graph-input \{[^}]*bottom: var\(--space-2\)/);
  const space = (step: number) => pixels(new RegExp(`--space-${step}: *(\\d+)px`));
  const row = pixels(/\.design-node-card \.graph-ports \{[^}]*min-height: (\d+)px/);
  // 11px text at 1.55, its padding and two borders.
  const label = 11 * 1.55 + 2 * space(1) + 2;
  assert.ok(row + space(3) >= space(2) + label, `a row of ${row}px leaves the label over the node ID`);
});

test("long component names stay inside the list", () => {
  assert.match(css, /\.component-picker \{[^}]*grid-template-columns: minmax\(0,1fr\)/);
  const wraps = css.search(/\.component-picker button \{[^}]*white-space: normal/);
  assert.ok(wraps > css.indexOf("button, .button, .button-link { white-space: nowrap; }"), "names are kept on one line");
});
