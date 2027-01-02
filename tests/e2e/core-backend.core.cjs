const { test, expect } = require('@playwright/test');
const { signIn } = require('./fixtures.cjs');
const admin = { username: 'admin', password: 'core-backend-test-password' };

test('save a personal agent and copy it to a project created inline', async ({page}) => {
  await signIn(page,admin,'/console/agent-definitions?resource=start');
  await expect(page.locator('#definition-project_id')).toHaveValue('personal');
  await page.locator('#definition-description').fill('Summarize quarterly reports');
  await page.locator('#definition-save').click();
  await page.getByRole('button',{name:'Copy to project'}).click();
  await page.getByRole('button',{name:'New project'}).click();
  await page.locator('#agent-project-name').fill('Research notes ' + test.info().project.name);
  await page.getByRole('button',{name:'Create project',exact:true}).click();
  await expect(page.locator('#definition-project_id')).toHaveValue(/^prj-/);
  await expect(page.locator('#definition-description')).toHaveValue('Summarize quarterly reports');
  await page.locator('#definition-save').click();
  await expect(page.locator('#definition-save')).toHaveText('Save revision');
  await page.reload();
  await expect(page.locator('#definition-project_id')).toHaveValue(/^prj-/);
});

test('Langflow opens the selected instance through the gateway and loads upstream assets', async ({page}) => {
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await signIn(page, admin, '/console/langflow');
  if (test.info().project.name === "narrow") await page.locator("#sidebar-toggle").click();
  await expect(page.locator('[data-view="langflow"]')).toBeVisible();
  await expect(page.locator('[data-view="langflow"]')).toHaveAttribute('aria-current', 'page');
  if (test.info().project.name === "narrow") await page.locator("#sidebar").getByRole("button", {name:"Close navigation"}).click();
  await expect(page.locator('#langflow-list')).toContainText('Local Langflow');
  const launch = page.waitForResponse(response => response.url().endsWith('/api/v1/langflow-workspaces/local/launch') && response.request().method() === 'POST');
  await page.getByRole('button', { name: 'Open canvas', exact: true }).click();
  await expect(page).toHaveURL(/\/workspace\?tool=langflow&instance=local/);
  expect((await launch).status()).toBe(200);
  await expect(page.locator('#workspace-tool')).toHaveValue('langflow');
  await expect(page.locator('#workspace-frame')).toHaveAttribute('src', '/workspaces/langflow/');
  const canvas = page.frameLocator('#workspace-frame');
  await expect(canvas.getByRole('heading', { name: 'Langflow workspace test upstream' })).toBeVisible();
  await expect(canvas.locator('#upstream-status')).toHaveText('Workspace assets loaded through the gateway');
  expect(errors).toEqual([]);
});

test('a Langflow link without an instance opens the chooser without launching another tool', async ({page}) => {
  await signIn(page, admin);
  const launches = [];
  page.on('request', request => { if (new URL(request.url()).pathname.endsWith('/launch')) launches.push(request.url()); });
  await page.goto('/workspace?tool=langflow&project=prj-demo');
  await expect(page).toHaveURL(/\/console\/langflow\?project=prj-demo/);
  await expect(page.locator('#langflow-list')).toContainText('Local Langflow');
  expect(launches).toEqual([]);
});

test('core backend APIs remain JSON endpoints after frontend routing changes', async ({page}) => {
  await signIn(page, admin);
  for (const path of ['/api/v1/health', '/api/v1/me', '/api/v1/projects', '/api/v1/project-options', '/api/v1/pipelines/runs', '/api/v1/pipelines/definitions', '/api/v1/models', '/api/v1/agents', '/api/v1/workspaces', '/api/v1/langflow-workspaces', '/api/v1/langflow-snapshots', '/api/openapi.json']) {
    const response = await page.request.get(path);
    expect(response.status(), path).toBe(200);
    expect(response.headers()['content-type'], path).toContain('application/json');
    await response.json();
  }
});

test('the API reference loads the gateway contract, filters it and opens an operation', async ({page}) => {
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await signIn(page, admin);
  const contract = page.waitForResponse(response => new URL(response.url()).pathname === '/api/openapi.json');
  await page.goto('/api-docs');
  expect((await contract).status()).toBe(200);
  const reference = page.locator('.swagger-ui');
  const unrelated = reference.locator('[data-path="/api/v1/access-requests"]');
  await expect(unrelated.first()).toBeVisible();
  await expect(reference.locator('.errors-wrapper')).toHaveCount(0);
  await page.getByPlaceholder('Filter by tag or path').fill('projects');
  // The list is filtered after a delay. Wait for it before opening an operation.
  await expect(unrelated).toHaveCount(0);
  const operation = reference.locator('.opblock-get').filter({has: page.locator('[data-path="/api/v1/projects"]')});
  await expect(operation).toHaveCount(1);
  await expect(operation.locator('.opblock-body')).toHaveCount(0);
  await operation.locator('.opblock-summary-control').click();
  await expect(operation.locator('.opblock-body')).toContainText('Parameters');
  expect(errors).toEqual([]);
});

test('anonymous callers cannot launch or proxy a Langflow workspace', async ({request}) => {
  for (const [method, path] of [['post', '/api/v1/langflow-workspaces/local/launch'], ['get', '/workspaces/langflow/']]) {
    const response = await request[method](path, { maxRedirects: 0 });
    expect([401, 302], path).toContain(response.status());
    expect(await response.text(), path).not.toContain('Langflow workspace test upstream');
  }
});

test('client navigation retains project context and browser history without replacing the document', async ({page}) => {
  await signIn(page, admin, '/console/langflow?project=prj-demo');
  await expect(page.locator('#page-title')).toHaveText('Langflow');
  await page.evaluate(() => { window.__navigationMarker = 'same-document'; });
  if (test.info().project.name === 'narrow') await page.locator('#sidebar-toggle').click();
  await page.locator('[data-view="projects"]').click();
  await expect(page).toHaveURL(/\/console\/projects\?project=prj-demo$/);
  await expect(page.locator('#page-title')).toHaveText('Projects');
  expect(await page.evaluate(() => window.__navigationMarker)).toBe('same-document');
  await page.goBack();
  await expect(page).toHaveURL(/\/console\/langflow\?project=prj-demo$/);
  await expect(page.locator('#page-title')).toHaveText('Langflow');
  expect(await page.evaluate(() => window.__navigationMarker)).toBe('same-document');
});

test('the root sends visitors to sign-in and signed-in users to the console; marketing pages are gone', async ({page, request}) => {
  const root = await request.get('/', { maxRedirects: 0 });
  expect(root.status()).toBe(302);
  expect(root.headers().location).toBe('/console');
  for (const route of ['/blog', '/blog/read?slug=anything']) {
    expect((await request.get(route, { maxRedirects: 0 })).status()).not.toBe(200);
  }
  await page.goto('/');
  await expect(page).toHaveURL(/\/login\?/);
  const website = page.locator('#website-link');
  await expect(website).toHaveAttribute('href', 'https://website.example.test/');
  await signIn(page, admin);
  await page.goto('/');
  await expect(page).toHaveURL(/\/console$/);
  await expect(page.locator('#page-title')).toBeVisible();
});

test('Applications on a Compose install explain how to enable them', async ({page}) => {
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  await signIn(page, admin, '/console/applications');
  if (test.info().project.name === 'narrow') await page.locator('#sidebar-toggle').click();
  await expect(page.locator('[data-view="applications"]')).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('#website-link')).toHaveAttribute('href', 'https://website.example.test/');
  if (test.info().project.name === 'narrow') await page.locator('#sidebar').getByRole('button', {name: 'Close navigation'}).click();
  await expect(page.getByRole('heading', {name: 'Applications are not enabled on this install'})).toBeVisible();
  await expect(page.getByText('Applications run only on Kubernetes.')).toBeVisible();
  await expect(page.getByRole('listitem').filter({hasText: 'applications.baseDomain'})).toBeVisible();
  await expect(page.getByRole('button', {name: 'Deploy application'})).toHaveCount(0);
  const api = await page.request.get('/api/v1/applications');
  expect(api.status()).toBe(409);
  expect((await api.json()).error).toBe('not_configured');
  expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(1);
  expect(errors).toEqual([]);
});

test('console drawer resizes and closes from either control', async ({page}) => {
  await page.setViewportSize({width:957, height:1262});
  await signIn(page, admin);
  const toggle = page.locator('#sidebar-toggle');
  const drawer = page.locator('#sidebar');
  await toggle.click();
  await expect(drawer).toBeVisible();
  await expect(page.locator('#main')).toHaveAttribute('inert', '');
  await toggle.click();
  await expect(drawer).toBeHidden();
  await expect(toggle).toBeFocused();
  await toggle.click();
  const grip = drawer.getByRole('separator', {name:'Navigation width'});
  const first = drawer.locator('.wordmark');
  await first.focus();
  await page.keyboard.press('Shift+Tab');
  await expect(toggle).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(first).toBeFocused();
  const box = await grip.boundingBox();
  await page.mouse.move(box.x + box.width/2, box.y + 100);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width/2 - 50, box.y + 100);
  await page.mouse.up();
  await expect(drawer).toHaveCSS('width', '270px');
  await grip.press('ArrowRight');
  await expect(drawer).toHaveCSS('width', '280px');
  await page.reload();
  await toggle.click();
  await expect(drawer).toHaveCSS('width', '280px');
  await page.setViewportSize({width:300, height:740});
  await expect(grip).toHaveAttribute('aria-valuenow', '268');
  await drawer.getByRole('button', {name:'Close navigation'}).click();
  await expect(drawer).toBeHidden();
  await toggle.click();
  await page.keyboard.press('Escape');
  await expect(toggle).toBeFocused();
  await expect(page.locator('#main')).not.toHaveAttribute('inert', '');
});

test('profile avatar opens the signed-in account from the top bar', async ({page}) => {
  await signIn(page, admin, '/console/platform');
  const avatar = page.locator('.app-topbar').getByRole('button', {name:/My access for .*admin/i});
  await expect(avatar).toBeVisible();
  await expect(page.locator('.console-page-header')).not.toContainText('admin');
  await avatar.click();
  await expect(page).toHaveURL(/\/console\/profile/);
});

test('system health uses recorded service checks independently of the event stream', async ({page}) => {
  await signIn(page, admin, '/console/langflow');
  const status = page.locator('#live-indicator');
  await expect(status).toContainText('1/1 healthy');
  await status.getByRole('button').click();
  const details = page.locator('#service-health');
  await expect(details).toContainText('API Gateway');
  await page.route('**/api/v1/components/health', route => route.fulfill({json:[
    {name:'API Gateway',type:'control plane',status:'healthy',checked_at:'2026-10-01T12:00:00Z'},
    {name:'Main store',type:'storage',status:'unhealthy'},
    {name:'Tracking',type:'mlflow',status:'pending'},
  ]}));
  await details.getByRole('button').click();
  await expect(status).toContainText('1/3 healthy');
  await expect(details).toContainText('Main store');
  await expect(details).toContainText('Not checked');
  await page.route('**/api/v1/components/health', route => route.fulfill({status:503,json:{}}));
  await details.getByRole('button').click();
  await expect(status).toContainText('Unavailable');
  await expect(details).not.toContainText('Main store');
  await page.keyboard.press('Escape');
  await expect(details).toBeHidden();
});

/** The words of an element that are split over more than one line. A break after a hyphen splits none. */
const splitWords = locator => locator.evaluate(element => {
  const split = [];
  const nodes = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  while (nodes.nextNode()) {
    for (const word of nodes.currentNode.data.matchAll(/[^\s-]+/g)) {
      const range = document.createRange();
      range.setStart(nodes.currentNode, word.index);
      range.setEnd(nodes.currentNode, word.index + word[0].length);
      if (new Set([...range.getClientRects()].map(box => Math.round(box.top))).size > 1) split.push(word[0]);
    }
  }
  return split;
});
/** How many lines the text of an element takes. */
const textLines = locator => locator.evaluate(element => {
  const range = document.createRange();
  range.selectNodeContents(element);
  return new Set([...range.getClientRects()].map(box => Math.round(box.top))).size;
});

/** What keeps a row's button from being seen or used, wherever its table is scrolled sideways. */
const hiddenAction = (button, name) => button.evaluate((element, label) => {
  element.scrollIntoView({block: 'center', inline: 'nearest'});
  const region = element.closest('.table-scroll'), cell = element.closest('td'), problems = [];
  if (!element.checkVisibility({opacityProperty: true, visibilityProperty: true})) problems.push('not visible');
  const range = document.createRange();
  range.selectNodeContents(label);
  const end = region.scrollWidth - region.clientWidth;
  for (const left of [0, end / 2, end]) {
    region.scrollLeft = left;
    const box = element.getBoundingClientRect(), area = region.getBoundingClientRect();
    if (box.left < area.left - 1 || box.right > area.right + 1) problems.push(`outside the table at ${left}`);
    for (const x of [box.left + 4, box.right - 4]) {
      if (!element.contains(document.elementFromPoint(x, box.top + box.height / 2))) problems.push(`covered at ${left}`);
    }
    if (!left && [...range.getClientRects()].some(text => text.right > cell.getBoundingClientRect().left && text.bottom > cell.getBoundingClientRect().top)) {
      if (getComputedStyle(cell).display === 'table-cell') problems.push('the actions cover the name');
    }
  }
  region.scrollLeft = 0;
  return problems;
}, name);
/** On a phone a row is a card: its cells stand below each other, and nothing scrolls sideways. */
const phoneCard = row => row.evaluate(element => {
  const region = element.closest('.table-scroll');
  return {cards: [...element.cells].every(cell => getComputedStyle(cell).display === 'block'), overflow: region.scrollWidth - region.clientWidth};
});
/** What keeps the text of an element from being read: none of it is drawn, or a part lies outside its section or cell, or outside any ancestor that cuts off or scrolls. */
const unreadable = locator => locator.evaluate(element => {
  const problems = [], nodes = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
  let drawn = 0;
  while (nodes.nextNode()) {
    const text = nodes.currentNode, range = document.createRange();
    range.selectNodeContents(text);
    const boxes = [...range.getClientRects()].filter(box => box.width && box.height);
    if (!boxes.length || !text.parentElement.checkVisibility({opacityProperty: true, visibilityProperty: true})) continue;
    drawn++;
    for (let around = text.parentElement; around; around = around.parentElement) {
      const {overflowX, overflowY} = getComputedStyle(around), holds = around.matches('section, td');
      const sideways = holds || overflowX !== 'visible', upright = holds || ['hidden', 'clip'].includes(overflowY);
      const area = around.getBoundingClientRect();
      if (boxes.some(box => (sideways && (box.left < area.left - 1 || box.right > area.right + 1)) || (upright && (box.top < area.top - 1 || box.bottom > area.bottom + 1)))) {
        problems.push(`"${text.data.slice(0, 30)}" reaches out of ${around.tagName.toLowerCase()}.${around.className}`);
      }
    }
  }
  return drawn ? problems : ['no text is drawn'];
});
/** Whether the halves of the sign-in page stand below each other. */
const stacked = page => page.evaluate(() => {
  const [copy, card] = ['.login-copy', '.login-card'].map(half => document.querySelector(half).getBoundingClientRect());
  return card.top >= copy.bottom && Math.abs(card.left - copy.left) <= 1;
});
const pageOverflow = page => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
/** A text measured before its font arrives wraps in another way. */
const resize = async (page, width) => {
  await page.setViewportSize({width, height: 900});
  await page.evaluate(async () => { await document.fonts.ready; await new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))); });
};
const TABLE_WIDTHS = [641, 768, 850, 950, 1024, 1100, 1440];
const PHONE_WIDTHS = [300, 390, 640];

for (const scale of [1, 1.5, 2]) {
  test(`the sign-in heading keeps its words whole at every window width with text at ${scale * 100}%`, async ({page}) => {
    await page.goto('/login');
    const heading = page.getByRole('heading', {name: 'Your work, connected.'});
    await expect(heading).toBeVisible();
    // At 150% the halves stand side by side from 922px.
    // On the smallest phone a word of twice its size is wider than the window.
    for (const width of [...(scale < 2 ? [320] : []), 390, 640, 641, 660, 700, 768, 921, 922, 923, 950, 1440]) {
      await resize(page, width);
      // What a browser does that enlarges text only: every font grows, and lengths in pixels stay.
      await page.evaluate(factor => {
        const all = [...document.querySelectorAll('.login-page, .login-page *')];
        for (const element of all) element.style.fontSize = '';
        const sizes = all.map(element => parseFloat(getComputedStyle(element).fontSize));
        if (factor !== 1) all.forEach((element, index) => { element.style.fontSize = `${sizes[index] * factor}px`; });
      }, scale);
      expect.soft(await splitWords(heading), `${width}px`).toEqual([]);
      for (const part of [heading, page.locator('.login-copy'), page.locator('.login-card')]) {
        expect.soft(await unreadable(part), `readable at ${width}px`).toEqual([]);
      }
      if (width <= 640) expect.soft(await stacked(page), `stacked at ${width}px`).toBe(true);
      else if (scale === 1) expect.soft(await stacked(page), `side by side at ${width}px`).toBe(false);
      expect.soft(await pageOverflow(page), `${width}px`).toBeLessThanOrEqual(1);
    }
  });
}

test('the team run list keeps run IDs on one line and the Open button in reach', async ({page}) => {
  const runs = [
    {id: 'atr-8e16d0f0204dfb00ad583d43', team: 'Quarterly supplier contract review team', status: 'succeeded'},
    {id: 'atr-0c5b7a91e2d84f36b1a9c7e0', team: 'Support answers', status: 'failed'},
  ];
  await page.route('**/api/v1/team-runs', route => route.fulfill({json: {items: runs.map(({id, team, status}) => ({
    id, status, team_id: `agt-${id}`, snapshot: {team: {name: team}}, subject: 'local:administrator@example.test',
    created_at: '2026-10-01T12:00:00Z', usage: {input_tokens: 12840, output_tokens: 2210}, resume_count: 0,
  }))}}));
  await signIn(page, admin, '/console/team-runs');
  await expect(page.getByText(runs[1].id, {exact: true})).toBeVisible();
  for (const width of [...PHONE_WIDTHS, ...TABLE_WIDTHS]) {
    await resize(page, width);
    for (const {id} of runs) {
      const name = page.getByText(id, {exact: true}), open = page.getByRole('button', {name: `Open run ${id}`});
      expect.soft(await unreadable(name), `${id} readable at ${width}px`).toEqual([]);
      if (width > 640) expect.soft(await textLines(name), `${id} at ${width}px`).toBe(1);
      else expect.soft(await phoneCard(page.getByRole('row').filter({has: name})), `${id} at ${width}px`).toEqual({cards: true, overflow: 0});
      expect.soft(await hiddenAction(open, await name.elementHandle()), `Open ${id} at ${width}px`).toEqual([]);
    }
    expect.soft(await pageOverflow(page), `${width}px`).toBeLessThanOrEqual(1);
  }
  // With the keyboard: focus scrolls the page, and the button it lands on shows.
  await resize(page, 641);
  await page.getByRole('region', {name: 'Scrollable table'}).focus();
  await page.keyboard.press('Tab');
  const first = page.getByRole('button', {name: `Open run ${runs[0].id}`});
  await expect(first).toBeFocused();
  await expect(first).toBeInViewport({ratio: 1});
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(new RegExp(`resource=${runs[0].id}`));
});

test('a long error does not squeeze the worker names of a run or push Transcript out of reach', async ({page}) => {
  const problem = 'The model stopped before it finished the answer because the request passed the time limit of the connection. '.repeat(4);
  const workers = [
    {id: 'atw-1', role: 'coordinator', agent: 'coordinator', status: 'failed', turns: 3, usage: {total_tokens: 2511}, active_millis: 4000},
    {id: 'atw-2', role: 'worker', agent: 'supplier-contract-reviewer', status: 'failed', turns: 3, usage: {total_tokens: 2511}, active_millis: 4000, last_error: 'check_failed', last_error_message: problem},
    {id: 'atw-3', role: 'worker', agent: 'x'.repeat(90), status: 'failed', turns: 1, usage: {total_tokens: 12}, active_millis: 1000},
  ];
  await page.route('**/api/v1/team-runs/atr-wide**', route => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith('/workers')) return route.fulfill({json: {items: workers}});
    if (path.includes('/workers/')) return route.fulfill({json: {...workers[0], transcript: []}});
    if (path.endsWith('/events/stream')) return route.fulfill({contentType: 'text/event-stream', body: 'event: end\ndata: {}\n\n'});
    if (path.endsWith('/events')) return route.fulfill({json: {events: [], done: true}});
    return route.fulfill({json: {id: 'atr-wide', team_id: 'atm-wide', status: 'failed', subject: 'admin', resume_count: 0}});
  });
  await signIn(page, admin, '/console/team-runs?resource=atr-wide');
  const table = page.locator('#team-workers');
  await expect(table.getByRole('button', {name: /^Show transcript of/})).toHaveCount(workers.length);
  for (const width of [...PHONE_WIDTHS, ...TABLE_WIDTHS]) {
    await resize(page, width);
    for (const {agent} of workers) {
      const name = page.locator('td > .team-mono').filter({hasText: new RegExp(`^${agent}$`)}), transcript = table.getByRole('button', {name: `Show transcript of ${agent}`, exact: true});
      const where = `${agent.slice(0, 30)} at ${width}px`;
      expect.soft(await unreadable(name), `${where} readable`).toEqual([]);
      // A name without a break in it has to wrap somewhere, but not after every few letters.
      if (agent.length > 30) expect.soft(await textLines(name), where).toBeLessThanOrEqual(7);
      else expect.soft(await splitWords(name), where).toEqual([]);
      if (width <= 640) expect.soft(await phoneCard(table.getByRole('row').filter({has: name})), where).toEqual({cards: true, overflow: 0});
      expect.soft(await hiddenAction(transcript, await name.elementHandle()), `Transcript of ${where}`).toEqual([]);
    }
    expect.soft(await pageOverflow(page), `${width}px`).toBeLessThanOrEqual(1);
  }
  // With the keyboard: every button takes focus in its turn, shows in full and works.
  await resize(page, 641);
  await table.getByRole('region', {name: 'Scrollable table'}).focus();
  for (const {agent} of workers) {
    await page.keyboard.press('Tab');
    const transcript = table.getByRole('button', {name: `Show transcript of ${agent}`, exact: true});
    await expect(transcript).toBeFocused();
    await expect(transcript).toBeInViewport({ratio: 1});
    await page.keyboard.press('Enter');
    await expect(transcript).toHaveAttribute('aria-pressed', 'true');
  }
});

test('a table that did not ask for it keeps its actions in the row while it scrolls', async ({page}) => {
  const name = 'quarterly-supplier-contract-review-'.repeat(4);
  await page.route('**/api/v1/agent-teams', route => route.fulfill({json: {items: [
    {id: 'atm-control', name, description: 'x'.repeat(200), coordinator: {instructions: 'Coordinate.'}, members: [], revision: 1},
  ]}}));
  await signIn(page, admin, '/console/agent-teams');
  const edit = page.getByRole('button', {name: `Edit ${name}`});
  await expect(edit).toBeVisible();
  for (const width of TABLE_WIDTHS) {
    await resize(page, width);
    const moved = await edit.evaluate(element => {
      const region = element.closest('.table-scroll'), left = () => element.getBoundingClientRect().left;
      region.scrollLeft = 0;
      const start = left(), end = region.scrollWidth - region.clientWidth;
      region.scrollLeft = end;
      const distance = start - left();
      region.scrollLeft = 0;
      return {end, distance, background: getComputedStyle(element.closest('td')).backgroundColor};
    });
    expect.soft(moved.end, `the table is wider than its region at ${width}px`).toBeGreaterThan(50);
    expect.soft(Math.abs(moved.distance - moved.end), `${width}px`).toBeLessThanOrEqual(1);
    expect.soft(moved.background, `${width}px`).toBe('rgba(0, 0, 0, 0)');
  }
});
