// Where messages and row actions stand on the page. The gateway's answers are
// canned, so the checks do not depend on what the installation holds.
const {test, expect, ADMIN, signIn, assertLayout} = require('./fixtures.cjs');

const PROJECT = 'prj-1798321476524678000';
const answer = (page, path, body, status = 200) =>
  page.route(url => url.pathname === path, route => route.fulfill({status, json: body}));
const boxOf = async locator => {
  const box = await locator.boundingBox();
  expect(box).not.toBeNull();
  return box;
};
const middle = box => box.y + box.height / 2;

async function knowledge(page) {
  const settings = {mode: 'extractive', chunk_size: 120, overlap: 20, min_score: 0.08, top_k: 4, temperature: 0.2, max_tokens: 512,
    system_prompt: 'Use evidence.', user_prompt: '{{question}}\n{{context}}', blocked_terms: ['salary']};
  const bases = ['Handbook', 'Old notes'].map((name, i) => ({id: `kb${i}`, name, project_id: PROJECT, backend: 'local'}));
  await answer(page, '/api/v1/project-options', {items: [{id: PROJECT, name: 'Churn prediction'}]});
  await answer(page, '/api/v1/rags', {defaults: settings, embedding_available: false, model_available: false, bases, items: [{
    id: 'r1', project_id: PROJECT, name: 'Help desk', knowledge_base_ids: ['kb0'], revision: 1, status: 'ready', chunks: 1, settings,
    sources: [{id: 's1', knowledge_base_id: 'kb0', name: 'Opening hours', revision: 1, status: 'ready', chunks: 1}],
  }]});
  await answer(page, '/api/v1/rags/r1/query', {message: 'The question matches a blocked term.'}, 422);
}

test('RAG rows line up and a refused question is answered beside Ask RAG', async ({page}) => {
  await knowledge(page);
  await signIn(page, ADMIN, '/console/rags');
  const open = page.getByRole('button', {name: 'Open Help desk'});
  const row = page.locator('section').filter({has: open}).last();
  const [button, panel] = [await boxOf(open), await boxOf(row)];
  expect(panel.x + panel.width - (button.x + button.width), 'Open sits at the end of its row').toBeLessThanOrEqual(24);
  await open.click();

  const remove = page.getByRole('button', {name: 'Delete base'});
  const option = page.getByRole('checkbox', {name: /Old notes/});
  expect(Math.abs(middle(await boxOf(remove)) - middle(await boxOf(option))), 'Delete base is level with its checkbox').toBeLessThanOrEqual(2);
  await expect(page.getByText('1 local chunk', {exact: false})).toBeVisible();
  await expect(page.getByText(/\b1 (local )?chunks/)).toHaveCount(0);

  await page.getByLabel('Question').fill('What is the salary?');
  const ask = page.getByRole('button', {name: 'Ask RAG'});
  await ask.focus();
  await page.keyboard.press('Enter');
  const message = page.getByRole('alert').filter({hasText: 'The question matches a blocked term.'});
  await expect(message).toBeInViewport();
  expect((await boxOf(message)).y - (await boxOf(ask)).y, 'the message stands under the button').toBeLessThan(120);
  await expect(ask, 'the keyboard stays on the button').toBeFocused();
  await assertLayout(page, 'rags');
});

test('connection actions are reachable without sideways scrolling', async ({page}, testInfo) => {
  test.skip(testInfo.project.name === 'narrow', 'This checks a window between phone and desktop width.');
  await page.setViewportSize({width: 1048, height: 800});
  const connection = (name, type, activated_at) => ({id: name, name, type, activated_at, status: 'healthy',
    endpoint: `http://${name}.kionga-system.svc.cluster.local:4200/api/health/ready`, message: 'Reached the service and read its version'});
  await answer(page, '/api/v1/connections', {items: [
    connection('engine-current', 'prefect', '2026-12-02T10:00:00Z'), connection('engine-spare', 'prefect'), connection('tracker', 'mlflow'),
  ]});
  await signIn(page, ADMIN, '/console/platform');
  const table = page.locator('section').filter({has: page.getByRole('heading', {name: 'Connected infrastructure'})}).locator('.table-wrap');
  await table.scrollIntoViewIfNeeded();
  const frame = await boxOf(table);
  const buttons = await table.getByRole('button').all();
  expect(buttons.length).toBe(7);
  for (const button of buttons) {
    const box = await boxOf(button);
    expect(box.x + box.width, await button.textContent()).toBeLessThanOrEqual(frame.x + frame.width + 1);
  }
  await expect(table.getByRole('row', {name: /engine-current/}).getByRole('button', {name: 'Use for new operations'})).toHaveCount(0);
  await expect(table.getByRole('row', {name: /engine-spare/}).getByRole('button', {name: 'Use for new operations'})).toBeVisible();
  await expect(table.getByRole('button', {name: /remove|delete/i})).toHaveCount(0);
});
