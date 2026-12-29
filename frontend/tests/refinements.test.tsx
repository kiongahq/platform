import './setup-dom';
import React from 'react';
import {test,afterEach,mock} from 'node:test';
import assert from 'node:assert/strict';
import {render,cleanup,waitFor,fireEvent} from '@testing-library/react';
import {Table,Facts} from '../features/operations/shared';
import {ResourceTable} from '../features/shared/View';
import {FileTree} from '../components/ui/FileTree';
import {GitHubConnection,githubName} from '../components/console/GitHubConnection';
afterEach(()=>{cleanup();mock.restoreAll();});
test('catalog versions with the same names remain distinct across table updates',()=>{
 const errors=mock.method(console,'error',()=>{});
 const rows=[{name:'churn-classifier',kind:'model',version:'v1'},{name:'churn-classifier',kind:'model',version:'v2'},{name:'churn-classifier',kind:'agent',version:'v1'}];
 const columns=[{key:'name',label:'Name'},{key:'version',label:'Version'}];
 const view=render(<Table rows={rows} columns={columns}/>);
 const first=view.container.querySelector('tbody tr');
 view.rerender(<Table rows={[rows[2],rows[1],rows[0]]} columns={columns}/>);
 assert.equal(view.container.querySelectorAll('tbody tr').length,3);
 assert.equal(view.container.querySelectorAll('tbody tr')[2],first);
 assert.equal(errors.mock.calls.length,0);
});
test('both shared tables label every cell and keep their table roles for phone cards',()=>{
 const columns=[{key:'name',label:'Team'},{key:'status',label:'Status'}],rows=[{id:'a',name:'desk',status:'succeeded'}],actions=()=><button>Open</button>;
 for(const [name,table] of [['operations',<Table rows={rows} columns={columns} actions={actions}/>],['shared',<ResourceTable rows={rows} columns={columns} actions={actions}/>]] as const){
  const view=render(table);
  const cells=[...view.container.querySelectorAll('tbody td')];
  assert.deepEqual(cells.map(cell=>cell.getAttribute('data-label')),['Team','Status',null],name);
  assert.ok(cells[2].classList.contains('record-actions'),name);
  assert.ok(view.container.querySelector('table.record-table[role=table]'),name);
  for(const [selector,role] of [['thead','rowgroup'],['tbody','rowgroup'],['tr','row'],['th','columnheader'],['td','cell']])
   for(const node of view.container.querySelectorAll(selector))assert.equal(node.getAttribute('role'),role,`${name} ${selector}`);
  view.unmount();
 }
 const empty=render(<ResourceTable rows={[]} columns={columns}/>);
 assert.equal(empty.container.querySelector('td.empty-state')?.getAttribute('role'),'cell');
});
test('resource facts separate collections, commands, S3 links and structured records',()=>{
 const view=render(<Facts value={{capabilities:['tests','ci'],scaffold_command:'kionga scaffold example',artifact:'s3://models/example/model.json',repository:{url:'https://github.com/org/repo'}}}/>);
 assert.deepEqual([...view.container.querySelectorAll('.fact-values li')].map(item=>item.textContent),['tests','ci']);
 assert.match(view.container.querySelector('.code-frame')?.textContent||'',/kionga scaffold example/);
 assert.equal(view.getByRole('link',{name:'model.json'}).getAttribute('href'),'/console/storage?bucket=models&key=example%2Fmodel.json');
 assert.equal(view.getByRole('link',{name:'example'}).getAttribute('href'),'/console/storage?bucket=models&prefix=example%2F');
 assert.equal(view.container.querySelector('.fact-structured')?.hasAttribute('open'),false);
});
test('produced files form nested expandable directories rather than flat paths',()=>{
 const view=render(<FileTree paths={['src/app/main.py','src/app/util.py','tests/test_app.py','README.md','src/app/main.py']}/>);
 assert.equal(view.container.querySelectorAll('.file-tree-leaf').length,4);
 assert.equal(view.container.querySelectorAll('details').length,3);
 assert.equal(view.container.querySelector('summary')?.textContent,'src');
 assert.equal(view.container.querySelector('details details summary')?.textContent,'app');
});
test('addresses of one GitHub repository have one name, and any other address has none',()=>{
 for(const same of ['https://github.com/org/model','https://github.com/org/%6Dodel','https://www.github.com:443//Org/model.git/','git@github.com:org/model.git','git@GitHub.com.:/org/model'])assert.equal(githubName(same),'org/model',same);
 // SSH sends the path as it is written. This names another repository.
 assert.equal(githubName('git@github.com:org/%6Dodel.git'),'org/%6dodel');
 for(const other of ['https://github.com:8443/org/model','https://gitlab.com/org/model','https://github.com.example.net/org/model','https://git.example.com/github.com/org/model','git@git.example.com:org/model.git','git@[2001:db8::7]:org/model','','https://github.com/org/%zz','https://github.com:65536/org/model','org/model','git@ｇithub.com:org/model.git','https://ｇithub.com/org/model','https://gİthub.com/org/model','git@gith\u00adub.com:org/model.git'])assert.equal(githubName(other),'',other);
});
test('an address that cannot be read matches no project',async()=>{
 const posts:string[]=[];
 globalThis.fetch=async(input,options)=>{const path=String(input);if(options?.method&&options.method!=='GET')posts.push(options.method+' '+path);
 const result=path==='/api/v1/settings/github'?{connected:true,configured:true,username:'alice'}:path==='/api/v1/settings/github/repositories'?{items:[{id:1,full_name:'org/odd',html_url:'https://github.com/org/%zz',default_branch:'main'}]}:path==='/api/v1/projects'?[{id:'prj-none'},{id:'prj-broken',repository:{url:'https://github.com/other/%zz'}}]:{};
 return new Response(JSON.stringify(result),{status:200});};
 const view=render(<GitHubConnection canImport/>);
 fireEvent.click(await view.findByRole('checkbox'));
 fireEvent.click(view.getByRole('button',{name:'Sync 1 selected'}));
 await waitFor(()=>assert.deepEqual(posts,['POST /api/v1/projects']));
});
test('GitHub synchronization imports selected repositories through authorized project endpoints',async()=>{
 const calls:{path:string;method:string;body:any}[]=[];
 globalThis.fetch=async(input,options)=>{const path=String(input),method=options?.method||'GET';calls.push({path,method,body:options?.body?JSON.parse(String(options.body)):null});
 const result=path==='/api/v1/settings/github'?{connected:true,configured:true,username:'alice',oauth_configured:false}:path==='/api/v1/settings/github/repositories'?{items:[{id:1,full_name:'org/existing',html_url:'https://github.com/org/existing',default_branch:'main'},{id:2,full_name:'org/new',html_url:'https://github.com/org/new',default_branch:'dev'},{id:3,full_name:'org/ssh',html_url:'https://github.com/org/ssh',default_branch:'trunk'},{id:4,full_name:'org/dot',html_url:'https://github.com/org/dot',default_branch:'main'},{id:5,full_name:'org/www',html_url:'https://github.com/org/www',default_branch:'main'},{id:6,full_name:'org/model',html_url:'https://github.com/org/model',default_branch:'main'},{id:7,full_name:'org/slash',html_url:'https://github.com/org/slash',default_branch:'main'}]}:path==='/api/v1/projects'?[{id:'prj-existing',repository:{url:'https://github.com/org/existing.git'}},{id:'prj-ssh',repository:{url:'git@github.com:Org/ssh.git'}},{id:'prj-dot',repository:{url:'git@GitHub.com.:org/dot.git'}},{id:'prj-www',repository:{url:'https://www.github.com:443/org/www/'}},{id:'prj-escaped',repository:{url:'https://github.com/org/%6Dodel'}},{id:'prj-slash',repository:{url:'https://github.com//org/slash'}},{id:'prj-broken',repository:{url:'https://github.com/org/%zz'}},{id:'prj-none'}]:{};
 return new Response(JSON.stringify(result),{status:200});};
 const view=render(<GitHubConnection canImport/>);
 await waitFor(()=>assert.equal(view.getAllByRole('checkbox').length,7));
 view.getAllByRole('checkbox').forEach(input=>fireEvent.click(input));
 fireEvent.click(view.getByRole('button',{name:'Sync 7 selected'}));
 await waitFor(()=>assert.match(view.container.textContent||'',/7 project connections synchronized/));
 const created=calls.find(call=>call.path==='/api/v1/projects'&&call.method==='POST');
 assert.equal(calls.filter(call=>call.method==='POST').length,1,'a project with the SSH address of a repository is that repository');
 assert.equal(created?.body.repository_url,'https://github.com/org/new');
 assert.equal(created?.body.default_branch,'dev');
 const updated=calls.find(call=>call.path==='/api/v1/projects/prj-existing/repository'&&call.method==='PUT');
 assert.deepEqual(updated?.body,{url:'https://github.com/org/existing',default_branch:'main'});
 assert.deepEqual(calls.find(call=>call.path==='/api/v1/projects/prj-ssh/repository')?.body,{url:'git@github.com:Org/ssh.git',default_branch:'trunk'});
 assert.equal(calls.find(call=>call.path==='/api/v1/projects/prj-dot/repository')?.body.url,'git@GitHub.com.:org/dot.git');
 assert.equal(calls.find(call=>call.path==='/api/v1/projects/prj-www/repository')?.body.url,'https://github.com/org/www');
 assert.equal(calls.find(call=>call.path==='/api/v1/projects/prj-escaped/repository')?.body.url,'https://github.com/org/model');
 assert.equal(calls.find(call=>call.path==='/api/v1/projects/prj-slash/repository')?.body.url,'https://github.com/org/slash');
});
