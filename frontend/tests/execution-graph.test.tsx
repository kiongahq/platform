import { dom } from "./setup-dom";
import { afterEach, test } from "node:test";
import assert from "node:assert/strict";
import React from "react";
import { cleanup, render, waitFor } from "@testing-library/react";
import { ExecutionGraph } from "../features/operations/ExecutionGraph";
import { Catalog } from "../features/operations/Data";
import { Logs } from "../features/operations/Logs";

afterEach(cleanup);
const jobs = [{ name: "validate", status: "pending" }, { name: "train", depends_on: ["validate"] }];

test("the wheel scrolls the page over a graph, and pinching zooms", async () => {
  const view = render(<ExecutionGraph jobs={jobs} />);
  const pane = await waitFor(() => {
    const found = view.container.querySelector(".react-flow__pane");
    assert.ok(found);
    return found;
  });
  const wheel = (ctrlKey: boolean) => {
    const event = new dom.window.WheelEvent("wheel", { deltaY: 40, ctrlKey, bubbles: true, cancelable: true });
    pane.dispatchEvent(event);
    return event.defaultPrevented;
  };
  const zoom = () => (view.container.querySelector(".react-flow__viewport") as HTMLElement).style.transform;
  const before = zoom();
  assert.equal(wheel(false), false, "the page gets the wheel");
  assert.equal(zoom(), before, "the graph stays");
  assert.equal(wheel(true), true, "the graph gets the pinch");
  await waitFor(() => assert.notEqual(zoom(), before, "the graph zooms"));
});

test("a graph names the state of a step in words", () => {
  const view = render(<ExecutionGraph jobs={jobs} />);
  const states = [...view.container.querySelectorAll(".execution-node-status")].map((node) => node.textContent);
  assert.deepEqual(states, ["Pending", "Container job"]);
});

test("the catalog has a metadata column only when there is metadata", async () => {
  for (const [metadata, shown] of [[undefined, false], [{}, false], [["a"], true], [{ owner: "ml" }, true]] as const) {
    globalThis.fetch = async () =>
      new Response(JSON.stringify({ items: [{ kind: "model", name: "churn", version: "1", status: "candidate", metadata }] }), { status: 200 });
    const view = render(<Catalog />);
    await view.findByText("churn");
    assert.equal(!!view.queryByRole("columnheader", { name: "Metadata" }), shown, JSON.stringify(metadata));
    view.unmount();
  }
});

test("the logs of one run are not cut to the last hour", async () => {
  for (const [run, address, since, chosen] of [
    ["", "", true, "1h"],
    ["run-1", "", false, ""],
    ["", "?run_id=run-1", false, ""],
    ["", "?run_id=run-1&window=24h", true, "24h"],
  ] as const) {
    history.replaceState(null, "", `http://localhost/console/logs${address}`);
    const asked: string[] = [];
    globalThis.fetch = async (input) => {
      asked.push(String(input));
      return new Response(JSON.stringify({ items: [] }), { status: 200 });
    };
    const view = render(<Logs run={run} />);
    const about = `run "${run}" at "${address}"`;
    await waitFor(() => assert.equal((view.getByLabelText("Time window") as HTMLSelectElement).value, chosen, about));
    await waitFor(() => assert.equal(new URL(asked.at(-1) || "/", "http://localhost").searchParams.has("since"), since, about));
    view.unmount();
  }
  history.replaceState(null, "", "http://localhost/");
});
