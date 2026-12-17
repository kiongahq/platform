const {test, expect, ADMIN, signIn, screenshotPath} = require('./fixtures.cjs');

test('native agent canvas saves and reloads a connected graph', async ({page}, testInfo) => {
  await signIn(page, ADMIN, '/console/agent-designer');
  await expect(page.locator('#agent-designer')).toBeVisible();
  await expect(page.locator('.design-node')).toHaveCount(0);
  const start = page.getByRole('button', {name: 'Add input and output'});
  await start.press('Enter');
  await expect(page.getByLabel('Agent graph canvas')).toBeFocused();
  await expect(page.locator('.design-node')).toHaveCount(2);
  await expect(page.locator('.design-edge')).toHaveCount(1);
  await page.getByRole('button', {name:'Undo', exact:true}).click();
  await expect(start).toBeVisible();
  await start.click();
  await expect(page.locator('.design-node')).toHaveCount(2);
  if (!(await page.locator('[data-design-add="prompt"]').isVisible())) await page.getByText('Components', {exact:true}).click();
  await page.locator('[data-design-add="prompt"]').click();
  await expect(page.locator('.design-node')).toHaveCount(3);
  await page.locator('[data-design-out="input"]').click();
  await page.locator('[data-design-in^="prompt-"]').click();
  await page.locator('[data-design-out^="prompt-"]').click();
  await page.locator('[data-design-in="output"]').click();
  await page.locator('#design-name').fill(`canvas-smoke-${Date.now()}`);
  await page.locator('#design-save').click();
  await expect(page.locator('#design-message')).toContainText('Saved revision 1.');
  await expect(page.locator('#design-revision')).toContainText('Revision 1');
  await expect(page.locator('#design-description')).toHaveValue('');
  await page.screenshot({path: screenshotPath(testInfo, 'agent-designer'), fullPage: false});
  await page.reload();
  await expect(page.locator('#agent-designer')).toBeVisible();
  await expect(page.locator('.design-node')).toHaveCount(3);
  await expect(page.locator('.design-edge')).toHaveCount(3);
  await expect(page.locator('#design-description')).toHaveValue('');
  await page.locator('[data-design-select^="prompt-"]').click();
  await page.locator('#design-node-name').fill('Revised prompt');
  await page.locator('#design-save').click();
  await expect(page.locator('#design-revision')).toContainText('Revision 2');
  await page.getByText('Revision history', {exact: true}).click();
  await expect(page.locator('[data-design-restore="1"]')).toBeVisible();
  page.once('dialog', dialog => dialog.accept());
  await page.locator('[data-design-restore="1"]').click();
  await expect(page.locator('[data-design-select^="prompt-"] strong')).toHaveText('Prompt');
  await page.locator('#design-save').click();
  await expect(page.locator('#design-revision')).toContainText('Revision 3');
});

test('the starter action remains part of the canvas drop target', async ({page}) => {
  await signIn(page, ADMIN, '/console/agent-designer');
  const start = page.getByRole('button', {name: 'Add input and output'});
  await expect(start).toBeVisible();
  const dataTransfer = await page.evaluateHandle(() => {
    const drag = new DataTransfer();
    drag.setData('application/kionga-component', 'prompt');
    return drag;
  });
  await start.dispatchEvent('drop', {dataTransfer});
  await expect(page.locator('.design-node')).toHaveCount(1);
  await expect(page.locator('[data-design-select^="prompt-"]')).toBeVisible();
});
