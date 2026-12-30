import './setup-dom';
import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import React from 'react';
import { render, fireEvent, waitFor, cleanup, within } from '@testing-library/react';
import { CaptureFlowForm, LangflowView } from '../features/langflow/LangflowView';
import { agentContractPayload, buildAgentDeployment, DeployAgentForm, AgentOperations } from '../features/agents/AgentsView';
Object.assign(globalThis,{FormData:window.FormData,self:window});
afterEach(cleanup);
const identity:any={subject:'owner',roles:['admin'],permissions:{agents_write:true},services:['agents','catalog']};
const projects=[{id:'p1',name:'Project one'},{id:'p2',name:'Project two'}];
function api(routes:Record<string,any>={}) {const calls:Array<{url:string;method:string;body:any}>=[];globalThis.fetch=async(input,init)=>{const url=String(input);calls.push({url,method:init?.method||'GET',body:init?.body?JSON.parse(String(init.body)):undefined});return {ok:true,status:200,text:async()=>JSON.stringify(routes[url]??{items:[]})} as Response;};return calls;}
test('capture choices track flow and project and include current snapshot revision',async()=>{
 const calls=api();let saved=false;const view=render(<CaptureFlowForm workspace={{id:'local'}} flows={[{id:'f1',name:'Flow one'},{id:'f2',name:'Flow two'}]} snapshots={[{id:'s1',workspace_id:'local',flow_id:'f1',project_id:'p1',name:'Snapshot one',revision:4},{id:'s2',workspace_id:'local',flow_id:'f2',project_id:'p2',name:'Snapshot two',revision:8}]} project="p1" projectOptions={projects.map(p=>({value:p.id,label:p.name}))} onSaved={()=>{saved=true}}/>);
 assert.ok(view.queryByText('Snapshot one revision 4'));assert.equal(view.queryByText('Snapshot two revision 8'),null);
 fireEvent.change(view.getByLabelText('Snapshot'),{target:{value:'s1'}});fireEvent.change(view.getByLabelText('Saved flow'),{target:{value:'f2'}});assert.equal((view.getByLabelText('Snapshot') as HTMLSelectElement).value,'');
 fireEvent.change(view.getByLabelText('Project'),{target:{value:'p2'}});fireEvent.change(view.getByLabelText('Snapshot'),{target:{value:'s2'}});fireEvent.click(view.getByRole('button',{name:'Save snapshot revision'}));await waitFor(()=>assert.equal(saved,true));assert.deepEqual(calls[0],{url:'/api/v1/langflow-workspaces/local/snapshots',method:'POST',body:{flow_id:'f2',project_id:'p2',snapshot_id:'s2',revision:8}});
});
test('deployment payload whitelists Go DTO fields and reserves capacity at maximum replicas',()=>{
 const values={project_id:'p1',name:'Help',version:'1',image:'registry/agent:1',graph_module:'agent:build',llm_backend:'mock',min_replicas:'1',max_replicas:'2',cpu:'500m',memory:'1Gi',gpu:0,gpu_type:'nvidia.com/gpu',tools:['search','search'],owner_subject:'intruder',snapshot_id:'forbidden'};
 assert.deepEqual(buildAgentDeployment(values,identity),{project_id:'p1',name:'Help',version:'1',image:'registry/agent:1',graph_module:'agent:build',llm_backend:'mock',replicas:1,autoscaling:{min_replicas:1,max_replicas:2},scaling:{metric:'requests',target:100},resources:{cpu:'500m',memory:'1Gi',gpu:0,gpu_type:'nvidia.com/gpu'},tools:['search']});
 assert.deepEqual(buildAgentDeployment({...values,scaling_metric:'cpu',scaling_target:65},identity).scaling,{metric:'cpu',target:65});
 assert.throws(()=>buildAgentDeployment({...values,scaling_metric:'cpu',scaling_target:150},identity),/percentage/);
 assert.throws(()=>buildAgentDeployment({...values,scaling_metric:'memory'},identity),/requests or CPU/);
 assert.throws(()=>buildAgentDeployment(values,{subject:'owner',roles:['user'],entitlements:{compute:{max_vms:2,gpus:0}}},[{owner_subject:'owner',replicas:1}]),/existing deployments/);
 assert.throws(()=>buildAgentDeployment({...values,max_replicas:0},identity),/positive minimum/);
 const imported=agentContractPayload({kind:'KiongaAgent',metadata:{name:'Imported'},spec:{replicas:{min:1,max:3},resources:{requests:{cpu:'1',memory:'2Gi','nvidia.com/gpu':1}},tools:[{name:'search'}]}});assert.deepEqual(imported.tools,['search']);assert.deepEqual(imported.autoscaling,{min_replicas:1,max_replicas:3});assert.equal(imported.resources.gpu,1);
});
test('framework selection retains entered fields and deployment posts registered tool names',async()=>{
 const calls=api();let deployed=false;const view=render(<DeployAgentForm identity={identity} project="p1" projects={projects} tools={[{name:'search',description:'Lookup'}]} existing={[]} onDeployed={()=>{deployed=true}}/>);
 fireEvent.change(view.getByLabelText('Name'),{target:{value:'Support'}});fireEvent.change(view.getByLabelText('Image'),{target:{value:'registry/support:1'}});fireEvent.change(view.getByLabelText('Framework'),{target:{value:'agno'}});assert.equal((view.getByLabelText('Name') as HTMLInputElement).value,'Support');
 fireEvent.click(view.getByRole('checkbox',{name:/search/}));fireEvent.click(view.getByRole('button',{name:'Deploy agent'}));await waitFor(()=>assert.equal(deployed,true));const posted=calls.filter(call=>call.method==='POST');assert.equal(posted.length,1);assert.equal(posted[0].body.graph_module,'agents.framework_examples:build_agno');assert.deepEqual(posted[0].body.tools,['search']);assert.deepEqual(posted[0].body.autoscaling,{min_replicas:1,max_replicas:1});assert.deepEqual(posted[0].body.scaling,{metric:'requests',target:100});assert.equal('min_replicas' in posted[0].body,false);
});
test('NOOA guidance says the runtime keeps it disabled with no opt-in flag',()=>{
 api();const view=render(<DeployAgentForm identity={identity} project="p1" projects={projects} tools={[]} existing={[]} onDeployed={()=>{}}/>);
 fireEvent.change(view.getByLabelText('Framework'),{target:{value:'nooa'}});
 assert.ok(view.queryByText(/refuses to start it until an isolated code sandbox is available/));assert.equal(view.queryByText(/KIONGA_ALLOW_CODE_EXECUTION/),null);
});
test('operations renders recorded series, unavailable latency and exact canary control',async()=>{
 const calls=api({'/api/v1/agents/a1/operations?hours=24':{totals:{requests:7,errors:1,p95_ms:null,input_tokens:35,output_tokens:12,cost_usd:0.012},success_rate:6/7,series:[{start:'2026-11-01T01:00:00Z',requests:7,errors:1,p95_ms:null,input_tokens:35,output_tokens:12,cost_usd:0.012}],siblings:[],timeline:[],recent_traces:[]}});
 const view=render(<AgentOperations agent={{id:'a1',name:'Support',canary_weight:10}} writable/>);await waitFor(()=>assert.equal(view.getAllByRole('img').length,3));assert.ok(within(view.getByText('Latency (ms)').closest('figure')!).getByText('Not measured in this window.'));assert.ok(view.getAllByText('Unavailable').length);assert.equal(view.getAllByText('$0.0120').length,2);fireEvent.change(view.getByLabelText('Canary weight (%)'),{target:{value:'35'}});fireEvent.click(view.getByRole('button',{name:'Update canary traffic'}));await waitFor(()=>assert.ok(calls.some(call=>call.method==='PUT')));assert.deepEqual(calls.find(call=>call.method==='PUT'),{url:'/api/v1/agents/a1/traffic',method:'PUT',body:{canary_weight:35}});
});
test('API and pgvector registrations use gateway DTO names without collection or base_url',async()=>{
 const calls=api({'/api/v1/langflow-workspaces':{mode:'local',items:[{id:'local',name:'Local canvas',state:'configured'}]},'/api/v1/project-options':{items:projects}});const view=render(<LangflowView view="langflow" identity={identity} project="p1" resource="" onNavigate={()=>{}}/>);await waitFor(()=>assert.ok(view.getByText('Local canvas')));
 fireEvent.click(view.getByRole('button',{name:'Register approved api connections'}));fireEvent.change(view.getByLabelText('Name'),{target:{value:'Approved'}});fireEvent.change(view.getByLabelText('Endpoint'),{target:{value:'https://api.example.test'}});fireEvent.change(view.getByLabelText('Secret reference'),{target:{value:'api-secret'}});fireEvent.click(view.getByRole('button',{name:/^Register$/}));await waitFor(()=>assert.ok(calls.some(call=>call.method==='POST')));assert.deepEqual(calls.find(call=>call.method==='POST')?.body,{project_id:'p1',name:'Approved',endpoint:'https://api.example.test',secret_ref:'api-secret',description:''});
 fireEvent.click(view.getByRole('button',{name:'Register knowledge bases'}));fireEvent.change(view.getByLabelText('Backend'),{target:{value:'pgvector'}});fireEvent.change(view.getByLabelText('Name'),{target:{value:'Knowledge'}});fireEvent.change(view.getByLabelText('PostgreSQL DSN reference'),{target:{value:'pg-secret'}});fireEvent.click(view.getByRole('button',{name:/^Register$/}));await waitFor(()=>assert.equal(calls.filter(call=>call.method==='POST').length,2));assert.deepEqual(calls.filter(call=>call.method==='POST')[1].body,{project_id:'p1',name:'Knowledge',dimensions:1536,dsn_ref:'pg-secret',backend:'pgvector'});
});
test('managed Langflow retains lifecycle, publication and rollback endpoints',async()=>{
 Object.assign(window.HTMLDialogElement.prototype,{showModal(this:HTMLDialogElement){this.setAttribute('open','')},close(this:HTMLDialogElement){this.removeAttribute('open')}});
 const calls=api({'/api/v1/langflow-workspaces':{mode:'kubernetes',items:[{id:'w1',name:'Hosted canvas',project_id:'p1',state:'stopped',cpu:1,memory_gb:2,storage_gb:10}]},'/api/v1/project-options':{items:projects},'/api/v1/langflow-snapshots':{items:[{id:'s1',name:'Flow',owner_subject:'owner',project_id:'p1',revision:3,history:[{revision:2}],active_agent_id:'new',active_revision:3}]},'/api/v1/agents':{items:[{id:'old',name:'Previous',snapshot_id:'s1',snapshot_revision:2,status:'ready'}]}});
 const view=render(<LangflowView view="langflow" identity={identity} project="p1" resource="" onNavigate={()=>{}}/>);await waitFor(()=>assert.ok(view.getByRole('button',{name:'Start'})));fireEvent.click(view.getByRole('button',{name:'Start'}));await waitFor(()=>assert.ok(calls.some(call=>call.url==='/api/v1/langflow-workspaces/w1/start')));
 fireEvent.click(await view.findByRole('button',{name:'Roll back to revision 2'}));await waitFor(()=>assert.ok(calls.some(call=>call.url.endsWith('/activate'))));assert.deepEqual(calls.find(call=>call.url.endsWith('/activate'))?.body,{agent_id:'old'});
 fireEvent.click(view.getByRole('button',{name:'Publish'}));fireEvent.change(view.getByLabelText('Revision'),{target:{value:'2'}});fireEvent.change(view.getByLabelText('Maximum replicas'),{target:{value:'3'}});fireEvent.click(view.getAllByRole('button',{name:'Publish'}).at(-1)!);await waitFor(()=>assert.ok(calls.some(call=>call.url.endsWith('/publish'))));assert.deepEqual(calls.find(call=>call.url.endsWith('/publish'))?.body,{revision:2,autoscaling:{min_replicas:1,max_replicas:3},resources:{cpu:'500m',memory:'1Gi'}});
});
