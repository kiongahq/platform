import './setup-dom';
import {test, afterEach} from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import React from 'react';
import {render, fireEvent, waitFor, cleanup, within} from '@testing-library/react';
import {AgentDesigner} from '../features/designer/AgentDesigner';
afterEach(cleanup);

const identity: any = {subject: 'admin', roles: ['admin'], services: [], permissions: {agents_write: true}};
const registry = JSON.parse(readFileSync(new URL('../../go/internal/agentgraph/components.v1.json', import.meta.url), 'utf8'));
const vectorHelp = /hashing embedder/, textHelp = /Searched by text/, empty = /No knowledge you can search in this project/;
const local = {id: `kb-${'a'.repeat(64)}`, project_id: 'p1', name: 'Shipping · Manual', backend: 'local', dimensions: 0};
const vector = {id: 'kb-1', project_id: 'p1', name: 'Runbooks', backend: 'qdrant', dimensions: 384};

async function knowledgeNode(bases: () => Response) {
  const design = {id: 'd1', project_id: 'p1', name: 'Assistant', revision: 1, edges: [], nodes: [
    {id: 'kb', kind: 'knowledge', name: 'Search', x: 0, y: 0}, {id: 'tool', kind: 'tool', name: 'Tool', x: 0, y: 200}]};
  const calls: string[] = [];
  let answered = false;
  globalThis.fetch = async (input) => {
    const path = String(input);
    calls.push(path);
    if (path.startsWith('/api/v1/knowledge-bases')) { answered = true; return bases(); }
    if (path.endsWith('/components')) return Response.json(registry);
    if (path === '/api/v1/agent-designs') return Response.json({items: [design]});
    if (path === '/api/v1/project-options') return Response.json({items: [{id: 'p1', name: 'Project'}]});
    return Response.json({items: []});
  };
  const view = render(<AgentDesigner identity={identity} view="agent-designer" project="p1" resource="d1" onNavigate={() => {}}/>);
  await waitFor(() => assert.ok(view.container.querySelector('[data-design-select="kb"]')));
  fireEvent.click(view.container.querySelector('[data-design-select="kb"]')!);
  const field = await waitFor(() => [...view.container.querySelectorAll('label.field')].find(item => /^Knowledge base/.test(item.textContent || '')) as HTMLElement);
  await waitFor(() => assert.ok(answered));
  return {view, field, calls, select: () => field.querySelector('select') as HTMLSelectElement};
}

test('the knowledge picker offers local and vector bases and explains each correctly', async () => {
  const foreign = {...local, id: `kb-${'b'.repeat(64)}`, project_id: 'p2', name: 'Other project'};
  const {view, field, calls, select} = await knowledgeNode(() => Response.json({items: [local, foreign, vector]}));
  await within(field).findByRole('option', {name: 'Shipping · Manual', hidden: true});
  assert.ok(calls.includes('/api/v1/knowledge-bases?for=agents'));
  assert.ok(!within(field).queryByRole('option', {name: 'Other project', hidden: true}));
  assert.doesNotMatch(field.textContent!, vectorHelp, 'nothing chosen yet');
  fireEvent.change(select(), {target: {value: local.id}});
  await waitFor(() => assert.equal(select().value, local.id));
  assert.match(field.textContent!, textHelp);
  assert.doesNotMatch(field.textContent!, vectorHelp);
  fireEvent.change(select(), {target: {value: vector.id}});
  await waitFor(() => assert.match(field.textContent!, vectorHelp));
  assert.doesNotMatch(field.textContent!, textHelp);
  assert.ok(!view.queryByText(empty));
});

test('a project with no knowledge says what to create and links to RAGs', async () => {
  const {view} = await knowledgeNode(() => Response.json({items: [{...local, project_id: 'p2'}]}));
  const line = await view.findByText(empty);
  assert.equal(within(line).getByRole('link', {name: 'RAGs'}).getAttribute('href'), '/console/rags?project=p1');
  // Other empty lists keep their own behaviour.
  fireEvent.click(view.container.querySelector('[data-design-select="tool"]')!);
  await waitFor(() => assert.ok(!view.queryByText(empty)));
});

test('a knowledge list that failed to load is not reported as empty', async () => {
  const {view} = await knowledgeNode(() => Response.json({error: 'x', message: 'down'}, {status: 503}));
  await new Promise(resolve => setTimeout(resolve, 50));
  assert.ok(!view.queryByText(empty));
});
