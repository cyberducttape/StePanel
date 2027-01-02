// Navigation and accessibility smoke tests. These prove that each critical
// workspace renders for a seeded instance; they do NOT execute the
// underlying workflows (site creation, deployment, restore, cancellation).
// End-to-end workflow coverage belongs in separate journey specs that assert
// job completion, host state, audit events, and state after a restart.
const { test, expect } = require('@playwright/test');
const AxeBuilder = require('@axe-core/playwright').default;
const fs = require('node:fs/promises');

const enabled = Boolean(process.env.STEPANEL_E2E_BASE_URL);
const username = process.env.STEPANEL_E2E_USERNAME || 'admin';
const password = process.env.STEPANEL_E2E_PASSWORD;
const totp = process.env.STEPANEL_E2E_TOTP;

test.beforeEach(async ({ page }) => {
  test.skip(!enabled || !password, 'Set STEPANEL_E2E_BASE_URL and STEPANEL_E2E_PASSWORD for a disposable seeded instance');
  await page.goto('/login');
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password', { exact: true }).fill(password);
  if (totp) await page.getByLabel('Authenticator code').fill(totp);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).not.toHaveURL(/\/login$/);
});

async function checkA11y(page) {
  const result = await new AxeBuilder({ page }).analyze();
  expect(result.violations, result.violations.map((violation) => `${violation.id}: ${violation.help}`).join('\n')).toEqual([]);
}

async function speedJobPolling(page) {
  // Keep the production 10-second polling behavior while shortening only that
  // delay in browser fixtures that exercise durable job transitions.
  await page.evaluate(() => {
    const original = window.setTimeout.bind(window);
    window.setTimeout = (callback, delay, ...args) => original(callback, delay === 10_000 ? 10 : delay, ...args);
  });
}

async function mockDurableInspectionLifecycle(page, inspections) {
  const jobs = new Map(Object.entries(inspections).map(([uploadId, spec]) => {
    let releaseGate;
    const job = { uploadId, ...spec, requests: 0 };
    if (spec.gatedState) {
      job.gate = new Promise((resolve) => { releaseGate = resolve; });
      job.releaseGate = releaseGate;
    }
    return [`cpmove-inspection-${uploadId}`, job];
  }));
  await page.route('**/api/cpmove/inspect', (route) => {
    const uploadId = route.request().postDataJSON().upload_id;
    const id = `cpmove-inspection-${uploadId}`;
    if (!jobs.has(id)) return route.fulfill({ status: 500, json: { error: `unexpected inspection for ${uploadId}` } });
    return route.fulfill({ status: 202, json: {
      upload_id: uploadId, inspection_state: 'pending', inspection_job_id: id,
      status_url: `/api/jobs/${id}`,
    } });
  });
  await page.route('**/api/jobs/cpmove-inspection-*', async (route) => {
    const id = new URL(route.request().url()).pathname.split('/').pop();
    const job = jobs.get(id);
    if (!job) return route.fulfill({ status: 404, json: { error: 'inspection job not found' } });
    const state = job.states[Math.min(job.requests, job.states.length - 1)];
    if (state === job.gatedState) await job.gate;
    const response = {
      id, kind: 'cpmove.inspect', user: 'admin', state, revision: job.requests + 1,
      started_at: '2026-12-06T12:00:00Z', attempts: 1, max_attempts: 1,
    };
    if (state === 'completed') response.output = job.result;
    if (state === 'failed') response.error = job.error || 'Archive verification failed.';
    if (['completed', 'failed'].includes(state)) response.finished_at = '2026-12-06T12:00:01Z';
    await route.fulfill({ json: response });
    job.requests += 1;
  });
  return {
    requests: (uploadId) => jobs.get(`cpmove-inspection-${uploadId}`)?.requests || 0,
    release: (uploadId) => jobs.get(`cpmove-inspection-${uploadId}`)?.releaseGate?.(),
    async advance(page, uploadId, through) {
      const id = `cpmove-inspection-${uploadId}`;
      const job = jobs.get(id);
      const target = through || job.states.length;
      await expect.poll(() => job.requests).toBeGreaterThanOrEqual(target);
    },
  };
}

test('login and overview accessibility', async ({ page }) => {
  await expect(page.getByRole('main')).toBeVisible();
  await expect(page.getByRole('link', { name: 'Download support bundle' })).toBeVisible();
  await checkA11y(page);
});

test('first-run primary action follows the next unresolved setup step', async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(error.message));
  let healthResponse = {
    operational: false,
    checks: { broker: { ready: false, detail: 'broker is unavailable' } },
  };
  let currentSites = [];
  let currentBackups = [];
  let currentRecovery = {};
  let recoveryUnavailable = false;
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ sites: currentSites, wordpress_provisioning: { available: true, reasons: [] } }),
  }));
  await page.route('**/api/backups/summary', (route) => {
    const bySite = new Map(currentSites.map((site) => [site.site, {
      site: site.site, backup_count: 0, last_verified_backup: null, verification_state: 'no_backups',
    }]));
    for (const backup of currentBackups) {
      const previous = bySite.get(backup.site) || { site: backup.site, backup_count: 0, last_verified_backup: null };
      previous.backup_count += 1;
      previous.verification_state = backup.verification_state || (backup.verified_at ? 'verified' : 'verification_pending');
      if (!previous.last_verified_backup || Date.parse(backup.verified_at) > Date.parse(previous.last_verified_backup.verified_at)) previous.last_verified_backup = backup;
      bySite.set(backup.site, previous);
    }
    return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ summaries: [...bySite.values()] }) });
  });
  await page.route('**/api/sites/recovery/**', (route) => route.fulfill({
    status: recoveryUnavailable ? 503 : 200,
    contentType: 'application/json',
    body: JSON.stringify(recoveryUnavailable ? { error: 'recovery status unavailable for test' } : currentRecovery),
  }));
  await page.route('**/api/health/operational', (route) => route.fulfill({
    status: healthResponse.operational ? 200 : 503,
    contentType: 'application/json',
    body: JSON.stringify(healthResponse),
  }));

  await page.reload();
  const primary = page.locator('#primarySetupAction');
  const overviewSections = await page.locator('#main > section').evaluateAll((sections) => sections.map((section) => section.id));
  expect(overviewSections.indexOf('sites')).toBeGreaterThan(-1);
  expect(overviewSections.indexOf('sites')).toBeLessThan(overviewSections.indexOf('security'));
  await expect(page.locator('#siteCreateTemplate')).toHaveValue('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toBeVisible();
  const createFormBox = await page.locator('#siteCreateForm').boundingBox();
  const wordpressFieldsBox = await page.locator('#wordpressCreateFields').boundingBox();
  expect(wordpressFieldsBox.width).toBeGreaterThan(createFormBox.width * 0.8);
  await expect(primary).toHaveAttribute('href', '#controlPlaneDetailsToggle');
  await expect(primary).toHaveText('Show what needs attention');
  await primary.click();
  await expect(page.locator('#controlPlaneDetails')).toBeVisible();

  healthResponse = { operational: true };
  await page.locator('#refreshOnboarding').click();
  const hostStep = page.locator('#onboardingChecklist .setup-step').filter({ hasText: 'Check host and job health' });
  await expect(hostStep).toHaveClass(/setup-step-unknown/);
  await expect(hostStep.locator('.setup-step-status')).toHaveText('Could not check');
  await expect(hostStep).toContainText('Health check details were not returned');
  const assertSetupActionFollowsExplanation = async () => {
    const explanation = hostStep.locator('.setup-step-copy p');
    const action = hostStep.locator('.setup-step-action');
    const explanationBox = await explanation.boundingBox();
    const actionBox = await action.boundingBox();
    expect(explanationBox).not.toBeNull();
    expect(actionBox).not.toBeNull();
    expect(actionBox.y).toBeGreaterThanOrEqual(explanationBox.y + explanationBox.height);
    expect(actionBox.x).toBeGreaterThanOrEqual(explanationBox.x);
  };
  await assertSetupActionFollowsExplanation();
  await page.setViewportSize({ width: 390, height: 844 });
  await assertSetupActionFollowsExplanation();
  await page.setViewportSize({ width: 1440, height: 1000 });
  await expect(primary).toHaveAttribute('href', '#controlPlaneDetailsToggle');

  healthResponse = {
    operational: false,
    checks: {
      broker: { ready: true, state: 'ready', detail: 'broker is ready' },
      offsite_backup: { ready: false, state: 'pending_first_workload', detail: 'degraded: remote target verified; no successful backup recorded' },
    },
  };
  await page.locator('#refreshOnboarding').click();
  const firstRunSteps = page.locator('#onboardingChecklist .setup-step');
  await expect(firstRunSteps.nth(0)).toContainText('Create your first site');
  await expect(firstRunSteps.nth(1)).toHaveClass(/setup-step-next/);
  await expect(firstRunSteps.nth(1)).toContainText('Create your first website, then make a backup and test restoring it from offsite storage');
  await expect(primary).toHaveAttribute('href', '#sites');
  await expect(primary).toHaveText('Create WordPress site');

  healthResponse = {
    operational: false,
    checks: { offsite_backup: { ready: false, state: 'degraded', detail: 'no offsite restore recorded' } },
  };
  await page.locator('#refreshOnboarding').click();
  await expect(hostStep).toHaveClass(/setup-step-degraded/);
  await expect(hostStep.locator('.setup-step-status')).toHaveText('Degraded');

  healthResponse = {
    operational: false,
    checks: { broker: { ready: false, state: 'failed', detail: 'broker is unavailable' } },
  };
  await page.locator('#refreshOnboarding').click();
  await expect(hostStep).toHaveClass(/setup-step-failed/);
  await expect(hostStep.locator('.setup-step-status')).toHaveText('Failed');

  healthResponse = {
    operational: true,
    checks: { broker: { ready: true, detail: 'broker is ready' } },
  };
  await page.locator('#refreshOnboarding').click();
  await expect(primary).toHaveAttribute('href', '#sites');
  await expect(primary).toHaveText('Create WordPress site');
  await expect(page.locator('#onboardingChecklist')).toContainText('Create your first site');
  await expect(page.locator('#site-create-heading')).toHaveText('Create your first website');
  await expect(page.locator('#sites-heading')).toHaveText('Your websites');
  await expect(page.locator('#siteCreateForm > .field input').nth(0)).toHaveAttribute('name', 'domain');
  await expect(page.locator('#siteCreateForm > .field input').nth(1)).toHaveAttribute('name', 'site');
  await primary.click();
  await expect(page.locator('#siteCreateTemplate')).toHaveValue('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toBeVisible();
  await page.locator('#siteCreateTemplate').selectOption('php');
  await page.locator('#siteCreateDomain').fill('www.blog.example.test');
  await expect(page.locator('#siteCreateName')).toHaveValue('blog');
  await page.locator('#siteCreateDomain').fill('store.example.test');
  await expect(page.locator('#siteCreateName')).toHaveValue('store');
  await page.locator('#siteCreateDomain').fill('this-site-name-is-longer-than-thirty-two-characters.example.test');
  await expect(page.locator('#siteCreateName')).toHaveValue('');
  await page.locator('#siteCreateDomain').fill('changed.example.test');
  await page.locator('#siteCreateName').fill('custom-store');
  await page.locator('#siteCreateDomain').fill('another.example.test');
  await expect(page.locator('#siteCreateName')).toHaveValue('custom-store');

  healthResponse = {
    operational: false,
    checks: { operator_notifications: { ready: false, detail: 'no SMTP or webhook alert destination is configured' } },
  };
  await page.locator('#refreshOnboarding').click();
  const setupSteps = page.locator('#onboardingChecklist .setup-step');
  await expect(setupSteps.nth(0)).toContainText('Create your first site');
  await expect(setupSteps.nth(1)).toContainText('Check host and job health');
  await expect(setupSteps.nth(1)).toContainText('Configure an email address or webhook');
  await expect(primary).toHaveAttribute('href', '#sites');
  await expect(primary).toHaveText('Create WordPress site');

  currentSites = [{ site: 'setup-a' }, { site: 'setup-b' }];
  healthResponse = {
    operational: true,
    checks: { broker: { ready: true, detail: 'broker is ready' } },
  };
  currentBackups = [{ site: 'setup-a', name: 'older-backup', verification_state: 'verification_pending' }];
  currentRecovery = {
    last_backup: { name: 'backup-a' },
    last_rehearsal: null,
    last_passed_rehearsal: null,
  };
  await page.reload();
  await expect(page.locator('#onboardingChecklist')).toContainText('Manage your websites');
  await expect(page.locator('#site-create-heading')).toHaveText('Create another website');
  await expect(page.locator('#siteCreateTemplate')).toHaveValue('php');
  await expect(page.locator('#onboardingChecklist')).not.toContainText('Create or migrate your first site');
  await expect(page.locator('#onboardingChecklist')).toContainText('No backup is recorded for setup-b');
  await expect(page.locator('#onboardingChecklist').getByRole('link', { name: 'Review setup-b backups' })).toHaveAttribute('href', '#site=setup-b&tab=backups');
  await expect(primary).toHaveAttribute('href', '#site=setup-b&tab=backups');
  const restoreStep = page.locator('#onboardingChecklist .setup-step').filter({ hasText: 'Test restoring setup-a' });
  await expect(restoreStep).toHaveClass(/setup-step-next/);
  await expect(restoreStep).toContainText('No full restore test has passed yet');
  await expect(restoreStep.getByRole('link', { name: 'Test setup-a restore' })).toHaveAttribute('href', '#site=setup-a&tab=backups');

  recoveryUnavailable = true;
  await page.locator('#refreshOnboarding').click();
  await expect(restoreStep).toHaveClass(/setup-step-unknown/);
  await expect(restoreStep).toContainText('Restore evidence for setup-a could not be checked');
  recoveryUnavailable = false;

  currentBackups = [
    { site: 'setup-a', verified_at: '2026-11-20T12:00:00Z' },
    ...Array.from({ length: 99 }, (_, index) => ({ site: `historical-${index}`, verified_at: '2026-11-19T12:00:00Z' })),
  ];
  currentRecovery.last_passed_rehearsal = {
    backup: 'backup-a', outcome: 'passed', level: 'archive', duration_ms: 73000,
  };
  await page.locator('#refreshOnboarding').click();
  const recoveryStep = page.locator('#onboardingChecklist .setup-step').filter({ hasText: 'Make and check a backup' });
  await expect(recoveryStep).toHaveClass(/setup-step-next/);
  await expect(recoveryStep).toContainText('No backup is recorded for setup-b');
  await expect(primary).toHaveAttribute('href', '#site=setup-b&tab=backups');
  await expect(restoreStep).toHaveClass(/setup-step-next/);
  await expect(restoreStep).toContainText('database import and website check have not passed yet');

  currentRecovery.last_rehearsal = {
    backup: 'backup-a', outcome: 'failed', level: 'application', error: 'database import failed',
  };
  await page.locator('#refreshOnboarding').click();
  await expect(restoreStep).toHaveClass(/setup-step-attention/);
  await expect(restoreStep).toContainText('database import failed');
  currentRecovery.last_rehearsal = null;

  currentBackups = [
    { site: 'setup-a', verified_at: '2026-11-20T12:00:00Z', verification_state: 'verified' },
    { site: 'setup-b', verified_at: '2026-11-20T13:00:00Z', verification_state: 'verified' },
  ];
  currentRecovery.last_passed_rehearsal = {
    backup: 'backup-a', outcome: 'passed', level: 'application', duration_ms: 42000,
  };
  await page.locator('#refreshOnboarding').click();
  await expect(recoveryStep).toHaveClass(/setup-step-done/);
  await expect(recoveryStep).toContainText('Every active site has a backup that StePanel checked for readability');
  await expect(restoreStep).toHaveClass(/setup-step-done/);
  await expect(restoreStep).toContainText('passed a full restore test in 42 seconds');
  await expect(restoreStep.getByRole('link', { name: 'Review restore test' })).toHaveAttribute('href', '#site=setup-a&tab=backups');

  currentBackups = [
    { site: 'setup-a', verified_at: 'not-a-date', verification_state: 'verified' },
    { site: 'setup-b', verified_at: '2026-11-20T13:00:00Z', verification_state: 'unrecognized-state' },
  ];
  await page.locator('#refreshOnboarding').click();
  await expect(recoveryStep).toHaveClass(/setup-step-unknown/);
  await expect(recoveryStep).toContainText('could not confirm a valid integrity result');
  await expect(recoveryStep).not.toContainText('Every active site has a backup');
  expect(pageErrors).toEqual([]);
  currentBackups = [
    { site: 'setup-a', verified_at: '2026-11-20T12:00:00Z', verification_state: 'verified' },
    { site: 'setup-b', verified_at: '2026-11-20T13:00:00Z', verification_state: 'verified' },
  ];
  await page.locator('#refreshOnboarding').click();

  await page.locator('#siteCreateTemplate').selectOption('wordpress');
  await expect(page.locator('#wordpressCreateFields')).toContainText('Before you create this site');
  await expect(page.locator('#wordpressCreateFields')).toContainText('Add an AAAA record only if your provider gave you an IPv6 address for this server');
  await expect(page.locator('#wordpressCreateFields')).toContainText('ports 80 and 443');
  await expect(page.locator('#wordpressCreateFields')).toContainText('cannot verify public A/AAAA routing or firewall reachability');
  await page.locator('#siteCreateDomain').fill('www.blog-example.test');
  await expect(page.locator('#siteCreateTitle')).toHaveValue('Blog Example');
  await page.locator('#siteCreateDomain').fill('store.example.test');
  await expect(page.locator('#siteCreateTitle')).toHaveValue('Store');
  await page.locator('#siteCreateTitle').fill('My Storefront');
  await page.locator('#siteCreateDomain').fill('changed.example.test');
  await expect(page.locator('#siteCreateTitle')).toHaveValue('My Storefront');
  await page.getByRole('button', { name: 'Generate password' }).click();
  await expect(page.locator('#siteCreateAdminPassword')).toHaveValue(/^[A-Za-z0-9+/]{24}$/);
});

test('unsupported WordPress is explained and never selected automatically', async ({ page }) => {
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({
      sites: [], wordpress_provisioning: { available: false, reasons: [
        'WordPress requires MySQL or MariaDB; the selected database engine is PostgreSQL.',
        'WP-CLI is unavailable. Install or configure the managed WP-CLI executable.',
      ] },
    }),
  }));
  await page.route('**/api/backups/summary', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"summaries":[]}' }));
  await page.route('**/api/health/operational', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '{"operational":true,"checks":{"broker":{"ready":true}}}' }));
  await page.reload();
  const template = page.locator('#siteCreateTemplate');
  await expect(template).toHaveValue('php');
  await expect(template.locator('option[value="wordpress"]')).toBeDisabled();
  await expect(page.locator('#wordpressCapabilityStatus')).toContainText('selected database engine is PostgreSQL');
  await expect(page.locator('#onboardingChecklist')).toContainText('Create a blank PHP site instead');
  await expect(page.locator('#onboardingChecklist')).toContainText('WP-CLI is unavailable');
});

test('first-run WordPress suggestion preserves a template choice made during inventory loading', async ({ page }) => {
  let releaseInventory;
  const inventoryGate = new Promise((resolve) => { releaseInventory = resolve; });
  await page.route('**/api/sites/overview', async (route) => {
    await inventoryGate;
    await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [] }) });
  });

  try {
    await page.reload();
    const template = page.locator('#siteCreateTemplate');
    await template.selectOption('php');
    releaseInventory();
    await expect(template).toHaveValue('php');
    await expect(page.locator('#wordpressCreateFields')).toBeHidden();
  } finally {
    releaseInventory();
  }
});

test('first-run readiness translates storage checks into readable next steps', async ({ page }) => {
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [] }),
  }));
  await page.route('**/api/backups/summary', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ summaries: [] }),
  }));
  await page.route('**/api/health/operational', (route) => route.fulfill({
    status: 503,
    contentType: 'application/json',
    body: JSON.stringify({
      operational: false,
      checks: {
        backup_capacity: { ready: false, detail: '1073741824 bytes free; minimum is 5368709120' },
        import_capacity: { ready: false, detail: '2147483648 bytes free; minimum is 5368709120' },
        job_capacity: { ready: false, detail: 'job state storage is nearly full' },
        recovery_capacity: { ready: false, detail: 'recovery journal storage is unavailable' },
      },
    }),
  }));

  await page.reload();
  const healthStep = page.locator('#onboardingChecklist .setup-step').filter({ hasText: 'Check host and job health' });
  await expect(healthStep).toContainText('Backup storage: 1.0 GiB free; 5.0 GiB required.');
  await expect(healthStep).toContainText('Free space on this filesystem or expand it, then refresh the host checks.');
  await expect(healthStep).toContainText('Import staging storage: 2.0 GiB free; 5.0 GiB required.');
  await expect(healthStep).not.toContainText('1073741824');
  await expect(healthStep).not.toContainText('backup_capacity');
  await expect(healthStep).toContainText('2 more checks need attention. Open the health details below to see the full list.');
  await expect(healthStep.getByRole('link', { name: 'Show what needs attention' })).toHaveAttribute('href', '#controlPlaneDetailsToggle');
});

test('first-run alert warning explains how to configure and verify delivery', async ({ page }) => {
  let alertDetail = 'no SMTP or webhook alert destination is configured';
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [] }),
  }));
  await page.route('**/api/backups/summary', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ summaries: [] }),
  }));
  await page.route('**/api/health/operational', (route) => route.fulfill({
    status: 503,
    contentType: 'application/json',
    body: JSON.stringify({
      operational: false,
      checks: {
        operator_notifications: { ready: false, detail: alertDetail },
      },
    }),
  }));

  await page.reload();
  const healthStep = page.locator('#onboardingChecklist .setup-step').filter({ hasText: 'Check host and job health' });
  await expect(healthStep).toContainText('Server alerts are not set up yet.');
  const alertInstructions = healthStep.locator('.setup-step-help');
  await expect(alertInstructions).toHaveCount(1);
  await expect(alertInstructions).not.toHaveAttribute('open', '');
  await alertInstructions.locator('summary').click();
  await expect(alertInstructions).toHaveAttribute('open', '');
  await expect(alertInstructions).toContainText('sudo stepanelctl alerts configure email');
  await expect(alertInstructions).toContainText('sudo stepanelctl alerts configure webhook');
  await expect(alertInstructions).toContainText('root-only settings file');
  await expect(alertInstructions).toContainText('restart the panel services');

  alertDetail = '2 alert delivery failure(s) require attention';
  await page.locator('#refreshOnboarding').click();
  await expect(healthStep).toContainText('sudo stepanelctl alerts configure email');

  alertDetail = '1 alert(s) await delivery';
  await page.locator('#refreshOnboarding').click();
  await expect(healthStep).toContainText('Check that stepanel-worker is running');
});

test('database health expands into a readable, host-wide snapshot', async ({ page }) => {
  let requests = 0;
  await page.route('**/api/database/diagnostics', async (route) => {
    requests += 1;
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        available: true,
        engine: 'mariadb',
        collected_at: '2026-11-21T18:00:00Z',
        values: { connections: 31, active_connections: 4, blocked_sessions: 2, long_transactions: 1, database_bytes: 4096 },
        warnings: ['blocked database sessions require investigation'],
      }),
    });
  });

  await page.getByRole('link', { name: 'Databases', exact: true }).click();
  const disclosure = page.locator('#databaseDiagnostics');
  await expect(disclosure).toBeVisible();
  await expect(disclosure).toContainText('Open this section to run a short, read-only health check.');
  await disclosure.locator('summary').click();
  await expect(disclosure).toContainText('31');
  await expect(disclosure).toContainText('4');
  await expect(disclosure).toContainText('2 blocked database session(s)');
  await expect(disclosure).toContainText('host-wide evidence');
  await expect(disclosure.locator('a[href^="/api/"]')).toHaveCount(0);
  expect(requests).toBe(1);
  await disclosure.getByRole('button', { name: 'Refresh health check' }).click();
  await expect.poll(() => requests).toBe(2);
});

test('database health distinguishes unavailable evidence and can retry', async ({ page }) => {
  let requests = 0;
  await page.route('**/api/database/diagnostics', async (route) => {
    requests += 1;
    const unavailable = requests === 1;
    await route.fulfill({
      status: unavailable ? 503 : 200,
      contentType: 'application/json',
      body: JSON.stringify(unavailable ? {
        available: false,
        engine: 'mariadb',
        failure_code: 'socket_unavailable',
        detail: 'The database socket could not be opened. Verify the service and configured socket path.',
      } : {
        available: true,
        engine: 'mariadb',
        values: { connections: 12 },
        warnings: [],
      }),
    });
  });

  await page.getByRole('link', { name: 'Databases', exact: true }).click();
  const disclosure = page.locator('#databaseDiagnostics');
  await disclosure.locator('summary').click();
  await expect(disclosure).toContainText('The database socket could not be opened. Verify the service and configured socket path.');
  await expect(disclosure.locator('#databaseDiagnosticsStatus')).toHaveAttribute('data-state', 'unknown');
  await disclosure.getByRole('button', { name: 'Refresh health check' }).click();
  await expect(disclosure).toContainText('12');
  await expect(disclosure.locator('#databaseDiagnosticsStatus')).toHaveAttribute('data-state', 'ready');
  expect(requests).toBe(2);
});

test('capture seeded administrator overview screenshots', async ({ page }, testInfo) => {
  const directory = process.env.STEPANEL_E2E_SCREENSHOT_DIR;
  test.skip(!directory, 'Screenshot capture is enabled only by the release/evidence runner');
  await expect(page.getByRole('main')).toBeVisible();
  await page.screenshot({ path: `${directory}/admin-overview-desktop-${testInfo.project.name}.png`, fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 });
  // Resizing crosses the desktop-to-drawer breakpoint and animates the
  // sidebar offscreen. Wait for its final closed position so this evidence
  // image represents the initial mobile view instead of a transition frame.
  await expect(page.locator('#navToggle')).toHaveAttribute('aria-expanded', 'false');
  await expect(page.locator('#navBackdrop')).toBeHidden();
  await expect.poll(() => page.locator('#workspaceSidebar').evaluate((sidebar) => {
    const transform = new DOMMatrixReadOnly(getComputedStyle(sidebar).transform);
    return Math.abs(transform.m41 + sidebar.getBoundingClientRect().width) < 0.5;
  })).toBe(true);
  const securityRow = page.locator('.security-item').filter({ hasText: 'Administrator authentication' }).first();
  await expect.poll(() => securityRow.evaluate((row) => getComputedStyle(row).display)).toBe('grid');
  expect(await securityRow.locator('strong').evaluate((label) => label.getBoundingClientRect().width)).toBeGreaterThan(120);
  await page.screenshot({ path: `${directory}/admin-overview-mobile-${testInfo.project.name}.png`, fullPage: true });
});

test('keyboard navigation and appearance dialog', async ({ page }) => {
  await page.getByRole('button', { name: /Appearance/ }).click();
  await expect(page.getByRole('dialog', { name: 'Appearance' })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('dialog', { name: 'Appearance' })).toBeHidden();
  await checkA11y(page);
});

test('mobile navigation manages focus and background interaction', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const toggle = page.locator('#navToggle');
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-label', 'Close navigation');
  await expect(page.locator('#workspaceSidebar')).toHaveClass(/is-open/);
  await expect.poll(() => page.evaluate(() => document.activeElement?.closest('#workspaceSidebar') !== null)).toBe(true);
  await expect(page.locator('main')).toHaveAttribute('inert', '');
  await page.keyboard.press('Escape');
  await expect(toggle).toHaveAttribute('aria-label', 'Open navigation');
  await expect(toggle).toBeFocused();
  await expect(page.locator('main')).not.toHaveAttribute('inert');
});

test('navigation: Sites workspace is reachable', async ({ page }) => {
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await expect(page.locator('#sites')).toBeInViewport();
});

test('navigation highlight and topbar title follow the section in view', async ({ page }) => {
  const title = page.locator('#workspaceContextTitle');
  const overviewTitle = await title.textContent();
  await page.locator('#sites').evaluate((node) => node.scrollIntoView({ block: 'start', behavior: 'instant' }));
  await expect(page.getByRole('link', { name: 'Sites', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(title).toHaveText('Sites');
  await page.evaluate(() => window.scrollTo({ top: 0, behavior: 'instant' }));
  await expect(page.getByRole('link', { name: 'Overview', exact: true })).toHaveAttribute('aria-current', 'page');
  await expect(title).toHaveText(overviewTitle);
});

test('site workspace restores non-secret form edits after switching tabs', async ({ page }) => {
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  const site = { site: 'draft-site', routes: [], applications: [], database_count: 0 };
  await page.route('**/api/sites/overview', (route) => route.fulfill(json({ sites: [site] })));
  await page.route('**/api/sites/overview/draft-site', (route) => route.fulfill(json(site)));
  await page.route('**/api/sites/php/draft-site', (route) => route.fulfill(json({
    configured: true,
    versions: ['8.3'],
    profile: { version: '8.3', memory_limit: '256M', max_execution_time: 30, upload_max_filesize: '64M', post_max_size: '64M', max_input_vars: 3000, opcache: true, display_errors: false, error_reporting: 'E_ALL & ~E_DEPRECATED' },
  })));
  await page.route('**/api/databases', (route) => route.fulfill(json({ databases: [] })));

  await page.goto('/#site=draft-site&tab=runtime');
  const panel = page.locator('#workspace-panel');
  const entrypoint = panel.getByLabel('Entrypoint (module:app)');
  await expect(entrypoint).toHaveValue('app:app');
  await entrypoint.fill('custom:application');
  await page.getByRole('tab', { name: 'Overview' }).click();
  await page.getByRole('tab', { name: 'Runtime' }).click();

  await expect(panel.getByLabel('Entrypoint (module:app)')).toHaveValue('custom:application');
  await expect(panel.locator('p[role="status"]')).toContainText('Form entries from this browser session were restored');

  await page.getByRole('tab', { name: 'Databases' }).click();
  const secret = panel.locator('input[type="password"]');
  await expect(secret).toBeVisible();
  await secret.fill('temporary-secret-value');
  let prompt = '';
  page.once('dialog', async (dialog) => {
    prompt = dialog.message();
    await dialog.dismiss();
  });
  await page.getByRole('tab', { name: 'Overview' }).click();
  expect(prompt).toContain('StePanel will not retain those sensitive values');
  await expect(secret).toHaveValue('temporary-secret-value');

  page.once('dialog', (dialog) => dialog.accept());
  await page.getByRole('tab', { name: 'Overview' }).click();
  await page.getByRole('tab', { name: 'Databases' }).click();
  await expect(panel.locator('input[type="password"]')).toHaveValue('');
  await expect(panel.locator('p[role="status"]')).toContainText('Passwords, tokens, and selected files must be entered again');
});

// Every workspace tab is rendered by a function one of the sites-*.js
// scripts registers in a shared namespace. A tab whose function is missing,
// renamed, or loaded out of order fails only when it is opened, and its
// render error is caught and shown in the panel rather than thrown, so open
// every tab and check both. API calls the fixture does not answer reach the
// disposable server, where the site does not exist; an API error message in
// a panel is expected and fine.
test('every site workspace tab renders without script errors', async ({ page }) => {
  const pageErrors = [];
  page.on('pageerror', (error) => pageErrors.push(error.message));
  page.on('dialog', (dialog) => dialog.accept());
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  const site = { site: 'tab-tour', routes: [], applications: [], database_count: 0 };
  await page.route('**/api/sites/overview', (route) => route.fulfill(json({ sites: [site] })));
  await page.route('**/api/sites/overview/tab-tour', (route) => route.fulfill(json(site)));

  await page.goto('/#site=tab-tour&tab=overview');
  const panel = page.locator('#workspace-panel');
  const advanced = page.locator('details.workspace-advanced');
  const tabs = ['Overview', 'Guided workflow', 'Domains', 'Runtime', 'Deployments', 'Databases', 'Backups', 'Logs', 'Workers', 'Tasks', 'Security', 'Settings'];
  const primary = new Set(['Overview', 'Guided workflow', 'Domains', 'Databases', 'Backups']);
  const scriptError = /is not loaded; check the order|is not defined|is not a function|Cannot read properties|is not iterable|Assignment to constant/;
  for (const name of tabs) {
    if (!primary.has(name) && !(await advanced.evaluate((details) => details.open))) {
      await advanced.locator('summary').click();
    }
    const tab = page.getByRole('tab', { name, exact: true });
    await tab.click();
    await expect(tab).toHaveAttribute('aria-selected', 'true');
    await expect(panel).not.toHaveText(/^\s*Loading…\s*$/);
    const text = (await panel.innerText()).trim();
    expect(text, `${name} tab rendered nothing`).not.toBe('');
    expect(text, `${name} tab showed a script error`).not.toMatch(scriptError);
  }
  expect(pageErrors).toEqual([]);
});

test('site overview makes backup failures explicit', async ({ page }) => {
  // The disposable UI harness intentionally has no host sites. Provide a
  // minimal inventory fixture so this test can exercise the site workspace
  // and backup-error rendering without requiring privileged host setup.
  await page.route('**/api/sites/overview', async (route) => {
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ sites: [{ site: 'e2e-site', routes: [], applications: [], database_count: 0 }] }),
    });
  });
  await page.route('**/api/sites/overview/e2e-site', async (route) => {
    await route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ site: 'e2e-site', routes: [], applications: [], database_count: 0 }),
    });
  });
  let backupInventoryRequests = 0;
  let overviewLogRequests = 0;
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (url.pathname === '/api/backups' && url.searchParams.get('site') === 'e2e-site' && url.searchParams.get('limit') === '500') backupInventoryRequests++;
    if (url.pathname === '/api/sites/logs/e2e-site') overviewLogRequests++;
  });
  await page.route('**/api/backups/summary', (route) => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'backup summary unavailable' }) }));
  await page.route('**/api/sites/recovery/e2e-site', async (route) => {
    await route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'recovery summary unavailable' }) });
  });
  await page.route('**/api/sites/logs/e2e-site?source=error&lines=100', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ lines: ['PHP Fatal error: test'], collected_at: new Date().toISOString() }) }));
  await page.route('**/api/sites/logs/e2e-site?source=php-fpm&lines=100', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ lines: [], collected_at: new Date().toISOString() }) }));
  await page.route('**/api/sites/logs/e2e-site?source=access&lines=100', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ lines: [], collected_at: new Date().toISOString() }) }));
  // The common login fixture has already loaded the overview once. Reload so
  // both routes above participate in the initial site-grid request rather
  // than waiting for a later tab activation.
  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await expect(page.locator('#siteOverviewStatus')).toContainText(/website|No websites/);
  const manage = page.getByRole('button', { name: /Manage site/ }).first();
  await expect(manage).toBeVisible();
  await manage.click();
  await expect(page.locator('.overview-stat').filter({ hasText: 'Last verified backup' })).toContainText('Unavailable');
  await expect(page.locator('.overview-stat').filter({ hasText: 'Last verified backup' })).toContainText('Recovery summary unavailable');
  expect(backupInventoryRequests).toBe(0);
  const overviewPanel = page.locator('#workspace-panel');
  await expect(overviewPanel).toContainText('Recent logs have not been sampled.');
  expect(overviewLogRequests).toBe(0);
  await overviewPanel.getByRole('button', { name: 'Load recent log evidence' }).click();
  await expect(overviewPanel).toContainText('PHP Fatal error: test');
  await expect(overviewPanel).toContainText('Recent log samples loaded.');
  expect(overviewLogRequests).toBe(3);
});

test('site inventory failure can be retried without reloading', async ({ page }) => {
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 503,
    contentType: 'application/json',
    body: JSON.stringify({ error: 'site inventory unavailable for test' }),
  }));
  await page.reload();
  const status = page.locator('#siteOverviewStatus');
  await expect(status).toContainText('Your sites may still exist');
  await expect(status.getByRole('button', { name: 'Retry' })).toBeVisible();
  await expect(page.locator('#site-create-heading')).toHaveText('Create a website');

  await page.unroute('**/api/sites/overview');
  await page.route('**/api/sites/overview', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({ sites: [{ site: 'retry-site', routes: [], applications: [], database_count: 0 }] }),
  }));
  await status.getByRole('button', { name: 'Retry' }).click();
  await expect(page.locator('#siteOverview')).toContainText('retry-site');
  await expect(status).toHaveText('1 website. Select one to manage it.');
});

test('site guided workflow connects lifecycle checks and practical diagnostics', async ({ page }) => {
  const site = { site: 'e2e-journey', routes: [{ domain: 'journey.example.test', state: 'applied' }, { domain: 'quiet.example.test', state: 'applied' }], applications: [], database_count: 1 };
  const accessAt = new Date();
  const accessTimestamp = `[${String(accessAt.getUTCDate()).padStart(2, '0')}/${accessAt.toLocaleString('en-US', { month: 'short', timeZone: 'UTC' })}/${accessAt.getUTCFullYear()}:${accessAt.toISOString().slice(11, 19)} +0000]`;
  let backupScheduleEnabled = true;
  let backupHasRun = false;
  let lifecycleDiagnostics = {
    collected_at: new Date().toISOString(),
    filesystem: { status: 'observed', mode: '0750', owner_uid: 1001, owner_gid: 1001, detail: 'Path metadata only.' },
    host_storage: [{ label: 'site files', status: 'pressure', pressure_reasons: ['free bytes below 10%', 'free inodes below 10%'], available_bytes: 1024, total_bytes: 1048576, available_inodes: 4, total_inodes: 100, detail: 'Filesystem headroom is below 10% for: free bytes below 10%, free inodes below 10%.' }],
    database: { available: true, engine: 'mariadb', databases: ['journey_wp'], detail: 'Inventory access only.' },
    database_connectivity: { status: 'unavailable', engine: 'mariadb', failure_code: 'connection_refused', collected_at: new Date().toISOString(), detail: 'The database helper reported that the local database connection was refused. Check that the configured database service is running.' },
    application_database_connectivity: { status: 'failed', collected_at: new Date().toISOString(), detail: 'WP-CLI db check reports database authentication failure; raw output is withheld.' },
    backup_schedule: backupScheduleEnabled
      ? backupHasRun
        ? { enabled: true, interval_minutes: 60, last_run: new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString(), next_run: new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(), last_success: null, has_error_detail: true, consecutive_failures: 2 }
        : { enabled: true, interval_minutes: 60, next_run: new Date(Date.now() + 60 * 60 * 1000).toISOString(), last_success: null, has_error_detail: false, consecutive_failures: 0 }
      : { enabled: false },
    tls: [
      { domain: 'journey.example.test', route_state: 'applied', status: 'unknown', renewal: 'dead-letter', renewal_job_id: 'certificate-42', renewal_at: new Date().toISOString(), renewal_evidence: 'Latest certificate issuance job certificate-42 for this domain is in dead-letter state.', detail: 'Live external handshake not tested.' },
      { domain: 'quiet.example.test', route_state: 'applied', status: 'unknown', renewal: 'unknown', renewal_evidence: 'Certificate issuance history could not be read from the durable job store.', detail: 'Live external handshake not tested.' },
    ],
  };
  const lifecycleBackupRequests = [];
  let lifecycleLogQueries = 0;
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (url.pathname === '/api/backups' && url.searchParams.get('site') === 'e2e-journey' && url.searchParams.get('limit') === '100') lifecycleBackupRequests.push(request);
  });
  await page.route('**/api/sites/overview', (route) => route.fulfill(json({ sites: [site] })));
  await page.route('**/api/sites/overview/e2e-journey', (route) => route.fulfill(json(site)));
  await page.route('**/api/sites/diagnostics/e2e-journey', (route) => route.fulfill(json(lifecycleDiagnostics)));
  await page.route('**/api/sites/usage/e2e-journey', (route) => route.fulfill(json({
    bytes: 950, inodes: 100, complete: true,
    quota: { enforced: true, limit_bytes: 1000, tree_bytes: 950, estimated_remaining_bytes: 50, inode_limit: 100, tree_inodes: 100, estimated_remaining_inodes: 0, scope_note: 'Measured site tree; account quota is shared.' },
  })));
  await page.route('**/api/sites/php/e2e-journey', (route) => route.fulfill(json({ configured: true, profile: { version: '8.3', state: 'applied' } })));
  await page.route('**/api/sites/resources/e2e-journey', (route) => route.fulfill(json({ configured: true, observed: { state: 'active', ActiveState: 'active', SubState: 'running', Result: 'success', OOMEvents: '3', OOMKillEvents: '2', OOMEvidence: 'available' }, fpm_status: { available: true, collected_at: new Date().toISOString(), pools: [{ php_version: '8.3', state: 'available', saturated: true, active_processes: 8, max_children: 8, listen_queue: 3, slow_requests: 2 }] } })));
  await page.route('**/api/sites/recovery/e2e-journey', (route) => route.fulfill(json({ confidence: 'unverified', last_backup: null, last_passed_rehearsal: null, summary: 'No verified recovery point.' })));
  await page.route('**/api/wordpress/status/e2e-journey', (route) => route.fulfill(json({ installed: true, wp_cli: true })));
  await page.route('**/api/sites/logs/e2e-journey?source=error&lines=40', (route) => {
    lifecycleLogQueries++;
    return route.fulfill(json({ lines: ['PHP Fatal error: test failure in plugin.php'], available: true }));
  });
  await page.route('**/api/sites/logs/e2e-journey?source=php-fpm&lines=40', (route) => {
    lifecycleLogQueries++;
    return route.fulfill(json({ lines: [], available: true }));
  });
  await page.route('**/api/sites/logs/e2e-journey?source=access&lines=100', (route) => route.fulfill(json({ lines: [`198.51.100.7 - - ${accessTimestamp} "GET / HTTP/1.1" 503 211`], available: true })));
  await page.route('**/api/sites/logs/e2e-journey?source=error&lines=100', (route) => route.fulfill(json({ lines: ['upstream connect() failed while connecting to PHP-FPM'], available: true, collected_at: new Date().toISOString() })));
  await page.route('**/api/deployments?site=e2e-journey', (route) => route.fulfill(json({ deployments: [{ stage: 'activation', state: 'completed', created_at: accessAt.toISOString() }] })));
  await page.route('**/api/wordpress/e2e-journey', (route) => route.fulfill(json({ output: 'Success: WordPress is installed.' })));

  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).click();
  const panel = page.locator('#workspace-panel');
  const diagnosis = panel.getByRole('region', { name: 'Site incident assessment' });
  await expect(panel).toContainText('Recent logs have not been sampled.');
  await panel.getByRole('button', { name: 'Load recent log evidence' }).click();
  await expect(diagnosis).toContainText('1 HTTP 503 response(s) observed');
  await expect(diagnosis).not.toContainText('Scheduled backup recovery point is stale');
  await expect(diagnosis).toContainText('site files is under capacity pressure');
  await expect(diagnosis).toContainText('free bytes below 10% and free inodes below 10%');
  await expect(diagnosis).toContainText('1.0 KB of 1.0 MB bytes');
  await expect(diagnosis).toContainText('PHP-FPM pool is currently saturated');
  await expect(diagnosis.getByRole('region', { name: 'HTTP 503 diagnosis' })).toContainText('1 HTTP 503 response(s) observed');
  await expect(diagnosis.getByRole('region', { name: 'HTTP 503 diagnosis' })).toContainText('8/8 workers active, queue 3');
  await expect(diagnosis.getByRole('region', { name: 'HTTP 503 diagnosis' })).toContainText('2 cgroup OOM kill(s) recorded since this cgroup was created');
  await expect(diagnosis.getByRole('region', { name: 'HTTP 503 diagnosis' })).toContainText('Deployment history');
  await expect(diagnosis.getByRole('region', { name: 'HTTP 503 diagnosis' })).toContainText('Timing is correlation evidence');
  await expect(diagnosis).toContainText('8/8 active, queue 3, 2 slow request(s)');
  await expect(diagnosis).toContainText('Sampled');
  await expect(diagnosis).toContainText('Site tree is near its configured storage allowance');
  await expect(diagnosis).toContainText('950 B of 1000 B (95%)');
  await expect(diagnosis).toContainText('Site tree is at or above its configured inode allowance');
  await expect(diagnosis).toContainText('WordPress database connection failed');
  await expect(diagnosis).toContainText('database authentication failure');
  await expect(diagnosis).toContainText('Database engine connectivity probe failed');
  await expect(diagnosis).toContainText('connection_refused');
  await expect(diagnosis).toContainText('connection was refused');
  await expect(diagnosis).toContainText('Application recovery is not proven');
  await expect(diagnosis).toContainText('No verified recovery point.');
  await expect(diagnosis).toContainText('Certificate renewal failed for journey.example.test');
  await expect(diagnosis).toContainText('Latest certificate issuance job certificate-42 for this domain is in dead-letter state.');
  await expect(diagnosis).toContainText('certificate-42');
  await expect(diagnosis).toContainText('Certificate renewal history unavailable for quiet.example.test');
  await expect(diagnosis).toContainText('Certificate issuance history could not be read from the durable job store.');
  const incidentFindings = diagnosis.locator('.incident-finding');
  const findingCount = await incidentFindings.count();
  expect(findingCount).toBeGreaterThan(0);
  for (const finding of await incidentFindings.all()) {
    await expect(finding.locator('strong')).not.toBeEmpty();
    await expect(finding.locator('p')).not.toBeEmpty();
    await expect(finding.locator('small')).not.toBeEmpty();
  }
  const backupRequestsBeforeGuided = lifecycleBackupRequests.length;
  const logQueriesBeforeGuided = lifecycleLogQueries;
  await page.getByRole('tab', { name: 'Guided workflow' }).click();
  await expect(panel.getByRole('heading', { name: 'Import or create the site' })).toBeVisible();
  const fileDatabaseStep = panel.locator('.lifecycle-step').filter({ hasText: 'Validate files, database, and application' });
  await expect(fileDatabaseStep).toHaveClass(/lifecycle-step-attention/);
  await expect(fileDatabaseStep).toContainText('database connection was refused');
  await expect(fileDatabaseStep).toContainText('database authentication failure');
  await expect(panel).toContainText('origin and exact set of imported cPanel components are not inferred');
  await expect(panel).toContainText('application login and HTTP behavior are not tested');
  await expect(panel).toContainText('TLS not verified');
  await expect(panel).toContainText('Live application check needed');
  await expect(panel).toContainText('No verified backup found');
  expect(lifecycleBackupRequests.length).toBe(backupRequestsBeforeGuided);
  expect(lifecycleLogQueries).toBe(logQueriesBeforeGuided);
  await panel.getByRole('button', { name: 'Load recent errors' }).click();
  await expect(panel).toContainText('PHP Fatal error: test failure in plugin.php');
  expect(lifecycleLogQueries).toBe(logQueriesBeforeGuided + 2);
  await checkA11y(page);
  await panel.getByRole('button', { name: 'Run WordPress status' }).click();
  await expect(panel.locator('#lifecycleWordPressOutput')).toContainText('Success: WordPress is installed.');
  await expect(panel.getByRole('link', { name: 'Open staging and clone actions' })).toHaveAttribute('href', /tab=backups/);
  backupHasRun = true;
  lifecycleDiagnostics = {
    ...lifecycleDiagnostics,
    backup_schedule: { enabled: true, interval_minutes: 60, last_run: new Date(Date.now() - 3 * 60 * 60 * 1000).toISOString(), next_run: new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(), last_success: null, has_error_detail: true, consecutive_failures: 2 },
  };
  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).click();
  const staleDiagnosis = page.locator('#workspace-panel').getByRole('region', { name: 'Site incident assessment' });
  await expect(staleDiagnosis).toContainText('Scheduled backups are failing');
  await expect(staleDiagnosis).toContainText('2 consecutive failure(s)');
  await expect(staleDiagnosis).toContainText('Scheduled backup recovery point is stale');
  await expect(staleDiagnosis).toContainText('has never succeeded');
  await expect(staleDiagnosis).toContainText('last attempt');
  backupScheduleEnabled = false;
  lifecycleDiagnostics = { ...lifecycleDiagnostics, backup_schedule: { enabled: false } };
  await page.getByRole('tab', { name: 'Overview' }).click();
  const unscheduledDiagnosis = page.locator('#workspace-panel').getByRole('region', { name: 'Site incident assessment' });
  await expect(unscheduledDiagnosis).toContainText('Backup freshness policy is not configured');
  await expect(unscheduledDiagnosis).toContainText('No enabled recurring backup schedule supplies a freshness threshold');
  await expect(unscheduledDiagnosis).toContainText('Set a backup schedule that matches the required recovery point objective');
  lifecycleDiagnostics = { filesystem: { status: 'unknown' }, database: { engine: 'mariadb' }, database_connectivity: { status: 'unknown' }, application_database_connectivity: { status: 'unknown' } };
  await page.getByRole('tab', { name: 'Guided workflow' }).click();
  const incompleteFileDatabaseStep = page.locator('#workspace-panel .lifecycle-step').filter({ hasText: 'Validate files, database, and application' });
  await expect(incompleteFileDatabaseStep).toHaveClass(/lifecycle-step-unknown/);
  await expect(incompleteFileDatabaseStep).toContainText('Evidence incomplete');
  await expect(incompleteFileDatabaseStep).not.toContainText('Checks passed at sample time');
});

test('site settings expose measured PHP-FPM demand and quota evidence', async ({ page }) => {
  const site = { site: 'e2e-resource', routes: [], applications: [], database_count: 0 };
  await page.route('**/api/sites/overview', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [site] }) }));
  await page.route('**/api/sites/overview/e2e-resource', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(site) }));
  await page.route('**/api/sites/environment/e2e-resource', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ environment: {} }) }));
  await page.route('**/api/sites/usage/e2e-resource', (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ bytes: 400 * 1024 * 1024, files: 1500, complete: true, quota: { enforced: true, tree_bytes: 400 * 1024 * 1024, estimated_remaining_bytes: 624 * 1024 * 1024, scope_note: 'Account quota is shared by its sites.', account_usage: { state: 'available', bytes_used: 400 * 1024 * 1024, bytes_limit: 1024 * 1024 * 1024, bytes_remaining: 624 * 1024 * 1024, inodes_used: 1500, inodes_limit: 10000, inodes_remaining: 8500, measured_at: '2026-10-29T08:00:00Z' } } }),
  }));
  await page.route('**/api/sites/resources/e2e-resource', (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({
      configured: true,
      profile: { cpu_percent: 100, cpu_weight: 100, memory_high_mb: 460, memory_mb: 512, io_weight: 100, tasks_max: 128, php_workers: 4, disk_mb: 1024, inodes: 10000, state: 'applied' },
      observed: { state: 'active', MemoryCurrent: String(192 * 1024 * 1024), MemoryMax: String(512 * 1024 * 1024), CPUUsageNSec: '9000000000', TasksCurrent: '12', TasksMax: '128' },
      fpm_status: {
        available: true, collected_at: '2026-10-29T08:00:00Z',
        pools: [{ php_version: '8.3', state: 'available', active_processes: 3, idle_processes: 1, total_processes: 4, max_children: 4, listen_queue: 2, max_listen_queue: 5, max_children_reached: 7, slow_requests: 11,
          worker_memory: { sampled_workers: 2, total_rss_bytes: 156 * 1024 * 1024, mean_rss_bytes: 78 * 1024 * 1024, p95_rss_bytes: 92 * 1024 * 1024, max_rss_bytes: 92 * 1024 * 1024, projected_rss_at_max_children_bytes: 368 * 1024 * 1024, one_additional_worker_bytes: 92 * 1024 * 1024, estimate: 'instantaneous sample', source: '/proc' } }],
        performance_guidance: [{ php_version: '8.3', title: 'Review PHP-FPM capacity under sustained load', state: 'review', evidence: '3 active, 2 queued; P95 worker RSS 92 MiB.', recommendation: 'Investigate slow requests and compare repeated samples with memory headroom.', operator_approval_needed: true }],
      },
    }),
  }));

  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).first().click();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Overview' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Settings' })).toBeHidden();
  await page.locator('#siteDetail .workspace-advanced summary').click();
  await page.getByRole('tab', { name: 'Settings' }).click();
  const panel = page.locator('#workspace-panel');
  await expect(panel).toContainText('Entire hosting account');
  await expect(panel).toContainText('624.0 MB remaining across all websites and account files');
  await expect(panel).toContainText('Inodes: 1,500 / 10,000 (8,500 remaining)');
  await expect(panel).toContainText('Measured 10/29/2026');
  await expect(panel).toContainText('Selected website');
  await expect(panel).toContainText('PHP-FPM measurements');
  await expect(panel).toContainText('current summed RSS 156.0 MB');
  await expect(panel).toContainText('sampled 10/29/2026');
  await expect(panel).toContainText('Request queue now 2 (historical peak 5)');
  await expect(panel).toContainText('slow requests since FPM start 11');
  await expect(panel).toContainText('P95 worker RSS 92 MiB');
  await expect(panel).toContainText('administrator approval and a separate preview');
});

// Every site workspace tab, including the forms the tabs build in
// JavaScript, passes axe in two states. With only the site inventory
// stubbed, each tab's own requests reach the disposable instance, which
// knows no such site, so tabs render their unavailable states. With the
// per-site inventories stubbed empty, list tabs render their empty states.
async function scanSiteWorkspaceTabs(page, siteName) {
  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).first().click();
  const everyday = page.getByRole('tablist', { name: `${siteName} sections` });
  await expect(everyday.getByRole('tab')).toHaveCount(5);
  await expect(everyday.getByRole('tab', { name: 'Overview' })).toBeVisible();
  await expect(page.locator('#siteDetail').getByRole('tab', { name: 'Settings' })).toBeHidden();
  await page.locator('#siteDetail .workspace-advanced summary').click();
  const tabs = page.locator('#siteDetail [role="tab"]');
  const panel = page.locator('#workspace-panel');
  const count = await tabs.count();
  expect(count).toBeGreaterThanOrEqual(12);
  for (let index = 0; index < count; index += 1) {
    const tab = tabs.nth(index);
    // Unavailable features are rendered as disabled tabs. They cannot be
    // activated, so keep their disabled state in axe coverage without
    // treating the workspace's pending panel as an activated tab.
    if (await tab.isDisabled()) continue;
    const label = (await tab.textContent()).trim();
    await tab.click();
    await expect(tab).toHaveAttribute('aria-selected', 'true');
    await expect(panel).toHaveAttribute('aria-labelledby', await tab.getAttribute('id'));
    await expect(panel.locator(':scope > p.import-note', { hasText: 'Loading…' })).toHaveCount(0);
    const result = await new AxeBuilder({ page }).include('#siteDetail').analyze();
    expect(result.violations, `${label} tab:\n` + result.violations.map((violation) => `${violation.id}: ${violation.help} (${violation.nodes.map((node) => node.target.join(' ')).join(', ')})`).join('\n')).toEqual([]);
  }
}

function stubSiteInventory(page, site) {
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  return Promise.all([
    page.route('**/api/sites/overview', (route) => route.fulfill(json({ sites: [site] }))),
    page.route(`**/api/sites/overview/${site.site}`, (route) => route.fulfill(json(site))),
  ]);
}

test('every site workspace tab passes axe when its data is unavailable', async ({ page }) => {
  test.setTimeout(60_000);
  const site = { site: 'e2e-a11y', routes: [{ domain: 'a11y.example.test', state: 'applied' }], applications: [], database_count: 0 };
  await stubSiteInventory(page, site);
  await scanSiteWorkspaceTabs(page, site.site);
});

test('every site workspace tab passes axe with empty inventories', async ({ page }) => {
  const site = { site: 'e2e-empty', routes: [], applications: [], database_count: 0 };
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  await stubSiteInventory(page, site);
  await page.route('**/api/backups?site=e2e-empty*', (route) => route.fulfill(json({ backups: [] })));
  await page.route('**/api/backups', (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ job_id: 'e2e-first-backup' }) });
  });
  await page.route('**/api/databases', (route) => route.fulfill(json({ databases: [] })));
  await page.route('**/api/deployments?site=e2e-empty', (route) => route.fulfill(json({ deployments: [] })));
  await page.route('**/api/workers/e2e-empty', (route) => route.fulfill(json({ workers: [] })));
  await page.route('**/api/tasks/e2e-empty', (route) => route.fulfill(json({ tasks: [] })));
  await page.route('**/api/sites/access/e2e-empty', (route) => route.fulfill(json({ sftp_enabled: false, shell_enabled: false, keys: [] })));
  await scanSiteWorkspaceTabs(page, site.site);
  // The empty states are list items, so assistive technology announces the
  // list and its single explanatory entry.
  await page.getByRole('tab', { name: 'Backups' }).click();
  await expect(page.locator('#workspace-panel ul.resource-list > li.empty-state')).toHaveText('No backups yet. Create one above.');
  await page.getByRole('button', { name: 'Create verified backup' }).click();
  const backupStatus = page.locator('#workspace-panel > output[role="status"]');
  await expect(backupStatus).toContainText('Backup queued (job e2e-first-backup).');
  await expect(backupStatus.getByRole('link', { name: 'View Activity' })).toHaveAttribute('href', '#activity');
  await expect(backupStatus).toContainText('Return to Backups after it finishes to see the result.');
});

test('navigation: cPanel migration controls render', async ({ page }) => {
  await page.getByRole('link', { name: 'Migrations' }).click();
  await expect(page.locator('#cpmoveForm')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Import a cpmove backup' })).toBeVisible();
});

test('cPanel staged upload remains available after revisiting migrations', async ({ page }) => {
  await speedJobPolling(page);
  let inventoryCalls = 0;
  await page.route('**/api/cpmove/uploads**', async (route) => {
    inventoryCalls += 1;
    await route.fulfill({ json: { uploads: [
      { id: 'saved-upload-a', filename: 'customer-backup-a.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
      { id: 'saved-upload-b', filename: 'customer-backup-b.tar.gz', size: 1024, uploaded_bytes: 1024, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    ] } });
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'saved-upload-a': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'saved-upload-a', detected_user: 'customer-a', archive_bytes: 2048, expanded_bytes: 4096, database_count: 1,
      mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
      dns_cutover_checklist: [], source_scan_recommended: false,
    } },
    'saved-upload-b': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'saved-upload-b', detected_user: 'customer-b', archive_bytes: 1024, expanded_bytes: 2048, database_count: 0,
      mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
      dns_cutover_checklist: [], source_scan_recommended: false,
    } },
  });
  const destinationPlanRequests = new Map();
  await page.route('**/api/cpmove/plan', (route) => {
    const uploadId = route.request().postDataJSON().upload_id;
    const requests = destinationPlanRequests.get(uploadId) || 0;
    destinationPlanRequests.set(uploadId, requests + 1);
    if (uploadId === 'saved-upload-a' && requests === 0) {
      return route.fulfill({ status: 202, json: {
        upload_id: uploadId, inspection_state: 'pending',
        inspection_job_id: 'cpmove-inspection-saved-upload-a',
        status_url: '/api/jobs/cpmove-inspection-saved-upload-a',
      } });
    }
    return route.fulfill({ json: {
    status: 'ready', preview_token: `token-${route.request().postDataJSON().upload_id}`,
    target_account: 'customer', archive_bytes: 2048, expanded_bytes: 4096,
    required_free_bytes: 8192, restore_databases: true, domain_mappings: [],
    blockers: [], warnings: [], rollback_plan: [],
    } });
  });
  await page.getByRole('link', { name: 'Migrations' }).click();
  const resume = page.getByRole('button', { name: /Continue customer-backup-a\.tar\.gz/ });
  await expect(resume).toBeVisible();
  await resume.click();
  await inspections.advance(page, 'saved-upload-a');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: customer-backup-a.tar.gz');
  await expect(page.locator('#cpmoveUsername')).toHaveValue('customer-a');
  await expect(page.locator('.migration-preview[aria-label="Migration preview"]')).toContainText('Transfer plan');
  await expect(page.locator('#cpmoveStatus')).toContainText('Saved archive ready');
  const importButton = page.locator('#cpmoveForm button[type="submit"]');
  await expect(importButton).toBeDisabled();
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await expect(importButton).toBeDisabled();
  await page.locator('#cpmoveConfirm').check();
  await expect(importButton).toBeEnabled();
  expect(destinationPlanRequests.get('saved-upload-a')).toBe(2);
  await page.locator('#cpmoveUsername').fill('customer-a-new');
  await expect(importButton).toBeDisabled();
  await page.getByRole('button', { name: /Continue customer-backup-b\.tar\.gz/ }).click();
  await inspections.advance(page, 'saved-upload-b');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: customer-backup-b.tar.gz');
  await expect(page.locator('#cpmoveUsername')).toHaveValue('customer-b');
  await page.getByRole('button', { name: /Continue customer-backup-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'saved-upload-a');
  await expect(page.locator('#cpmoveUsername')).toHaveValue('customer-a-new');
  await expect(importButton).toBeDisabled();
  expect(inventoryCalls).toBeGreaterThan(0);
  await page.reload();
  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue customer-backup-a\.tar\.gz/ }).click();
  await expect(page.locator('#cpmoveUsername')).toHaveValue('customer-a-new');
});

test('cPanel inspection and destination planning retry bounded Retry-After conflicts', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'retry-archive', filename: 'retry.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspections = await mockDurableInspectionLifecycle(page, {
    'retry-archive': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'retry-archive', detected_user: 'retryuser', archive_bytes: 2048, expanded_bytes: 4096,
      database_count: 0, mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [], dns_cutover_checklist: [],
    } },
  });
  let inspectionRequests = 0;
  await page.route('**/api/cpmove/inspect', async (route) => {
    inspectionRequests += 1;
    if (inspectionRequests === 1) return route.fulfill({ status: 409, headers: { 'Retry-After': '0' }, json: { error: 'inspection queue is busy' } });
    return route.fallback();
  });
  let planRequests = 0;
  await page.route('**/api/cpmove/plan', (route) => {
    planRequests += 1;
    if (planRequests === 1) return route.fulfill({ status: 409, headers: { 'Retry-After': '0' }, json: { error: 'planning is busy' } });
    return route.fulfill({ json: {
      status: 'ready', preview_token: 'retry-plan-token', target_account: 'retryuser', archive_bytes: 2048,
      expanded_bytes: 4096, required_free_bytes: 8192, restore_databases: false,
      domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
    } });
  });

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue retry\.tar\.gz/ }).click();
  await inspections.advance(page, 'retry-archive');
  expect(inspectionRequests).toBe(2);
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await expect(page.locator('.migration-destination-plan')).toContainText('Ready for review');
  expect(planRequests).toBe(2);
});

test('cPanel source scan results never attach to a later archive selection', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'scan-archive-a', filename: 'server-a.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'scan-archive-b', filename: 'server-b.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspectionResult = (uploadId, user) => ({
    upload_id: uploadId, detected_user: user, archive_bytes: 2048, expanded_bytes: 4096, database_count: 0,
    mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
    components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
    dns_cutover_checklist: [], source_scan_recommended: true,
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'scan-archive-a': { states: ['completed'], result: inspectionResult('scan-archive-a', 'customera') },
    'scan-archive-b': { states: ['completed'], result: inspectionResult('scan-archive-b', 'customerb') },
  });
  await page.route('**/api/admin/migration-doctor', (route) => route.fulfill({ status: 202, json: { job_id: 'source-scan-a' } }));
  let releaseScan;
  const scanGate = new Promise((resolve) => { releaseScan = resolve; });
  let scanPolls = 0;
  await page.route('**/api/jobs/source-scan-a', async (route) => {
    scanPolls += 1;
    const done = scanPolls > 1;
    if (done) await scanGate;
    await route.fulfill({ json: {
      id: 'source-scan-a', kind: 'migration.doctor', user: 'admin', state: done ? 'completed' : 'running', revision: scanPolls,
      started_at: '2026-12-10T12:00:00Z', attempts: 1, max_attempts: 1,
      ...(done ? { finished_at: '2026-12-10T12:00:05Z', output: { analysis: {
        source_inventory: { hostname: 'evidence-host-a.invalid', php: { version: '7.4.33' } },
        readiness_checks: [{ status: 'blocker', category: 'php', title: 'Archive A PHP finding', detail: 'evidence from server A' }],
        blockers: [], warnings: [], ready_for_migration: false,
      } } } : {}),
    } });
  });
  await page.route('**/api/cpmove/plan', (route) => route.fulfill({ json: {
    status: 'ready', preview_token: `token-${route.request().postDataJSON().upload_id}`,
    target_account: 'customerb', archive_bytes: 2048, expanded_bytes: 4096, required_free_bytes: 8192,
    restore_databases: false, domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
  } }));

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue server-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'scan-archive-a');
  const preview = page.locator('.migration-preview[aria-label="Migration preview"]');
  await preview.getByLabel('Source SSH host').fill('source-a.invalid');
  await preview.getByRole('button', { name: 'Run read-only source scan' }).click();
  await expect.poll(() => scanPolls).toBeGreaterThanOrEqual(1);

  await page.getByRole('button', { name: /Continue server-b\.tar\.gz/ }).click();
  await inspections.advance(page, 'scan-archive-b');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: server-b.tar.gz');
  releaseScan();
  // Give a stale waiter every chance to land before inspecting B's report.
  await page.waitForTimeout(500);
  await expect(preview).not.toContainText('Archive A PHP finding');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await expect(page.locator('.migration-destination-plan')).toContainText('Ready for review');
  const links = page.locator('.migration-report-downloads a');
  expect(await links.count()).toBeGreaterThan(0);
  const downloads = [];
  for (let index = 0; index < await links.count(); index += 1) {
    const [download] = await Promise.all([page.waitForEvent('download'), links.nth(index).click()]);
    downloads.push(await fs.readFile(await download.path(), 'utf8'));
  }
  for (const content of downloads) {
    expect(content).not.toContain('evidence-host-a.invalid');
    expect(content).not.toContain('Archive A PHP finding');
  }
});

test('cPanel SQL dumps do not request database restore when disabled', async ({ page }) => {
  await speedJobPolling(page);
  await page.locator('#cpmoveForm input[name="restore_databases"]').evaluate((input) => { input.disabled = true; });
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'postgres-archive', filename: 'postgres-backup.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspections = await mockDurableInspectionLifecycle(page, {
    'postgres-archive': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'postgres-archive', detected_user: 'customer', archive_bytes: 2048, expanded_bytes: 4096, database_count: 2,
      mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
      dns_cutover_checklist: [], source_scan_recommended: false,
    } },
  });
  let request;
  await page.route('**/api/cpmove/plan', (route) => {
    request = route.request().postDataJSON();
    return route.fulfill({ json: {
      status: 'ready', preview_token: 'postgres-plan-token', target_account: 'customer', archive_bytes: 2048,
      expanded_bytes: 4096, required_free_bytes: 8192, restore_databases: false,
      domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
    } });
  });
  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue postgres-backup\.tar\.gz/ }).click();
  await inspections.advance(page, 'postgres-archive');
  const database = page.locator('#cpmoveForm input[name="restore_databases"]');
  await expect(database).toBeDisabled();
  await expect(database).not.toBeChecked();
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await expect.poll(() => request?.restore_databases).toBe(false);
});

test('migration result report stays bound to the archive submitted', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'report-archive-a', filename: 'account-a.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'report-archive-b', filename: 'account-b.tar.gz', size: 1024, uploaded_bytes: 1024, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspections = await mockDurableInspectionLifecycle(page, {
    'report-archive-a': { states: ['queued', 'completed'], result: {
      upload_id: 'report-archive-a', detected_user: 'accounta', archive_bytes: 2048, expanded_bytes: 4096,
      database_count: 0, mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [], dns_cutover_checklist: [],
    } },
    'report-archive-b': { states: ['queued', 'completed'], result: {
      upload_id: 'report-archive-b', detected_user: 'accountb', archive_bytes: 1024, expanded_bytes: 2048,
      database_count: 0, mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [], dns_cutover_checklist: [],
    } },
  });
  await page.route('**/api/cpmove/plan', (route) => route.fulfill({ json: {
    status: 'ready', preview_token: 'account-a-plan', target_account: 'accounta', archive_bytes: 2048,
    expanded_bytes: 4096, required_free_bytes: 8192, restore_databases: false,
    domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
  } }));

  let releaseMigration;
  let migrationStatusStarted;
  const started = new Promise((resolve) => { migrationStatusStarted = resolve; });
  const finished = new Promise((resolve) => { releaseMigration = resolve; });
  await page.route('**/api/cpmove/import', (route) => route.fulfill({ status: 202, json: { job_id: 'migration-report-a' } }));
  await page.route('**/api/jobs/migration-report-a', async (route) => {
    migrationStatusStarted();
    await finished;
    await route.fulfill({ json: {
      id: 'migration-report-a', kind: 'cpmove.restore', user: 'admin', state: 'completed', revision: 2,
      result: { user: 'accounta', source_archive: 'account-a.tar.gz', archive_bytes: 2048, expanded_bytes: 4096, files_restored: true, components: [], migration_evidence: [] },
    } });
  });
  await page.route('**/api/sites/recovery/accounta', (route) => route.fulfill({ json: { evidence_unavailable: 'No recovery record yet.' } }));

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue account-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'report-archive-a');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await page.locator('#cpmoveConfirm').check();
  await page.locator('#cpmoveForm button[type="submit"]').click();
  await started;

  await page.getByRole('button', { name: /Continue account-b\.tar\.gz/ }).click();
  await inspections.advance(page, 'report-archive-b');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: account-b.tar.gz');
  releaseMigration();

  const reportPanel = page.locator('.migration-operation-result').filter({ hasText: 'account-a.tar.gz → accounta' });
  await expect(reportPanel).toContainText('Import completed');
  const reportLink = reportPanel.locator('a[download$=".json"]');
  const [reportDownload] = await Promise.all([page.waitForEvent('download'), reportLink.click()]);
  const report = JSON.parse(await fs.readFile(await reportDownload.path(), 'utf8'));
  expect(report.archive).toBe('account-a.tar.gz');
  expect(report.source_upload_id).toBe('report-archive-a');
  expect(report.destination_plan.target_account).toBe('accounta');
});

test('concurrent cPanel imports keep results and button state bound to each job', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'parallel-archive-a', filename: 'parallel-a.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'parallel-archive-b', filename: 'parallel-b.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspections = await mockDurableInspectionLifecycle(page, {
    'parallel-archive-a': { states: ['queued', 'completed'], result: { upload_id: 'parallel-archive-a', detected_user: 'accounta', archive_bytes: 2048, expanded_bytes: 4096, database_count: 0, mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true, components: [], compatibility: [], domain_mappings: [], dns_comparisons: [], dns_cutover_checklist: [] } },
    'parallel-archive-b': { states: ['queued', 'completed'], result: { upload_id: 'parallel-archive-b', detected_user: 'accountb', archive_bytes: 2048, expanded_bytes: 4096, database_count: 0, mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true, components: [], compatibility: [], domain_mappings: [], dns_comparisons: [], dns_cutover_checklist: [] } },
  });
  await page.route('**/api/cpmove/plan', (route) => {
    const id = route.request().postDataJSON().upload_id;
    const account = id.endsWith('-a') ? 'accounta' : 'accountb';
    return route.fulfill({ json: { status: 'ready', preview_token: `token-${id}`, target_account: account, archive_bytes: 2048, expanded_bytes: 4096, required_free_bytes: 8192, restore_databases: false, domain_mappings: [], blockers: [], warnings: [], rollback_plan: [] } });
  });
  const started = new Map();
  const finish = new Map();
  for (const [suffix, id] of [['a', 'parallel-job-a'], ['b', 'parallel-job-b']]) {
    let start;
    let complete;
    started.set(id, new Promise((resolve) => { start = resolve; }));
    finish.set(id, () => complete());
    await page.route(`**/api/jobs/${id}`, async (route) => {
      start();
      await new Promise((resolve) => { complete = resolve; });
      await route.fulfill({ json: { id, kind: 'cpmove.restore', state: 'completed', revision: 2, result: { user: `account${suffix}`, source_archive: `parallel-${suffix}.tar.gz`, archive_bytes: 2048, expanded_bytes: 4096, files_restored: true, components: [], migration_evidence: [] } } });
    });
  }
  await page.route('**/api/sites/recovery/**', (route) => route.fulfill({ json: { evidence_unavailable: 'No recovery record yet.' } }));
  await page.route('**/api/cpmove/import', (route) => {
    const body = route.request().postDataBuffer()?.toString('utf8') || '';
    const upload = body.includes('parallel-archive-a') || body.includes('accounta') ? 'a' : 'b';
    return route.fulfill({ status: 202, json: { job_id: `parallel-job-${upload}` } });
  });

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue parallel-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'parallel-archive-a');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await page.locator('#cpmoveConfirm').check();
  await page.locator('#cpmoveForm button[type="submit"]').click();
  await started.get('parallel-job-a');

  await page.getByRole('button', { name: /Continue parallel-b\.tar\.gz/ }).click();
  await inspections.advance(page, 'parallel-archive-b');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await page.locator('#cpmoveConfirm').check();
  await page.locator('#cpmoveForm button[type="submit"]').click();
  await started.get('parallel-job-b');
  const importButton = page.locator('#cpmoveForm button[type="submit"]');
  await expect(importButton).toBeDisabled();

  finish.get('parallel-job-a')();
  const operationA = page.locator('.migration-operation-result').filter({ hasText: 'parallel-a.tar.gz → accounta' });
  await expect(operationA).toContainText('Import completed');
  await expect(importButton).toBeDisabled();
  await expect(page.locator('.migration-operation-result').filter({ hasText: 'parallel-b.tar.gz → accountb' })).toContainText('Import queued');

  finish.get('parallel-job-b')();
  await expect(page.locator('.migration-operation-result').filter({ hasText: 'parallel-b.tar.gz → accountb' })).toContainText('Import completed');
  await expect(importButton).toBeDisabled();
  await expect(operationA).toContainText('parallel-a.tar.gz');
});

test('discarding the selected cPanel archive clears its migration plan', async ({ page }) => {
  await speedJobPolling(page);
  let archived = true;
  await page.route('**/api/cpmove/uploads**', async (route) => {
    if (route.request().method() === 'DELETE') {
      archived = false;
      return route.fulfill({ json: { discarded: true } });
    }
    return route.fulfill({ json: { uploads: archived ? [
      { id: 'selected-archive', filename: 'selected.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    ] : [] } });
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'selected-archive': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'selected-archive', detected_user: 'customer', archive_bytes: 2048, expanded_bytes: 4096, database_count: 1,
      mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
      dns_cutover_checklist: [], source_scan_recommended: false,
    } },
  });
  await page.route('**/api/cpmove/plan', (route) => route.fulfill({ json: {
    status: 'ready', preview_token: 'selected-plan-token', target_account: 'customer', archive_bytes: 2048,
    expanded_bytes: 4096, required_free_bytes: 8192, restore_databases: true,
    domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
  } }));

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue selected\.tar\.gz/ }).click();
  await inspections.advance(page, 'selected-archive');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: selected.tar.gz');
  const importButton = page.locator('#cpmoveForm button[type="submit"]');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await expect(importButton).toBeDisabled();
  await page.locator('#cpmoveConfirm').check();
  await expect(importButton).toBeEnabled();
  await page.getByRole('button', { name: 'Discard selected.tar.gz' }).click();
  await expect(importButton).toBeDisabled();
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Choose cPanel backup (.tar.gz)');
  await expect(page.locator('.migration-preview[aria-label="Migration preview"]')).toBeEmpty();
  await expect(page.locator('#cpmoveStatus')).toContainText('selected staged archive was discarded');
  await expect(page.locator('.staged-migrations [role="status"]')).toContainText('No staged migration uploads');
});

test('staged upload inventory distinguishes empty and unavailable states and can be refreshed', async ({ page }) => {
  let available = false;
  let calls = 0;
  await page.route('**/api/cpmove/uploads**', (route) => {
    calls += 1;
    if (!available) return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: 'temporary inventory failure' }) });
    return route.fulfill({ json: { uploads: [] } });
  });
  await page.getByRole('link', { name: 'Migrations' }).click();
  await expect(page.locator('.staged-migrations [role="status"]')).toContainText('inventory is unavailable');
  available = true;
  await page.getByRole('button', { name: 'Refresh staged uploads' }).click();
  await expect(page.locator('.staged-migrations [role="status"]')).toHaveText('No staged migration uploads are available.');
  expect(calls).toBeGreaterThanOrEqual(2);
});

test('failed durable cPanel inspection remains a failed operation', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'invalid-archive', filename: 'invalid.tar.gz', size: 128, uploaded_bytes: 128, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspections = await mockDurableInspectionLifecycle(page, {
    'invalid-archive': {
      states: ['queued', 'running', 'failed'],
      error: 'Archive verification rejected the archive format.',
    },
  });
  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue invalid\.tar\.gz/ }).click();
  await inspections.advance(page, 'invalid-archive');
  await expect(page.locator('#cpmoveStatus')).toContainText('Could not continue this staged upload: Archive verification rejected the archive format.');
  await expect(page.locator('.migration-preview[aria-label="Migration preview"]')).toBeEmpty();
});

test('staged archive inventory distinguishes ready, pending, and failed verification', async ({ page }) => {
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'ready-archive', filename: 'ready.tar.gz', size: 128, uploaded_bytes: 128, complete: true, inspection_state: 'ready', expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'pending-archive', filename: 'pending.tar.gz', size: 128, uploaded_bytes: 128, complete: true, inspection_state: 'pending', inspection_job_id: 'inspect-pending-archive', expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'failed-archive', filename: 'failed.tar.gz', size: 128, uploaded_bytes: 128, complete: true, inspection_state: 'failed', inspection_error: 'Archive format is invalid.', expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  await page.getByRole('link', { name: 'Migrations' }).click();
  await expect(page.getByRole('button', { name: /Continue ready\.tar\.gz/ })).toBeVisible();
  await expect(page.getByRole('button', { name: /View verification pending\.tar\.gz/ })).toBeVisible();
  await expect(page.locator('.staged-migrations')).toContainText('Operation inspect-pending-archive');
  await expect(page.getByRole('button', { name: /Verification failed: failed\.tar\.gz/ })).toBeDisabled();
  await expect(page.locator('.staged-migrations')).toContainText('Archive format is invalid.');
  await expect(page.getByRole('button', { name: 'Discard failed.tar.gz' })).toBeVisible();
});

test('only the latest staged archive and destination plan can update migration state', async ({ page }) => {
  await speedJobPolling(page);
  let releasePlan;
  let markPlanStarted;
  const planGate = new Promise((resolve) => { releasePlan = resolve; });
  const planStarted = new Promise((resolve) => { markPlanStarted = resolve; });
  await page.route('**/api/cpmove/uploads**', (route) => route.fulfill({ json: { uploads: [
    { id: 'archive-a', filename: 'archive-a.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
    { id: 'archive-b', filename: 'archive-b.tar.gz', size: 2048, uploaded_bytes: 2048, complete: true, expires_at: new Date(Date.now() + 3600000).toISOString() },
  ] } }));
  const inspectionResult = (uploadId) => ({
    upload_id: uploadId, detected_user: uploadId === 'archive-a' ? 'accounta' : 'accountb', archive_bytes: 2048, expanded_bytes: 4096, database_count: 0,
    mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
    components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
    dns_cutover_checklist: [], source_scan_recommended: false,
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'archive-a': { states: ['queued', 'running', 'completed'], gatedState: 'completed', result: inspectionResult('archive-a') },
    'archive-b': { states: ['queued', 'running', 'completed'], result: inspectionResult('archive-b') },
  });
  await page.route('**/api/cpmove/plan', async (route) => {
    const uploadId = route.request().postDataJSON().upload_id;
    if (uploadId === 'archive-a') {
      markPlanStarted();
      await planGate;
    }
    return route.fulfill({ json: {
      status: 'ready', preview_token: `token-${uploadId}`, target_account: 'customer',
      archive_bytes: 2048, expanded_bytes: 4096, required_free_bytes: 8192,
      restore_databases: false, domain_mappings: [], blockers: [], warnings: [], rollback_plan: [],
    } });
  });

  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.getByRole('button', { name: /Continue archive-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'archive-a', 2);
  await page.getByRole('button', { name: /Continue archive-b\.tar\.gz/ }).click();
  await inspections.advance(page, 'archive-b');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: archive-b.tar.gz');
  const staleInspectionResponse = page.waitForResponse((response) => response.url().includes('/api/jobs/cpmove-inspection-archive-a'));
  inspections.release('archive-a');
  await staleInspectionResponse;
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: archive-b.tar.gz');

  await page.getByRole('button', { name: /Continue archive-a\.tar\.gz/ }).click();
  await inspections.advance(page, 'archive-a');
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: archive-a.tar.gz');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  await planStarted;
  const stalePlanRequest = page.waitForEvent('requestfailed', (request) => request.url().includes('/api/cpmove/plan'));
  await page.getByRole('button', { name: /Continue archive-b\.tar\.gz/ }).click();
  await expect(page.locator('#cpmoveFileLabel')).toHaveText('Staged: archive-b.tar.gz');
  await stalePlanRequest;
  releasePlan();
  await page.waitForTimeout(50);
  await expect(page.locator('#cpmoveForm button[type="submit"]')).toBeDisabled();
});

test('cPanel interrupted uploads resume from the server-saved byte offset', async ({ page }) => {
  await speedJobPolling(page);
  const offsets = [];
  await page.route('**/api/cpmove/uploads**', (route) => {
    if (route.request().method() === 'GET') return route.fulfill({ json: {
      uploads: [{ id: 'partial-upload', filename: 'customer-backup.tar.gz', size: 7, uploaded_bytes: 3, complete: false, expires_at: new Date(Date.now() + 86400000).toISOString() }],
    } });
    const request = route.request().postDataJSON();
    expect(request.upload_id).toBe('partial-upload');
    return route.fulfill({ json: { upload_id: 'partial-upload', uploaded_bytes: 3, size: 7 } });
  });
  await page.route('**/api/cpmove/uploads/partial-upload', (route) => {
    if (route.request().method() === 'PUT') {
      offsets.push(Number(route.request().headers()['upload-offset']));
      return route.fulfill({ json: { uploaded_bytes: 7, size: 7 } });
    }
    return route.fulfill({ status: 202, json: { upload_id: 'partial-upload', complete: true, inspection_state: 'pending', inspection_job_id: 'cpmove-inspection-partial-upload', status_url: '/api/jobs/cpmove-inspection-partial-upload' } });
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'partial-upload': { states: ['queued', 'running', 'completed'], result: {
      upload_id: 'partial-upload', archive_bytes: 7, expanded_bytes: 10, database_count: 0,
      mailbox_count: 0, dns_zone_count: 0, cron_job_count: 0, has_home: true,
      components: [], compatibility: [], domain_mappings: [], dns_comparisons: [],
      dns_cutover_checklist: [], source_scan_recommended: false,
    } },
  });
  await page.getByRole('link', { name: 'Migrations' }).click();
  const resume = page.getByRole('button', { name: /Resume customer-backup\.tar\.gz/ });
  await expect(resume).toContainText('3 B of 7 B');
  const chooserPromise = page.waitForEvent('filechooser');
  await resume.click();
  await (await chooserPromise).setFiles({ name: 'customer-backup.tar.gz', mimeType: 'application/gzip', buffer: Buffer.from('archive') });
  await inspections.advance(page, 'partial-upload');
  await expect(page.locator('#cpmoveStatus')).toContainText('Ready:');
  expect(offsets).toEqual([3]);
});

test('high-risk change confirmation exposes the complete review plan', async ({ page }) => {
  await page.evaluate(() => {
    const opener = document.createElement('button');
    opener.id = 'reviewDialogOpener';
    opener.textContent = 'Open review';
    document.querySelector('main').append(opener);
    opener.focus();
    window.__reviewDialog = window.StepanelUI.confirmDangerous({
      title: 'Review risky change', message: 'Confirm only after reviewing the plan.',
      confirmText: 'example.test', plan: {
        before: { php: '8.2', memory_limit: '256M' },
        proposed: { php: '8.3', memory_limit: '512M' },
        validation_commands: [{ when: 'before', command: 'php-fpm -t', expected: 'Syntax is valid.', automated: true }],
        expected_interruptions: [{ point: 'During apply', expected: 'Desired state stays pending.', recovery: 'Reconcile the PHP-FPM pool.' }],
        desired_state_proof: ['Profile is persisted as applied after helper success.'],
        recovery_plan: ['Restore the previous profile.'],
      },
    });
  });
  const dialog = page.locator('dialog.confirm-dialog');
  // The typed confirmation takes focus when the dialog opens.
  await expect(page.getByLabel('Type example.test to confirm')).toBeFocused();
  await expect(dialog).toContainText('Exact before/after configuration');
  await dialog.locator('summary').click();
  await expect(dialog).toContainText('"memory_limit": "256M"');
  await expect(dialog).toContainText('"memory_limit": "512M"');
  await expect(dialog).toContainText('php-fpm -t');
  await expect(dialog).toContainText('During apply');
  await expect(dialog).toContainText('Restore the previous profile.');
  // The dialog is announced by its title and message, passes axe while
  // open, and returns focus to what opened it when cancelled.
  await expect(page.getByRole('dialog', { name: 'Review risky change' })).toBeVisible();
  await expect(dialog).toHaveAccessibleDescription('Confirm only after reviewing the plan.');
  const result = await new AxeBuilder({ page }).include('dialog.confirm-dialog').analyze();
  expect(result.violations, result.violations.map((violation) => `${violation.id}: ${violation.help}`).join('\n')).toEqual([]);
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toHaveCount(0);
  expect(await page.evaluate(() => window.__reviewDialog)).toBe(false);
  await expect(page.locator('#reviewDialogOpener')).toBeFocused();
});

test('cPanel preflight exposes compatibility evidence and downloadable report', async ({ page }) => {
  await speedJobPolling(page);
  await page.route('**/api/cpmove/uploads**', (route) => {
    if (route.request().method() === 'GET') return route.fulfill({ json: { uploads: [] } });
    return route.fulfill({ json: { upload_id: 'fixture-upload', uploaded_bytes: 0, size: 7 } });
  });
  await page.route('**/api/cpmove/uploads/fixture-upload', (route) => {
    if (route.request().method() === 'PUT') return route.fulfill({ json: { uploaded_bytes: 7, size: 7 } });
    return route.fulfill({ status: 202, json: { upload_id: 'fixture-upload', complete: true, inspection_state: 'pending', inspection_job_id: 'cpmove-inspection-fixture-upload', status_url: '/api/jobs/cpmove-inspection-fixture-upload' } });
  });
  const inspections = await mockDurableInspectionLifecycle(page, {
    'fixture-upload': { states: ['queued', 'running', 'completed'], result: {
    upload_id: 'fixture-upload', detected_user: 'acct', archive_bytes: 1024, expanded_bytes: 2048, database_count: 1,
    mailbox_count: 1, dns_zone_count: 1, cron_job_count: 0, has_home: true, has_mysql: true,
    components: [{ category: 'website_files', source: 'home', planned_disposition: 'imported' }],
    compatibility: [{ name: 'PHP extensions', status: 'unknown', details: 'Run source scan.' }],
    database_versions: [{ database: 'acct_wp', source_family: 'MariaDB', source_version: '10.11.6', destination_version: '10.11.6', status: 'passed', details: 'Version line matches.' }],
    domain_mappings: [
      { source_domain: 'example.test', kind: 'main', source_document_root: '/home/acct/public_html', destination: 'public_html', status: 'planned', details: 'Provisional.' },
      { source_domain: 'shop.example.test', kind: 'addon', source_document_root: '/home/acct/public_html/shop', destination: 'public_html/shop-example-test', status: 'planned', details: 'Provisional.' },
    ],
    mailbox_validation: [{ address: 'web@example.test', maildir_layout: 'complete', message_files: 4, bytes: 2048, status: 'valid', details: 'Staged only.' }],
    dns_comparisons: [{ zone: 'example.test', source_status: 'archive_zone_found', destination_status: 'not_compared', details: 'Review the authoritative destination zone.' }],
    tls_certificates: [{ domains: ['example.test', 'www.example.test'], status: 'valid', destination_status: 'not_imported', fingerprint_sha256: 'abc123', details: 'Public metadata only.' }],
    dns_cutover_checklist: [{ step: 'Mail routing', status: 'required', detail: 'Validate MX and mail delivery.' }],
    source_scan_recommended: false,
    } },
  });
  await page.route('**/api/cpmove/plan', (route) => route.fulfill({ json: {
    status: 'ready', preview_token: 'multi-domain-preview-token', target_account: 'acct',
    archive_bytes: 1024, expanded_bytes: 2048, required_free_bytes: 4096,
    restore_databases: true,
    domain_mappings: [
      { source_domain: 'example.test', kind: 'main', source_document_root: '/home/acct/public_html', destination: 'public_html', status: 'planned', details: 'Ready.' },
      { source_domain: 'shop.example.test', kind: 'addon', source_document_root: '/home/acct/public_html/shop', destination: 'public_html/shop-example-test', status: 'planned', details: 'Ready.' },
    ],
    blockers: [], warnings: [], rollback_plan: ['Restore previous account snapshot.'],
  } }));
  await page.getByRole('link', { name: 'Migrations' }).click();
  await page.locator('#cpmoveForm input[name="backup"]').setInputFiles({ name: 'cpmove-acct.tar.gz', mimeType: 'application/gzip', buffer: Buffer.from('archive') });
  await inspections.advance(page, 'fixture-upload');
  await expect(page.locator('#cpmoveStatus')).toContainText('Ready:');
  const preview = page.locator('.migration-preview[aria-label="Migration preview"]');
  await expect(preview).toContainText('example.test');
  await expect(preview).toContainText('shop.example.test');
  await expect(preview).toContainText('MariaDB 10.11.6');
  await expect(preview).toContainText('Mail routing');
  await expect(preview).toContainText('DNS source and destination comparison');
  await expect(preview).toContainText('TLS certificate differences');
  const importAuthorization = page.locator('#cpmoveConfirm');
  await expect(importAuthorization).toBeDisabled();
  const downloadPromise = page.waitForEvent('download');
  await page.getByRole('link', { name: 'Download evidence (JSON)' }).click();
  const download = await downloadPromise;
  expect(download.suggestedFilename()).toMatch(/\.json$/);
  const downloaded = JSON.parse(await fs.readFile(await download.path(), 'utf8'));
  expect(downloaded.domain_mappings[0].source_domain).toBe('example.test');
  expect(downloaded.dns_comparisons[0].destination_status).toBe('not_compared');
  expect(downloaded.tls_certificates[0].fingerprint_sha256).toBe('abc123');
  const markdownPromise = page.waitForEvent('download');
  await page.getByRole('link', { name: 'Download evidence (Markdown)' }).click();
  const markdown = await markdownPromise;
  expect(await fs.readFile(await markdown.path(), 'utf8')).toContain('DNS cutover checklist');
  await page.getByRole('button', { name: 'Check destination and build plan' }).click();
  const destinationPlan = preview.locator('.migration-destination-plan');
  await expect(destinationPlan).toContainText('Ready for review');
  await expect(destinationPlan).toContainText('shop.example.test');
  await expect(destinationPlan).toContainText('public_html/shop-example-test');
  await expect(importAuthorization).toBeEnabled();
  await expect(importAuthorization).not.toBeChecked();
  await expect(page.locator('#cpmoveConfirmLabel')).toContainText('hosting account acct');
  await importAuthorization.check();
  await expect(importAuthorization).toBeChecked();
  await page.locator('#cpmoveUsername').fill('new-account');
  await expect(importAuthorization).not.toBeChecked();
  await expect(importAuthorization).toBeDisabled();
});

test('navigation: Job Center opens', async ({ page }) => {
  // Status panels above this button fill in after the page loads and can move
  // it between Playwright's position check and the click.
  await expect(async () => {
    await page.getByRole('button', { name: /Open operations/ }).click({ timeout: 2_000 });
    await expect(page.getByRole('heading', { name: 'Operations', exact: true })).toBeVisible({ timeout: 1_000 });
  }).toPass({ timeout: 15_000 });
  await expect(page.locator('#jobCenterList')).toBeVisible();
  await expect(page.getByRole('link', { name: 'View JSON' })).toHaveCount(0);
  await expect(page.locator('#jobFeed a[href^="/api/jobs/"]')).toHaveCount(0);
});

test('navigation: Job Center lists operations or empty state', async ({ page }) => {
  await page.getByRole('button', { name: /Operations/ }).click();
  await expect(page.locator('#jobCenter')).toBeVisible();
  await expect(page.locator('#jobCenter')).toContainText(/No operations|Cancel|Complete/);
});

test('operation history shows readable details instead of raw JSON', async ({ page }) => {
  const operation = {
    id: 'job-ux-example', kind: 'site.backup', user: 'example', state: 'failed',
    started_at: '2026-11-20T12:00:00Z', finished_at: '2026-11-20T12:01:00Z',
    attempts: 2, max_attempts: 3, error: 'Database connection timed out',
  };
  await page.route('**/api/jobs', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ jobs: [operation] }),
  }));
  await page.evaluate(() => window.StepanelJobs.load());
  await page.getByRole('button', { name: /Operations/ }).click();

  const row = page.locator('#jobCenterList [data-job-id="job-ux-example"]');
  await expect(row).toContainText('Backup · example');
  await row.getByText('Operation details').click();
  await expect(row).toContainText('Job ID');
  await expect(row).toContainText('job-ux-example');
  await expect(row).toContainText('2 of 3');
  await expect(row).toContainText('Database connection timed out');
  await expect(row.locator('a[href^="/api/jobs/"]')).toHaveCount(0);
  await row.getByText('Operation details').click();
  await page.locator('#jobFeed button.activity-link').click();
  await expect(row.locator('details')).toHaveAttribute('open', '');
  await checkA11y(page);
});

test('navigation: deployment form renders', async ({ page }) => {
  await page.getByRole('link', { name: 'Deployments' }).click();
  await expect(page.locator('#deployForm')).toBeVisible();
});

test('navigation: WordPress restore form renders when migration tools are unavailable', async ({ page }) => {
  await page.route('**/api/wpress/preflight', (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ ready: false, requirements: { wp_cli: { ready: false, issue: 'WP-CLI is missing.', next_step: 'Contact your hosting provider.' } } }),
  }));
  await page.getByRole('link', { name: 'Migrations', exact: true }).click();
  await page.getByRole('heading', { name: 'Move a WordPress site' }).scrollIntoViewIfNeeded();
  await expect(page.locator('#wpressForm')).toBeVisible();
  await expect(page.locator('#wpressDependencies')).toContainText('WP-CLI is missing');
  await expect(page.locator('#wpressForm input[type="file"]')).toHaveAccessibleName('All-in-One WP Migration backup');
});

test('navigation: managed database controls render', async ({ page }) => {
  await page.getByRole('link', { name: 'Databases' }).click();
  await expect(page.locator('#database')).toBeInViewport();
  await expect(page.locator('#databaseForm')).toBeVisible();
});

test('major administrator workspaces remain accessible after navigation', async ({ page }) => {
  // Keep this broad pass focused on navigation reliability. Dedicated
  // workspace and lifecycle tests run Axe where it is most useful, without
  // making this eight-page smoke check repeatedly scan the entire DOM.
  const workspaces = [
    ['Sites', '#sites'],
    ['Migrations', '#migrations'],
    ['Deployments', '#deploy'],
    ['Customers', '#accounts'],
    ['Databases', '#database'],
    ['Infrastructure', '#operations'],
    ['Security', '#security'],
    ['Activity / Jobs', '#jobs'],
  ];
  for (const [label, selector] of workspaces) {
    await page.getByRole('link', { name: label, exact: true }).click();
    await page.locator(selector).scrollIntoViewIfNeeded();
    await expect(page.locator(selector)).toBeInViewport();
  }
});

test('platform capability details stay out of the first-run view and open from navigation', async ({ page }) => {
  const operations = page.locator('#operations');
  await expect(operations).not.toHaveAttribute('open', '');
  await expect(page.locator('#capabilityCenter')).toBeHidden();

  await page.getByRole('link', { name: 'Infrastructure', exact: true }).click();
  await expect(operations).toHaveAttribute('open', '');
  await expect(operations.locator('summary')).toContainText(/unavailable|available|report unavailable|View details/i);
});

test('secondary administrator workspaces are collapsed but direct navigation opens them', async ({ page }) => {
  const customerTools = page.locator('#customer-admin-tools');
  const migrationTools = page.locator('#migration-admin-tools');
  await expect(customerTools).not.toHaveAttribute('open', '');
  await expect(migrationTools).not.toHaveAttribute('open', '');
  await expect(page.locator('#accounts')).toBeHidden();
  await expect(page.locator('#migrations')).toBeHidden();

  const customerSummary = customerTools.locator(':scope > summary');
  await customerSummary.focus();
  await customerSummary.press('Enter');
  await expect(customerTools).toHaveAttribute('open', '');
  await customerSummary.press('Enter');
  await expect(customerTools).not.toHaveAttribute('open', '');

  await page.getByRole('link', { name: 'Customers', exact: true }).click();
  await expect(customerTools).toHaveAttribute('open', '');
  await expect(page.locator('#accounts')).toBeInViewport();

  await page.getByRole('link', { name: 'Databases', exact: true }).click();
  await expect(page.locator('#database')).toBeInViewport();

  await page.getByRole('link', { name: 'Migrations', exact: true }).click();
  await expect(migrationTools).toHaveAttribute('open', '');
  await expect(page.locator('#migrations')).toBeInViewport();

  await page.goto('/#migrations');
  await expect(migrationTools).toHaveAttribute('open', '');
  await expect(page.locator('#migrations')).toBeInViewport();
});

test('customer session hides administrator navigation', async ({ page }) => {
  test.skip(!process.env.STEPANEL_E2E_CUSTOMER_PASSWORD, 'Provide customer credentials for the second-context isolation check');
  const customer = await page.context().browser().newContext({ baseURL: process.env.STEPANEL_E2E_BASE_URL });
  const customerPage = await customer.newPage();
  await customerPage.goto('/login');
  await customerPage.getByLabel('Username').fill(process.env.STEPANEL_E2E_CUSTOMER_USERNAME || 'customer');
  await customerPage.getByLabel('Password', { exact: true }).fill(process.env.STEPANEL_E2E_CUSTOMER_PASSWORD);
  await customerPage.getByRole('button', { name: 'Sign in' }).click();
  await expect(customerPage.getByRole('link', { name: 'Customers' })).toHaveCount(0);
  await expect(customerPage.getByRole('link', { name: 'Security' })).toHaveCount(0);
  await customer.close();
});

test('shared destructive confirmation requires the exact typed value', async ({ page }) => {
  const result = page.evaluate(() => {
    window.__stepanelCopiedText = '';
    Object.defineProperty(window.navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async (value) => { window.__stepanelCopiedText = value; } },
    });
    return window.StepanelUI.confirmDangerous({
      title: 'Prepare a staging copy?', message: 'The live site is not changed.',
      confirmText: 'CREATE staging', actionLabel: 'Create staging copy',
      extraFields: [
        { name: 'database_password', label: 'Database password', type: 'password', pattern: window.StepanelAPI.DATABASE_PASSWORD_PATTERN, maxlength: 128 },
        { name: 'auth_password', label: 'Basic Auth password', type: 'password', minBytes: 12, maxBytes: 72 },
      ],
    });
  });
  const dialog = page.getByRole('dialog');
  await expect(dialog).toBeVisible();
  const databasePassword = dialog.getByLabel('Database password');
  await dialog.getByRole('button', { name: 'Generate', exact: true }).first().click();
  expect(await databasePassword.inputValue()).toHaveLength(24);
  expect(await databasePassword.evaluate((input) => input.checkValidity())).toBe(true);
  await databasePassword.locator('xpath=..').getByRole('button', { name: 'Copy', exact: true }).click();
  await expect(databasePassword.locator('xpath=..').getByRole('button', { name: 'Copied' })).toBeVisible();
  const copiedDatabasePassword = await page.evaluate(() => window.__stepanelCopiedText);
  expect(copiedDatabasePassword).toBe(await databasePassword.inputValue());

  const authPassword = dialog.getByLabel('Basic Auth password');
  await dialog.getByRole('button', { name: 'Generate', exact: true }).nth(1).click();
  expect(await authPassword.inputValue()).toHaveLength(24);
  expect(await authPassword.evaluate((input) => input.checkValidity())).toBe(true);
  await authPassword.locator('xpath=..').getByRole('button', { name: 'Copy', exact: true }).click();
  await expect(authPassword.locator('xpath=..').getByRole('button', { name: 'Copied' })).toBeVisible();
  const copiedAuthPassword = await page.evaluate(() => window.__stepanelCopiedText);
  expect(copiedAuthPassword).toBe(await authPassword.inputValue());

  const action = dialog.getByRole('button', { name: 'Create staging copy' });
  await expect(action).toBeDisabled();
  await dialog.getByLabel('Type CREATE staging to confirm').fill('CREATE staging?');
  await expect(action).toBeDisabled();
  await dialog.getByLabel('Type CREATE staging to confirm').fill('CREATE staging');
  await expect(action).toBeEnabled();
  await checkA11y(page);
  await action.click();
  expect(await result).toEqual({ confirmed: true, values: { database_password: copiedDatabasePassword, auth_password: copiedAuthPassword } });
});

test('site backups tab shows a failing restore rehearsal and what it proves', async ({ page }) => {
  // Fixture: one site whose most recent rehearsal failed after an earlier
  // pass. The UI must lead with the failure, not the older success.
  const site = { site: 'e2e-site', routes: [], applications: [], database_count: 0 };
  await page.route('**/api/sites/overview', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [site] }) }));
  await page.route('**/api/sites/overview/e2e-site', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(site) }));
  await page.route('**/api/backups?site=*', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ backups: [] }) }));
  const now = new Date().toISOString();
  await page.route('**/api/sites/recovery/e2e-site', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({
      site: 'e2e-site',
      confidence: 'failing',
      summary: 'The most recent restore rehearsal failed; recovery from this site\'s backups is not proven.',
      reasons: ['Rehearsal of nightly-backup failed: extract verified backup: unexpected EOF'],
      last_backup: { name: 'nightly-backup', created_at: now, verified_at: now, age_seconds: 60, integrity: 'verified', encrypted: true },
      offsite: { state: 'pending' },
      last_rehearsal: { at: now, backup: 'nightly-backup', outcome: 'failed', trigger: 'scheduled', level: 'archive', level_description: 'Backup signature verified, archive decrypted and extracted, files and database dumps recovered. Database import and application start are not yet rehearsed.', duration_ms: 1200, error: 'unexpected EOF' },
      last_passed_rehearsal: { at: now, backup: 'older-backup', outcome: 'passed', trigger: 'manual', level: 'archive', level_description: 'Backup signature verified, archive decrypted and extracted, files and database dumps recovered. Database import and application start are not yet rehearsed.', duration_ms: 77000 },
      measured_recovery_ms: 77000,
      recovery_point_age_seconds: 60,
      encryption_key: 'healthy',
      history: [],
      rehearsal_interval_hours: 24,
      automatic_rehearsals_enabled: true,
      scheduled_backups: true,
    }),
  }));
  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).first().click();
  await expect(page.locator('.overview-stat').filter({ hasText: /^Recovery/ })).toContainText('Failing');
  await page.getByRole('tab', { name: 'Backups' }).click();
  const panel = page.getByRole('region', { name: 'Recovery status' });
  await expect(panel).toContainText('Failing');
  await expect(panel).toContainText('Last successful backup');
  await expect(panel).toContainText('nightly-backup · signed · archive verified · encrypted');
  await expect(panel).toContainText('Can this backup be restored?');
  await expect(panel).toContainText('Not proven — latest restore test failed');
  await expect(panel).toContainText('Proven recovery point');
  await expect(panel).toContainText('older-backup');
  await expect(panel).toContainText('Newest backup nightly-backup is not covered by this proof.');
  await expect(panel).toContainText('Last successful remote restore');
  await expect(panel).toContainText('Not recorded');
  await expect(panel.getByRole('list', { name: 'Recovery findings' })).toContainText('unexpected EOF');
  await expect(panel).toContainText('1m 17s');
  await expect(panel).toContainText('Not yet uploaded');
  await expect(panel).toContainText('Database import and application start are not yet rehearsed');
  await expect(panel).toContainText('at most every 24h');
  const result = await new AxeBuilder({ page }).include('section.recovery-status').analyze();
  expect(result.violations.map((violation) => `${violation.id}: ${violation.help}`)).toEqual([]);
});

test('recovery status shows evidence level, successful test, measured recovery, and offsite restore', async ({ page }) => {
  const now = new Date().toISOString();
  const site = { site: 'e2e-recovered', routes: [], applications: [], database_count: 1 };
  await page.route('**/api/sites/overview', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ sites: [site] }) }));
  await page.route('**/api/sites/overview/e2e-recovered', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(site) }));
  await page.route('**/api/backups?site=*', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ backups: [] }) }));
  await page.route('**/api/sites/recovery/e2e-recovered', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({
      site: site.site,
      confidence: 'verified',
      confidence_level: 'synthetic_transaction_passed',
      summary: 'The backup passed database, application, and synthetic transaction checks.',
      reasons: [],
      last_backup: { name: 'latest-good', created_at: now, verified_at: now, age_seconds: 1, integrity: 'verified', encrypted: true },
      offsite: { state: 'verified', uploaded_at: now, restore_verified_at: now },
      last_rehearsal: { at: now, backup: 'latest-good', outcome: 'passed', trigger: 'scheduled', level: 'application', synthetic_transaction_passed: true, level_description: 'Database and application recovered and passed a synthetic transaction.', duration_ms: 42000 },
      last_passed_rehearsal: { at: now, backup: 'latest-good', outcome: 'passed', trigger: 'scheduled', level: 'application', synthetic_transaction_passed: true, level_description: 'Database and application recovered and passed a synthetic transaction.', duration_ms: 42000 },
      measured_recovery_ms: 42000,
      recovery_point_age_seconds: 1,
      encryption_key: 'healthy',
      checks: [
        { name: 'archive', status: 'pass', detail: 'Manifest and archive verified.', at: now, backup: 'latest-good' },
        { name: 'database', status: 'pass', detail: 'Database imported and checked.', at: now, backup: 'latest-good', duration_ms: 42000 },
        { name: 'application', status: 'pass', detail: 'Application booted and HTTP probe passed.', at: now, backup: 'latest-good', duration_ms: 42000 },
        { name: 'synthetic_transaction', status: 'pass', detail: 'Unique canary write/read passed.', at: now, backup: 'latest-good', duration_ms: 42000 },
        { name: 'offsite_restore', status: 'pass', detail: 'Offsite copy restored.', at: now, backup: 'latest-good' },
      ],
      history: [],
      rehearsal_interval_hours: 24,
      automatic_rehearsals_enabled: true,
      scheduled_backups: true,
    }),
  }));
  await page.reload();
  await page.getByRole('link', { name: 'Sites', exact: true }).click();
  await page.getByRole('button', { name: /Manage site/ }).click();
  await page.getByRole('tab', { name: 'Backups' }).click();
  const panel = page.getByRole('region', { name: 'Recovery status' });
  await expect(panel).toContainText('Yes — application recovery passed');
  await expect(panel).toContainText('Synthetic transaction passed');
  await expect(panel).toContainText('Last successful test');
  await expect(panel).toContainText('42s');
  await expect(panel.getByRole('list', { name: 'Recovery evidence steps' })).toContainText('synthetic transaction');
  await expect(panel.getByRole('list', { name: 'Recovery evidence steps' })).toContainText('offsite restore');
  await expect(panel).toContainText('Proven recovery point');
  await expect(panel).toContainText('latest-good');
  await expect(panel).toContainText('Upload confirmed');
  await expect(panel).toContainText('remote access is not being probed live');
  await expect(panel).toContainText('Last successful remote restore');
  await expect(panel).toContainText('does not by itself prove application health');
});

test('a site creation conflict offers the earlier request or a confirmed new one', async ({ page }) => {
  const keys = [];
  await page.route('**/api/sites', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    const key = route.request().headers()['idempotency-key'];
    keys.push(key);
    // Like the server: every retry with the conflicting key is refused.
    if (key === keys[0]) {
      return route.fulfill({
        status: 409,
        contentType: 'application/json',
        body: JSON.stringify({
          error: 'A request to create this site was already accepted with different details, such as another WordPress password.',
          code: 'idempotency_conflict', job_id: 'job-earlier', site: 'conflict-site', status_url: '/api/jobs/job-earlier',
        }),
      });
    }
    return route.fulfill({ status: 422, contentType: 'application/json', body: JSON.stringify({ error: 'second request reached the server' }) });
  });
  await page.goto('/#sites');
  await page.locator('#siteCreateTemplate').selectOption('php');
  await page.locator('#siteCreateDomain').fill('conflict.example.test');
  await page.locator('#siteCreateName').fill('conflict-site');
  await page.locator('#siteCreateForm button[type="submit"]').click();

  const status = page.locator('#siteCreateStatus');
  await expect(status).toContainText('A request to create conflict-site was already accepted with different details');
  await expect(status.getByRole('link', { name: 'Open the earlier request' })).toHaveAttribute('href', '#jobs');
  // The conflicting key is kept until the operator chooses to start over.
  await page.locator('#siteCreateForm button[type="submit"]').click();
  await expect(status).toContainText('already accepted with different details');
  expect(keys).toHaveLength(2);
  expect(keys[1]).toBe(keys[0]);

  await status.getByRole('button', { name: 'Start a new request' }).click();
  const dialog = page.locator('dialog.confirm-dialog');
  await expect(dialog).toContainText('Start a new request only if that one failed or was cancelled');
  await dialog.getByRole('button', { name: 'Start a new request' }).click();
  await expect(status).toContainText('second request reached the server');
  expect(keys).toHaveLength(3);
  expect(keys[2]).toBeTruthy();
  expect(keys[2]).not.toBe(keys[0]);
});

test('overview shows recovery readiness across every website, not just the first', async ({ page }) => {
  const json = (body) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });
  const sites = ['alpha', 'bravo', 'charlie'].map((site) => ({ site, exists: true, domains: [] }));
  await page.route('**/api/sites/overview*', (route) => route.fulfill(json({ sites })));
  await page.route('**/api/backups/summary*', (route) => route.fulfill(json({
    summaries: [
      { site: 'alpha', backup_count: 2, verification_state: 'verified', last_verified_backup: { verified_at: '2026-12-01T10:00:00Z' } },
      { site: 'bravo', backup_count: 2, verification_state: 'verified', last_verified_backup: { verified_at: '2026-12-02T10:00:00Z' } },
      { site: 'charlie', backup_count: 1, verification_state: 'verified', last_verified_backup: { verified_at: '2026-12-03T10:00:00Z' } },
    ],
  })));
  await page.route('**/api/install/progress', (route) => route.fulfill(json({
    site_count: 3, rehearsed_site_count: 2, application_tested_site_count: 1,
    latest_backup_restore_passed_site_count: 1,
    latest_backup_offsite_restore_passed_site_count: 0,
    recovery_evidence_expired_site_count: 0,
    // The summary endpoint above is intentionally inconsistent. The recovery
    // panel must use this single authoritative per-site snapshot for backup,
    // restore, and freshness evidence instead of combining two samples.
    recovery_sites: [
      { site: 'alpha', latest_backup: 'alpha-new', latest_backup_verified_at: '2026-12-01T10:00:00Z', backup_integrity_state: 'verified', latest_backup_restore_passed: false, latest_backup_offsite_restore_passed: false },
      { site: 'bravo', latest_backup: 'bravo-new', latest_backup_verified_at: '2026-12-02T10:00:00Z', backup_integrity_state: 'verified', latest_backup_restore_passed: true, latest_backup_offsite_restore_passed: false },
      { site: 'charlie', backup_integrity_state: 'no_backups', latest_backup_restore_passed: false, latest_backup_offsite_restore_passed: false },
    ],
  })));
  await page.goto('/');
  const readiness = page.locator('#recoveryReadiness');
  await expect(readiness).toBeVisible();
  await expect(readiness.getByRole('heading', { name: 'Website recovery readiness' })).toBeVisible();
  const facts = readiness.locator('#recoveryReadinessFacts');
  await expect(facts).toContainText('Websites3');
  await expect(facts).toContainText('Latest backup integrity verified2 of 3');
  await expect(facts).toContainText('Latest application restore attempt passed1 of 3');
  await expect(facts).toContainText('Latest backup restore passed1 of 3');
  await expect(readiness.locator('#recoveryReadinessNext')).toContainText('1 latest backup is not integrity verified; 2 latest backups have not passed a full restore test; 3 latest backups have not passed an offsite restore test.');
  await expect(readiness.getByRole('link', { name: 'Open Backups' })).toHaveAttribute('href', '#backups');
  await checkA11y(page);
});
