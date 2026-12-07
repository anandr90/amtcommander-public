import { expect, test } from '@playwright/test';

const cases = [
  { label: 'Disabled in AMT', status: 'disabled', detail: 'KVM is disabled in AMT.' },
  { label: 'Disabled in MEBx', status: 'disabled-in-mebx', detail: 'KVM is disabled in Intel MEBx.' },
  { label: 'Listener disabled', status: 'listener-disabled', detail: 'The AMT redirection listener is disabled.' },
  { label: 'Unverified', status: 'unknown', detail: 'could not verify KVM readiness' },
  { label: 'Unverified', status: undefined, detail: 'could not verify KVM readiness' },
];

for (const { label, status, detail } of cases) {
  test(`explains desktop readiness for ${status ?? 'older observations'}`, async ({ page }) => {
    const host = { id: 'test-unit', name: 'Test unit', address: '192.0.2.1', power: 'on', status: 'verified', lastResult: 'success',
      capabilitiesCurrent: true, capabilities: { desktop: false, desktopStatus: status, serial: true } };
    await page.route('**/api/config', r => r.fulfill({ json: { simulated: true } }));
    await page.route('**/api/machines', r => r.fulfill({ json: [host] }));
    await page.route('**/api/machines/test-unit', r => r.fulfill({ json: host }));
    await page.route('**/api/profiles', r => r.fulfill({ json: [] }));
    await page.goto('/');
    await page.getByRole('button', { name: /Test unit/ }).click();
    await expect(page.getByText(detail, { exact: false })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Connect', exact: true })).toBeDisabled();
    await page.getByRole('button', { name: 'Details', exact: true }).click();
    await expect(page.getByText(label, { exact: true }).first()).toBeVisible();
    await page.getByRole('button', { name: 'Serial', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Connect', exact: true })).toBeEnabled();
  });
}

test('offers sign-in when the auth proxy redirects a fleet read', async ({ page }) => {
  await page.route('**/api/config', r => r.fulfill({ json: { simulated: false } }));
  await page.route('**/api/profiles', r => r.fulfill({ json: [] }));
  await page.route('**/api/machines', r => r.fulfill({ status: 302, headers: { location: '/test-auth-redirect' } }));
  await page.goto('/');
  await expect(page.getByRole('link', { name: 'Sign in again' })).toHaveAttribute('href', '/');
});
