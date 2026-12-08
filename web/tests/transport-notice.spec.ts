import { expect, test } from '@playwright/test';

const modes = [
  { name: 'live legacy', config: { simulated: false, transport: 'legacy' }, showNotice: true },
  { name: 'live TLS', config: { simulated: false, transport: 'tls' }, showNotice: false },
  { name: 'live with no transport field', config: { simulated: false }, showNotice: false },
  { name: 'simulator', config: { simulated: true, transport: 'legacy' }, showNotice: false },
];

for (const { name, config, showNotice } of modes) {
  test(`shows the legacy device connection warning only in live legacy mode (${name})`, async ({ page }) => {
    await page.route('**/api/config', (route) => route.fulfill({ json: config }));
    await page.route('**/api/{machines,profiles}', (route) => route.fulfill({ json: [] }));
    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Fleet', level: 1 })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();

    const notice = page.getByRole('status').filter({ hasText: 'Legacy AMT connections' });
    if (showNotice) {
      await expect(notice).toBeVisible();
      await expect(notice.getByText('Device traffic is unencrypted.')).toBeVisible();
      await notice.getByLabel('About legacy AMT connections').click();
      await expect(notice.getByText(/every AMT device without encryption and uses Digest authentication/)).toBeVisible();
      const explanation = notice.getByText(/Browser access uses HTTPS and Authentik/);
      await expect(explanation).toBeVisible();
      const summaryBox = await notice.getByLabel('About legacy AMT connections').boundingBox();
      const explanationBox = await explanation.boundingBox();
      expect(explanationBox!.y).toBeGreaterThanOrEqual(summaryBox!.y + summaryBox!.height - 1);
      await page.getByRole('main').getByRole('button', { name: 'Add machine', exact: true }).click();
      await expect(page.getByRole('heading', { level: 1, name: 'Add machine', exact: true })).toBeVisible();
      await expect(notice).toBeVisible();
    } else {
      await expect(notice).toBeHidden();
    }
  });
}
