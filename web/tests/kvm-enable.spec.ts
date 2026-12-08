import { expect, test, type Page, type Request } from '@playwright/test';
import type { Machine } from '../src/api';

const fixture: Machine = {
  id: 'kvm-fixture', name: 'KVM test unit', address: '192.0.2.1',
  power: 'on', status: 'verified', lastResult: 'success', capabilitiesCurrent: true,
  capabilities: { desktop: false, desktopStatus: 'disabled', serial: false, listenerStatus: 'enabled' },
};

async function mockFleet(page: Page, getMachine: () => Machine) {
  await page.route('**/api/config', (route) => route.fulfill({ json: { simulated: true } }));
  await page.route('**/api/machines', (route) => route.fulfill({ json: [getMachine()] }));
  await page.route('**/api/profiles', (route) => route.fulfill({ json: [] }));
  await page.goto('/');
  await page.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name: fixture.name, exact: true }).click();
  await page.getByRole('button', { name: 'Desktop', exact: true }).click();
}

function watchPost(page: Page, suffix: string) {
  const requests: Request[] = [];
  page.on('request', (request) => {
    if (request.method() === 'POST' && request.url().endsWith(suffix)) requests.push(request);
  });
  return requests;
}

test('asks before enabling the shared listener and leaves the newly enabled desktop disconnected', async ({ page }) => {
  const config = await page.request.get('/api/config');
  expect(config.ok()).toBe(true);
  expect(await config.json()).toMatchObject({ simulated: true });
  await page.goto('/');
  await page.evaluate(async () => {
    async function post(path: string, data: object) {
      const response = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data) });
      if (!response.ok) throw new Error(`Fixture setup returned HTTP ${response.status}`);
      return response.json();
    }
    const { checkId } = await post('/api/machine-checks', {
      name: 'Disabled KVM fixture', address: 'kvm-disabled.example.test', username: 'operator', password: 'fixture-only',
    });
    await post('/api/machines', { checkId });
  });
  const writes = watchPost(page, '/kvm/enable');
  const sessions = watchPost(page, '/sessions');
  await page.reload();
  await page.getByRole('complementary', { name: 'Fleet' }).getByRole('button', { name: 'Disabled KVM fixture', exact: true }).click();

  const desktop = page.getByRole('region', { name: 'Desktop console for Disabled KVM fixture' });
  const enable = desktop.getByRole('button', { name: 'Enable KVM', exact: true });
  const dialog = page.getByRole('dialog', { name: 'Enable KVM?' });
  const submit = dialog.getByRole('button', { name: 'Enable KVM', exact: true });
  const checkbox = dialog.getByRole('checkbox', { name: 'Also enable the AMT redirection listener' });
  await expect(desktop.getByRole('heading', { name: 'KVM is disabled', exact: true })).toBeVisible();
  await expect(desktop.getByText('Enable KVM on Disabled KVM fixture to open a desktop session.')).toBeVisible();
  await enable.click();
  await expect(dialog).toContainText('Disabled KVM fixture');
  await expect(dialog).toContainText('kvm-disabled.example.test');
  await expect(dialog).toContainText('already enabled Serial-over-LAN (SOL) or IDE Redirection (IDE-R) reachable');
  await expect(dialog).toContainText('Any firmware consent requirement still applies.');
  await expect(checkbox).not.toBeChecked();
  await expect(submit).toBeDisabled();
  await checkbox.check();
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await expect(dialog).toBeHidden();
  expect(writes).toHaveLength(0);

  await enable.click();
  await expect(checkbox).not.toBeChecked();
  await checkbox.check();
  await submit.click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole('status').filter({ hasText: 'KVM enabled' })).toBeVisible();
  await expect(enable).toBeHidden();
  const connect = desktop.getByRole('button', { name: 'Connect', exact: true });
  await expect(connect).toBeEnabled();
  expect(writes).toHaveLength(1);
  expect(writes[0].postDataJSON()).toEqual({ expectedAddress: 'kvm-disabled.example.test', allowListener: true });
  expect(sessions).toHaveLength(0);

  await page.route('**/api/machines/*/sessions', (route) => route.fulfill({
    status: 201, json: { id: 'consent-fixture', state: 'consent_required', simulated: true, expiresAt: new Date(Date.now() + 60_000).toISOString() },
  }));
  await connect.click();
  await expect(desktop.getByText('Enter the code shown on site')).toBeVisible();
  expect(sessions).toHaveLength(1);
});

test('enables KVM without listener permission when the listener is already enabled and the host is off', async ({ page }) => {
  let machine: Machine = { ...fixture, power: 'off' };
  await page.route('**/api/machines/kvm-fixture/kvm/enable', (route) => {
    expect(route.request().postDataJSON()).toEqual({ expectedAddress: fixture.address, allowListener: false });
    machine = { ...machine, capabilities: { desktop: true, desktopStatus: 'enabled', serial: true, listenerStatus: 'enabled' } };
    return route.fulfill({ json: machine });
  });
  await mockFleet(page, () => machine);
  await expect(page.getByText('This machine is powered off. KVM is disabled in AMT.')).toBeVisible();
  await page.getByRole('button', { name: 'Enable KVM', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Enable KVM?' });
  await expect(dialog.getByRole('checkbox')).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Enable KVM', exact: true }).click();
  await expect(page.getByRole('status').filter({ hasText: 'KVM enabled' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Connect', exact: true })).toBeDisabled();
});

test('shows firmware failure in the confirmation dialog without opening a console', async ({ page }) => {
  const machine: Machine = {
    ...fixture, capabilities: { desktop: false, desktopStatus: 'listener-disabled', serial: false, listenerStatus: 'disabled' },
  };
  const requests = watchPost(page, '/sessions');
  await page.route('**/api/machines/kvm-fixture/kvm/enable', (route) => route.fulfill({
    status: 409, json: { error: 'The AMT login cannot change the KVM setting.' },
  }));
  await mockFleet(page, () => machine);
  await expect(page.getByText('The AMT redirection listener is disabled.')).toBeVisible();
  await page.getByRole('button', { name: 'Enable KVM', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Enable KVM?' });
  await dialog.getByRole('checkbox').check();
  await dialog.getByRole('button', { name: 'Enable KVM', exact: true }).click();
  await expect(dialog.getByRole('alert')).toContainText('The AMT login cannot change the KVM setting.');
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
  await expect(page.getByRole('status').filter({ hasText: 'KVM enabled' })).toBeHidden();
  expect(requests).toHaveLength(0);
});

test('requires a new confirmation after the AMT address changes', async ({ page }) => {
  let machine = fixture;
  const writes = watchPost(page, '/kvm/enable');
  await mockFleet(page, () => machine);
  await page.getByRole('button', { name: 'Enable KVM', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Enable KVM?' });
  machine = { ...fixture, address: '192.0.2.2' };
  await expect(dialog.getByText('Machine details or KVM readiness changed')).toBeVisible();
  await expect(dialog.getByRole('button', { name: 'Enable KVM', exact: true })).toBeDisabled();
  expect(writes).toHaveLength(0);
});

const hidden: Array<{ name: string; machine: Partial<Machine> }> = [
  { name: 'local MEBx block', machine: { capabilities: { desktop: false, desktopStatus: 'disabled-in-mebx', serial: false, listenerStatus: 'disabled' } } },
  { name: 'unknown listener', machine: { capabilities: { desktop: false, desktopStatus: 'disabled', serial: false, listenerStatus: 'unknown' } } },
  { name: 'older reading without listener state', machine: { capabilities: { desktop: false, desktopStatus: 'disabled', serial: false } } },
  { name: 'stale capabilities', machine: { capabilitiesCurrent: false } },
  { name: 'pending verification', machine: { status: 'pending', lastResult: 'unreachable' } },
  { name: 'paused shared login', machine: { profilePaused: true } },
  { name: 'already enabled', machine: { capabilities: { desktop: true, desktopStatus: 'enabled', serial: false, listenerStatus: 'enabled' } } },
];

for (const { name, machine } of hidden) {
  test(`hides Enable KVM with ${name}`, async ({ page }) => {
    await mockFleet(page, () => ({ ...fixture, ...machine }));
    await expect(page.getByRole('region', { name: 'Desktop console for KVM test unit' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Enable KVM', exact: true })).toBeHidden();
    if (name === 'local MEBx block') await expect(page.getByText('KVM is disabled in Intel MEBx.', { exact: false })).toBeVisible();
  });
}
