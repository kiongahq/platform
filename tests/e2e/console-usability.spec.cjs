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
/** A person can click it: it is inside the frame and nothing covers any corner. */
async function reachable(button, frame) {
  const name = await button.textContent(), box = await boxOf(button);
  expect(box.x, `${name} is not cut off on the left`).toBeGreaterThanOrEqual(frame.x - 1);
  expect(box.x + box.width, `${name} is not cut off on the right`).toBeLessThanOrEqual(frame.x + frame.width + 1);
  await button.scrollIntoViewIfNeeded();
  expect(await button.evaluate(element => {
    const {left, right, top, bottom} = element.getBoundingClientRect();
    return [[left + 6, top + 6], [right - 6, top + 6], [left + 6, bottom - 6], [right - 6, bottom - 6], [(left + right) / 2, (top + bottom) / 2]]
      .every(([x, y]) => element.contains(document.elementFromPoint(x, y)));
  }), `nothing covers ${name}`).toBe(true);
}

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
  const [note, asked] = [await boxOf(message), await boxOf(ask)];
  const gap = note.y - (asked.y + asked.height);
  expect(gap, 'the message starts below the button').toBeGreaterThanOrEqual(0);
  expect(gap, 'the message stands close to the button').toBeLessThanOrEqual(60);
  await expect(ask, 'the keyboard stays on the button').toBeFocused();
  await assertLayout(page, 'rags');
});

const connection = (name, type, activated_at) => ({id: name, name, type, activated_at, status: 'healthy',
  endpoint: `http://${name}.kionga-system.svc.cluster.local:4200/api/health/ready`, message: 'Reached the service and read its version'});
async function connections(page, items) {
  await page.setViewportSize({width: 1048, height: 800});
  await answer(page, '/api/v1/connections', {items});
  await signIn(page, ADMIN, '/console/platform');
  const table = page.locator('section').filter({has: page.getByRole('heading', {name: 'Connected infrastructure'})}).locator('.table-wrap');
  await expect(table.getByRole('button', {name: 'Test'})).toHaveCount(items.length);
  return table;
}
const overflow = table => table.evaluate(element => element.scrollWidth - element.clientWidth);

test('connection actions are reachable without sideways scrolling', async ({page}, testInfo) => {
  test.skip(testInfo.project.name === 'narrow', 'This checks a window between phone and desktop width.');
  const table = await connections(page, [
    connection('engine-current', 'prefect', '2026-12-02T10:00:00Z'), connection('engine-spare', 'prefect'), connection('tracker', 'mlflow'),
  ]);
  for (const button of await table.getByRole('button').all()) await reachable(button, await boxOf(table));
  await expect(table.getByRole('row', {name: /engine-current/}).getByRole('button', {name: 'Use for new operations'})).toHaveCount(0);
  await expect(table.getByRole('row', {name: /engine-spare/}).getByRole('button', {name: 'Use for new operations'})).toBeVisible();
});

test('connection actions stay in place when the table is wider than its frame', async ({page}, testInfo) => {
  test.skip(testInfo.project.name === 'narrow', 'This checks a window between phone and desktop width.');
  // A name without a place to break makes the table wider than its frame.
  const table = await connections(page, [
    connection('warehouse_engine_for_the_nightly_training_and_scoring_jobs', 'prefect'), connection('tracker', 'mlflow'),
  ]);
  expect(await overflow(table), 'the table is wider than its frame').toBeGreaterThan(50);
  for (const left of [0, 50, 10000]) {
    await table.evaluate((element, value) => { element.scrollLeft = value; }, left);
    for (const button of await table.getByRole('button').all()) await reachable(button, await boxOf(table));
  }
});
