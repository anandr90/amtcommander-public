import { test, expect, type Page } from '@playwright/test';

async function requireSimulator(page: Page) {
  const config = await page.request.get('/api/config');
  expect(config.ok()).toBe(true);
  expect(await config.json()).toMatchObject({ simulated: true });
}

test('deletes only the confirmed machine and keeps the shared login', async ({ page }) => {
  await requireSimulator(page);
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();
  await page.evaluate(async () => {
    async function post(path: string, payload: object) {
      const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) });
      if (!r.ok) throw Error(String(r.status));
      return r.json();
    }
    const p = await post('/api/profiles', { name: 'Lab shared', username: 'operator', password: 'synthetic' });
    for (const [name, address] of [['Remove me', 'offline.example.test'], ['Keep me', 'online.example.test']]) {
      const { checkId } = await post('/api/machine-checks', { name, address, profileId: p.id });
      await post('/api/machines', { checkId });
    }
  });
  await page.reload();
  const fleet = page.getByRole('complementary', { name: 'Fleet' });
  const remove = page.getByRole('button', { name: 'Delete machine', exact: true });
  await fleet.getByRole('button', { name: 'Remove me', exact: true }).click();
  await page.getByRole('button', { name: 'Details', exact: true }).click();
  await remove.click();
  const dialog = page.getByRole('dialog', { name: 'Delete machine?' });
  await expect(dialog).toContainText('offline.example.test');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(fleet.getByRole('button', { name: 'Remove me', exact: true })).toBeVisible();
  await remove.click();
  await dialog.getByRole('button', { name: 'Delete machine' }).click();
  await expect(fleet.getByRole('button', { name: 'Remove me', exact: true })).toHaveCount(0);
  await fleet.getByRole('button', { name: 'Keep me', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Keep me', exact: true, level: 1 })).toBeVisible();
  await page.getByRole('button', { name: 'Details', exact: true }).click();
  await remove.click();
  await dialog.getByRole('button', { name: 'Delete machine' }).click();
  await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();
  expect(await (await page.request.get('/api/profiles')).json()).toMatchObject([{ name: 'Lab shared', machineCount: 0 }]);
});

test('removal from a second tab closes a live simulator session', async ({ page, context }) => {
  const name = 'Live removal fixture';
  await requireSimulator(page);
  await page.goto('/');
  await page.evaluate(async (name) => {
    const post = (path: string, data: object) => fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) });
    const check = await post('/api/machine-checks', { name, address: 'session-removal.example.test', username: 'operator', password: 'fixture' });
    const saved = await post('/api/machines', { checkId: (await check.json()).checkId });
    if (!saved.ok) throw Error(String(saved.status));
  }, name);
  await page.reload();
  await page.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name, exact: true }).click();
  await page.getByRole('button', { name: 'Serial', exact: true }).click();
  const closed = page.waitForEvent('websocket').then(socket => socket.waitForEvent('close'));
  await page.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(page.getByText('View only', { exact: true })).toBeVisible();
  const editor = await context.newPage();
  await editor.goto('/');
  await editor.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name, exact: true }).click();
  await editor.getByRole('button', { name: 'Details', exact: true }).click();
  await editor.getByRole('button', { name: 'Delete machine', exact: true }).click();
  await editor.getByRole('dialog').getByRole('button', { name: 'Delete machine' }).click();
  await closed;
  await expect(page.getByRole('status').filter({ hasText: 'Machine is no longer in this fleet' })).toBeVisible();
  await page.getByRole('main').getByRole('button', { name: 'Return to Fleet', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();
});
