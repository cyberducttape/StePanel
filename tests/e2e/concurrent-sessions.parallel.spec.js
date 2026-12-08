// Read-only concurrency coverage for independent authenticated sessions.
// This runs as a separate Playwright project after the stateful UI suite, so
// the SQLite-backed critical journeys stay deterministic while key inventory
// and admission APIs still receive real simultaneous requests in CI.
const { test, expect } = require('@playwright/test');

const enabled = Boolean(process.env.STEPANEL_E2E_BASE_URL && process.env.STEPANEL_E2E_PASSWORD);
const routes = [
  ['/api/accounts', 'accounts'],
  ['/api/backups?limit=5', 'backups'],
  ['/api/cpmove/uploads?limit=5&offset=0&q=', 'uploads'],
  ['/api/site-capabilities', 'capabilities'],
  ['/api/jobs', 'jobs'],
];

test.describe.configure({ mode: 'parallel' });

async function login(browser, suffix) {
  const context = await browser.newContext({ baseURL: process.env.STEPANEL_E2E_BASE_URL });
  const page = await context.newPage();
  await page.goto('/login');
  await page.getByLabel('Username').fill(process.env.STEPANEL_E2E_USERNAME || 'admin');
  await page.getByLabel('Password', { exact: true }).fill(process.env.STEPANEL_E2E_PASSWORD);
  if (process.env.STEPANEL_E2E_TOTP) {
    await page.getByLabel('Authenticator code').fill(process.env.STEPANEL_E2E_TOTP);
  }
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).not.toHaveURL(/\/login$/);
  return { context, page, suffix };
}

async function closeSessions(...sessions) {
  await Promise.all(sessions.map(({ context }) => context.close()));
}

async function fetchInventory(session, [path, name]) {
  const response = await session.context.request.get(path);
  expect(response.status(), `${session.suffix} ${path}`).toBe(200);
  expect(response.headers()['content-type'] || '').toContain('application/json');
  const value = await response.json();
  expect(value, `${session.suffix} ${name} response`).toBeTruthy();
  expect(typeof value).toBe('object');
  return { session: session.suffix, name, value };
}

test('two administrator sessions can concurrently read account, migration, backup, job and provisioning state', async ({ browser }) => {
  test.skip(!enabled, 'Requires the disposable authenticated E2E panel');
  const sessions = await Promise.all([
    login(browser, 'session-a'),
    login(browser, 'session-b'),
  ]);
  try {
    const responses = await Promise.all(sessions.flatMap((session) => routes.map((route) => fetchInventory(session, route))));
    expect(responses).toHaveLength(10);
    for (const route of routes) {
      expect(responses.filter((response) => response.name === route[1])).toHaveLength(2);
    }
  } finally {
    await closeSessions(...sessions);
  }
});

test('independent sessions remain usable during repeated simultaneous inventory refreshes', async ({ browser }) => {
  test.skip(!enabled, 'Requires the disposable authenticated E2E panel');
  const sessions = await Promise.all([
    login(browser, 'refresh-a'),
    login(browser, 'refresh-b'),
  ]);
  try {
    // Repeated concurrent rounds exercise request overlap and durable-state
    // reads without mutating shared customer data or hiding API failures.
    for (let round = 0; round < 3; round += 1) {
      const selectedRoutes = [routes[0], routes[1], routes[2], routes[4]];
      const responses = await Promise.all(sessions.flatMap((session) => selectedRoutes.map((route) => fetchInventory(session, route))));
      expect(responses).toHaveLength(8);
    }
    await Promise.all(sessions.map(async ({ page }) => {
      await page.goto('/');
      await expect(page.locator('body')).not.toContainText('Internal Server Error');
    }));
  } finally {
    await closeSessions(...sessions);
  }
});
