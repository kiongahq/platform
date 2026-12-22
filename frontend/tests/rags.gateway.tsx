// Invoked by TestRAGConsoleThroughGateway against a disposable loopback server.
import "./setup-dom";
import assert from "node:assert/strict";
import React from "react";
import { render, fireEvent, waitFor, cleanup } from "@testing-library/react";
import { RagsView } from "../features/rags/RagsView";

async function run() {
  const [origin, project] = process.argv.slice(2);
  assert.match(origin, /^http:\/\/127\.0\.0\.1:\d+$/);
  const realFetch = globalThis.fetch;
  globalThis.fetch = (path, options) => {
    const url = new URL(String(path), origin);
    assert.equal(url.origin, origin);
    return realFetch(url, options);
  };
  window.confirm = () => true;
  const view = render(<RagsView project={project} resource="" view="rags"
    identity={{subject:"user-1",roles:["user"],services:["langflow"],mode:"local",permissions:{}}} onNavigate={() => {}}/>);
  const fill = (label: string, value: string) => fireEvent.change(view.getByLabelText(label), {target:{value}});
  const find = (text: string | RegExp) => view.findByText(text, {}, {timeout:10000});
  async function click(name: string) {
    const button = await waitFor(() => {
      const control = view.getByRole("button", {name});
      assert.equal(control.matches(":disabled"),false);
      return control;
    }, {timeout:10000});
    fireEvent.click(button);
  }
  try {
    await click("New RAG");
    fill("RAG name","Harbor guide");
    fill("New local base","Timetables");
    await click("Create & select");
    await click("Create RAG");
    await find("Sources");
    fill("Source name","timetable.md");
    fill("Source text","The Aurora ferry departs at 07:45.");
    await click("Add & index");
    await find(/revision 1 · ready · 1 chunks/);
    fill("Question","When does the Aurora ferry depart?");
    await click("Preview prompts");
    await find(/Question \(JSON string\)/);
    fill("System prompt","Report the ferry time.");
    fill("User prompt","Find {{question}} in {{context}}");
    fill("Blocked terms","restricted");
    await click("Preview prompts");
    await find(/Report the ferry time\./);
    await click("Save & reindex");
    await find(/Revision 3 · ready/);
    await click("Ask RAG");
    await find("The Aurora ferry departs at 07:45. [1]");
    await find(/\[1\] timetable.md/);
    fill("Question","Restricted");
    await click("Ask RAG");
    await find(/matches a blocked term/);
    await click("Replace");
    fill("Source text","Aurora ferry departs at 09:30.");
    await click("Replace & index");
    await find(/revision 2 · ready/);
    await click("Reindex");
    fill("Question","Aurora ferry");
    await click("Ask RAG");
    await find("Aurora ferry departs at 09:30. [1]");
    assert.equal(view.queryByText(/07:45/),null);
    await click("Delete RAG");
    await find("New RAG");
    console.log("RAG console and gateway passed. Cited ferry time changed from 07:45 to 09:30.");
  } finally {
    cleanup();
    globalThis.fetch = realFetch;
  }
}

run().catch(error => { console.error(error); process.exitCode = 1; });
