import './setup-dom';
import {test, afterEach} from 'node:test';
import assert from 'node:assert/strict';
import React from 'react';
import {render, fireEvent, waitFor, cleanup, act} from '@testing-library/react';
import {AgentDesigner} from '../features/designer/AgentDesigner';
afterEach(cleanup);
const identity:any={subject:'admin',roles:['admin'],services:[],permissions:{agents_write:true}};
const design:any={id:'d1',project_id:'p1',name:'Original',revision:1,nodes:[{id:'input',kind:'input',name:'Input',x:40,y:100},{id:'prompt',kind:'prompt',name:'Prompt',x:300,y:100},{id:'output',kind:'output',name:'Output',x:600,y:100}],edges:[{from:'input',to:'prompt'},{from:'prompt',to:'output'}]};
test('saving a graph preserves edits made while the request is pending and handles omitted node config',async()=>{
 let finish!:(value:Response)=>void; let saving=false; const calls:any[]=[];
 globalThis.fetch=async(input,init)=>{const path=String(input);calls.push([path,init?.method]);if(init?.method==='PUT'){saving=true;return new Promise(resolve=>{finish=resolve;});}const body=path==='/api/v1/agent-designs'?{items:[design]}:path==='/api/v1/project-options'?{items:[{id:'p1',name:'Project'}]}:path.endsWith('/components')?{components:[{kind:'prompt',label:'Prompt',config:[{key:'template',label:'Template',type:'string'}]}]}:{items:[]};return new Response(JSON.stringify(body));};
 const view=render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={()=>{}}/>);
 await waitFor(()=>assert.equal((view.getByLabelText('Name') as HTMLInputElement).value,'Original'));
 fireEvent.click(view.container.querySelector('[data-design-select="prompt"]')!);
 assert.equal((view.getByRole('textbox',{name:'Template'}) as HTMLInputElement).value,'');
 fireEvent.change(view.getByLabelText('Name'),{target:{value:'Submitted'}});
 fireEvent.click(view.getByRole('button',{name:'Save revision'}));await waitFor(()=>assert.ok(saving));
 fireEvent.change(view.getByLabelText('Name'),{target:{value:'New edit'}});
 await act(async()=>{finish(new Response(JSON.stringify({...design,name:'Submitted',revision:2})));});
 await waitFor(()=>assert.match(view.getByText('Saved revision 2.').textContent||'',/Saved/));
 assert.equal((view.getByLabelText('Name') as HTMLInputElement).value,'New edit');
 assert.match(view.container.querySelector('#design-revision')?.textContent||'',/unsaved/i);
});

import {DesignStudio} from "../features/designer/DesignStudio";

test("the first save keeps the graph on the canvas while the address changes before the list refreshes", async () => {
  let saved = false;
  let release!: () => void;
  const held = new Promise<void>(resolve => { release = resolve; });
  globalThis.fetch = async (input, init) => {
    const path = String(input);
    if (path === "/api/v1/agent-designs" && init?.method === "POST") {
      saved = true;
      return Response.json(design);
    }
    if (path === "/api/v1/agent-designs") {
      if (!saved) return Response.json({items: []});
      await held;
      return Response.json({items: [design]});
    }
    if (path.endsWith("/templates")) return Response.json({items:[{id:"sample", name:design.name,graph:design}]});
    if (path.endsWith("/project-options")) return Response.json({items:[{id:"p1",name:"Project"}]});
    if (path.endsWith("/components")) return Response.json({components:[]});
    return Response.json({items:[]});
  };
  const page = (resource: string) => <AgentDesigner identity={identity} view="agent-designer" project="p1" resource={resource} onNavigate={()=>{}}/>;
  const view = render(page(""));
  const shown = () => {
    assert.equal((view.getByLabelText("Name") as HTMLInputElement).value, design.name);
    assert.ok(view.container.querySelector('[data-design-select="prompt"]'), "the graph left the canvas");
  };
  await view.findByRole("option", {name:"Original"});
  fireEvent.change(view.container.querySelector("#design-template")!,{target:{value:"sample"}});
  fireEvent.click(view.getByRole("button",{name:"Save revision"}));
  await view.findByText("Saved revision 1.");
  // The router reports the new address at once; the list is still the old one.
  view.rerender(page("d1"));
  shown();
  await act(async () => release());
  await view.findByRole("option", {name:"Original revision 1"});
  shown();
  assert.equal(view.container.querySelector("#design-revision")?.textContent, "Revision 1");
});

test("deploy confirmation can be dismissed without sending a deployment request", async () => {
  const writes: string[] = [];
  globalThis.fetch = async (input, init) => {
    if (init?.method === "POST") writes.push(String(input));
    return Response.json({items: String(input).endsWith("/versions")
      ? [{id:"v1",version:1,evaluation:{passed:true},created_at:"2026-12-26T00:00:00Z"}] : []});
  };
  Object.assign(window.HTMLDialogElement.prototype, {
    showModal(this: HTMLDialogElement) { this.open = true; },
    close(this: HTMLDialogElement) { this.open = false; },
  });
  const view = render(<DesignStudio draft={design} dirty={false} writable validation={null}
    onValidate={async()=>{}} onIssueNode={()=>{}} onSettingsChange={()=>{}} onOutputChange={()=>{}} onNodeStatus={()=>{}}/>);
  fireEvent.click(view.getByRole("tab",{name:"Versions"}));
  fireEvent.click(await view.findByRole("button",{name:"Deploy"}));
  await view.findByRole("dialog",{name:"Deploy version 1?"});
  fireEvent.click(view.getByRole("button",{name:"Cancel"}));
  assert.equal(view.queryByRole("dialog"),null);
  assert.deepEqual(writes,[]);
});

test("a new studio action clears the error of the last one, on every tab that saves", async () => {
  const nodeFormData = globalThis.FormData;
  globalThis.FormData = window.FormData as unknown as typeof FormData;
  globalThis.fetch = async (input, init) => {
    const path = String(input);
    if (init?.method === "PUT" && path.endsWith("/fixtures")) return Response.json({message:"Test cases refused."},{status:422});
    if (init?.method === "POST" && path.endsWith("/evaluations")) return Response.json({id:"age-1",status:"running"});
    if (init?.method === "POST" && path.endsWith("/publish")) return Response.json({version:3});
    return Response.json({items:[]});
  };
  const view = render(<DesignStudio draft={design} dirty={false} writable validation={null}
    onValidate={async()=>{}} onIssueNode={()=>{}} onSettingsChange={()=>{}} onOutputChange={()=>{}} onNodeStatus={()=>{}}/>);
  const fail = async () => {
    fireEvent.click(view.getByRole("tab",{name:"Tests"}));
    const save = await view.findByRole("button",{name:"Save test cases"}) as HTMLButtonElement;
    await waitFor(()=>assert.equal(save.disabled,false,"the saved cases have loaded"));
    fireEvent.click(save);
    await view.findByText("Test cases refused.");
  };
  for (const [tab, button, done] of [["Evaluations","Run evaluation","Evaluation started."],["Versions","Publish version",/Published v3|Nothing new to publish|published as version 3/]] as const) {
    await fail();
    fireEvent.click(view.getByRole("tab",{name:tab}));
    fireEvent.click(await view.findByRole("button",{name:button}));
    await view.findByText(done);
    assert.equal(!!view.queryByText("Test cases refused."),false,tab);
  }
  globalThis.FormData = nodeFormData;
});
