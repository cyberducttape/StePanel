// Browser contract for both managed-database interfaces. API responses are
// mocked so the test verifies the UI sequence and request bodies without
// changing a real database or creating a real backup.
const { test, expect } = require('@playwright/test');

const enabled = Boolean(process.env.STEPANEL_E2E_BASE_URL);
const username = process.env.STEPANEL_E2E_USERNAME || 'admin';
const password = process.env.STEPANEL_E2E_PASSWORD;
const totp = process.env.STEPANEL_E2E_TOTP;

const json = (body, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

test('administrator and site workspace database lifecycle use preview and safety backup contracts', async ({ page }) => {
  test.skip(!enabled || !password, 'Set STEPANEL_E2E_BASE_URL and STEPANEL_E2E_PASSWORD for a disposable seeded instance');
  await page.addInitScript(() => {
    window.__stepanelCopiedText = '';
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async (value) => { window.__stepanelCopiedText = value; } },
    });
  });
  await page.goto('/login');
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password', { exact: true }).fill(password);
  if (totp) await page.getByLabel('Authenticator code').fill(totp);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).not.toHaveURL(/\/login$/);

  const databases = [
    { name: 'site_db', site: 'shop', user: 'site_user', bytes: 4096, encoding: 'utf8mb4', connection_engine: 'mariadb', connection_host: 'localhost' },
    { name: 'admin_db', site: 'shop', user: 'admin_user', bytes: 8192, encoding: 'utf8mb4', connection_engine: 'mariadb', connection_host: 'localhost' },
  ];
  const availableSites = [{ site: 'shop', routes: [], applications: [], database_count: databases.length }];
  const requests = [];
  await page.route('**/api/sites/overview**', (route) => {
    const pathname = new URL(route.request().url()).pathname;
    if (pathname.endsWith('/shop')) return route.fulfill(json({ site: 'shop', routes: [], applications: [], proxies: [], database_count: databases.length }));
    return route.fulfill(json({ sites: availableSites, wordpress_provisioning: { available: false, reasons: ['The selected database engine is PostgreSQL.'] } }));
  });
  await page.route('**/api/sites/suspensions', (route) => route.fulfill(json({ suspensions: [] })));
  await page.route('**/api/backups**', (route) => route.fulfill(json(new URL(route.request().url()).pathname.endsWith('/summary') ? { summaries: [] } : { backups: [] })));
  // The dashboard enables database changes only after this readiness check
  // reports a ready service; the browser test has no real database helper.
  await page.route('**/api/database', (route) => route.fulfill(json({ database: { engine: 'postgresql', lifecycle_ready: true, readiness_state: 'ready', readiness_detail: 'The database service and managed credentials are ready.' } })));
  await page.route('**/api/databases**', async (route) => {
    const request = route.request();
    const pathname = new URL(request.url()).pathname;
    const name = decodeURIComponent(pathname.split('/').filter(Boolean)[2] || '');
    requests.push({ method: request.method(), path: pathname, body: request.postDataJSON() });
    if (pathname === '/api/databases' && request.method() === 'GET') return route.fulfill(json({ databases }));
    if (pathname === '/api/databases' && request.method() === 'POST') {
      const body = request.postDataJSON();
      await new Promise((resolve) => setTimeout(resolve, 100));
      databases.push({ name: body.name, site: body.site, user: body.user, bytes: 0, encoding: 'utf8mb4', connection_engine: 'mariadb', connection_host: 'localhost' });
      return route.fulfill(json({
        name: body.name, site: body.site, user: body.user, encoding: 'utf8mb4',
        connection_engine: 'mariadb', connection_host: 'localhost',
      }, 201));
    }
    if (pathname.endsWith('/deletion-preview') && request.method() === 'GET') {
      return route.fulfill(json({
        database: databases.find((item) => item.name === name), engine: 'mariadb',
        database_effect: `Drop database ${name}.`,
        backup_effect: 'Create and verify a safety backup before deletion.',
        service_effect: 'The database server remains running.', preview_token: `preview-${name}`,
      }));
    }
    if (pathname.endsWith('/credentials') && request.method() === 'PATCH') return route.fulfill({ status: 204, body: '' });
    if (request.method() === 'DELETE') {
      const body = request.postDataJSON();
      requests[requests.length - 1].body = body;
      databases.splice(databases.findIndex((item) => item.name === name), 1);
      return route.fulfill(json({ deleted: name, safety_backup: { path: `/backups/${name}.sql.gz`, sha256: 'abc123' } }));
    }
    return route.fulfill(json({ error: 'unexpected database request' }, 500));
  });

  await page.reload();
  await page.goto('/#site=shop&tab=databases');
  const sitePanel = page.locator('#siteDetail');
  await expect(sitePanel.getByRole('heading', { name: 'Create a database' })).toBeVisible();
  await sitePanel.getByLabel('Database name').fill('site_new');
  await sitePanel.getByLabel('Database user').fill('site_new_user');
  const siteCreatePassword = sitePanel.getByLabel('Password', { exact: true });
  await siteCreatePassword.fill('😀'.repeat(20));
  expect(await siteCreatePassword.evaluate((input) => input.checkValidity())).toBe(false);
  const beforeInvalidSiteCreate = requests.length;
  await sitePanel.getByRole('button', { name: 'Create database' }).click();
  expect(requests).toHaveLength(beforeInvalidSiteCreate);
  await siteCreatePassword.locator('xpath=..').getByRole('button', { name: 'Generate', exact: true }).click();
  expect(await siteCreatePassword.evaluate((input) => input.checkValidity())).toBe(true);
  expect(await siteCreatePassword.inputValue()).toHaveLength(28);
  await siteCreatePassword.fill('Long-site-database-password-123');
  expect(await siteCreatePassword.evaluate((input) => input.checkValidity())).toBe(true);
  await sitePanel.getByRole('button', { name: 'Create database' }).click();
  await expect(sitePanel).toContainText('Database site_new created.');
  expect(requests.find((item) => item.method === 'POST' && item.path === '/api/databases')?.body).toMatchObject({ name: 'site_new', user: 'site_new_user', site: 'shop' });
  const newCredentials = sitePanel.locator('section[aria-label="New database credentials"]');
  await expect(newCredentials).toBeFocused();
  await expect(newCredentials).toContainText('MariaDB');
  await expect(newCredentials).toContainText('localhost');
  await expect(newCredentials).toContainText('site_new_user');
  await expect(sitePanel.locator('#siteDatabaseStatus')).not.toContainText('Long-site-database-password-123');
  await newCredentials.getByText('Show database password').click();
  await expect(newCredentials.getByText('Long-site-database-password-123', { exact: true })).toBeVisible();
  await expect(newCredentials.getByRole('button', { name: 'Copy database password' })).toBeVisible();

  const sitePassword = sitePanel.getByLabel('New password for site_new');
  await sitePassword.fill('😀'.repeat(20));
  expect(await sitePassword.evaluate((input) => input.checkValidity())).toBe(false);
  const beforeInvalidSiteRotation = requests.length;
  await sitePanel.locator('.resource-list-item').filter({ hasText: 'site_new' }).getByRole('button', { name: 'Rotate credentials' }).click();
  expect(requests).toHaveLength(beforeInvalidSiteRotation);
  const siteDatabaseRow = sitePanel.locator('.resource-list-item').filter({ hasText: 'site_new' });
  await siteDatabaseRow.getByRole('button', { name: 'Generate', exact: true }).click();
  expect(await sitePassword.inputValue()).toHaveLength(28);
  await expect(sitePassword).toHaveAttribute('type', 'text');
  await siteDatabaseRow.getByRole('button', { name: 'Copy', exact: true }).click();
  await expect(siteDatabaseRow.getByRole('button', { name: 'Copied' })).toBeVisible();
  const copiedSitePassword = await page.evaluate(() => window.__stepanelCopiedText);
  expect(copiedSitePassword).toBe(await sitePassword.inputValue());
  await sitePanel.locator('.resource-list-item').filter({ hasText: 'site_new' }).getByRole('button', { name: 'Rotate credentials' }).click();
  await expect(sitePanel).toContainText('Credentials rotated for site_new');
  expect(requests.find((item) => item.method === 'PATCH' && item.path.endsWith('/site_new/credentials'))?.body).toMatchObject({ user: 'site_new_user', password: copiedSitePassword });
  await expect(sitePassword).toHaveAttribute('type', 'password');
  await expect(siteDatabaseRow.getByRole('button', { name: 'Copy', exact: true })).toBeDisabled();

  await sitePanel.getByRole('button', { name: 'Delete', exact: true }).last().click();
  const siteDialog = page.getByRole('dialog');
  await expect(siteDialog).toContainText('Create and verify a safety backup before deletion.');
  await siteDialog.getByLabel('Type DROP site_new to confirm').fill('DROP site_new');
  await siteDialog.getByRole('button', { name: 'Create safety backup and delete' }).click();
  await expect(sitePanel).toContainText('/backups/site_new.sql.gz');
  const siteDelete = requests.find((item) => item.method === 'DELETE' && item.path.endsWith('/site_new'));
  expect(siteDelete?.body).toMatchObject({ user: 'site_new_user', confirm: 'DROP site_new', preview_token: 'preview-site_new' });
  expect(requests.some((item) => item.method === 'GET' && item.path.endsWith('/site_new/deletion-preview'))).toBe(true);

  await page.goto('/');
  const wpressPassword = page.locator('#wpressDbPassword');
  await wpressPassword.evaluate((input) => { input.value = '😀'.repeat(20); });
  expect(await wpressPassword.evaluate((input) => input.checkValidity())).toBe(false);
  await wpressPassword.evaluate((input) => { input.value = 'with-hyphen-1234567'; });
  expect(await wpressPassword.evaluate((input) => input.checkValidity())).toBe(true);

  const adminTools = page.locator('#customer-admin-tools');
  await adminTools.locator(':scope > summary').click();
  const adminForm = page.locator('#databaseForm');
  // The real host disables writes until /api/database reports a ready
  // database service; the readiness mock above makes this form usable.
  await adminForm.getByLabel('Database name').fill('admin_new');
  await adminForm.getByLabel('Database user').fill('admin_new_user');
  const createDatabaseButton = adminForm.getByRole('button', { name: 'Create database' });
  await expect(createDatabaseButton).toBeDisabled();
  await adminForm.getByLabel('Owning website').selectOption('shop');
  await expect(createDatabaseButton).toBeEnabled();
  const adminCreatePassword = adminForm.getByRole('textbox', { name: 'Password', exact: true });
  await adminCreatePassword.fill('😀'.repeat(20));
  expect(await adminCreatePassword.evaluate((input) => input.checkValidity())).toBe(false);
  const beforeInvalidAdminCreate = requests.length;
  await adminForm.getByRole('button', { name: 'Create database' }).click();
  expect(requests).toHaveLength(beforeInvalidAdminCreate);
  await adminForm.getByRole('button', { name: 'Generate password' }).click();
  expect(await adminCreatePassword.evaluate((input) => input.checkValidity())).toBe(true);
  expect(await adminCreatePassword.inputValue()).toHaveLength(28);
  await adminForm.getByRole('button', { name: 'Copy password' }).click();
  const copiedAdminCreatePassword = await page.evaluate(() => window.__stepanelCopiedText);
  expect(copiedAdminCreatePassword).toBe(await adminCreatePassword.inputValue());
  await createDatabaseButton.click();
  await expect(createDatabaseButton).toBeDisabled();
  await expect(adminForm.getByRole('button', { name: 'Generate password' })).toBeEnabled();
  await expect(page.locator('#databaseStatus')).toContainText('Database created.');
  await expect(createDatabaseButton).toBeDisabled();
  expect(requests.find((item) => item.method === 'POST' && item.path === '/api/databases' && item.body?.name === 'admin_new')?.body).toMatchObject({ name: 'admin_new', user: 'admin_new_user', site: 'shop', password: copiedAdminCreatePassword });
  const adminCredentials = page.locator('#databaseCredentialResults section').first();
  await expect(adminCredentials).toContainText('Database admin_new is ready');
  await expect(adminCredentials).toContainText('admin_new_user');
  await expect(adminCredentials).toContainText('localhost');
  await expect(adminCreatePassword).toHaveValue('');
  await expect(adminCreatePassword).toHaveAttribute('type', 'password');
  await adminCredentials.getByText('Show database password').click();
  await expect(adminCredentials.getByText(copiedAdminCreatePassword, { exact: true })).toBeVisible();
  await adminCredentials.getByRole('button', { name: 'Copy database password' }).click();
  expect(await page.evaluate(() => window.__stepanelCopiedText)).toBe(copiedAdminCreatePassword);

  const adminRow = page.locator('#databaseInventory .database-record').filter({ hasText: 'admin_new' });
  const adminRotatePassword = adminRow.getByPlaceholder('New password (20–128 supported characters)');
  await adminRotatePassword.fill('😀'.repeat(20));
  expect(await adminRotatePassword.evaluate((input) => input.checkValidity())).toBe(false);
  const beforeInvalidAdminRotation = requests.length;
  await adminRow.getByRole('button', { name: 'Rotate' }).click();
  expect(requests).toHaveLength(beforeInvalidAdminRotation);
  await adminRow.getByRole('button', { name: 'Generate password' }).click();
  expect(await adminRotatePassword.inputValue()).toHaveLength(28);
  await adminRow.getByRole('button', { name: 'Copy password' }).click();
  const copiedAdminRotationPassword = await page.evaluate(() => window.__stepanelCopiedText);
  expect(copiedAdminRotationPassword).toBe(await adminRotatePassword.inputValue());
  await adminRow.getByRole('button', { name: 'Rotate' }).click();
  await expect(page.locator('#databaseStatus')).toContainText('Credentials rotated for admin_new');
  expect(requests.find((item) => item.method === 'PATCH' && item.path.endsWith('/admin_new/credentials'))?.body).toMatchObject({ user: 'admin_new_user', password: copiedAdminRotationPassword });

  await adminRow.getByPlaceholder('DROP admin_new').fill('DROP admin_new');
  await adminRow.getByRole('button', { name: 'Delete' }).click();
  const adminDialog = page.getByRole('dialog');
  await expect(adminDialog).toContainText('Create and verify a safety backup before deletion.');
  await adminDialog.getByLabel('Type DROP admin_new to confirm').fill('DROP admin_new');
  await adminDialog.getByRole('button', { name: 'Create safety backup and delete' }).click();
  await expect(page.locator('#databaseStatus')).toContainText('/backups/admin_new.sql.gz');
  const adminDelete = requests.find((item) => item.method === 'DELETE' && item.path.endsWith('/admin_new'));
  expect(adminDelete?.body).toMatchObject({ user: 'admin_new_user', confirm: 'DROP admin_new', preview_token: 'preview-admin_new' });
  expect(requests.some((item) => item.method === 'GET' && item.path.endsWith('/admin_new/deletion-preview'))).toBe(true);

  availableSites.push({ site: 'newsite', routes: [], applications: [], database_count: 0 });
  await page.evaluate(() => window.dispatchEvent(new CustomEvent('stepanel:job-completed', { detail: { kind: 'site.create' } })));
  await expect(adminForm.locator('#databaseSite option[value="newsite"]')).toHaveCount(1);
  await expect(createDatabaseButton).toBeDisabled();
  await adminForm.getByLabel('Owning website').selectOption('newsite');
  await expect(createDatabaseButton).toBeEnabled();
});
