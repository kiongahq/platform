import "./setup-dom";
import { test, afterEach } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import React from "react";
import { render, fireEvent, cleanup, waitFor } from "@testing-library/react";
import { RagsView } from "../features/rags/RagsView";
import type { Library, Rag } from "../features/rags/types";

const originalFetch = globalThis.fetch;
const originalConfirm = window.confirm;
afterEach(() => {cleanup(); globalThis.fetch = originalFetch; window.confirm = originalConfirm;});
const defaults = {
  mode: "extractive" as const, chunk_size: 120, overlap: 20, min_score: .08, top_k: 4,
  temperature: .2, max_tokens: 512, system_prompt: "Use evidence.", user_prompt: "{{question}}\n{{context}}", blocked_terms: [],
};
const base = {id:"kb", name:"Guide", project_id:"p", backend:"local" as const};
const item: Rag = {
  project_id:"p", id:"a", knowledge_base_ids:["kb"], revision:1, name:"Help", chunks:0,
  settings: defaults, sources: [], status:"empty",
};
function setup({viewer = false, saved = false, resource = "", model = false} = {}) {
  const data: Library = {
    defaults, embedding_available:false, model_available:model,
    items: saved ? [{...item, ...(model && {chunks:1, status:"ready" as const, sources:[{id:"doc",knowledge_base_id:"kb",name:"Hours",revision:1,status:"ready" as const,chunks:1}], settings:{...defaults, mode:"model" as const}})}] : [], bases: [
      {...base, id:"hidden", name:"Other project", project_id:"other"},
      {...base, id:"remote", name:"Manual", backend:"qdrant"},
      ...(saved ? [base] : []),
    ],
  };
  const calls: {method: string; url: string; body: any}[] = [];
  window.confirm = () => true;
  const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), {status});
  globalThis.fetch = async (input, options) => {
    const url = String(input);
    const method = options?.method || "GET";
    const body = options?.body ? JSON.parse(String(options.body)) : undefined;
    calls.push({method, url, body});
    if (url === "/api/v1/project-options") return json({items:[{id:"p",name:"Project"}]});
    if (url === "/api/v1/rags" && method === "GET") return json(data);
    if (url === "/api/v1/rags/bases") { data.bases.push(base); return json(base,201); }
    if (url === "/api/v1/rags") {data.items = [{...item,...body}]; return json(data.items[0],201);}
    const r = data.items[0];
    if (url === "/api/v1/rags/a/sources/doc/selection" && r.sources) {
      const source = r.sources[0];
      source.enabled = body.enabled;
      source.revision++;
      source.status = body.enabled ? "ready" : "excluded";
      source.chunks = body.enabled ? 1 : 0;
      r.status = body.enabled ? "ready" : "empty";
      return json(r);
    }
    if (url === "/api/v1/rags/a/sources" || url === "/api/v1/rags/a/sources/doc") {
      if (method === "DELETE") {r.sources = []; r.status = "empty"; return new Response(null,{status:204});}
      if (body.text === "invalid") return json({message:"No readable text"},422);
      r.sources = [{id:"doc",knowledge_base_id:"kb",name:body.name,revision:(body.revision || 0)+1,status:"ready",chunks:1,...(/\.csv$/.test(body.name) ? {note:"Indexed as plain text, without column names, because it is not valid CSV."} : {})}];
      r.status = "ready"; r.chunks = 1;
      return json(r);
    }
    if (url === "/api/v1/rags/a" && method === "PUT") {
      data.items = [{...r, ...body, revision:2}]; return json(data.items[0]);
    }
    if (url === "/api/v1/rags/a/preview") return json({status:"preview",system:body.settings.system_prompt,user:"Rendered question"});
    if (url === "/api/v1/rags/a/query") {
      if (body.question === "forbidden") return json({message:"Guardrail denied request"},403);
      if (body.question === "uncovered") return json({status:"no_evidence",answer:"",citations:[{source_id:"doc",source_name:"harbor.md",knowledge_base_id:"kb",text:"Open on Monday",revision:1,chunk:1,score:.185}]});
      if (body.question === "heading") return json({status:"answered",answer:"## Refunds [7]\n\nWithin 21 days. [1]\n\nOpen on Monday [2]",citations:[
        {source_id:"doc",source_name:"Refunds",knowledge_base_id:"kb",text:"Café 😀 Within 21 days.\n\n## Refunds [7]\n\nWithin 21 days. Keep the receipt.",revision:1,chunk:1,score:.9,quote:{start:24,end:55}},
        {source_id:"doc",source_name:"Hours",knowledge_base_id:"kb",text:"Open on Monday",revision:1,chunk:2,score:.8,quote:{start:0,end:14}}]});
      if (body.question === "older gateway") return json({status:"answered",answer:"Monday [1]",citations:[{source_id:"doc",source_name:"Hours",knowledge_base_id:"kb",text:"Open on Monday",revision:1,chunk:1,score:.9}]});
      if (body.question === "unknown") return json({status:"no_evidence"});
      return json({status:"answered",answer:"Monday [1]",citations:[{source_id:"doc",source_name:"Hours",knowledge_base_id:"kb",text:"Open on Monday",revision:1,chunk:1,score:.9,quote:{start:8,end:14}}]});
    }
    if (url === "/api/v1/rags/a" && method === "DELETE") {data.items = [];return new Response(null,{status:204});}
    if (url.endsWith("/reindex")) return json(r);
    return json({message:"Unknown route"},404);
  };
  const view = render(<RagsView project="p" resource={resource} view="rags" identity={{subject:"user",roles:[viewer?"viewer":"user"],services:["langflow"],mode:"local",permissions:{}}} onNavigate={()=>{}}/>);
  const fill = (label:string,value:string) => fireEvent.change(view.getByLabelText(label),{target:{value}});
  const click = async(name:string) => {
    const button = await view.findByRole("button",{name}, {timeout:4000});
    await waitFor(() => assert.equal(button.matches(":disabled"),false),{timeout:4000});
    fireEvent.click(button);
  };
  const find = (text:string|RegExp) => view.findByText(text,{}, {timeout:8000});
  return {view,calls,fill,click,find};
}

test("RAG editor scopes knowledge, previews draft roles and queries only the saved configuration", async () => {
  const {view, calls, fill, click, find} = setup();
  await click("New RAG");
  assert.equal(view.queryByText(/Other project/),null);
  assert.equal(view.getByRole("checkbox",{name:/Manual/}).matches(":disabled"),true);
  assert.equal((view.getByLabelText("User prompt") as HTMLTextAreaElement).value,defaults.user_prompt);
  fill("New local base","Guide");
  fill("RAG name","Help");
  await click("Create & select");
  await click("Create RAG");
  await find("Sources");
  assert.deepEqual(calls.find(c => c.method === "POST" && c.url === "/api/v1/rags")?.body.knowledge_base_ids,["kb"]);
  fill("Source name","Hours"); fill("Source text","invalid");
  await click("Add & index");
  await find("No readable text");
  fill("Source text","Open on Monday");
  await click("Add & index");
  await find("Hours");
  fill("System prompt","Cite sources");
  fill("Blocked terms","secret\nforbidden");
  fill("Question","When?");
  await click("Preview prompts");
  await find("Rendered question");
  assert.equal(view.getByRole("button",{name:"Ask RAG"}).matches(":disabled"),true);
  await click("Save & reindex");
  await click("Ask RAG");
  assert.deepEqual(calls.find(c => c.method === "PUT")?.body.settings.blocked_terms,["secret","forbidden"]);
  assert.deepEqual(calls.find(c => c.url.endsWith("/query"))?.body,{question:"When?"});
  await find("Monday [1]");
  await find(/quotes the closest sentence or line of each passage/);
  view.getByRole("heading",{name:"Evidence"});
  fireEvent.click(view.getByText(/^\[1\] Hours/));
  const passage = view.container.querySelector("blockquote");
  assert.equal(passage?.textContent,"Open on Monday");
  assert.equal(passage?.querySelector("mark")?.textContent,"Monday");
  assert.equal(passage?.closest("details")?.open,true);
  fill("Question","unknown"); await click("Ask RAG");
  await find(/No passage reached the minimum score/);
  assert.ok(!view.queryByText("Closest passages"));
  fill("Question","forbidden"); await click("Ask RAG");
  await find("Guardrail denied request");
  assert.equal(view.queryByText("Monday [1]"),null);
  await click("Replace"); fill("Source text","Open on Friday");
  await click("Replace & index");
  await find(/Guide · revision 2/);
  assert.deepEqual(calls.find(c => c.url.endsWith("/sources/doc"))?.body,{revision:1,name:"Hours",text:"Open on Friday"});
  const include = view.getByLabelText("Include Hours");
  await waitFor(() => assert.equal(include.matches(":disabled"), false),{timeout:4000});
  fireEvent.click(include);
  await find(/revision 3 · excluded/);
  assert.deepEqual(calls.find(c => c.url.endsWith("/selection"))?.body,{revision:2,enabled:false});
  assert.equal(view.getByRole("button",{name:"Ask RAG"}).matches(":disabled"),true);
  await click("Reindex"); await click("Remove"); await click("Delete RAG");
  await find("New RAG");
  assert.equal(calls.filter(c => c.method === "DELETE").length,2);
});

test("an answer of the model says that it is one quote", async () => {
  const {view, fill, click, find} = setup({saved:true, resource:"a", model:true});
  await waitFor(() => assert.ok(view.getByLabelText("Question")));
  fill("Question","When?"); await click("Ask RAG");
  await find(/one quote from one passage\. Ask each part of a longer question on its own/);
  assert.equal(view.queryByText(/closest sentence or line/),null);
});

test("progress and errors of a question show beside it, those of a save at the top", async () => {
  const {view, fill, click, find} = setup({saved:true, resource:"a", model:true});
  const inTest = (node: Element) => !!node.closest(".panel")?.querySelector("h3")?.textContent?.includes("Test retrieval");
  await waitFor(() => assert.ok(view.getByLabelText("Question")));
  const reply = globalThis.fetch;
  let release = () => {};
  const held = new Promise<void>(resolve => { release = resolve; });
  globalThis.fetch = async (input, options) => { if (String(input).endsWith("/query")) await held; return reply(input, options); };
  fill("Question","forbidden"); await click("Ask RAG");
  const bar = await view.findByRole("progressbar",{name:"Retrieving evidence…"});
  assert.equal(inTest(bar),true);
  assert.equal(view.getAllByRole("progressbar").length,1);
  release();
  assert.equal(inTest(await find("Guardrail denied request")),true);
  assert.equal(view.getAllByText("Guardrail denied request").length,1);
  fill("RAG name",""); await click("Save & reindex");
  assert.equal(inTest(await find(/enter a name and choose/)),false);
});

test("read-only users cannot create, modify, test or remove a RAG", async () => {
  const {view,click,calls} = setup({viewer:true,saved:true});
  assert.equal(view.queryByText("New RAG"),null);
  await click("Open Help");
  assert.equal(view.getByLabelText("System prompt").matches(":disabled"),true);
  assert.equal(view.queryByText("Ask RAG"),null);
  assert.equal(view.queryByText("Delete RAG"),null);
  assert.equal(calls.some(c => c.method !== "GET"), false);
});

test("failed save and failed refresh preserve the unsaved prompt", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  fill("System prompt","Keep my draft");
  globalThis.fetch = async (_,options) => {
    throw new Error(options?.method === "PUT" ? "Save interrupted" : "Library offline");
  };
  await click("Save & reindex");
  await find(/Refresh failed/);
  await find(/Save interrupted/);
  assert.equal((view.getByLabelText("System prompt") as HTMLTextAreaElement).value,"Keep my draft");
});

for (const failure of ["expired session","missing item"]) {
  test("editor recovers unsaved work after " + failure, async () => {
    const {view,fill,click,find} = setup({saved:true});
    await click("Open Help");
    fill("System prompt","Keep this prompt");
    const healthy = globalThis.fetch;
    globalThis.fetch = async (_,options) => {
      const status = failure === "expired session" ? 401 : options?.method === "PUT" ? 503 : 200;
      return new Response(JSON.stringify({items:[],bases:[],defaults}),{status});
    };
    await click("Save & reindex");
    await find(/Refresh failed/);
    assert.equal(view.queryByRole("button",{name:"Save & reindex"}), null);
    globalThis.fetch = healthy;
    await click("Retry refresh");
    await view.findByRole("button",{name:"Save & reindex"});
    assert.equal((view.getByLabelText("System prompt") as HTMLTextAreaElement).value,"Keep this prompt");
  });
}

for (const saved of [false, true]) {
  test("session recovery retains " + (saved ? "pasted source text" : "a new RAG"), async () => {
    const {view,fill,click,find} = setup({saved});
    await click(saved ? "Open Help" : "New RAG");
    const field = saved ? "Source text" : "RAG name";
    if (saved) fill("Source name","Guide");
    fill(field,"Unsaved example");
    const healthy = globalThis.fetch;
    globalThis.fetch = async () => new Response("{}", {status:401});
    fireEvent(window, new window.Event("kionga:refresh"));
    await find(/Refresh failed/);
    globalThis.fetch = healthy;
    await click("Retry refresh");
    await waitFor(() => assert.equal(!!view.queryByText(/Refresh failed/),false));
    assert.equal((view.getByLabelText(field) as HTMLInputElement).value,"Unsaved example");
  });
}

/** The part of the page a message stands in: the panel or form section around it. */
const standsWith = (message: HTMLElement, control: HTMLElement) => {
  const row = control.closest(".button-row, .rag-inline, .rag-base, .toolbar") || control;
  return row.nextElementSibling === message;
};

test("each RAG action reports its error beside itself and leaves the other messages alone", async () => {
  const {view,fill,click} = setup({saved:true});
  await click("Open Help");
  const working = globalThis.fetch;
  const refuse = (match: string, method: string, message: string) => {
    const next = globalThis.fetch;
    globalThis.fetch = async (input, options) => String(input).endsWith(match) && options?.method === method
      ? new Response(JSON.stringify({message}), {status:422}) : next(input, options);
  };
  refuse("/preview","POST","The question matches a blocked term.");
  refuse("/rags/a","PUT","The name is already used.");
  refuse("/rags/a","DELETE","The RAG is in use.");
  refuse("/bases","POST","The base name is already used.");
  const alert = (text: string) => view.findByText(text, {selector:'[role="alert"]'}, {timeout:4000});

  fill("Question","a blocked question");
  await click("Preview prompts");
  assert.ok(standsWith(await alert("The question matches a blocked term."), view.getByRole("button",{name:"Ask RAG"})));

  fill("RAG name","Other");
  assert.ok(view.queryByText("The question matches a blocked term."), "editing the name keeps the message about the question");
  await click("Save & reindex");
  assert.ok(standsWith(await alert("The name is already used."), view.getByRole("button",{name:"Save & reindex"})));

  assert.ok(view.queryByText("The question matches a blocked term."), "a save that failed keeps the message about the question");

  fill("Question","another question");
  assert.ok(view.queryByText("The name is already used."), "editing the question keeps the message about the name");
  await click("Preview prompts");
  await alert("The question matches a blocked term.");
  fill("Question","a third question");
  assert.equal(view.queryByText("The question matches a blocked term."), null);
  fill("RAG name","Third");
  assert.equal(view.queryByText("The name is already used."), null);
  await click("Discard edits");

  fill("New local base","Guide");
  await click("Create & select");
  assert.ok(standsWith(await alert("The base name is already used."), view.getByRole("button",{name:"Create & select"})));
  fill("New local base","");
  assert.equal(view.queryByText("The base name is already used."), null);

  await click("Delete RAG");
  assert.ok(standsWith(await alert("The RAG is in use."), view.getByRole("button",{name:"Delete RAG"})));
  globalThis.fetch = working;
});

test("a refused source keeps its message beside Add & index until the source is edited", async () => {
  const {view,fill,click} = setup({saved:true});
  await click("Open Help");
  fill("Source name","Hours"); fill("Source text","invalid");
  await click("Add & index");
  const message = await view.findByText("No readable text", {selector:'[role="alert"]'}, {timeout:4000});
  assert.ok(standsWith(message, view.getByRole("button",{name:"Add & index"})));
  fill("Source text","Open on Monday");
  assert.equal(view.queryByText("No readable text"), null);
});

test("the keyboard stays on the button after a refused question", async () => {
  const {view,fill,click} = setup({saved:true});
  await click("Open Help");
  let answer = () => {};
  globalThis.fetch = () => new Promise(resolve => {
    answer = () => resolve(new Response(JSON.stringify({message:"Refused"}), {status:422}));
  });
  fill("Question","anything");
  const button = view.getByRole("button",{name:"Preview prompts"}) as HTMLButtonElement;
  button.focus();
  fireEvent.click(button);
  // A browser moves focus to the page once the focused button is disabled. This
  // DOM does not, and refuses to blur a disabled button, so enable it for the blur.
  await waitFor(() => assert.equal(button.disabled, true));
  button.disabled = false; button.blur(); button.disabled = true;
  assert.ok(document.activeElement === document.body, "focus is lost while the question is sent");
  answer();
  await view.findByText("Refused");
  assert.ok(document.activeElement === button, "focus is back on " + document.activeElement?.outerHTML.slice(0, 80));
});

test("one chunk is counted in the singular everywhere", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  fill("Source name","Hours"); fill("Source text","Open on Monday");
  await click("Add & index");
  await find(/Guide · revision 1/);
  assert.match(view.container.textContent || "", /1 local chunk(?!s)/);
  assert.doesNotMatch(view.container.textContent || "", /\b1 (local )?chunks/);
});

test("a base row and a RAG row line their button up with the text", async () => {
  const {view,click} = setup({saved:true});
  await view.findByRole("button",{name:"Open Help"});
  await click("New RAG");
  const remove = await view.findByRole("button",{name:"Delete base"});
  assert.ok(remove.parentElement?.classList.contains("rag-base"));
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /\.rag-base \{[^}]*align-items: center;[^}]*justify-content: space-between/);
  assert.match(css, /\.rag-view > \.panel\.toolbar > div \{ flex: 1; min-width: 0; \}/);
});

test("saved RAG links reopen the editor and clear the resource on return", async () => {
  const {click} = setup({saved:true, resource:"a"});
  await click("All RAGs");
  await click("Open Help");
  assert.equal(new URL(window.location.href).searchParams.get("resource"),"a");
  await click("All RAGs");
  assert.equal(new URL(window.location.href).searchParams.has("resource"),false);
});

test("evidence highlights a quote that spans a heading and the text below it", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  fill("Source name","Refunds"); fill("Source text","Refund policy");
  await click("Add & index");
  await find(/revision 1 · ready/);
  fill("Question","heading"); await click("Ask RAG");
  assert.equal((await view.findAllByText(/^\[1\]/)).length,1);
  const marks = [...view.container.querySelectorAll("blockquote mark")].map(mark => mark.textContent);
  assert.deepEqual(marks,["## Refunds [7]\n\nWithin 21 days.","Open on Monday"]);
  // An older gateway does not say which part it quoted.
  fill("Question","older gateway"); await click("Ask RAG");
  await find("Monday [1]");
  assert.equal(view.container.querySelector("blockquote")?.textContent,"Open on Monday");
  assert.equal(view.container.querySelectorAll("mark").length,0);
});

test("a source says how its CSV was indexed and an empty file shows an error", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  const input = view.getByLabelText("Text, Markdown, CSV or Word file");
  for (const name of ["Empty.docx","empty.md"]) {
    fireEvent.change(input,{target:{files:[Object.assign(new window.File([],name), {arrayBuffer: async () => new ArrayBuffer(0)})]}});
    await find("This file is empty. Choose a file with text in it.");
    assert.equal(view.getByRole("button",{name:"Add & index"}).matches(":disabled"),true);
    await waitFor(() => assert.equal(input.matches(":disabled"),false));
    fill("Source name","x"); await click("Cancel source");
    assert.ok(!view.queryByText(/This file is empty/));
  }
  fill("Source name","plans.csv"); fill("Source text","a,b");
  await click("Add & index");
  await find("Indexed as plain text, without column names, because it is not valid CSV.");
});

test("a Word file is sent to the gateway unread and other binary files are refused", async () => {
  const {view,calls,click,find} = setup({saved:true});
  await click("Open Help");
  const input = view.getByLabelText("Text, Markdown, CSV or Word file");
  const file = (bytes:number[], name:string) => Object.assign(new window.File([],name), {arrayBuffer: async () => new Uint8Array(bytes).buffer});
  fireEvent.change(input,{target:{files:[file([37,80,68,70],"report.pdf")]}});
  await find(/or a Word \.docx file up to 2 MiB/);
  assert.equal(view.getByRole("button",{name:"Add & index"}).matches(":disabled"),true);
  fireEvent.change(input,{target:{files:[file([80,75,3,4,255,0],"Refunds.docx")]}});
  await waitFor(() => assert.equal((view.getByLabelText("Source name") as HTMLInputElement).value,"Refunds.docx"));
  assert.equal(view.getByLabelText("Source text").matches(":disabled"),true);
  await click("Add & index");
  await find(/revision 1 · ready/);
  assert.deepEqual(calls.find(c => c.url.endsWith("/sources"))?.body,{knowledge_base_id:"kb",name:"Refunds.docx",file:"UEsDBP8A"});
  await waitFor(() => assert.equal(view.getByLabelText("Source text").matches(":disabled"),false));
});

test("passages that do not answer the question are not reported as a low score", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  fill("Source name","Hours"); fill("Source text","Open on Monday");
  await click("Add & index");
  await find(/revision 1 · ready · 1 chunk$/);
  await find(/· 1 local chunk$/);
  fill("Question","uncovered"); await click("Ask RAG");
  await find(/The sources found do not answer this question/);
  view.getByRole("heading",{name:"Closest passages"});
  view.getByText("[1] harbor.md · 0.185");
  assert.ok(!view.queryByText(/minimum score\./));
});

test("each passage has one control", async () => {
  const {view,fill,click,find} = setup({saved:true});
  await click("Open Help");
  fill("Source name","Hours"); fill("Source text","Open on Monday");
  await click("Add & index");
  await find(/revision 1 · ready/);
  fill("Question","When?"); await click("Ask RAG");
  await find("Monday [1]");
  assert.equal(view.container.querySelectorAll("details blockquote").length,1);
  assert.ok(!view.queryByRole("button",{name:/evidence/i}));
});

test("deleting sits apart from testing and base rows and selects share one style", async () => {
  const {view,click} = setup({saved:true});
  await click("Open Help");
  const section = view.getByRole("region",{name:"Delete this RAG"});
  const remove = view.getByRole("button",{name:"Delete RAG"});
  assert.ok(section.contains(remove) && remove.closest(".button-row"));
  assert.ok(!section.contains(view.getByLabelText("Question")));
  for (const label of ["Project","Answer mode","Local knowledge base"])
    assert.ok(view.getByLabelText(label).closest(".select-control"),label);
  const rows = [...view.container.querySelectorAll(".rag-option")].filter(row => row.textContent?.includes("·"));
  assert.ok(rows.length && rows.every(row => row.parentElement?.className === "rag-base"));
});

test("RAG choices use the shared dropdown, and bare groups and file pickers match the other controls", async () => {
  const {view, find} = setup({saved:true, resource:"a"});
  await find("Sources");
  const selects = Array.from(view.container.querySelectorAll("select"));
  assert.ok(selects.length > 0);
  for (const select of selects) assert.ok(select.closest(".select-control"), select.closest("label")?.textContent || "select");
  const css = readFileSync(join(import.meta.dirname, "../app/globals.css"), "utf8");
  assert.match(css, /(?:^|\s)fieldset \{[^}]*border-radius: var\(/m);
  assert.match(css, /::file-selector-button \{[^}]*border-radius: var\(/);
});
