import { expect, test, type Page } from '@playwright/test';
import type { Machine, MachineTelemetry, TelemetryMinutes } from '../src/api';

const telemetryPath = /\/api\/machines\/[^/]+\/telemetry\?minutes=(?:15|60)$/;

function reading(minutes: TelemetryMinutes, cpu: number, hostMapped = true): MachineTelemetry {
  const window = (current: number | null) => [...Array<number | null>(minutes).fill(null), current];
  return {
    end: 1_759_996_800, step: 60, minutes, hostMapped, iface: hostMapped ? 'eth0' : undefined,
    cpu: window(cpu), mem: window(null), rx: window(0), tx: window(3.5),
    power: window(0), age: window(0),
  };
}

const fixtures: Machine[] = [
  { id: 'trace-a', name: 'Telemetry Alpha', address: '192.0.2.1' },
  { id: 'trace-b', name: 'Telemetry Beta', address: '192.0.2.2' },
].map((identity) => ({
  ...identity, status: 'verified', lastResult: 'success', power: 'on', capabilitiesCurrent: true,
  capabilities: { desktop: true, serial: true, listenerStatus: 'enabled' },
}));

async function mockFleet(page: Page) {
  await page.route('**/api/config', (route) => route.fulfill({ json: { simulated: true } }));
  await page.route('**/api/machines', (route) => route.fulfill({ json: fixtures }));
  await page.route('**/api/profiles', (route) => route.fulfill({ json: [] }));
}

async function selectMachine(page: Page, name: string) {
  await page.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name, exact: true }).click();
}

function panel(page: Page) {
  return page.getByRole('region', { name: 'Machine telemetry', exact: true });
}

test('shows aligned gaps and zero values and supports both time windows', async ({ page }) => {
  await mockFleet(page);
  await page.route(telemetryPath, (route) => {
    const minutes = Number(new URL(route.request().url()).searchParams.get('minutes')) as TelemetryMinutes;
    const data = reading(minutes, minutes === 60 ? 0 : 42);
    data.cpu.splice(0, 5, 10, 20, null, 40, 50);
    return route.fulfill({ json: data });
  });
  await page.goto('/');
  await selectMachine(page, fixtures[0].name);

  const telemetry = panel(page);
  const card = (name: string) => telemetry.locator('.telemetry-card').filter({ has: page.getByRole('heading', { name, exact: true }) });
  await expect(card('CPU usage').getByText('0.0%')).toBeVisible();
  await expect(card('Memory used').getByText('No samples')).toBeVisible();
  await expect(card('Network I/O').getByText('0.00↓ Mb/s')).toBeVisible();
  await expect(card('Network I/O').getByText('↑ 3.5 Mb/s · eth0')).toBeVisible();
  await expect(telemetry.getByText('Off', { exact: true })).toBeVisible();
  await expect(telemetry.getByText('0s ago')).toBeVisible();
  await expect(telemetry.getByText('At window end', { exact: true })).toBeVisible();

  const cpuHistory = telemetry.getByRole('img', { name: 'CPU usage over 60 minutes, percent' });
  await expect(cpuHistory.locator('polyline')).toHaveCount(2);
  await expect(cpuHistory.locator('polygon')).toHaveCount(2);
  await expect(cpuHistory.locator('circle')).toHaveCount(1);
  await telemetry.getByRole('button', { name: '15m', exact: true }).click();
  await expect(telemetry.getByRole('button', { name: '15m', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(card('CPU usage').getByText('42.0%')).toBeVisible();

  await page.setViewportSize({ width: 390, height: 844 });
  await telemetry.scrollIntoViewIfNeeded();
  await expect(telemetry.getByRole('heading', { name: 'Last AMT verification' })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('aborts an obsolete range request on machine switch and hides telemetry in the expanded console', async ({ page }) => {
  await mockFleet(page);
  let releaseHeldResponse!: () => void;
  const holdResponse = new Promise<void>((resolve) => { releaseHeldResponse = resolve; });
  await page.route(telemetryPath, async (route) => {
    const url = new URL(route.request().url());
    const minutes = Number(url.searchParams.get('minutes')) as TelemetryMinutes;
    if (url.pathname.includes('/trace-a/') && minutes === 15) {
      await holdResponse;
      await route.fulfill({ json: reading(minutes, 13) }).catch(() => {});
    } else {
      await route.fulfill({ json: reading(minutes, url.pathname.includes('/trace-a/') ? 72 : 38) });
    }
  });
  try {
    await page.goto('/');
    await selectMachine(page, fixtures[0].name);
    await expect(panel(page).getByText('72.0%')).toBeVisible();

    const shortRange = page.waitForRequest(/\/trace-a\/telemetry\?minutes=15$/);
    await panel(page).getByRole('button', { name: '15m', exact: true }).click();
    await shortRange;
    await expect(panel(page).getByText('Loading telemetry…')).toBeVisible();
    await expect(panel(page).getByText('72.0%')).toHaveCount(0);

    const aborted = page.waitForEvent('requestfailed', (request) => request.url().endsWith('/trace-a/telemetry?minutes=15'));
    await selectMachine(page, fixtures[1].name);
    expect((await aborted).failure()).toBeTruthy();
    releaseHeldResponse();
    await expect(panel(page).getByText('38.0%')).toBeVisible();
    await expect(panel(page).getByText('13.0%')).toHaveCount(0);
    await expect(panel(page).getByRole('button', { name: '1h', exact: true })).toHaveAttribute('aria-pressed', 'true');

    await panel(page).getByRole('button', { name: '15m', exact: true }).click();
    await expect(panel(page).getByRole('img', { name: 'CPU usage over 15 minutes, percent' })).toBeVisible();
    await page.getByRole('button', { name: 'Enter fullscreen', exact: true }).click();
    await expect(panel(page)).toBeHidden();
    await page.getByRole('button', { name: 'Exit fullscreen', exact: true }).click();
    await expect(panel(page).getByRole('img', { name: 'CPU usage over 15 minutes, percent' })).toBeVisible();
  } finally {
    releaseHeldResponse();
  }
});

test('refreshes and keeps AMT history available without a host mapping', async ({ page }) => {
  await page.clock.install();
  await mockFleet(page);
  let calls = 0;
  await page.route(telemetryPath, (route) => {
    calls++;
    if (calls === 1) return route.fulfill({ status: 503, json: { error: 'fixture unconfigured' } });
    if (calls === 3) return route.fulfill({ status: 502, json: { error: 'fixture upstream failure' } });
    return route.fulfill({ json: reading(60, 0, false) });
  });
  await page.goto('/');
  await selectMachine(page, fixtures[0].name);

  const telemetry = panel(page);
  await expect(telemetry.getByText('Machine telemetry is not configured.')).toBeVisible();
  await expect(telemetry.getByRole('heading', { name: 'CPU usage' })).toHaveCount(0);

  await page.clock.fastForward(31_000);
  await expect(telemetry.getByText('CPU, memory, and network metrics are not mapped for this machine.')).toBeVisible();
  await expect(telemetry.getByText('Off', { exact: true })).toBeVisible();

  await page.clock.fastForward(31_000);
  await expect(telemetry.getByText('Could not refresh telemetry. Showing the last available window.')).toBeVisible();
  await expect(telemetry.getByText('Off', { exact: true })).toBeVisible();
});

test('range controls release active Serial input without disconnecting the console', async ({ page }) => {
  const config = await page.request.get('/api/config');
  expect(await config.json()).toMatchObject({ simulated: true });
  await page.route(telemetryPath, (route) => route.fulfill({ status: 503, json: { error: 'fixture unconfigured' } }));
  await page.goto('/');
  const machine = await page.evaluate(async () => {
    async function post(path: string, body: object) {
      const response = await fetch(path, {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
      });
      if (!response.ok) throw new Error(`Fixture failed with HTTP ${response.status}`);
      return response.json();
    }
    const check = await post('/api/machine-checks', {
      name: 'Telemetry simulator', address: 'telemetry-fixture.example.test', username: 'fixture-user', password: 'fixture-only',
    });
    return post('/api/machines', { checkId: check.checkId });
  });
  await page.reload();
  await selectMachine(page, machine.name);
  await page.getByRole('button', { name: 'Serial', exact: true }).click();
  const serial = page.getByRole('region', { name: `Serial console for ${machine.name}` });
  await serial.getByRole('button', { name: 'Connect', exact: true }).click();
  await serial.getByRole('button', { name: 'Take control', exact: true }).click();
  await expect(serial.getByText('Control active', { exact: true })).toBeVisible();
  await panel(page).getByRole('button', { name: '15m', exact: true }).click();
  await expect(serial.getByText('View only', { exact: true })).toBeVisible();
  await expect(serial.getByRole('button', { name: 'Disconnect', exact: true })).toBeVisible();
  await expect(panel(page).getByText('Machine telemetry is not configured.')).toBeVisible();
});

test('restores telemetry after a browser exit or a denied fullscreen request', async ({ page }) => {
  await mockFleet(page);
  await page.route(telemetryPath, route => route.fulfill({ json: reading(60, 12) }));
  await page.goto('/');
  await selectMachine(page, fixtures[0].name);
  const enter = page.getByRole('button', { name: 'Enter fullscreen' });
  await enter.click();
  await expect.poll(() => page.evaluate(() => !!document.fullscreenElement)).toBe(true);
  await page.evaluate(() => document.exitFullscreen());
  await expect(panel(page)).toBeVisible();
  await page.evaluate(() => {
    Element.prototype.requestFullscreen = () => Promise.reject(new TypeError('Not allowed'));
  });
  await enter.click();
  await expect(page.getByRole('button', { name: 'Exit fullscreen' })).toBeVisible();
  await expect(panel(page)).toBeHidden();
  expect(await page.evaluate(() => !!document.fullscreenElement)).toBe(false);
  await page.keyboard.press('Escape');
  await expect(panel(page)).toBeVisible();
  await expect(enter).toBeVisible();
});
