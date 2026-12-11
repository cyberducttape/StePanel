// Customer panel (web/panel.html) journey against a disposable seeded
// instance: an administrator provisions a customer, the customer signs in
// with an authenticator code and lands on /panel, and every view renders and
// passes axe. File manager responses are stubbed because the disposable host
// has no hosting-account sites; the server side of the file manager is
// covered by site_files_test.go and deploy/lab/filectl-smoke.sh.
const crypto = require('crypto');
const { test, expect } = require('@playwright/test');
const AxeBuilder = require('@axe-core/playwright').default;

const enabled = Boolean(process.env.STEPANEL_E2E_BASE_URL);
const adminUser = process.env.STEPANEL_E2E_USERNAME || 'admin';
const adminPassword = process.env.STEPANEL_E2E_PASSWORD;

function randomTotpSecret() {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  const bytes = crypto.randomBytes(20);
  let bits = '';
  for (const byte of bytes) bits += byte.toString(2).padStart(8, '0');
  let encoded = '';
  for (let i = 0; i < bits.length; i += 5) encoded += alphabet[parseInt(bits.slice(i, i + 5).padEnd(5, '0'), 2)];
  return encoded;
}

const customer = { username: 'e2ecustomer', password: `E2E-${crypto.randomBytes(24).toString('base64url')}`, secret: randomTotpSecret() };

function totp(secret) {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const char of secret) bits += alphabet.indexOf(char).toString(2).padStart(5, '0');
  const key = Buffer.from(bits.match(/.{8}/g).map((byte) => parseInt(byte, 2)));
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)));
  const digest = crypto.createHmac('sha1', key).update(counter).digest();
  const offset = digest[digest.length - 1] & 15;
  return String((digest.readUInt32BE(offset) & 0x7fffffff) % 1e6).padStart(6, '0');
}

async function checkA11y(page) {
  const result = await new AxeBuilder({ page }).analyze();
  expect(result.violations, result.violations.map((violation) => `${violation.id}: ${violation.help}`).join('\n')).toEqual([]);
}

function hostingFor(username) {
  return {
    account: username,
    unix_user: username,
    home: `/home/${username}`,
    sites: [
      { site: 'e2e-main', placed: true, kind: 'main', directory: 'public_html', doc_root: `/home/${username}/public_html` },
      { site: 'e2e-shop', placed: true, kind: 'addon', directory: 'shop.example.org', doc_root: `/home/${username}/shop.example.org` },
    ],
  };
}

test('customer panel: views, file manager and accessibility', async ({ browser }, testInfo) => {
  test.setTimeout(150_000);
  test.skip(!enabled || !adminPassword, 'Set STEPANEL_E2E_BASE_URL and STEPANEL_E2E_PASSWORD for a disposable seeded instance');
  const baseURL = process.env.STEPANEL_E2E_BASE_URL;
  // Keep repeated/parallel Playwright attempts isolated in the shared test
  // control plane rather than racing to create the same customer account.
  const testCustomer = {
    ...customer,
    username: `${customer.username}-w${testInfo.workerIndex}-r${testInfo.repeatEachIndex}`,
  };
  const populatedHosting = hostingFor(testCustomer.username);
  let hosting = { ...populatedHosting, sites: [] };
  let wordpressCapabilityAvailable = false;
  const wordpressCapabilityReasons = [
    'WordPress requires MySQL or MariaDB; the selected database engine is PostgreSQL.',
    'WP-CLI is unavailable. Install or configure the managed WP-CLI executable.',
  ];

  // Provision the customer as the administrator.
  const admin = await browser.newContext({ baseURL });
  const adminPage = await admin.newPage();
  await adminPage.goto('/login');
  await adminPage.getByLabel('Username').fill(adminUser);
  await adminPage.getByLabel('Password', { exact: true }).fill(adminPassword);
  if (process.env.STEPANEL_E2E_TOTP) await adminPage.getByLabel('Authenticator code').fill(process.env.STEPANEL_E2E_TOTP);
  await adminPage.getByRole('button', { name: 'Sign in' }).click();
  await expect(adminPage).not.toHaveURL(/\/login$/);
  const csrf = decodeURIComponent((await admin.cookies()).find((cookie) => cookie.name === 'stepanel_csrf').value);
  const bootstrapUsername = `e2ebootstrap-w${testInfo.workerIndex}-r${testInfo.repeatEachIndex}`;
  await adminPage.locator('#customer-admin-tools > summary').click();
  await adminPage.locator('.account-create summary').click();
  await expect(adminPage.locator('#newAccountTOTP')).toHaveCount(0);
  await expect(adminPage.locator('#newAccountSites')).toHaveCount(0);
  await adminPage.locator('#newAccountUsername').fill(bootstrapUsername);
  await adminPage.locator('#newAccountEmail').fill(`${bootstrapUsername}@example.test`);
  await adminPage.getByRole('button', { name: 'Create invitation', exact: true }).click();
  await expect(adminPage.locator('#accountCreateStatus')).toContainText('Send this private link');
  const invitationURL = await adminPage.locator('#accountInviteLink a').getAttribute('href');
  const invitationPage = await browser.newPage({ baseURL });
  await invitationPage.goto(invitationURL);
  const bootstrapPassword = 'e2e-bootstrap-password-at-least-20';
  await invitationPage.locator('#invitePassword').fill(bootstrapPassword);
  await invitationPage.locator('#invitePasswordConfirm').fill(bootstrapPassword);
  await invitationPage.getByRole('button', { name: 'Activate account' }).click();
  await expect(invitationPage.locator('#inviteStatus')).toContainText(`Your account (${bootstrapUsername}) is ready`);
  await invitationPage.close();
  const bootstrapInventory = await (await adminPage.request.get('/api/accounts')).json();
  const bootstrapAccount = bootstrapInventory.accounts.find((account) => account.username === bootstrapUsername);
  expect(bootstrapAccount).toMatchObject({
    mfa_enabled: false,
    mfa_enrollment_required: true,
    password_reset_required: false,
  });
  const created = await adminPage.request.post('/api/accounts', {
    headers: { 'X-CSRF-Token': csrf },
    data: { username: testCustomer.username, password: testCustomer.password, totp_secret: testCustomer.secret, plan: 'professional', sites: [] },
  });
  expect([201, 409]).toContain(created.status());
  await admin.close();

  const context = await browser.newContext({ baseURL });
  const page = await context.newPage();
  // This scenario mocks the durable jobs API below. Keep the server's live
  // SSE snapshot from replacing those deterministic fixture jobs.
  await page.addInitScript(() => { window.EventSource = undefined; });
  const pageErrors = [];
  const customerOperatorOnlyRequests = [];
  let requireSecuritySetup = false;
  page.on('pageerror', (error) => pageErrors.push(error.message));
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname;
    if (/^\/api\/sites\/(php|resources)\//.test(path) || path === '/api/deployments') customerOperatorOnlyRequests.push(path);
  });
  await page.route('**/panel', async (route) => {
    const response = await route.fetch();
    let body = (await response.text()).replace(/data-caddy-cache-status="[^"]*"/, 'data-caddy-cache-status="enabled"');
    if (requireSecuritySetup) {
      body = body
        .replace('data-password-reset-required="false"', 'data-password-reset-required="true"')
        .replace('data-mfa-enrollment-required="false"', 'data-mfa-enrollment-required="true"');
    }
    await route.fulfill({ response, body });
  });
  await page.route('**/api/account/hosting', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(hosting) }));
  await page.route('**/api/jobs', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ jobs: [
      {
        id: 'customer-activity-reference-123', kind: 'site.create', user: 'e2e-shop', state: 'failed',
        started_at: '2026-12-04T12:00:00Z', error: 'The website setup could not be completed.',
      },
      { id: 'customer-active-job-456', kind: 'site.backup', user: 'e2e-shop', state: 'running', started_at: '2026-12-04T12:01:00Z' },
    ] }),
  }));
  await page.route('**/api/site-capabilities', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ wordpress_provisioning: {
      available: wordpressCapabilityAvailable,
      reasons: wordpressCapabilityAvailable ? [] : wordpressCapabilityReasons,
    } }),
  }));
  let customerBackups = [
    { site: 'e2e-main', name: 'older-backup', verification_state: 'verification_pending' },
  ];
  let backupInventoryRequests = 0;
  let backupChecklistRequests = 0;
  let suspensionRequests = 0;
  let overviewRequests = 0;
  const siteCacheClearRequests = [];
  await page.route('**/api/sites/recovery/**', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({
      confidence: 'unverified', confidence_level: 'archive_verified',
      last_backup: { name: 'newest-backup', created_at: '2026-11-20T12:00:00Z' },
      last_passed_rehearsal: { backup: 'older-backup', outcome: 'passed', level: 'archive' },
      last_rehearsal: null, offsite: { state: 'not_configured' },
    }),
  }));
  await page.route(/\/api\/backups(?:\/|\?|$)/, (route) => {
    const url = new URL(route.request().url());
    if (url.pathname.endsWith('/summary')) {
      backupChecklistRequests += 1;
      const summaries = new Map(hosting.sites.map((site) => [site.site, {
        site: site.site, backup_count: 0, last_verified_backup: null, verification_state: 'no_backups',
      }]));
      for (const backup of customerBackups) {
        const summary = summaries.get(backup.site) || { site: backup.site, backup_count: 0, last_verified_backup: null };
        summary.backup_count += 1;
        summary.verification_state = backup.verification_state || (backup.verified_at ? 'verified' : 'verification_pending');
        if (!summary.last_verified_backup || Date.parse(backup.verified_at) > Date.parse(summary.last_verified_backup.verified_at)) summary.last_verified_backup = backup;
        summaries.set(backup.site, summary);
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ summaries: [...summaries.values()] }) });
    }
    if (url.searchParams.has('limit')) backupChecklistRequests += 1;
    else backupInventoryRequests += 1;
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ backups: customerBackups }) });
  });
  let shopRouteConfigured = false;
  let createdSite = null;
  await page.route('**/api/sites/overview', (route) => {
    overviewRequests += 1;
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [
    ...hosting.sites.map((site) => site.site === 'e2e-main'
      ? { site: site.site, routes: [{ site: site.site, domain: 'main.example.org' }], database_count: 1, kind: 'main' }
      : { site: site.site, routes: shopRouteConfigured ? [{ site: site.site, domain: 'shop.example.org' }] : [], database_count: 0, kind: 'addon' }),
    ...(createdSite ? [{ site: createdSite.site, routes: [{ site: createdSite.site, domain: createdSite.domain }], database_count: 1, kind: 'addon' }] : []),
    ], wordpress_provisioning: {
      available: wordpressCapabilityAvailable,
      reasons: wordpressCapabilityAvailable ? [] : wordpressCapabilityReasons,
    } }) });
  });
  await page.route('**/api/sites/overview/e2e-main', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ routes: hosting.sites.some((site) => site.site === 'e2e-main')
      ? [{ site: 'e2e-main', domain: 'main.example.org' }]
      : [] }),
  }));
  await page.route('**/api/sites/overview/e2e-shop', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ routes: shopRouteConfigured ? [{ site: 'e2e-shop', domain: 'shop.example.org' }] : [] }),
  }));
  await page.route('**/api/sites/diagnostics/e2e-shop', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ tls: [], filesystem: { status: 'observed' }, database: { available: true }, database_connectivity: { status: 'connected' }, application_database_connectivity: { status: 'not_applicable' } }),
  }));
  await page.route('**/api/sites/php/e2e-shop', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"profiles":[]}' }));
  await page.route('**/api/sites/resources/e2e-shop', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"fpm_status":{"pools":[]}}' }));
  let wordpressMainStatus = { state: 'not_installed', installed: false, wp_cli: true };
  let wordpressTLSStatus = 'valid';
  await page.route('**/api/wordpress/status/e2e-main', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(wordpressMainStatus) }));
  await page.route('**/api/wordpress/status/e2e-shop', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"state":"installed","installed":true,"wp_cli":false}' }));
  let mainAppDatabase = { status: 'connected' };
  let mainIPv6Status = 'ready';
  // Matched by path, so the retry's ?refresh=database is served here too.
  await page.route((url) => url.pathname === '/api/sites/diagnostics/e2e-main', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ tls: [{ domain: 'main.example.org', status: wordpressTLSStatus }], ...(mainAppDatabase ? { application_database_connectivity: mainAppDatabase } : {}) }) }));
  await page.route('**/api/sites/domain-connection/e2e-main**', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ checks: [{ key: 'ipv4', status: 'ready' }, { key: 'ipv6', status: 'ready' }] }) }));
  await page.route('**/api/deployments?site=e2e-shop', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"deployments":[]}' }));
  await page.route('**/api/sites/suspensions', (route) => {
    suspensionRequests += 1;
    return route.fulfill({ status: 200, contentType: 'application/json', body: '{"suspensions":[]}' });
  });
  const writes = [];
  const writeRevisions = [];
  const shopWriteRevisions = [];
  let accountMfaEnabled = false;
  const testSetupSecret = randomTotpSecret();
  let confirmedMfaCode = '';
  let confirmedMfaCurrentPassword = '';
  let confirmedMfaCurrentTOTP = '';
  await page.route('**/api/account/me', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
    username: testCustomer.username, tenant_id: testCustomer.username, role: 'owner', plan: 'professional',
    created_at: '2026-01-01T00:00:00Z', sites: [], sites_used: 0, site_limit: 5, sites_percent: 0,
    databases_used: 0, database_limit: 10, databases_percent: 0, warning_threshold_percent: 80,
    critical_threshold_percent: 95, cpu_percent: 200, memory_mb: 1024, disk_mb: 51200,
    inodes: 1000000, tasks_max: 256, redis_memory_mb: 1024,
    mfa_enabled: accountMfaEnabled, mfa_enrollment_required: false,
    password_reset_required: false, suspended: false,
  }) }));
  await page.route('**/api/account/mfa/setup', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({
    secret: testSetupSecret,
    otpauth_uri: `otpauth://totp/StePanel:${testCustomer.username}?secret=${testSetupSecret}&issuer=StePanel`,
    qr_data_url: 'data:image/png;base64,iVBORw0KGgo=',
  }) }));
  await page.route('**/api/account/mfa', async (route) => {
    const body = route.request().postDataJSON();
    confirmedMfaCode = body.code;
    confirmedMfaCurrentPassword = body.current_password;
    confirmedMfaCurrentTOTP = body.current_totp;
    accountMfaEnabled = true;
    return route.fulfill({ status: 204, body: '' });
  });
  const revisionA = `"sha256-${'a'.repeat(64)}"`;
  const revisionB = `"sha256-${'b'.repeat(64)}"`;
  let conflictOnMainWrite = true;
  let releaseMainRead;
  const mainReadPending = new Promise((resolve) => { releaseMainRead = resolve; });
  let releaseShopList;
  const shopListPending = new Promise((resolve) => { releaseShopList = resolve; });
  let failNextMainList = false;
  let truncateMainList = false;
  let failUploadPath = '';
  let resumableUploadOffset = 0;
  let resumableUploadChunks = 0;
  await page.route('**/api/sites/files/e2e-main**', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.pathname.endsWith('/uploads') && request.method() === 'POST') {
      const body = request.postDataJSON();
      resumableUploadOffset = 0;
      resumableUploadChunks = 0;
      return route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({ id: 'a'.repeat(32), path: body.path, size: body.size, offset: 0, sha256: body.sha256 }) });
    }
    if (url.pathname.includes('/uploads/')) {
      const isComplete = url.pathname.endsWith('/complete');
      if (isComplete) return route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' });
      if (request.method() === 'GET') return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ id: 'a'.repeat(32), path: 'wp-content/large.bin', size: 4 * 1024 * 1024 + 19, offset: resumableUploadOffset, sha256: 'test' }) });
      resumableUploadChunks += 1;
      resumableUploadOffset = Number(request.headers()['upload-offset']) + request.postDataBuffer().length;
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ id: 'a'.repeat(32), path: 'wp-content/large.bin', size: 4 * 1024 * 1024 + 19, offset: resumableUploadOffset, sha256: 'test' }) });
    }
    if (request.method() !== 'GET') {
      writes.push(`${request.method()} ${url.pathname}${url.search}`);
      writeRevisions.push(request.headers()['if-match'] || '');
      if (request.method() === 'PUT' && failUploadPath && url.searchParams.get('path') === failUploadPath) {
        failUploadPath = '';
        return route.fulfill({ status: 503, contentType: 'text/plain', body: 'temporary upload failure' });
      }
      if (request.method() === 'PUT' && conflictOnMainWrite) {
        conflictOnMainWrite = false;
        return route.fulfill({ status: 409, contentType: 'text/plain', body: 'file changed since it was opened' });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' });
    }
    if (url.pathname.endsWith('/content')) {
      if (url.searchParams.get('path') === 'index.php' && !releaseMainRead.done) await mainReadPending;
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ path: url.searchParams.get('path'), size: 21, text: true, revision: revisionA, content: '<?php echo "hello";\n' }) });
    }
    if (failNextMainList) {
      failNextMainList = false;
      return route.fulfill({ status: 503, contentType: 'text/plain', body: 'temporary listing failure' });
    }
    if (url.searchParams.get('path') === 'wp-content' && !releaseShopList.done) await shopListPending;
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ path: url.searchParams.get('path') || '', truncated: truncateMainList, entries: [
      { name: 'wp-content', type: 'dir', size: 4096, mode: '2750', mod_time: '2026-10-01T12:00:00Z' },
      { name: 'index.php', type: 'file', size: 21, mode: '640', mod_time: '2026-10-01T12:00:00Z' },
    ] }) });
  });
  await page.route('**/api/sites/files/e2e-shop**', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() !== 'GET') {
      writes.push(`${request.method()} ${url.pathname}${url.search}`);
      writeRevisions.push(request.headers()['if-match'] || '');
      shopWriteRevisions.push(request.headers()['if-match'] || '');
      return route.fulfill({ status: 200, contentType: 'application/json', body: '{"ok":true}' });
    }
    if (url.pathname.endsWith('/content')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ path: url.searchParams.get('path'), size: 20, text: true, revision: revisionB, content: '<?php echo "shop";\n' }) });
    }
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ path: url.searchParams.get('path') || '', truncated: false, entries: [
      { name: 'shop.php', type: 'file', size: 20, mode: '640', mod_time: '2026-10-01T12:00:00Z' },
    ] }) });
  });
  await page.route('**/api/sites/files/fresh-php**', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ path: '', truncated: false, entries: [] }) }));

  await page.goto('/login');
  await page.getByLabel('Username').fill(testCustomer.username);
  await page.getByLabel('Password', { exact: true }).fill(testCustomer.password);
  const secondFactor = page.getByLabel('Authenticator or recovery code');
  await secondFactor.fill('0123456789abcdef'.repeat(2));
  expect(await secondFactor.evaluate((input) => input.checkValidity())).toBe(true);
  await secondFactor.fill(totp(testCustomer.secret));
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(/\/panel/);

  // Home for a new tenant: show a supported first-site action without
  // scanning site, backup, or administrator-only suspension inventories.
  await expect(page.getByRole('heading', { name: 'Create your first website' })).toBeVisible();
  await expect(page.locator('#panelWelcomeMessage')).toContainText('Start with a blank website. WordPress setup is unavailable:');
  await expect(page.locator('#panelWelcomeMessage')).toContainText('selected database engine is PostgreSQL');
  await expect(page.locator('#panelHome')).toHaveText(`/home/${testCustomer.username}`);
  await expect(page.locator('#panelOnboardingList')).toContainText('Create your first website');
  await expect(page.locator('#panelOnboardingList')).toContainText('WordPress setup is unavailable:');
  await expect(page.locator('#panelOnboardingList')).toContainText('WP-CLI is unavailable');
  await expect(page.locator('#panelWordPressCapabilityStatus')).toContainText('selected database engine is PostgreSQL');
  const firstSiteTemplate = page.locator('#siteCreateTemplate');
  await expect(firstSiteTemplate).toHaveAttribute('aria-describedby', 'panelWordPressCapabilityStatus');
  await expect(firstSiteTemplate.locator('option[value="wordpress"]')).toBeDisabled();
  await expect(page.locator('#panelOnboardingProgress')).toContainText('0 of 3 essentials complete');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#websites');
  await expect(page.locator('body')).toHaveAttribute('data-site-creation-state', 'available');
  expect(overviewRequests).toBe(0);
  expect(backupChecklistRequests).toBe(0);
  expect(backupInventoryRequests).toBe(0);
  expect(suspensionRequests).toBe(0);

  // Exercise the server-rendered plan-limit state: a tenant at capacity must
  // get a useful next step instead of a dead-end create form.
  await page.locator('body').evaluate((body) => {
    body.dataset.siteCreationState = 'limit';
    body.dataset.siteLimit = '1';
    document.querySelector('#siteCreateForm').remove();
  });
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Your plan’s website limit is reached');
  await expect(page.locator('#panelOnboardingList')).toContainText('all slots are in use');
  await expect(page.locator('#panelOnboardingProgress')).toContainText('need attention');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#account');
  await expect(page.locator('#panelPrimaryAction')).toHaveText('Review plan usage');
  await page.reload();
  await expect(page.locator('#panelOnboardingList')).toContainText('Create your first website');
  await expect(page.locator('#panelPrimaryAction')).toHaveText('Create blank website');

  await expect(page.locator('#panelSiteList')).toContainText('You have no websites yet');
  await expect(page.locator('#siteOverview')).toBeEmpty();

  // Once sites are assigned, load their setup evidence on demand from the
  // checklist refresh; the hidden site grid still waits for its own view.
  hosting = populatedHosting;
  let beforeChecklistRefresh = { overview: overviewRequests, backups: backupChecklistRequests };
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Open your website workspace');
  await expect(page.locator('#panelOnboardingList')).toContainText('No backup is recorded for e2e-shop');
  await expect(page.locator('#panelOnboardingList').getByRole('link', { name: 'Review e2e-shop backups' })).toHaveAttribute('href', '#site=e2e-shop&tab=backups');
  expect(overviewRequests - beforeChecklistRefresh.overview).toBe(1);
  expect(backupChecklistRequests - beforeChecklistRefresh.backups).toBe(1);
  customerBackups = [
    { site: 'e2e-main', name: 'bad-main', verification_state: 'verified', verified_at: 'not-a-date' },
    { site: 'e2e-shop', name: 'bad-shop', verification_state: 'unknown-state', verified_at: 'not-a-date' },
  ];
  beforeChecklistRefresh = { overview: overviewRequests, backups: backupChecklistRequests };
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('StePanel could not confirm a valid integrity result');
  await expect(page.locator('#panelOnboardingList')).not.toContainText('Every website has a backup that StePanel checked');
  expect(overviewRequests - beforeChecklistRefresh.overview).toBe(1);
  expect(backupChecklistRequests - beforeChecklistRefresh.backups).toBe(1);
  expect(pageErrors).toEqual([]);
  customerBackups = [{ site: 'e2e-main', name: 'older-backup', verification_state: 'verification_pending' }];
  beforeChecklistRefresh = { overview: overviewRequests, backups: backupChecklistRequests };
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('No backup is recorded for e2e-shop');
  await expect(page.locator('#panelOnboardingList')).toContainText('e2e-shop is not connected to a domain yet');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#site=e2e-shop&tab=domains');
  expect(overviewRequests - beforeChecklistRefresh.overview).toBe(1);
  expect(backupChecklistRequests - beforeChecklistRefresh.backups).toBe(1);
  await expect(page.locator('#panelSiteList')).toContainText('public_html');
  await expect(page.locator('#panelSiteList')).not.toContainText(`/home/${testCustomer.username}/public_html`);
  expect(backupInventoryRequests).toBe(0);

  // Exercise an unavailable inventory and verify that it is not presented as
  // an empty list. The hidden Websites grid has not made a competing request.
  await page.unroute('**/api/sites/overview');
  wordpressCapabilityAvailable = true;
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 503,
    contentType: 'application/json',
    body: JSON.stringify({ error: 'overview unavailable for test' }),
  }));
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Domain routes could not be checked');
  await expect(page.locator('#panelOnboardingProgress')).toContainText('1 of 3 essentials complete');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#websites');
  await expect(page.locator('#panelSitesStatus')).toContainText('could not be refreshed');

  await page.unroute('**/api/sites/overview');
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ sites: [
      ...hosting.sites.map((site) => site.site === 'e2e-main'
        ? { site: site.site, routes: [{ site: site.site, domain: 'main.example.org' }], database_count: 1, kind: 'main' }
        : { site: site.site, routes: shopRouteConfigured ? [{ site: site.site, domain: 'shop.example.org' }] : [], database_count: 0, kind: 'addon' }),
      ...(createdSite ? [{ site: createdSite.site, routes: createdSite.domain ? [{ site: createdSite.site, domain: createdSite.domain }] : [], database_count: 1, kind: 'addon' }] : []),
    ], wordpress_provisioning: { available: true, reasons: [] } }),
  }));
  await page.locator('#panelSitesStatus').getByRole('button', { name: 'Retry' }).click();
  await expect(page.locator('#panelSitesStatus')).toBeHidden();
  await expect(page.locator('#panelOnboardingList')).toContainText('e2e-shop is not connected to a domain yet');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#site=e2e-shop&tab=domains');
  await expect(page.locator('#panelOnboardingProgress')).toContainText('1 of 3 essentials complete');
  shopRouteConfigured = true;
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Check your domain connection');
  await expect(page.locator('#panelOnboardingList')).toContainText('cannot confirm that your domain provider points visitors here or that the secure connection works for them');
  await expect(page.locator('#panelOnboardingList').getByRole('link', { name: 'Check domain setup' })).toHaveAttribute('href', '#site=e2e-main&tab=domains');
  await expect(page.locator('#panelPrimaryAction')).toHaveAttribute('href', '#site=e2e-main&tab=domains');
  await expect(page.locator('#panelOnboardingProgress')).toContainText('1 of 3 essentials complete');
  customerBackups[0].verification_state = 'verified';
  customerBackups[0].verified_at = '2026-11-20T12:00:00Z';
  customerBackups = [
    ...customerBackups,
    { site: 'e2e-shop', verified_at: '2026-11-20T13:00:00Z', verification_state: 'verified' },
  ];
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Every website has a backup that StePanel checked for readability');
  await expect(page.locator('#panelOnboardingProgress')).toContainText('2 of 3 essentials complete');

  // Connecting a domain after TXT ownership proof is a reversible routing
  // change. The customer confirms it with one clear button click instead of
  // retyping a hostname they just verified.
  let connectedDomain = false;
  await page.route('**/api/sites/overview/e2e-shop', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ routes: connectedDomain ? [{ site: 'e2e-shop', domain: 'connect.example.org' }] : [] }),
  }));
  await page.route('**/api/sites/domains/claim', (route) => route.fulfill({
    status: 201,
    contentType: 'application/json',
    body: JSON.stringify({ site: 'e2e-shop', domain: 'connect.example.org', state: 'pending', txt_name: '_stepanel.connect.example.org', txt_value: 'customer-proof-token' }),
  }));
  await page.route('**/api/sites/domains/verify', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"state":"verified"}' }));
  const observedDomainModes = [];
  let savedShopNetworkMode = 'direct';
  let savedShopOriginTransport = '';
  let shopVisitorAccessAt = null;
  let shopVisitorEvidence = '';
  let mainNetworkMode = 'direct';
  // Behind a proxy: the origin certificate verdict the server would derive
  // from the saved origin transport (STP-1211-014).
  let mainOrigin = null;
  let mainVisitorAccessAt = null;
  let mainVisitorEvidence = '';
  let failShopLoads = 0;
  let failMainLoads = 0;
  const domainConnectionPosts = [];
  // Mirrors the server contract: a visitor confirmation names the evidence
  // of the result it vouches for and counts only while that evidence is
  // current; readiness is one verdict derived from one observation.
  const failingStatus = (status) => ['attention', 'pending', 'missing', 'failed', 'expired', 'hostname_mismatch'].includes(status);
  await page.route('**/api/sites/domain-connection/**', (route) => {
    const body = route.request().method() === 'POST' ? route.request().postDataJSON() : null;
    if (body) domainConnectionPosts.push(body);
    const isMain = new URL(route.request().url()).pathname.includes('/e2e-main');
    if (!body && !isMain && failShopLoads > 0) {
      failShopLoads -= 1;
      return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'domain route inventory is unavailable' }) });
    }
    if (!body && isMain && failMainLoads > 0) {
      failMainLoads -= 1;
      return route.abort('connectionreset');
    }
    const mainEvidence = () => `main:${mainNetworkMode}:${mainNetworkMode === 'direct' ? wordpressTLSStatus : 'edge'}`;
    const shopEvidence = () => `shop:${savedShopNetworkMode}`;
    if (body) {
      const currentEvidence = isMain ? mainEvidence() : shopEvidence();
      const savedMode = isMain ? mainNetworkMode : savedShopNetworkMode;
      if (body.visitor_access_verified) {
        if (body.network_mode !== savedMode || body.evidence !== currentEvidence) {
          return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: 'the domain checks changed after you reviewed them' }) });
        }
        if (isMain) { mainVisitorAccessAt = new Date().toISOString(); mainVisitorEvidence = currentEvidence; }
        else { shopVisitorAccessAt = new Date().toISOString(); shopVisitorEvidence = currentEvidence; }
      } else if (isMain) {
        if (body.network_mode !== mainNetworkMode) { mainVisitorAccessAt = null; mainVisitorEvidence = ''; }
        mainNetworkMode = body.network_mode;
      } else {
        const transport = body.network_mode === 'direct' ? '' : ('origin_transport' in body ? body.origin_transport : savedShopOriginTransport);
        if (body.network_mode !== savedShopNetworkMode || transport !== savedShopOriginTransport) { shopVisitorAccessAt = null; shopVisitorEvidence = ''; }
        savedShopNetworkMode = body.network_mode;
        savedShopOriginTransport = transport;
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ network_mode: isMain ? mainNetworkMode : savedShopNetworkMode, origin_transport: isMain ? '' : savedShopOriginTransport }) });
    }
    const readinessFor = (mode, checks, confirmed, evidence) => {
      const status = Object.fromEntries(checks.map((check) => [check.key, check.status]));
      let dns = 'unconfirmed';
      let certificate = 'unconfirmed';
      // DNS and certificate report observations only; a confirmation never
      // upgrades them. Configured is the server-side verdict; ready also
      // needs a current browser confirmation.
      if (mode === 'direct') {
        if (failingStatus(status.ipv4) || failingStatus(status.ipv6)) dns = 'failed';
        else if (status.ipv4 === 'ready' && ['ready', 'not_applicable'].includes(status.ipv6)) dns = 'ready';
        else if (status.ipv4 === 'ready' && status.ipv6 === 'unconfirmed') dns = 'unverified';
        if (failingStatus(status.https)) certificate = 'failed';
        else if (['valid', 'expiring'].includes(status.https)) certificate = 'ready';
        else if (status.https === 'not_tested') certificate = 'uninspected';
      } else if (status.ipv4 === 'pending') {
        dns = 'failed';
      }
      let configured = dns !== 'failed' && certificate !== 'failed';
      if (mode === 'direct') configured = configured && ['ready', 'unverified'].includes(dns) && ['ready', 'uninspected'].includes(certificate);
      return { route_state: 'applied', dns, certificate, visitor_access: confirmed ? 'confirmed' : 'pending', configured, ready: configured && confirmed, evidence, collected_at: new Date().toISOString() };
    };
    // Mirrors visitorConfirmationBlock: the server, not the panel, decides
    // whether a confirmation of this result would be accepted.
    const eligibility = (readiness, checks) => {
      const status = Object.fromEntries(checks.map((check) => [check.key, check.status]));
      if (readiness.dns === 'failed' || readiness.certificate === 'failed') return { can_confirm_visitor_access: false, confirmation_blocked_reason: 'Current DNS or certificate checks show a problem. Fix it before confirming visitor access.' };
      if (status.https === 'unknown') return { can_confirm_visitor_access: false, confirmation_blocked_reason: 'Certificate inspection unavailable: StePanel could not read this domain\'s certificate just now. Check the domain again before confirming visitor access.' };
      return { can_confirm_visitor_access: true };
    };
    if (isMain) {
      const mainMode = mainNetworkMode;
      observedDomainModes.push(mainMode);
      const evidence = mainEvidence();
      const confirmed = Boolean(mainVisitorAccessAt) && mainVisitorEvidence === evidence;
      const checks = [
        { key: 'ipv4', status: mainMode === 'direct' ? 'ready' : 'unconfirmed', detail: mainMode === 'direct' ? 'A record matches.' : 'CDN addresses cannot be compared with this server.' }, { key: 'ipv6', status: mainMode === 'direct' ? mainIPv6Status : 'unconfirmed', detail: 'IPv6 routing is managed by your provider.' },
        { key: 'https', status: mainMode === 'direct' ? wordpressTLSStatus : 'unconfirmed' },
        { key: 'visitor_access', status: confirmed ? 'ready' : 'pending' },
      ];
      const readiness = readinessFor(mainMode, checks, confirmed, evidence);
      if (mainOrigin && mainMode !== 'direct') {
        readiness.origin_certificate = mainOrigin.certificate;
        readiness.origin_transport = mainOrigin.transport;
        if (mainOrigin.problem) {
          readiness.origin_problem = mainOrigin.problem;
          readiness.configured = false;
          readiness.ready = false;
        }
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ network_mode: mainMode, visitor_access_verified_at: mainVisitorAccessAt, collected_at: new Date().toISOString(), checks, readiness, ...eligibility(readiness, checks) }) });
    }
    const mode = savedShopNetworkMode;
    observedDomainModes.push(mode);
    const evidence = shopEvidence();
    const confirmed = Boolean(shopVisitorAccessAt) && shopVisitorEvidence === evidence;
    const checks = [
      { key: 'ownership', label: 'Domain ownership', status: 'ready', detail: 'TXT proof recorded.' },
      { key: 'ipv4', label: 'IPv4 address', status: mode === 'direct' ? 'attention' : 'unconfirmed', expected: mode === 'direct' ? '198.51.100.20' : undefined, records: ['203.0.113.8'], detail: mode === 'direct' ? 'Update the A record.' : 'CDN addresses cannot be compared with this server.' },
      { key: 'ipv6', label: 'IPv6 address', status: 'unconfirmed', records: ['2001:db8::8'], detail: mode === 'direct' ? 'Confirm with your host before changing the AAAA record.' : 'CDN IPv6 is managed by the provider.' },
      { key: 'http', label: 'Public HTTP connection', status: 'not_tested', detail: 'No independent external probe is configured.' },
      { key: 'https', label: 'HTTPS certificate', status: 'not_tested', detail: 'Test from outside this server.' },
      { key: 'visitor_access', label: 'Visitor access', status: confirmed ? 'ready' : 'pending', detail: confirmed ? 'Browser access was confirmed.' : 'Confirm the site opens securely in a browser.' },
    ];
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        site: 'e2e-shop', domain: 'connect.example.org', collected_at: '2026-12-05T12:00:00Z', visitor_access_verified_at: shopVisitorAccessAt,
        network_mode: mode, origin_transport: savedShopOriginTransport,
        http_url: 'http://connect.example.org', https_url: 'https://connect.example.org',
        checks,
        readiness: readinessFor(mode, checks, confirmed, evidence),
        ...eligibility(readinessFor(mode, checks, confirmed, evidence), checks),
      }),
    });
  });
  await page.route('**/api/sites/cache/clear', (route) => {
    siteCacheClearRequests.push(route.request().postDataJSON());
    return route.fulfill({ status: 200, contentType: 'application/json', body: '{"status":"cleared"}' });
  });
  await page.route('**/api/sites/deploy', (route) => {
    const body = route.request().postDataJSON();
    if (!body.preview_token) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ preview_token: 'customer-domain-preview', expires_at: new Date(Date.now() + 60_000).toISOString(), proposed: {}, effects: [], recovery_plan: [] }) });
    }
    connectedDomain = true;
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ verification: { desired_state: 'applied', checks: ['Managed route installed'] } }) });
  });
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=domains'; });
  await page.getByLabel('Domain', { exact: true }).fill('connect.example.org');
  await page.getByRole('button', { name: 'Start domain verification' }).click();
  await page.getByRole('button', { name: 'I’ve added the record — verify and connect' }).click();
  const domainConfirmation = page.getByRole('dialog');
  await expect(domainConfirmation.getByRole('button', { name: 'Connect domain' })).toBeEnabled();
  await expect(domainConfirmation.getByLabel('Type connect.example.org to confirm')).toHaveCount(0);
  await domainConfirmation.getByRole('button', { name: 'Connect domain' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Domain ownership is verified and the domain is connected here');
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=backups'; });
  await expect(page.locator('#workspace-panel')).toHaveAttribute('aria-labelledby', 'tab-backups');
  // If the saved network setup cannot be loaded, nothing is preselected and
  // nothing can be saved by accident.
  failShopLoads = 1;
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=domains'; });
  await expect(page.locator('#workspace-panel')).toHaveAttribute('aria-labelledby', 'tab-domains');
  await expect(page.locator('#workspace-panel')).toContainText('Connected to this website');
  await page.getByText('Check domain connection').click();
  await expect(page.locator('#workspace-panel')).toContainText('could not be loaded, so none is selected');
  await expect(page.getByLabel('Domain network setup')).toHaveValue('');
  await expect(page.getByRole('button', { name: 'Save network setup' })).toBeHidden();
  // Checking is read-only; the network setup is saved only on request.
  await expect(page.getByLabel('Domain network setup')).toBeEnabled();
  const domainPostsBeforeCheck = domainConnectionPosts.length;
  await page.getByRole('button', { name: 'Check DNS and TLS setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Update the A record.');
  expect(domainConnectionPosts.length).toBe(domainPostsBeforeCheck);
  await expect(page.getByLabel('Domain network setup')).toHaveValue('direct');
  // A current DNS failure cannot be confirmed away.
  await expect(page.getByRole('button', { name: 'I confirmed HTTPS opens without a browser warning' })).toHaveCount(0);
  await expect(page.locator('#workspace-panel')).toContainText('Current DNS or certificate checks show a problem. Fix it before confirming visitor access.');
  // STP-1211-014: how the proxy reaches this server is asked only behind a
  // proxy, and saved with the network setup.
  const originTransport = page.getByLabel('How your proxy connects to this server');
  await expect(originTransport).toBeHidden();
  await page.getByLabel('Domain network setup').selectOption('proxy');
  await expect(originTransport).toBeVisible();
  await expect(originTransport).toHaveValue('');
  await originTransport.selectOption('http');
  await expect(page.getByRole('button', { name: 'Check DNS and TLS setup' })).toBeDisabled();
  await page.getByRole('button', { name: 'Save network setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Network setup saved.');
  expect(domainConnectionPosts.at(-1)).toEqual({ domain: 'connect.example.org', network_mode: 'proxy', origin_transport: 'http' });
  await expect(originTransport).toHaveValue('http');
  await page.getByRole('button', { name: 'Check DNS and TLS setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('CDN addresses cannot be compared with this server.');
  await expect(page.locator('#workspace-panel')).not.toContainText('Update the A record.');
  expect(observedDomainModes.at(-1)).toBe('proxy');
  await page.getByRole('button', { name: 'I confirmed HTTPS opens without a browser warning' }).click();
  // The whole result is replaced by the refreshed diagnostics.
  await expect(page.locator('#workspace-panel')).toContainText('Your browser check was recorded.');
  await expect(page.locator('#workspace-panel')).toContainText('Browser access was confirmed.');
  await expect(page.locator('#workspace-panel')).not.toContainText('Confirm the site opens securely in a browser.');
  await expect(page.getByRole('button', { name: 'I confirmed HTTPS opens without a browser warning' })).toHaveCount(0);
  expect(shopVisitorAccessAt).toBeTruthy();
  expect(domainConnectionPosts.at(-1)).toEqual({ domain: 'connect.example.org', network_mode: 'proxy', evidence: 'shop:proxy', visitor_access_verified: true });
  await page.getByLabel('Domain network setup').selectOption('direct');
  await expect(originTransport).toBeHidden();
  await page.getByRole('button', { name: 'Save network setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Network setup saved.');
  expect(domainConnectionPosts.at(-1)).toEqual({ domain: 'connect.example.org', network_mode: 'direct' });
  await page.getByRole('button', { name: 'Check DNS and TLS setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('IPv4 address');
  await expect(page.locator('#workspace-panel')).toContainText('Update the A record.');
  await expect(page.locator('#workspace-panel')).toContainText('Confirm with your host before changing the AAAA record.');
  await expect(page.locator('#workspace-panel')).toContainText('Not checked externally');
  await expect(page.getByRole('link', { name: 'Open HTTP test' })).toHaveAttribute('href', 'http://connect.example.org');
  expect(observedDomainModes.at(-1)).toBe('direct');
  expect(connectedDomain).toBe(true);
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=overview'; });
  const clearSiteCache = page.getByRole('button', { name: 'Clear this website’s cache' });
  await expect(clearSiteCache).toBeVisible();
  await clearSiteCache.click();
  await expect(page.locator('#workspace-panel')).toContainText('The cache for this website was cleared.');
  expect(siteCacheClearRequests).toEqual([{ site: 'e2e-shop' }]);

  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Websites' }).click();
  await expect(page.locator('#siteOverview')).toContainText('e2e-main');
  await expect(page.locator('#siteOverview')).toContainText('main.example.org');
  await expect(page.locator('#siteOverview')).not.toContainText('1 app');
  await expect(page.locator('#siteOverview')).not.toContainText('1 database');
  const siteDomain = page.locator('#siteCreateDomain');
  await expect(siteDomain).toHaveJSProperty('required', true);
  await expect(siteDomain).toHaveAttribute('aria-describedby', 'siteCreateDomainHint');
  await expect(page.locator('#siteCreateDomainHint')).toContainText('Required for this addon or subdomain');
  await expect(page.locator('#siteCreateDomainHint')).toContainText('without https:// or a path');
  await page.locator('#siteCreateAdvanced summary').click();
  await page.locator('#siteCreateKind').selectOption('main');
  await expect(siteDomain).toHaveJSProperty('required', false);
  await expect(page.locator('#siteCreateDomainHint')).toContainText('does not connect a domain');
  await expect(page.locator('#siteCreateDomainHint')).toContainText('Domains tab');
  await expect(page.locator('#siteCreateDomainHint')).toContainText('without https:// or a path');
  await expect(page.locator('#siteCreateName').locator('xpath=..')).toContainText('If you do not have a domain yet');
  await expect(page.locator('#siteCreateName').locator('xpath=..')).toContainText('lowercase letters, numbers, dashes, or underscores');
  await expect(page.locator('#siteCreateName')).toHaveAttribute('aria-describedby', 'siteCreateNameHint');
  await expect(page.locator('#siteCreateName')).toHaveAttribute('title', 'Use lowercase letters, numbers, dashes, or underscores.');
  await page.locator('#siteCreateKind').selectOption('subdomain');
  await expect(siteDomain).toHaveJSProperty('required', true);
  await page.locator('#siteCreateKind').selectOption('');
  await expect(siteDomain).toHaveJSProperty('required', true);
  await page.locator('#siteCreateAdvanced summary').click();
  expect(backupInventoryRequests).toBe(0);
  expect(suspensionRequests).toBe(0);
  await expect(page.getByRole('link', { name: 'Customers' })).toHaveCount(0);
  await page.locator('#siteCreateTemplate').selectOption('wordpress');
  await expect(page.locator('#siteCreateTemplate')).toHaveValue('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toBeVisible();
  await expect(page.locator('#siteCreateForm > .field input').nth(0)).toHaveAttribute('name', 'domain');
  await expect(page.locator('#siteCreateForm > .field input').nth(1)).toHaveAttribute('name', 'site');
  await expect(page.locator('#siteOverview')).toContainText('e2e-main');
  wordpressMainStatus = { state: 'unavailable', installed: null, wp_cli: true, detail: 'WordPress files could not be safely inspected. Ask your hosting provider to check this website’s file access.' };
  await page.locator('#siteOverview').getByRole('button', { name: 'Manage site' }).first().click();
  await expect(page.locator('#siteDetail .wordpress-status-unavailable')).toContainText('WordPress files could not be safely inspected');
  await expect(page.locator('#siteDetail')).not.toContainText('WordPress not detected');
  await page.locator('#siteDetail').getByRole('button', { name: 'Close' }).click();
  wordpressMainStatus = { state: 'installed', installed: true, wp_cli: true, canonical_url: 'https://main.example.org', site_url: 'https://main.example.org/wordpress' };
  await page.locator('#siteOverview').getByRole('button', { name: 'Manage site' }).first().click();
  await expect(page.locator('#siteDetail')).toBeVisible();
  await expect(page.locator('#siteDetail')).toContainText('e2e-main workspace');
  await expect(page.locator('#siteDetail').getByRole('tablist', { name: 'e2e-main everyday sections' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Overview' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Databases' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Runtime' })).toBeHidden();
  // Configured locally is not the same as reachable by visitors: until a
  // browser confirmation is recorded, WordPress Admin is offered as an
  // attempt next to the connection test, never as a ready action.
  const readinessCard = page.locator('#siteDetail .wordpress-readiness');
  await expect(readinessCard).toContainText('WordPress installation complete');
  await expect(readinessCard).toContainText('Web server route published');
  await expect(readinessCard).toContainText('DNS configuration verified');
  await expect(readinessCard).toContainText('Local HTTPS certificate ready');
  await expect(readinessCard).toContainText('HTTPS access not yet confirmed from a browser');
  await expect(readinessCard).toContainText('Your website is configured. Open your website from your browser to confirm that visitors can access it.');
  await expect(page.locator('#siteDetail').getByRole('link', { name: 'Open WordPress Admin' })).toHaveCount(0);
  await expect(readinessCard.getByRole('link', { name: 'Try WordPress Admin' })).toHaveAttribute('href', 'https://main.example.org/wordpress/wp-admin/');
  await expect(readinessCard.getByRole('link', { name: 'Test website connection' })).toHaveAttribute('href', '#site=e2e-main&tab=domains');
  // A failed diagnostic request is reported as such, not as a DNS or
  // certificate problem, with a retry next to it.
  failMainLoads = 1;
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  const failedCheck = page.locator('#siteDetail .wordpress-check-failed');
  await expect(failedCheck).toContainText('StePanel could not complete the domain connection check. Retry the check before changing your DNS or HTTPS configuration.');
  await expect(page.locator('#siteDetail')).not.toContainText('DNS configuration verified');
  await expect(page.locator('#siteDetail').getByRole('link', { name: /WordPress Admin/ })).toHaveCount(0);
  await failedCheck.getByRole('button', { name: 'Retry the check' }).click();
  await expect(readinessCard).toContainText('DNS configuration verified');
  await expect(page.locator('#siteDetail .wordpress-check-failed')).toHaveCount(0);
  wordpressMainStatus = { state: 'installed', installed: true, wp_cli: true, canonical_url: 'https://main.example.org', site_url: 'https://unexpected.example.org/wordpress' };
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  await expect(page.locator('#siteDetail').getByRole('link', { name: 'Open WordPress Admin' })).toHaveCount(0);
  await expect(page.locator('#siteDetail .wordpress-admin-guidance')).toContainText('use different hostnames');
  wordpressMainStatus = { state: 'installed', installed: true, wp_cli: true, canonical_url: 'https://main.example.org', site_url: 'https://main.example.org/wordpress' };
  wordpressTLSStatus = 'unknown';
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  await expect(page.locator('#siteDetail').getByRole('link', { name: /WordPress Admin/ })).toHaveCount(0);
  await expect(readinessCard).toContainText('Local HTTPS certificate could not be checked');
  await expect(readinessCard).toContainText('Your website is not fully configured yet.');
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=domains'; });
  await page.getByText('Check domain connection', { exact: true }).click();
  // STP-1211-004: with the certificate uninspectable the server would refuse
  // a confirmation, so the panel shows its reason instead of the button.
  await page.getByRole('button', { name: 'Check DNS and TLS setup' }).click();
  await expect(page.locator('#workspace-panel .visitor-confirmation-blocked')).toContainText('Certificate inspection unavailable');
  await expect(page.getByRole('button', { name: 'I confirmed HTTPS opens without a browser warning' })).toHaveCount(0);
  await page.getByLabel('Domain network setup').selectOption('proxy');
  await page.getByRole('button', { name: 'Save network setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Network setup saved.');
  await page.getByRole('button', { name: 'Check DNS and TLS setup' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('CDN addresses cannot be compared with this server.');
  await page.getByRole('button', { name: 'I confirmed HTTPS opens without a browser warning' }).click();
  await expect(page.locator('#workspace-panel')).toContainText('Your browser check was recorded.');
  expect(mainVisitorAccessAt).toBeTruthy();
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  await expect(page.locator('#siteDetail').getByRole('link', { name: 'Open WordPress Admin' })).toHaveAttribute('href', 'https://main.example.org/wordpress/wp-admin/');
  // Reopening the workspace reads the saved server-side routing mode and
  // visitor attestation rather than browser-local preferences.
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=domains'; });
  await page.getByText('Check domain connection', { exact: true }).click();
  await expect(page.getByLabel('Domain network setup')).toHaveValue('proxy');
  // A direct connection whose certificate is now expired must not reuse an
  // earlier browser confirmation as proof that WordPress Admin is reachable.
  mainNetworkMode = 'direct';
  mainVisitorAccessAt = new Date().toISOString();
  wordpressTLSStatus = 'expired';
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  await expect(readinessCard).toContainText('Local HTTPS certificate needs attention');
  await expect(page.locator('#siteDetail').getByRole('link', { name: /WordPress Admin/ })).toHaveCount(0);
  wordpressTLSStatus = 'valid';
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  // The certificate is fine again, but the earlier confirmation vouched for
  // other evidence: configured, not yet confirmed.
  await expect(readinessCard.getByRole('link', { name: 'Try WordPress Admin' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('link', { name: 'Open WordPress Admin' })).toHaveCount(0);
  const reloadOverview = async () => {
    await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
    await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  };
  // A working dual-stack site: IPv4 matches, the published IPv6 address has
  // no expected value to compare with. It is unverified, not misconfigured,
  // so a browser confirmation makes it ready.
  mainIPv6Status = 'unconfirmed';
  mainVisitorAccessAt = new Date().toISOString();
  mainVisitorEvidence = 'main:direct:valid';
  await reloadOverview();
  await expect(readinessCard).toContainText('IPv4 verified; IPv6 not verified');
  await expect(readinessCard).toContainText('IPv6 connectivity has not been independently verified.');
  await expect(readinessCard).not.toContainText('your browser test covers it');
  await expect(readinessCard).toContainText('HTTPS access confirmed from a browser');
  // STP-1211-016: a confirmation is historical, not monitoring.
  await expect(readinessCard).toContainText('StePanel does not monitor public availability continuously.');
  await expect(readinessCard).toContainText('That confirmation is not live monitoring');
  await expect(readinessCard).toContainText('Your website is configured, and a browser confirmed that visitors could open it over HTTPS.');
  await expect(readinessCard.getByRole('link', { name: 'Open WordPress Admin' })).toHaveAttribute('href', 'https://main.example.org/wordpress/wp-admin/');
  // A working domain does not make a working WordPress: a failed database
  // connection replaces the success summary with repair guidance.
  mainAppDatabase = { status: 'failed', detail: 'WordPress could not reach its database server.' };
  await reloadOverview();
  await expect(readinessCard).toContainText('Database connection failed');
  await expect(readinessCard).toContainText('WordPress could not reach its database server.');
  await expect(readinessCard).toContainText('WordPress cannot connect to its database');
  await expect(readinessCard).not.toContainText('Your website is configured, and a browser confirmed');
  await expect(page.locator('#siteDetail').getByRole('link', { name: /WordPress Admin/ })).toHaveCount(0);
  await expect(readinessCard.getByRole('link', { name: 'Review the database' })).toHaveAttribute('href', '#site=e2e-main&tab=databases');
  // STP-1211-001: the customer repairs WordPress and retries. The retry
  // asks for a fresh database check and the failure disappears in place,
  // without navigating away or reloading.
  const diagnosticsRequests = [];
  const recordDiagnostics = (request) => { if (request.url().includes('/api/sites/diagnostics/e2e-main')) diagnosticsRequests.push(request.url()); };
  page.on('request', recordDiagnostics);
  mainAppDatabase = { status: 'connected' };
  const urlBeforeRetry = page.url();
  await readinessCard.getByRole('button', { name: 'Retry the check' }).click();
  await expect(readinessCard).toContainText('Database connected');
  await expect(readinessCard).not.toContainText('Database connection failed');
  await expect(readinessCard).toContainText('Your website is configured, and a browser confirmed that visitors could open it over HTTPS.');
  await expect(readinessCard.getByRole('link', { name: 'Open WordPress Admin' })).toBeVisible();
  expect(page.url()).toBe(urlBeforeRetry);
  expect(diagnosticsRequests.some((url) => url.includes('refresh=database'))).toBe(true);
  page.off('request', recordDiagnostics);
  // STP-1211-014: behind a proxy, a failing origin certificate is a problem
  // only when it matters for how the proxy connects; never "needs
  // attention" beside "configured".
  mainNetworkMode = 'proxy';
  mainVisitorAccessAt = null;
  mainOrigin = { certificate: 'expired', transport: 'unknown', problem: 'transport_unknown' };
  await reloadOverview();
  await expect(readinessCard).toContainText('Origin HTTPS certificate needs attention');
  await expect(readinessCard).toContainText('Choose the proxy’s connection type under Domains');
  await expect(readinessCard).toContainText('Your website is not fully configured yet.');
  await expect(readinessCard).not.toContainText('Your website is configured');
  mainOrigin = { certificate: 'expired', transport: 'https_verified', problem: 'certificate_rejected' };
  await reloadOverview();
  await expect(readinessCard).toContainText('Origin HTTPS certificate rejected');
  await expect(readinessCard).toContainText('Your website is not fully configured yet.');
  mainOrigin = { certificate: 'expired', transport: 'http' };
  await reloadOverview();
  await expect(readinessCard).toContainText('Proxy connects over HTTP');
  await expect(readinessCard).not.toContainText('needs attention');
  await expect(readinessCard).toContainText('Your website is configured. Open your website from your browser');
  mainOrigin = null;
  mainNetworkMode = 'direct';
  mainVisitorAccessAt = new Date().toISOString();
  mainAppDatabase = { status: 'failed', detail: 'WordPress could not reach its database server.' };
  await reloadOverview();
  await expect(readinessCard).toContainText('Database connection failed');
  // A missing database observation is shown, never omitted, and keeps the
  // admin link an attempt rather than the ready action.
  mainAppDatabase = null;
  await reloadOverview();
  await expect(readinessCard).toContainText('Database connection not verified');
  await expect(readinessCard).toContainText('StePanel could not verify WordPress’s database connection');
  await expect(page.locator('#siteDetail').getByRole('link', { name: 'Open WordPress Admin' })).toHaveCount(0);
  await expect(readinessCard.getByRole('link', { name: 'Try WordPress Admin' })).toBeVisible();
  mainAppDatabase = { status: 'connected' };
  mainIPv6Status = 'ready';
  await reloadOverview();
  await expect(readinessCard).toContainText('Database connected');
  await expect(page.locator('#siteDetail .wordpress-password-reset')).toBeVisible();
  customerOperatorOnlyRequests.length = 0;
  let resetRequest;
  let completeReset;
  let resetResponse = 'ok';
  await page.route('**/api/wordpress/e2e-main', async (route) => {
    resetRequest = route.request().postDataJSON();
    if (resetResponse === 'lost') return route.abort('connectionreset');
    await new Promise((resolve) => { completeReset = resolve; });
    await route.fulfill({ status: 200, json: { site: 'e2e-main', action: 'reset_admin_password' } });
  });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  const resetForm = page.locator('.wordpress-password-reset');
  await expect(resetForm).toBeVisible();
  await resetForm.getByLabel('WordPress administrator username').fill('siteadmin');
  await resetForm.getByLabel('New WordPress password').fill('very-strong-wordpress-password-123');
  // The new password must be saved before it is sent, as for WordPress setup.
  const resetSaved = resetForm.getByLabel(/I saved this password in my password manager/);
  await expect(resetSaved).not.toBeChecked();
  await resetForm.getByRole('button', { name: 'Reset WordPress password' }).click();
  expect(resetRequest).toBeUndefined();
  await resetSaved.check();
  await resetForm.getByLabel('New WordPress password').fill('very-strong-wordpress-password-1234');
  await expect(resetSaved).not.toBeChecked();
  await resetForm.getByLabel('New WordPress password').fill('very-strong-wordpress-password-123');
  await resetSaved.check();
  await resetForm.getByRole('button', { name: 'Reset WordPress password' }).click();
  await expect.poll(() => typeof completeReset).toBe('function');
  await expect(resetForm).toContainText('A password update is already in progress');
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=overview'; });
  await expect(page.locator('#siteDetail .wordpress-password-reset')).toContainText('A password update is already in progress');
  // Overview deliberately loads site-scoped status data. Start the assertion
  // after that view is rendered so it continues to cover requests made by the
  // customer guided workflow itself.
  customerOperatorOnlyRequests.length = 0;
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  completeReset();
  await expect(resetForm).toContainText('The WordPress password for siteadmin was changed. Sign in with the password you saved.');
  expect(resetRequest).toEqual({ action: 'reset_admin_password', username: 'siteadmin', password: 'very-strong-wordpress-password-123' });
  await expect(resetForm.getByLabel('New WordPress password')).toHaveValue('');
  expect(await page.evaluate(() => JSON.stringify(localStorage))).not.toContain('very-strong-wordpress-password-123');
  // A lost response is not a confirmed failure: the password may be active.
  resetResponse = 'lost';
  await expect(resetForm.getByLabel('WordPress administrator username')).toHaveValue('siteadmin');
  await resetForm.getByLabel('New WordPress password').fill('another-strong-wordpress-password-456');
  await resetSaved.check();
  await resetForm.getByRole('button', { name: 'Reset WordPress password' }).click();
  await expect.poll(() => resetRequest?.password).toBe('another-strong-wordpress-password-456');
  await expect(resetForm).toContainText('StePanel could not confirm whether the password for siteadmin changed');
  await expect(resetForm).toContainText('try signing in with the password you saved');
  await expect(page.locator('#siteDetail')).toContainText('An earlier backup passed an archive-level restore test, but the latest backup has not been tested.');
  await expect(page.locator('#siteDetail')).not.toContainText('A restore test has passed.');
  expect(customerOperatorOnlyRequests).toEqual([]);
  connectedDomain = false;
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=journey'; });
  await expect(page.locator('#siteDetail .wordpress-password-reset')).toHaveCount(0);
  await expect(page.locator('#siteDetail .wordpress-password-reset-unavailable')).toContainText('WP-CLI is not installed');
  const unconnectedDomainStep = page.locator('#siteDetail .lifecycle-step').filter({ has: page.getByRole('heading', { name: 'Domain and secure connection' }) });
  await expect(unconnectedDomainStep).toHaveClass(/lifecycle-step-next/);
  await expect(unconnectedDomainStep).toContainText('Connect a domain when ready');
  await expect(unconnectedDomainStep).toContainText('When you are ready, connect one here');
  await expect(unconnectedDomainStep).not.toContainText('Could not confirm connection');
  connectedDomain = true;
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  const domainTab = page.locator('#siteDetail').getByRole('tab', { name: 'Domains' });
  await domainTab.focus();
  await domainTab.press('ArrowRight');
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Databases' })).toHaveAttribute('aria-selected', 'true');
  await page.locator('#siteDetail .workspace-advanced summary').click();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Runtime' })).toBeVisible();
  await page.locator('#siteDetail .workspace-advanced summary').click();
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=databases'; });
  await expect(page.locator('#siteDetail .workspace-advanced')).toHaveJSProperty('open', false);
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Databases' })).toHaveAttribute('aria-selected', 'true');
  await checkA11y(page);
  await expect.poll(() => pageErrors).toEqual([]);
  await page.locator('#siteDetail').getByRole('button', { name: 'Close' }).click();
  await page.route('**/api/wordpress/status/e2e-main', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: '{"installed":true,"wp_cli":false}',
  }));
  await page.evaluate(() => { location.hash = '#site=e2e-shop&tab=journey'; });
  await page.evaluate(() => { location.hash = '#site=e2e-main&tab=journey'; });
  await expect(page.locator('#siteDetail .wordpress-password-reset')).toHaveCount(0);
  await expect(page.locator('#siteDetail .wordpress-password-reset-unavailable')).toContainText('WP-CLI is not installed');
  await page.locator('#siteDetail').getByRole('button', { name: 'Close' }).click();
  await expect(page.locator('#siteCreateTemplate option[value="wordpress"]')).toHaveCount(1);
  await expect(page.locator('#siteCreateAdvanced')).toHaveJSProperty('open', false);
  await expect(page.locator('#siteCreateKind')).toBeHidden();
  await page.locator('#siteCreateAdvanced summary').click();
  await expect(page.locator('#siteCreateKind')).toBeVisible();
  await page.locator('#siteCreateTemplate').selectOption('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toBeVisible();
  const wordpressAdminUsername = page.locator('#siteCreateAdminUser');
  await expect(wordpressAdminUsername).toHaveAttribute('autocomplete', 'section-wordpress username');
  await expect(wordpressAdminUsername).toHaveAttribute('aria-describedby', 'siteCreateAdminUserHint');
  await expect(wordpressAdminUsername).toHaveAttribute('title', 'Use 1–60 letters, numbers, dots, dashes, or underscores.');
  await expect(page.locator('#siteCreateAdminUserHint')).toContainText('Do not use “admin”');
  await expect(page.locator('#siteCreateAdminEmail')).toHaveAttribute('aria-describedby', 'siteCreateAdminEmailHint');
  await expect(page.locator('#siteCreateAdminEmailHint')).toContainText('On Apache, this address is also used for the HTTPS certificate request.');
  await expect(page.locator('#wordpressCreateFields')).toContainText('Before you create this site');
  await expect(page.locator('#wordpressCreateFields')).toContainText('first backup of your website and database');
  await expect(page.locator('#wordpressCreateFields')).not.toContainText('PHP-FPM');
  await expect(page.locator('#wordpressCreateFields')).toContainText('point the A record to the IPv4 address from your hosting provider');
  await expect(page.locator('#wordpressCreateFields')).toContainText('Your hosting provider handles secure website access');
  await expect(page.locator('#wordpressCreateFields')).toContainText('cannot confirm when DNS changes have reached visitors');
  await page.locator('#siteCreateDomain').fill('www.shop.example.org');
  await expect(page.locator('#siteCreateName')).toHaveValue('shop');
  await page.locator('#siteCreateDomain').fill('store.example.org');
  await expect(page.locator('#siteCreateName')).toHaveValue('store');
  await page.locator('#siteCreateDomain').fill('this-site-name-is-longer-than-thirty-two-characters.example.org');
  await expect(page.locator('#siteCreateName')).toHaveValue('');
  await page.locator('#siteCreateDomain').fill('another.example.org');
  await expect(page.locator('#siteCreateName')).toHaveValue('another');
  await page.locator('#siteCreateName').fill('my-store');
  await page.locator('#siteCreateDomain').fill('last-domain.example.org');
  await expect(page.locator('#siteCreateName')).toHaveValue('my-store');
  await page.locator('#siteCreateDomain').fill('new-domain.example.org');
  await expect(page.locator('#siteCreateTitle')).toBeHidden();
  await expect(page.locator('#siteCreateAdminPassword')).toBeHidden();

  // Customer WordPress creation must complete domain ownership verification
  // before the provisioning API is called, avoiding a predictable HTTP 409.
  let claimRequests = 0;
  let verificationRequests = 0;
  let createRequests = 0;
  let failNextSiteCreation = false;
  let creationBody;
  await page.route('**/api/sites/domains/claim', async (route) => {
    claimRequests += 1;
    const body = route.request().postDataJSON();
    await route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({
      site: body.site, domain: body.domain, state: 'pending',
      txt_name: `_stepanel.${body.domain}`, txt_value: 'e2e-domain-proof-token',
    }) });
  });
  await page.route('**/api/sites/domains/verify', async (route) => {
    verificationRequests += 1;
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ state: 'verified' }) });
  });
  await page.route('**/api/sites', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    createRequests += 1;
    creationBody = route.request().postDataJSON();
    if (failNextSiteCreation) {
      failNextSiteCreation = false;
      await route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ job_id: 'customer-site-create-failed' }) });
      return;
    }
    createdSite = { site: creationBody.site, domain: creationBody.domain };
    if (creationBody.template === 'php') {
      hosting.sites = [{ site: creationBody.site, placed: true, kind: 'addon', directory: creationBody.domain, doc_root: `/home/${testCustomer.username}/${creationBody.domain}` }];
    }
    await route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ job_id: 'customer-wordpress-create' }) });
  });
  await page.route('**/api/jobs/customer-wordpress-create', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 250));
    await route.fulfill({
      status: 200, contentType: 'application/json', body: JSON.stringify({
        id: 'customer-wordpress-create', kind: 'site.create', state: 'completed',
        output: { domain: 'newsite.example.org', https: 'Caddy automatic HTTPS is configured; issuance requires public DNS and reachable ACME ports 80/443.', database: 'newsite', recovery_point: 'backup-1', recovery_verified_at: '2026-11-22T12:00:00Z', backup_schedule: 'daily; keep last 7; include database' },
      }),
    });
  });
  await page.route('**/api/jobs/customer-site-create-failed', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ id: 'customer-site-create-failed', kind: 'site.create', state: 'failed', error: 'The website setup could not be completed.' }),
  }));
  await page.evaluate(() => {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async (value) => { window.__copiedText = value; } },
    });
  });
  await page.locator('#siteCreateDomain').fill('newsite.example.org');
  await page.locator('#siteCreateName').fill('newsite');
  await expect(page.locator('#siteCreateTitle')).toBeHidden();
  await page.locator('#siteCreateForm button[type="submit"]').click();
  await expect(page.locator('#siteCreateStatus')).toContainText('Verify control of this domain first');
  expect(createRequests).toBe(0);
  await page.getByRole('button', { name: 'Get DNS verification record' }).click();
  await expect(page.locator('.site-domain-proof-record')).toContainText('TXT');
  await expect(page.locator('.site-domain-proof-record')).toContainText('_stepanel');
  await expect(page.locator('.site-domain-proof-record')).toContainText('_stepanel.newsite.example.org');
  await expect(page.locator('#wordpressCreateFields')).toContainText('e2e-domain-proof-token');
  await expect(page.locator('#wordpressCreateFields')).toContainText('Use Host / name if the form asks for a host or name');
  await page.getByRole('button', { name: 'Copy host name' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('Host name copied');
  expect(await page.evaluate(() => window.__copiedText)).toBe('_stepanel');
  await page.getByRole('button', { name: 'Copy full name' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('Full DNS name copied');
  expect(await page.evaluate(() => window.__copiedText)).toBe('_stepanel.newsite.example.org');
  await page.getByRole('button', { name: 'Copy TXT value' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('TXT value copied');
  expect(await page.evaluate(() => window.__copiedText)).toBe('e2e-domain-proof-token');
  await page.getByRole('button', { name: 'Check TXT record' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('Domain ownership verified for newsite.example.org');
  await page.locator('#siteCreateDomain').fill('changed.example.org');
  await expect(page.locator('#wordpressCreateFields')).toContainText('The website name or domain changed. Request and verify a new DNS TXT record.');
  await page.locator('#siteCreateForm button[type="submit"]').click();
  await expect(page.locator('#siteCreateStatus')).toContainText('Verify control of this domain first');
  expect(createRequests).toBe(0);
  await page.locator('#siteCreateDomain').fill('newsite.example.org');
  await page.getByRole('button', { name: 'Get DNS verification record' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('e2e-domain-proof-token');
  await page.getByRole('button', { name: 'Check TXT record' }).click();
  await expect(page.locator('#wordpressCreateFields')).toContainText('Domain ownership verified for newsite.example.org');
  await expect(page.locator('#siteCreateTitle')).toBeVisible();
  const wordpressPassword = page.locator('#siteCreateAdminPassword');
  await wordpressPassword.fill('😀'.repeat(5));
  expect(await wordpressPassword.evaluate((input) => input.checkValidity())).toBe(true);
  await wordpressPassword.fill('😀'.repeat(19));
  expect(await wordpressPassword.evaluate((input) => input.checkValidity())).toBe(false);
  await page.getByRole('button', { name: 'Generate password' }).click();
  expect(await wordpressPassword.evaluate((input) => input.checkValidity())).toBe(true);
  await page.locator('#siteCreateTitle').fill('New Site');
  await page.locator('#siteCreateAdminUser').fill('siteadmin');
  await page.locator('#siteCreateAdminEmail').fill('owner@example.org');
  await page.getByRole('button', { name: 'Generate password' }).click();
  const generatedPassword = await wordpressPassword.inputValue();
  expect(generatedPassword).toHaveLength(24);
  await page.getByRole('button', { name: 'Copy password' }).click();
  await expect(page.locator('#siteCreateStatus')).toContainText('Password copied');
  expect(await page.evaluate(() => window.__copiedText)).toBe(generatedPassword);
  await page.getByRole('button', { name: 'Show', exact: true }).click();
  await expect(wordpressPassword).toHaveAttribute('type', 'text');
  await page.getByRole('button', { name: 'Hide', exact: true }).click();
  await page.locator('#siteCreateAdminPassword').fill(generatedPassword);
  await page.locator('#siteCreateAdminPassword').dispatchEvent('input');
  await expect(wordpressPassword).toHaveAttribute('type', 'password');
  const passwordSaved = page.getByLabel(/I saved this password in my password manager/);
  await expect(passwordSaved).toHaveJSProperty('required', true);
  await page.locator('#siteCreateForm button[type="submit"]').click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  expect(createRequests).toBe(0);
  await passwordSaved.check();
  await page.locator('#siteCreateForm button[type="submit"]').click();
  const createConfirmation = page.getByRole('dialog');
  await expect(createConfirmation).toBeVisible();
  await expect(createConfirmation.getByLabel('Type newsite to confirm')).toHaveCount(0);
  await createConfirmation.getByRole('button', { name: 'Create WordPress site' }).click();
  await expect(page.locator('#siteCreateStatus')).toContainText('Creating newsite: setting up your website');
  await expect(page.locator('#siteCreateStatus')).toContainText('WordPress is installed for newsite.example.org');
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'visit your website' })).toHaveCount(0);
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'open WordPress login' })).toHaveCount(0);
  await expect(page.locator('#siteCreateStatus')).toContainText('Your administrator password was saved before setup began.');
  await expect(page.locator('#siteCreateAdminPassword')).toHaveValue('');
  await expect(page.locator('#createdWordPressCredentials')).toHaveCount(0);
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'Manage domain setup' })).toHaveAttribute('href', '#site=newsite&tab=domains');
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'Review backups' })).toHaveAttribute('href', '#site=newsite&tab=backups');
  await expect(page.locator('#siteCreateStatus')).toContainText('Before visitors can reach the site');
  await expect(page.locator('#siteCreateStatus')).toContainText('website and database backup is readable');
  await expect(page.locator('#siteCreateStatus')).toContainText('Automatic daily backups are scheduled; the latest 7 are kept');
  expect(claimRequests).toBe(2);
  expect(verificationRequests).toBe(2);
  expect(createRequests).toBe(1);
  expect(creationBody).toMatchObject({ site: 'newsite', domain: 'newsite.example.org', template: 'wordpress' });

  await expect.poll(() => pageErrors).toEqual([]);
  await checkA11y(page);

  // Files: browse, open, edit and save.
  failNextMainList = true;
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Files' }).click();
  await expect(page.locator('#files')).toBeVisible();
  await expect(page.locator('#fileUploadBehavior')).toContainText('Uploading a file with an existing name replaces it');
  await expect(page.locator('#fileUploadBehavior')).toContainText('files that finish before a later failure remain live');
  await expect(page.locator('#fileTransferLimits')).toHaveText('Upload files up to 100 MiB. Edit text files up to 4 MiB. For larger uploads, open the SFTP instructions below.');
  const sftpGuide = page.locator('#fileSftpGuide');
  await expect(sftpGuide).toBeVisible();
  await sftpGuide.locator('summary').click();
  await expect(page.locator('#fileSftpUsername')).toHaveText(testCustomer.username);
  await expect(page.locator('#fileSftpRoot')).toHaveText(`/home/${testCustomer.username}/public_html`);
  await expect(page.locator('#fileSftpSettings')).toHaveAttribute('href', '#site=e2e-main&tab=security');
  await expect(page.locator('#fileStatus')).toContainText('temporary listing failure');
  await sftpGuide.locator('summary').click();
  await page.locator('#fileUpload').evaluate((input) => {
    Object.defineProperty(input, 'files', {
      configurable: true,
      value: [{ name: 'large-backup.tar.gz', size: 100 * 1024 * 1024 + 1 }],
    });
    input.dispatchEvent(new Event('change', { bubbles: true }));
    delete input.files;
  });
  await expect(sftpGuide).toHaveJSProperty('open', true);
  await expect(page.locator('#fileStatus')).toContainText('SFTP details are shown below.');
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Websites' }).click();
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Files' }).click();
  await expect(page.getByRole('button', { name: 'index.php', exact: true })).toBeVisible();
  await expect(page.locator('#fileRows tr')).toHaveCount(2);
  await expect(page.locator('#fileRows tr').first().locator('td')).toHaveCount(4);
  await expect(page.locator('#fileRows tr').first().locator('td').first()).toContainText('wp-content');
  await checkA11y(page);
  // Navigating clears old rows before the new directory response arrives.
  await page.getByRole('button', { name: 'wp-content', exact: true }).click();
  await expect(page.locator('#fileTable')).toBeHidden();
  await expect(page.getByRole('button', { name: 'index.php', exact: true })).toHaveCount(0);
  await expect(page.locator('#fileToolbar')).toHaveAttribute('aria-busy', 'true');
  await expect(page.locator('#fileToolbar')).toHaveJSProperty('inert', true);
  releaseShopList.done = true;
  releaseShopList();
  await expect(page.locator('#fileBreadcrumbs [aria-current="location"]')).toHaveText('wp-content');
  await page.locator('#fileUpload').setInputFiles({ name: 'large.bin', mimeType: 'application/octet-stream', buffer: Buffer.alloc(4 * 1024 * 1024 + 19, 7) });
  await expect(page.locator('#fileStatus')).toContainText('Uploaded 1 file.');
  expect(resumableUploadChunks).toBe(2);
  await page.getByRole('button', { name: 'index.php', exact: true }).click();
  await page.locator('#fileSite').selectOption('e2e-shop');
  await expect(page.locator('#fileSftpRoot')).toHaveText(`/home/${testCustomer.username}/shop.example.org`);
  await expect(page.locator('#fileSftpSettings')).toHaveAttribute('href', '#site=e2e-shop&tab=security');
  await expect(page.getByRole('button', { name: 'shop.php', exact: true })).toBeVisible();
  releaseMainRead.done = true;
  releaseMainRead();
  await expect(page.locator('#fileEditor')).toBeHidden();
  await expect(page.locator('#fileEditorText')).not.toHaveValue('<?php echo "hello";\n');
  expect(writes.some((entry) => entry.startsWith('PUT /api/sites/files/e2e-shop/'))).toBe(false);
  await page.getByRole('button', { name: 'shop.php', exact: true }).click();
  await expect(page.locator('#fileEditorText')).toHaveValue('<?php echo "shop";\n');
  const changedShopContent = '<?php echo "changed shop";\n';
  await page.locator('#fileEditorText').fill(changedShopContent);
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.locator('#fileEditorStatus')).toContainText('Saved shop.php');
  expect(writes).toContain('PUT /api/sites/files/e2e-shop/content?path=shop.php');
  expect(writeRevisions).toContain(revisionB);
  const secondShopContent = '<?php echo "saved twice";\n';
  await page.locator('#fileEditorText').fill(secondShopContent);
  const secondShopSave = page.waitForResponse((response) => {
    const request = response.request();
    return request.method() === 'PUT' &&
      new URL(request.url()).pathname === '/api/sites/files/e2e-shop/content' &&
      request.postData() === secondShopContent;
  });
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await secondShopSave;
  await expect(page.locator('#fileEditorStatus')).toContainText('Saved shop.php');
  const secondShopWriteIndex = writes.lastIndexOf('PUT /api/sites/files/e2e-shop/content?path=shop.php');
  expect(secondShopWriteIndex).toBeGreaterThan(0);
  expect(shopWriteRevisions.at(-1)).toBe(`"sha256-${crypto.createHash('sha256').update(changedShopContent).digest('hex')}"`);
  await page.locator('#fileSite').selectOption('e2e-main');
  await expect(page.getByRole('button', { name: 'index.php', exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'index.php', exact: true }).click();
  await expect(page.locator('#fileEditorText')).toHaveValue('<?php echo "hello";\n');
  await page.locator('#fileEditorText').fill('<?php echo "edited";\n');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.locator('#fileEditorStatus')).toContainText('file changed since it was opened');
  await expect(page.getByRole('button', { name: 'Reload latest' })).toBeVisible();
  await page.getByRole('button', { name: 'Reload latest' }).click();
  await expect(page.locator('#fileEditorText')).toHaveValue('<?php echo "hello";\n');
  await page.locator('#fileEditorText').fill('<?php echo "edited";\n');
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.locator('#fileEditorStatus')).toContainText('Saved index.php');
  await expect(page.getByRole('button', { name: 'index.php', exact: true })).toBeVisible();
  expect(writes).toContain('PUT /api/sites/files/e2e-main/content?path=index.php');
  expect(writeRevisions).toContain(revisionA);
  const writesBeforeReplacement = writes.length;
  await page.locator('#fileUpload').setInputFiles({ name: 'index.php', mimeType: 'application/octet-stream', buffer: Buffer.from('replacement') });
  const replacementDialog = page.getByRole('dialog');
  await expect(replacementDialog).toContainText('Uploading these files will replace the current versions on your live website immediately.');
  await expect(replacementDialog).toContainText('index.php');
  await replacementDialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(page.locator('#fileStatus')).toHaveText('Upload canceled. No files were changed.');
  expect(writes).toHaveLength(writesBeforeReplacement);
  await page.locator('#fileUpload').setInputFiles({ name: 'index.php', mimeType: 'application/octet-stream', buffer: Buffer.from('replacement') });
  await page.getByRole('dialog').getByRole('button', { name: 'Replace file' }).click();
  await expect(page.locator('#fileStatus')).toContainText('Uploaded 1 file.');

  // A filename outside a truncated listing still receives a replacement warning.
  truncateMainList = true;
  await page.locator('#fileRefresh').click();
  await expect(page.locator('#fileStatus')).toContainText('more files than the panel can show');
  const writesBeforeHiddenReplacement = writes.length;
  await page.locator('#fileUpload').setInputFiles({ name: 'hidden.php', mimeType: 'application/octet-stream', buffer: Buffer.from('replacement') });
  const truncatedListingDialog = page.getByRole('dialog');
  await expect(truncatedListingDialog).toContainText('An uploaded file may match a file the panel cannot show');
  await expect(truncatedListingDialog).toContainText('hidden.php');
  expect(writes).toHaveLength(writesBeforeHiddenReplacement);
  await truncatedListingDialog.getByRole('button', { name: 'Continue upload' }).click();
  await expect(page.locator('#fileStatus')).toContainText('Uploaded 1 file.');
  truncateMainList = false;

  failNextMainList = true;
  await page.locator('#fileRefresh').click();
  await expect(page.locator('#fileStatus')).toContainText('temporary listing failure');
  const writesBeforeUnverifiedReplacement = writes.length;
  await page.locator('#fileUpload').setInputFiles({ name: 'possibly-existing.php', mimeType: 'application/octet-stream', buffer: Buffer.from('replacement') });
  const unverifiedListingDialog = page.getByRole('dialog');
  await expect(unverifiedListingDialog).toContainText('The panel could not verify the full folder listing');
  await expect(unverifiedListingDialog).toContainText('possibly-existing.php');
  expect(writes).toHaveLength(writesBeforeUnverifiedReplacement);
  await unverifiedListingDialog.getByRole('button', { name: 'Cancel' }).click();
  await page.locator('#fileRefresh').click();
  await expect(page.locator('#fileRows')).toBeVisible();

  failUploadPath = 'second.txt';
  await page.locator('#fileUpload').setInputFiles([
    { name: 'first.txt', mimeType: 'text/plain', buffer: Buffer.from('first') },
    { name: 'second.txt', mimeType: 'text/plain', buffer: Buffer.from('second') },
  ]);
  await expect(page.locator('#fileStatus')).toContainText('Upload stopped at second.txt. 1 earlier file is already on your website.');
  await expect(page.locator('#fileStatus')).toContainText('temporary upload failure');
  await page.getByRole('button', { name: 'wp-content', exact: true }).click();
  await expect(page.locator('#fileBreadcrumbs [aria-current="location"]')).toHaveText('wp-content');

  // Domains: connected domains and a link into the site's Domains tab.
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Domains' }).click();
  await expect(page.locator('#panelDomainGuidance')).toContainText('point it to the IP address from your hosting provider');
  await expect(page.locator('#panelDomainGuidance')).toContainText('Keep your existing email settings');
  await expect(page.locator('#panelDomainRows')).toContainText('main.example.org');
  await expect(page.locator('#panelDomainTable')).not.toContainText('Document root');
  await expect(page.locator('#panelDomainRows').getByRole('link', { name: 'Manage files' }).first()).toHaveAttribute('href', '#files');
  await expect(page.locator('#panelDomainRows')).not.toContainText(`/home/${testCustomer.username}/public_html`);
  await checkA11y(page);

  for (const [name, id] of [['Websites', '#websites'], ['Databases & backups', '#data'], ['Advanced tools', '#runtime'], ['Account', '#account'], ['Activity', '#activity']]) {
    await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name }).click();
    await expect(page.locator(id)).toBeVisible();
    if (id === '#activity') {
      await expect(page.locator('#jobFeed')).toContainText('Reference: customer-activity-reference-123');
      await expect(page.locator('#jobFeed')).toContainText('The website setup could not be completed.');
      await page.evaluate(() => {
        document.body.dataset.accountRole = 'viewer';
        window.StepanelJobs.render();
      });
      await expect(page.locator('#jobFeed .activity-cancel')).toHaveCount(0);
      await page.evaluate(() => {
        document.body.dataset.accountRole = 'owner';
        window.StepanelJobs.render();
      });
      await expect(page.locator('#jobFeed')).not.toContainText('No recent operations');
    }
    await checkA11y(page);
  }
  await page.route('**/api/account/me', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({
      username: testCustomer.username, role: 'owner', plan: 'professional', created_at: '2026-01-01T00:00:00Z',
      sites_used: 1, site_limit: 5, sites_percent: 20,
      databases_used: 3, database_limit: 10, databases_percent: 30,
      database_inventory_stale: true, database_inventory_updated_at: '2026-12-04T12:00:00Z',
      warning_threshold_percent: 80, critical_threshold_percent: 95,
      cpu_percent: 200, memory_mb: 1024, disk_mb: 51200, inodes: 1000000, tasks_max: 256, redis_memory_mb: 1024,
      mfa_enabled: false, mfa_enrollment_required: false, password_reset_required: false, suspended: false,
    }),
  }));
  await page.reload();
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Account' }).click();
  await expect(page.locator('#accountDatabases')).toHaveText('3 / 10');
  await expect(page.locator('#accountDatabasesLimit')).toContainText('Last known count · last checked');
  await expect(page.locator('#accountDatabasesLimit')).toContainText('10 databases included · 30% used');
  await page.unroute('**/api/account/me');
  await page.reload();
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Account' }).click();
  await page.getByText('Change account password', { exact: true }).click();
  const changedPassword = page.locator('#accountPassword');
  await changedPassword.fill('😀'.repeat(4));
  expect(await changedPassword.evaluate((input) => input.checkValidity())).toBe(false);
  await changedPassword.fill('😀'.repeat(5));
  expect(await changedPassword.evaluate((input) => input.checkValidity())).toBe(true);
  await page.locator('#accountTeam summary').click();
  const memberPassword = page.locator('#accountMemberPassword');
  await memberPassword.fill('😀'.repeat(18));
  expect(await memberPassword.evaluate((input) => input.checkValidity())).toBe(true);
  await memberPassword.fill('😀'.repeat(19));
  expect(await memberPassword.evaluate((input) => input.checkValidity())).toBe(false);
  await page.locator('#accountMFASetup summary').click();
  await expect(page.getByRole('button', { name: 'Replace authenticator app' })).toBeVisible();
  await page.getByRole('button', { name: 'Replace authenticator app' }).click();
  await expect(page.locator('#accountMFAQRCode')).toHaveAttribute('src', /^data:image\/png;base64,/);
  await expect(page.locator('#accountTOTPSecretDisplay')).toHaveText(testSetupSecret);
  await page.locator('#accountMFACurrentPassword').fill('a sufficiently long customer password');
  await page.locator('#accountMFACurrentTOTP').fill(totp(testCustomer.secret));
  await page.getByLabel('6-digit code from your authenticator').fill('123456');
  await page.getByRole('button', { name: 'Verify and replace authenticator app' }).click();
  await expect(page.locator('#accountMFAStatus')).toContainText('Authenticator saved');
  await expect(page.locator('#accountReauthenticate')).toBeVisible();
  await expect(page.locator('#accountReauthenticate a')).toHaveAttribute('href', '/login');
  expect(confirmedMfaCode).toBe('123456');
  expect(confirmedMfaCurrentPassword).toBe('a sufficiently long customer password');
  expect(confirmedMfaCurrentTOTP).toMatch(/^\d{6}$/);
  await expect(page.locator('#accountMFASetup')).toBeHidden();
  // The backend revokes sessions after MFA enrollment. Reload to model the
  // fresh authenticated account view, where recovery code controls are shown.
  await page.reload();
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Account' }).click();
  await expect(page.locator('#accountRecoveryCodes')).toBeVisible();
  await page.locator('#accountRecoveryCodes summary').click();
  const recoveryTotp = totp(testCustomer.secret);
  let recoveryCodeRequests = 0;
  await page.route('**/api/account/recovery-codes', async (route) => {
    recoveryCodeRequests += 1;
    expect(route.request().method()).toBe('POST');
    expect(route.request().postDataJSON()).toMatchObject({
      current_password: testCustomer.password,
      current_totp: recoveryTotp,
    });
    if (recoveryCodeRequests > 1) {
      await route.fulfill({ status: 503, contentType: 'text/plain', body: 'temporarily unavailable' });
      return;
    }
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      headers: { 'Cache-Control': 'no-store, private' },
      body: JSON.stringify({ recovery_codes: Array.from({ length: 10 }, (_, index) => `recovery-code-${index + 1}`) }),
    });
  });
  await page.locator('#accountRecoveryPassword').fill(testCustomer.password);
  await page.locator('#accountRecoveryCurrentTOTP').fill(recoveryTotp);
  await page.getByRole('button', { name: 'Generate new recovery codes' }).click();
  await expect(page.locator('#accountRecoveryCodesList')).toContainText('recovery-code-1');
  await expect(page.locator('#accountRecoveryCodesStatus')).toContainText('Save them before leaving');
  await expect(page.locator('#accountReauthenticate')).toBeVisible();
  await page.locator('#accountRecoveryPassword').fill(testCustomer.password);
  await page.locator('#accountRecoveryCurrentTOTP').fill(recoveryTotp);
  await page.getByRole('button', { name: 'Generate new recovery codes' }).click();
  await expect(page.locator('#accountRecoveryCodesList')).toContainText('recovery-code-1');
  await expect(page.locator('#accountRecoveryCodesStatus')).toContainText('could not confirm whether they are still valid');
  await page.unroute('**/api/account/recovery-codes');
  hosting.sites = [];
  createdSite = null;
  await page.reload();
  await page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Websites' }).click();
  await page.locator('#siteCreateTemplate').selectOption('php');
  await page.evaluate(() => { location.hash = '#home'; });
  await expect(page.locator('#home')).toBeVisible();
  await page.locator('#panelOnboardingRefresh').click();
  await expect(page.locator('#panelOnboardingList')).toContainText('Create your first website');
  await expect(page.locator('#panelPrimaryAction')).toHaveText('Create WordPress site');
  await page.locator('#panelPrimaryAction').click();
  await expect(page.locator('#siteCreateTemplate')).toHaveValue('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toBeVisible();

  await page.locator('#siteCreateAdvanced summary').click();
  await page.locator('#siteCreateKind').selectOption('');
  await page.locator('#siteCreateTemplate').selectOption('php');
  await page.locator('#siteCreateName').fill('failed-php');
  await expect(page.locator('#siteCreateDomain')).toHaveJSProperty('required', false);
  failNextSiteCreation = true;
  await page.locator('#siteCreateForm button[type="submit"]').click();
  await expect(page.locator('#siteCreateStatus')).toContainText('StePanel could not finish setting up failed-php (failed).');
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'Activity' })).toHaveAttribute('href', '#activity');
  await expect(page.locator('#siteCreateStatus')).toContainText('ask your hosting provider to review it');

  await page.locator('#siteCreateName').fill('fresh-php');
  await expect(page.locator('#siteCreateDomain')).toHaveJSProperty('required', false);
  await expect(page.locator('#siteCreateDomain')).toHaveValue('');
  await page.locator('#siteCreateForm button[type="submit"]').click();
  expect(creationBody).toMatchObject({ site: 'fresh-php', domain: '', template: 'php' });
  await expect(page.locator('#siteCreateStatus')).toContainText('fresh-php is ready.');
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'Open Files' })).toHaveAttribute('href', '#files');
  await expect(page.locator('#siteCreateStatus').getByRole('link', { name: 'open Domains' })).toHaveAttribute('href', '#site=fresh-php&tab=domains');
  await expect(page.locator('#siteCreateStatus')).not.toContainText('Files could not be refreshed');
  await page.locator('#siteCreateStatus').getByRole('link', { name: 'Open Files' }).click();
  await expect(page.locator('#files')).toBeVisible();
  await expect(page.locator('#fileSite')).toHaveValue('fresh-php');

  // Credential recovery requirements lead the customer to the account forms
  // before they continue with ordinary hosting tasks.
  requireSecuritySetup = true;
  await page.evaluate(() => { location.hash = '#home'; });
  await page.reload();
  await expect(page.locator('#home-heading')).toHaveText('Secure your account first');
  await expect(page.locator('#panelWelcomeMessage')).toContainText('temporary one provided by your hosting provider');
  await expect(page.locator('#panelOnboardingList a').nth(0)).toHaveText('Change password');
  await expect(page.locator('#panelOnboardingList a').nth(0)).toHaveAttribute('href', '#account');
  await expect(page.locator('#panelOnboardingList a').nth(1)).toHaveText('Set up authenticator');
  await expect(page.locator('#panelOnboardingList a').nth(1)).toHaveAttribute('href', '#account');
  await expect(page.locator('#panelPrimaryAction')).toHaveText('Change password');
  await page.locator('#panelPrimaryAction').click();
  await expect(page.locator('#account')).toBeVisible();
  await expect(page.locator('#accountPasswordForm').locator('xpath=ancestor::details[1]')).toHaveAttribute('open', '');
  await expect(page.locator('#accountMFASetup')).toHaveAttribute('open', '');

  requireSecuritySetup = false;
  await page.route('**/api/account/hosting', (route) => route.fulfill({ status: 503, contentType: 'text/plain', body: 'temporary account outage' }));
  await page.evaluate(() => { location.hash = '#home'; });
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Your hosting account' })).toBeVisible();
  await expect(page.locator('#panelWelcomeMessage')).toContainText('Website status could not be confirmed');
  await expect(page.locator('#panelSitesStatus')).toContainText('temporary account outage');
  await context.close();
});
