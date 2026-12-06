const { test, expect } = require('@playwright/test');

const baseURL = process.env.STEPANEL_E2E_BASE_URL || '';
const username = process.env.STEPANEL_E2E_USERNAME || '';
const password = process.env.STEPANEL_E2E_PASSWORD || '';
const totp = process.env.STEPANEL_E2E_TOTP || '';

test('loopback SSH tunnel preserves Secure session cookies and MFA login', async ({ page, context }) => {
  test.skip(!baseURL || !username || !password || !totp, 'Run against a disposable MFA-enabled instance forwarded to localhost by SSH.');
  const address = new URL(baseURL);
  expect(address.hostname).toBe('localhost');
  await page.goto('/login');
  expect(await page.evaluate(() => window.isSecureContext)).toBe(true);
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password', { exact: true }).fill(password);
  await page.getByLabel('Authenticator or recovery code (if set up)').fill(totp);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).not.toHaveURL(/\/login$/);

  const session = (await context.cookies()).find((cookie) => cookie.name === 'stepanel_session');
  expect(session, 'authenticated session cookie').toBeTruthy();
  expect(session.secure, 'session cookie must retain Secure over localhost').toBe(true);
  expect(session.httpOnly).toBe(true);
  await page.reload();
  await expect(page).not.toHaveURL(/\/login$/);
});
