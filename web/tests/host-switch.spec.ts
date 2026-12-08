import { randomUUID } from 'node:crypto';
import { expect, test } from '@playwright/test';

test('switching targets requires fresh serial capture and keeps machine passwords write-only', async ({ page }) => {
  const run = randomUUID().slice(0, 8);
  const units = ['a', 'b'].map((suffix) => ({
    address: `serial-qa-${suffix}-${run}.example.test`,
    name: `Serial QA ${suffix.toUpperCase()} ${run}`,
    password: `synthetic-qa-secret-${suffix}-${run}`,
  }));
  const [first, second] = units;
  const browserErrors: string[] = [];
  page.on('pageerror', (error) => browserErrors.push(error.message));

  const config = await page.request.get('/api/config');
  expect(config.ok()).toBe(true);
  expect(await config.json()).toMatchObject({ simulated: true });

  await page.goto('/');
  await expect(page.getByText('Simulated mode', { exact: true })).toBeVisible();
  const enrollment = await page.evaluate(async (fixtures) => {
    const results = [];
    for (const fixture of fixtures) {
      const probe = await fetch('/api/machine-checks', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...fixture, username: 'synthetic-qa-operator' }),
      });
      const check = await probe.json();
      const commit = await fetch('/api/machines', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ checkId: check.checkId }),
      });
      results.push({ probeStatus: probe.status, commitStatus: commit.status, check, saved: await commit.json() });
    }
    const machines = await (await fetch('/api/machines')).text();
    return { results, machines };
  }, units);
  for (const [index, result] of enrollment.results.entries()) {
    expect(result.probeStatus).toBe(200);
    expect(result.commitStatus).toBe(201);
    expect(result.saved).toMatchObject({ name: units[index].name, status: 'verified', power: 'on' });
    expect(JSON.stringify(enrollment)).not.toContain(units[index].password);
  }

  const [firstID, secondID] = enrollment.results.map(({ saved }) => saved.id as string);
  expect(firstID).toBeTruthy();
  expect(secondID).toBeTruthy();
  expect(firstID).not.toBe(secondID);

  const connectedMachineIDs: string[] = [];
  page.on('request', (request) => {
    if (request.method() !== 'POST') return;
    const path = new URL(request.url()).pathname;
    const session = /^\/api\/machines\/([^/]+)\/sessions$/.exec(path);
    if (session) connectedMachineIDs.push(decodeURIComponent(session[1]));
  });
  const received: string[][] = [];
  page.on('websocket', (socket) => {
    if (!socket.url().endsWith('/stream')) return;
    const frames: string[] = [];
    received.push(frames);
    socket.on('framereceived', ({ payload }) => {
      if (Buffer.isBuffer(payload)) frames.push(payload.toString());
    });
  });

  await page.getByRole('table', { name: 'Machine inventory' }).getByRole('link', { name: `Open ${first.name}`, exact: true }).click();
  await page.getByRole('button', { name: 'Serial', exact: true }).click();
  const firstConsole = page.getByRole('region', { name: `Serial console for ${first.name}` });
  await firstConsole.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(firstConsole.getByText('View only', { exact: true })).toBeVisible();
  await firstConsole.getByRole('button', { name: 'Take control' }).click();
  await expect(firstConsole.getByText('Control active', { exact: true })).toBeVisible();
  await page.keyboard.type('from-a');
  await expect(firstConsole.getByText('simulator> from-a')).toBeVisible();

  await page.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name: second.name, exact: true }).click();
  await expect(firstConsole).toBeHidden();
  await page.getByRole('button', { name: 'Serial', exact: true }).click();
  const secondConsole = page.getByRole('region', { name: `Serial console for ${second.name}` });
  await secondConsole.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(secondConsole.getByText('View only', { exact: true })).toBeVisible();
  await secondConsole.locator('.xterm-helper-textarea').focus();
  await page.keyboard.type('before-capture');
  await secondConsole.getByRole('button', { name: 'Take control' }).click();
  await expect(secondConsole.getByText('Control active', { exact: true })).toBeVisible();
  await page.keyboard.type('from-b');
  await expect(secondConsole.getByText('simulator> from-b')).toBeVisible();

  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await expect(secondConsole.getByText('View only', { exact: true })).toBeVisible();
  await page.keyboard.type('after-blur');
  await secondConsole.getByRole('button', { name: 'Take control' }).click();
  await expect(secondConsole.getByText('Control active', { exact: true })).toBeVisible();
  await page.keyboard.type('after-recapture');
  await expect.poll(() => received[1]?.join('')).toContain('after-recapture');

  expect(connectedMachineIDs).toEqual([firstID, secondID]);
  expect(received).toHaveLength(2);
  const [firstData, secondData] = received.map((frames) => frames.join(''));
  expect(firstData).toContain(first.address);
  expect(firstData).toContain('from-a');
  expect(firstData).not.toContain('from-b');
  expect(secondData).toContain(second.address);
  expect(secondData).toContain('from-b');
  expect(secondData).not.toMatch(/from-a|before-capture|after-blur/);
  expect(browserErrors).toEqual([]);
});
