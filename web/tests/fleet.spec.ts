import { expect, test, type Page } from '@playwright/test';

async function enterMachine(page: Page, address: string, name: string) {
  await page.getByLabel('AMT hostname or IP').fill(address);
  await page.getByLabel('Display name').fill(name);
}

test('enrolls and recovers machines, manages logins, confirms power, and operates both consoles', async ({ page }) => {
  const config = await page.request.get('/api/config');
  expect(config.ok()).toBe(true);
  expect(await config.json()).toMatchObject({ simulated: true });

  await page.goto('/');
  const main = page.getByRole('main');
  const rail = page.getByRole('complementary', { name: 'Fleet' });
  const openFleet = rail.getByRole('button', { name: 'Fleet', exact: true });
  const inventory = main.getByRole('table', { name: 'Machine inventory' });
  const pendingLink = inventory.getByRole('link', { name: 'Open Pending simulator', exact: true });
  const pendingRow = inventory.getByRole('row').filter({ has: page.getByRole('link', { name: 'Open Pending simulator', exact: true }) });
  await expect(main.getByRole('heading', { name: 'Fleet', level: 1 })).toBeVisible();
  await expect(page.getByText('Simulated mode', { exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Add your first machine' })).toBeVisible();
  await main.getByRole('button', { name: 'Add machine', exact: true }).click();
  await enterMachine(page, 'pending.example.test', 'Pending simulator');
  await page.getByRole('button', { name: 'New shared login' }).click();
  const newLogin = page.getByRole('dialog', { name: 'New shared login' });
  await newLogin.getByLabel('Shared login name').fill('Simulator login');
  await newLogin.getByLabel('AMT username').fill('fixture-operator');
  await newLogin.getByLabel('AMT password').fill('simulated-initial');
  await newLogin.getByRole('button', { name: 'Save shared login' }).click();
  await expect(newLogin).toBeHidden();

  await page.getByRole('button', { name: 'Test connection' }).click();
  await expect(page.getByRole('heading', { name: 'Host unreachable', exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Save as pending' }).click();
  await expect(page.getByRole('heading', { name: 'Pending simulator', exact: true })).toBeVisible();
  await expect(page.getByRole('main').getByText('Pending verification').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Power', exact: true })).toBeDisabled();
  await openFleet.click();
  await expect(pendingRow.getByText('Pending', { exact: true })).toBeVisible();
  await pendingLink.click();
  await page.getByRole('button', { name: 'Details', exact: true }).click();
  await main.getByRole('button', { name: 'Retry now' }).click();
  await expect(main.getByText('Verified', { exact: true })).toBeVisible();
  await openFleet.click();
  await expect(pendingRow.getByText('Verified', { exact: true })).toBeVisible();

  await main.getByRole('button', { name: 'Add machine', exact: true }).click();
  await enterMachine(page, 'node-01.example.test', 'Console simulator');
  await page.getByRole('button', { name: 'Test connection' }).click();
  await expect(page.getByText('AMT connection verified')).toBeVisible();
  await page.getByLabel('AMT hostname or IP').fill('untrusted.example.test');
  await expect(page.getByRole('button', { name: 'Save machine', exact: true })).toBeHidden();
  await page.getByRole('button', { name: 'Test connection' }).click();
  await expect(page.getByText('Certificate check failed')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Save as pending' })).toBeHidden();
  await page.getByLabel('AMT hostname or IP').fill('node-01.example.test');
  await page.getByRole('button', { name: 'Test connection' }).click();
  await page.getByRole('button', { name: 'Save machine', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Console simulator' })).toBeVisible();

  await page.getByRole('button', { name: 'Edit machine', exact: true }).click();
  await page.getByRole('button', { name: 'Use machine-specific login' }).click();
  await page.getByLabel('AMT username').fill('fixture-override');
  await page.getByLabel('AMT password').fill('simulated-override');
  await page.getByRole('button', { name: 'Test connection' }).click();
  await page.getByRole('button', { name: 'Save changes' }).click();
  await expect(page.getByRole('main').getByText('This machine only', { exact: true })).toBeVisible();

  await rail.getByRole('button', { name: 'Shared logins', exact: true }).click();
  await page.getByRole('button', { name: 'Replace saved login', exact: true }).click();
  const rotation = page.getByRole('dialog', { name: 'Replace saved login' });
  await expect(rotation.getByText('1 machine uses this login')).toBeVisible();
  await expect(rotation.getByLabel('Replacement AMT password')).toHaveValue('');
  await rotation.getByLabel('Replacement AMT password').fill('simulated-replacement');
  await rotation.getByRole('button', { name: 'Replace saved login' }).click();
  await expect(rotation).toBeHidden();

  await rail.getByRole('button', { name: 'Console simulator', exact: true }).click();
  await page.getByRole('button', { name: 'Details', exact: true }).click();
  await expect(page.getByRole('main').getByText('This machine only', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Power', exact: true }).click();
  await page.getByRole('button', { name: 'Power off', exact: true }).click();
  const confirm = page.getByRole('dialog', { name: 'Power off' });
  await expect(confirm.getByText('Console simulator', { exact: true })).toBeVisible();
  await expect(confirm.getByText('node-01.example.test', { exact: true })).toBeVisible();
  await confirm.getByRole('button', { name: 'Cancel' }).click();
  await expect(confirm).toBeHidden();

  await page.getByRole('button', { name: 'Power', exact: true }).click();
  await page.getByRole('button', { name: 'Power off', exact: true }).click();
  const submitted = page.waitForRequest((request) => request.method() === 'POST' && request.url().endsWith('/power-actions'));
  await confirm.getByRole('button', { name: 'Power off', exact: true }).click();
  const submission = await submitted;
  expect(submission.headers()['idempotency-key']).toMatch(/[a-f0-9-]{36}/);
  expect(submission.postDataJSON()).toEqual({ action: 'off', expectedAddress: 'node-01.example.test' });
  const receipt = page.getByRole('complementary', { name: 'Power receipt' });
  await expect(receipt.getByText('Outcome confirmed')).toBeVisible();
  await expect(receipt.getByText('Observed power:')).toContainText('Off');
  await expect(page.getByRole('main').getByText('Power off', { exact: true }).first()).toBeVisible();

  await page.getByRole('button', { name: 'Power', exact: true }).click();
  await page.getByRole('button', { name: 'Power on', exact: true }).click();
  await page.getByRole('dialog', { name: 'Power on' }).getByRole('button', { name: 'Power on' }).click();
  await expect(receipt.getByText('Observed power:')).toContainText('On');
  await page.getByRole('button', { name: 'Power', exact: true }).click();
  await page.getByRole('button', { name: 'Restart', exact: true }).click();
  await page.getByRole('dialog', { name: 'Restart' }).getByRole('button', { name: 'Restart' }).click();
  await expect(receipt.getByText('Command accepted')).toBeVisible();
  await expect(receipt.getByText(/cannot confirm a restart/)).toBeVisible();
  await expect(receipt.getByText('Outcome confirmed')).toBeHidden();

  await page.getByRole('button', { name: 'Desktop', exact: true }).click();
  const desktop = page.getByRole('region', { name: 'Desktop console for Console simulator' });
  await expect(desktop.getByRole('button', { name: 'Connect', exact: true })).toBeVisible();
  await desktop.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(desktop.getByText('View only', { exact: true })).toBeVisible();
  await expect.poll(async () => desktop.getByLabel('Remote desktop screen').evaluate((screen: HTMLCanvasElement) =>
    (screen.getContext('2d')?.getImageData(0, 0, 1, 1).data[3] ?? 0))).toBe(255);
  await desktop.getByRole('button', { name: 'Enter fullscreen' }).click();
  await expect.poll(() => desktop.evaluate(element => document.fullscreenElement === element)).toBe(true);
  await expect(page.getByRole('complementary', { name: 'Fleet' })).toBeHidden();
  await expect(page.getByRole('navigation', { name: 'Machine views' })).toBeHidden();
  const screen = desktop.getByLabel('Remote desktop screen');
  await expect.poll(() => screen.evaluate(element => {
    const rect = element.getBoundingClientRect();
    return rect.x === 0 && rect.y === 0 && rect.width === innerWidth && rect.height === innerHeight;
  })).toBe(true);
  await desktop.getByRole('button', { name: 'Show console controls' }).click();
  await expect(desktop.getByText('node-01.example.test', { exact: false }).first()).toBeVisible();
  await desktop.getByRole('button', { name: 'Exit fullscreen' }).click();
  await expect.poll(() => page.evaluate(() => !document.fullscreenElement)).toBe(true);
  await expect(page.getByRole('complementary', { name: 'Fleet' })).toBeVisible();
  await desktop.getByRole('button', { name: 'Take control' }).click();
  await expect(desktop.getByText('Control active', { exact: true })).toBeVisible();
  await page.keyboard.press('Shift+Escape');
  await expect(desktop.getByText('View only', { exact: true })).toBeVisible();

  await page.getByRole('button', { name: 'Serial', exact: true }).click();
  await expect(desktop).toBeHidden();
  const serial = page.getByRole('region', { name: 'Serial console for Console simulator' });
  await serial.getByRole('button', { name: 'Connect', exact: true }).click();
  await expect(serial.getByText('View only', { exact: true })).toBeVisible();
  await expect(serial.getByText('Typed input appears here.')).toBeVisible();
  await serial.getByRole('button', { name: 'Enter fullscreen' }).click();
  await expect.poll(() => serial.evaluate(element => document.fullscreenElement === element)).toBe(true);
  await expect(serial.getByRole('button', { name: 'Show console controls' })).toBeVisible();
  await expect.poll(() => serial.locator('.xterm-screen').evaluate(element => {
    const { width, height } = element.getBoundingClientRect();
    return Math.abs(innerHeight - height) < 36 && Math.abs(innerWidth - width) < 52;
  })).toBe(true);
  await page.keyboard.press('Escape');
  await expect.poll(() => page.evaluate(() => !document.fullscreenElement)).toBe(true);
  await expect(serial.getByRole('button', { name: 'Enter fullscreen' })).toBeVisible();
  await expect(serial.getByText('View only', { exact: true })).toBeVisible();
  await serial.getByRole('button', { name: 'Take control' }).click();
  await expect(serial.getByText('Control active', { exact: true })).toBeVisible();
  await page.keyboard.type('echo fixture');
  await expect(serial.getByText('simulator> echo fixture')).toBeVisible();
  await serial.getByRole('button', { name: 'Disconnect' }).click();
  await expect(serial.getByText('Disconnected', { exact: true })).toBeVisible();

  await page.getByRole('button', { name: 'Collapse machine list' }).click();
  await expect(page.getByRole('complementary', { name: 'Fleet' })).toBeHidden();
  await page.getByRole('button', { name: 'Open machine list' }).click();
  await expect(page.getByRole('complementary', { name: 'Fleet' })).toBeVisible();
});
