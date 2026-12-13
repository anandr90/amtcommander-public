import { expect, test, type Page } from '@playwright/test';
import type { Machine } from '../src/api';

function overview(page: Page) {
  const main = page.getByRole('main');
  const inventory = main.getByRole('table', { name: 'Machine inventory' });
  const open = (name: string) => inventory.getByRole('link', { name: `Open ${name}`, exact: true });
  const row = (name: string) => inventory.getByRole('row').filter({ has: page.getByRole('link', { name: `Open ${name}`, exact: true }) });
  return { main, open, row };
}

async function supplyFleet(page: Page, getMachines: () => Machine[] | undefined) {
  await page.route('**/api/config', (route) => route.fulfill({ json: { simulated: true } }));
  await page.route('**/api/machines', (route) => {
    const machines = getMachines();
    return machines ? route.fulfill({ json: machines }) : route.fulfill({ status: 503 });
  });
  await page.route('**/api/profiles', (route) => route.fulfill({ json: [] }));
}

const recent = new Date(Date.now() - 5_000).toISOString();
const expired = new Date(Date.now() - 600_000).toISOString();
const online: Machine = {
  id: 'qa-online', name: 'Nightingale', address: '192.0.2.10', status: 'verified', lastResult: 'success',
  power: 'on', powerObservedAt: recent, lastAttemptAt: recent, lastSuccessAt: recent,
  capabilitiesCurrent: true, capabilitiesObservedAt: recent,
  capabilities: { desktop: true, serial: true, listenerStatus: 'enabled' },
};
const stale: Machine = {
  id: 'qa-stale', name: 'Tern', address: '192.0.2.11', status: 'verified', lastResult: 'success',
  power: 'unknown', lastKnownPower: 'on', lastKnownPowerAt: expired, lastAttemptAt: expired, lastSuccessAt: expired,
  capabilitiesCurrent: false, capabilitiesObservedAt: expired,
};
const pending: Machine = {
  id: 'qa-pending', name: 'Osprey', address: '192.0.2.12', status: 'pending', lastResult: 'unreachable',
  power: 'unknown', lastAttemptAt: recent, capabilitiesCurrent: false,
};

test('shows fresh, stale and pending readings from the fleet response and updates after polling', async ({ page }) => {
  let machines: Machine[] | undefined = [online, stale, pending];
  await supplyFleet(page, () => machines);
  await page.goto('/');
  const { main, row } = overview(page);
  await expect(main.getByRole('heading', { name: 'Fleet overview', level: 1, exact: true })).toBeVisible();
  await expect(row(online.name)).toContainText(online.address);
  await expect(row(online.name).getByText('Verified', { exact: true })).toBeVisible();
  await expect(row(stale.name).getByText('Stale', { exact: true })).toBeVisible();
  await expect(row(stale.name).getByText('Verified', { exact: true })).toBeHidden();
  await expect(row(pending.name).getByText('Pending', { exact: true })).toBeVisible();
  await expect(row(online.name).locator('time')).toHaveAttribute('datetime', recent);
  await expect(row(online.name).locator('time')).toHaveText(/^[0-9]+[sm] ago$/);
  await expect(row(stale.name).locator('time')).toHaveAttribute('datetime', expired);
  await expect(row(pending.name).getByText('—', { exact: true })).toBeVisible();
  await expect(row(online.name).getByRole('cell', { name: 'Power On', exact: true })).toBeVisible();
  await expect(row(stale.name).getByRole('cell', { name: 'Power Unknown', exact: true })).toBeVisible();
  await expect(row(pending.name).getByRole('cell', { name: 'Power Unknown', exact: true })).toBeVisible();
  await expect(main.getByText('3 machines', { exact: true })).toBeVisible();
  await expect(main.getByText('1 verified', { exact: true })).toBeVisible();
  await expect(main.getByText('1 pending', { exact: true })).toBeVisible();
  await expect(main.getByText('1 to review', { exact: true })).toBeVisible();

  machines = [online, { ...online, id: stale.id, name: stale.name, address: stale.address }, pending];
  await expect(row(stale.name).getByText('Verified', { exact: true })).toBeVisible();
  await expect(row(stale.name).getByText('Stale', { exact: true })).toBeHidden();
  await expect(main.getByText('2 verified', { exact: true })).toBeVisible();
  await expect(main.getByText('1 to review', { exact: true })).toBeHidden();
  await expect(main.getByRole('heading', { name: 'Fleet overview', level: 1, exact: true })).toBeVisible();

  machines = undefined;
  await expect(main.getByText('Fleet status unavailable', { exact: true })).toBeVisible();
  await expect(row(online.name).getByText('Unverified', { exact: true })).toBeVisible();
  await expect(row(online.name).getByRole('cell', { name: 'Power Unknown', exact: true })).toBeVisible();
});

test('opens the selected inventory row and restores the fleet with browser Back', async ({ page }) => {
  await supplyFleet(page, () => [online, stale, pending]);
  let sessions = 0;
  await page.route('**/api/machines/*/sessions', (route) => {
    sessions++;
    return route.fulfill({ status: 409, json: { error: 'Unexpected console connection in this fixture' } });
  });
  await page.goto('/');
  const { main, open } = overview(page);
  const rail = page.getByRole('complementary', { name: 'Fleet' });
  const railItem = rail.getByRole('button', { name: online.name, exact: true });
  await expect(rail.getByText('03', { exact: true })).toBeVisible();
  await open(online.name).focus();
  await expect(open(online.name)).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(main.getByRole('heading', { name: online.name, level: 1, exact: true })).toBeVisible();
  await expect(main.getByText(online.address, { exact: true }).first()).toBeVisible();
  await expect(railItem).toHaveAttribute('aria-current', 'page');
  const collapse = rail.getByRole('button', { name: 'Collapse machine list', exact: true });
  await collapse.focus();
  await page.keyboard.press('Enter');
  const reopen = main.getByRole('button', { name: 'Open machine list', exact: true });
  await expect(rail).toBeHidden();
  await expect(reopen).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(collapse).toBeFocused();
  await expect(railItem).toHaveAttribute('aria-current', 'page');
  expect(sessions).toBe(0);
  await page.reload();
  await expect(main.getByRole('heading', { name: online.name, level: 1, exact: true })).toBeVisible();
  expect(sessions).toBe(0);
  await page.goBack();
  await expect(main.getByRole('heading', { name: 'Fleet overview', level: 1, exact: true })).toBeVisible();
  await expect(open(stale.name)).toBeVisible();
});

test('keeps the mobile page within the viewport and opens a machine from the rail', async ({ page }) => {
  const longName = 'A very long machine name to exercise narrow layouts and management inventory without horizontal page scrolling';
  const longAddress = 'very-long-amt-hostname-for-a-small-mobile-viewport.management.inventory.example.test';
  const machine = { ...online, name: longName, address: longAddress };
  await page.setViewportSize({ width: 375, height: 812 });
  let machines = [machine, pending];
  let retryRequests = 0;
  await supplyFleet(page, () => machines);
  await page.route('**/api/machines/qa-pending/retry', (route) => {
    retryRequests++;
    machines = [machine, { ...online, id: pending.id, name: pending.name, address: pending.address }];
    return route.fulfill({ status: 202, json: { attemptId: 'qa-retry' } });
  });
  await page.goto('/');
  const { main, open, row } = overview(page);
  const rail = page.getByRole('complementary', { name: 'Fleet' });
  const toggle = page.getByRole('button', { name: 'Open machine list', exact: true });
  const overflow = () => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);

  await expect(main.getByRole('heading', { name: 'Fleet overview', level: 1, exact: true })).toBeVisible();
  await expect(open(longName)).toBeVisible();
  await expect(row(longName).getByRole('link', { name: 'Open Desktop for ' + longName })).toBeHidden();
  await row(pending.name).getByRole('button', { name: 'Retry now for ' + pending.name, exact: true }).click();
  await expect(row(pending.name).getByText('Verified', { exact: true })).toBeVisible();
  expect(retryRequests).toBe(1);
  await expect(main.getByRole('heading', { name: 'Fleet overview', level: 1, exact: true })).toBeVisible();
  await expect(rail).toBeHidden();
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await expect.poll(overflow).toBeLessThanOrEqual(1);

  await toggle.click();
  await expect(rail).toBeVisible();
  await expect(page.getByRole('button', { name: 'Collapse machine list', exact: true })).toHaveAttribute('aria-expanded', 'true');
  await expect.poll(overflow).toBeLessThanOrEqual(1);
  await rail.getByRole('button', { name: longName, exact: true }).click();
  await expect(rail).toBeHidden();
  await expect(main.getByRole('heading', { name: longName, level: 1, exact: true })).toBeVisible();
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await expect.poll(overflow).toBeLessThanOrEqual(1);
});

test('opens the requested console tab without connecting and keeps the entire row clickable', async ({ page }) => {
  await supplyFleet(page, () => [online, pending]);
  let sessions = 0;
  await page.route('**/api/machines/*/sessions', (route) => {
    sessions++;
    return route.fulfill({ status: 409 });
  });
  await page.goto('/');
  const { main, row } = overview(page);
  for (const [label, mode] of [['Serial', 'serial'], ['Desktop', 'desktop']]) {
    const shortcut = row(online.name).getByRole('link', { name: 'Open ' + label + ' for ' + online.name, exact: true });
    await shortcut.focus();
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(new RegExp('/' + mode + '$'));
    await expect(main.getByRole('button', { name: label, exact: true })).toHaveAttribute('aria-current', 'page');
    expect(sessions).toBe(0);
    await page.goBack();
  }

  const address = row(pending.name).getByRole('cell', { name: pending.address });
  await expect(address).toBeVisible();
  const bounds = await address.boundingBox();
  if (!bounds) throw new Error('The pending machine address has no clickable bounds.');
  await page.mouse.click(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
  await expect(page).toHaveURL(/qa-pending\/details$/);
  expect(sessions).toBe(0);
});

test('tracks connection retries independently on two pending rows', async ({ page }) => {
  const other = { ...pending, id: 'qa-other-pending', name: 'Kestrel', address: '192.0.2.13' };
  let machines = [pending, other];
  const firstRetry = Promise.withResolvers<void>();
  await supplyFleet(page, () => machines);
  await page.route('**/api/machines/*/retry', async (route) => {
    const item = route.request().url().includes('/' + pending.id + '/') ? pending : other;
    if (item === pending) await firstRetry.promise;
    machines = machines.map(machine => machine.id === item.id ? {
      ...machine, status: 'verified', lastResult: 'success', lastAttemptAt: new Date().toISOString(),
      lastSuccessAt: new Date().toISOString(), capabilitiesCurrent: true,
    } : machine);
    return route.fulfill({ status: 202, json: { attemptId: 'retry-' + item.id } });
  });
  await page.goto('/');
  const { row } = overview(page);

  try {
    await row(pending.name).getByRole('button', { name: 'Retry now for ' + pending.name }).click();
    await expect(row(pending.name).getByRole('button', { name: 'Checking ' + pending.name })).toBeDisabled();
    await row(other.name).getByRole('button', { name: 'Retry now for ' + other.name }).click();
    await expect(row(other.name).getByText('Verified', { exact: true })).toBeVisible();
    await expect(row(pending.name).getByRole('button', { name: 'Checking ' + pending.name })).toBeDisabled();
  } finally {
    firstRetry.resolve();
  }
  await expect(row(pending.name).getByText('Verified', { exact: true })).toBeVisible();
});
