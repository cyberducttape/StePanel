// Overview and Lifecycle tabs, including the incident assessment.
// Loaded after sites-kit.js, which provides the shared helpers; see sites.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    detail, el, errorState, evidenceLevelLabels, formatBytes, grid, plural,
    recoveryBadge, renderWordPressReadiness, websiteCacheControls,
    wordpressPasswordResetForm, workspaceHash,
  } = shared;

  // A site lifecycle guide that brings the existing migration, deployment,
  // diagnostics, TLS, recovery, staging, and termination workflows together.
  // Every status is based on a named API observation; unavailable evidence is
  // rendered as unknown instead of being treated as a successful check.
  async function renderLifecycleTab(site, panel, ctx) {
    const observe = (promise) => promise.then((value) => ({ value }), (error) => ({ error }));
    const checks = await Promise.all([
      observe(ctx.getJSON(`/api/sites/overview/${encodeURIComponent(site)}`)),
      observe(ctx.getJSON(`/api/sites/diagnostics/${encodeURIComponent(site)}`)),
      ctx.isAdministrator ? observe(ctx.getJSON(`/api/sites/php/${encodeURIComponent(site)}`)) : Promise.resolve({ value: { profiles: [] } }),
      ctx.isAdministrator ? observe(ctx.getJSON(`/api/sites/resources/${encodeURIComponent(site)}`)) : Promise.resolve({ value: { fpm_status: { pools: [] } } }),
      ctx.can('backup:read') ? observe(ctx.getJSON(`/api/sites/recovery/${encodeURIComponent(site)}`)) : Promise.resolve(null),
      observe(ctx.getJSON(`/api/wordpress/status/${encodeURIComponent(site)}`)),
      ctx.isAdministrator ? observe(ctx.getJSON(`/api/deployments?site=${encodeURIComponent(site)}`)) : Promise.resolve({ value: { deployments: [] } }),
    ]);
    const [overviewResult, diagnosticResult, phpResult, resourceResult, recoveryResult, wordpressResult, deploymentResult] = checks;
    const overview = overviewResult.value || {};
    const diagnostics = diagnosticResult.value || {};
    const php = phpResult.value || {};
    const resources = resourceResult.value || {};
    const recovery = recoveryResult?.value || null;
    const wordpress = wordpressResult.value || {};
    const wordpressInspectionUnavailable = Boolean(wordpressResult.error) || wordpress.state === 'unavailable';
    const tls = diagnostics.tls || [];
    const routes = overview.routes || [];
    const apps = overview.applications || [];
    const deployments = (deploymentResult.value?.deployments || []).slice().sort((a, b) => new Date(b.created_at) - new Date(a.created_at));
    // The recovery summary already includes the newest backup's integrity and
    // verification timestamps. Avoid a second backup-directory scan here.
    const latest = recovery?.last_backup || null;
    const fpm = resources.fpm_status || {};
    const profiles = php.profiles || (php.profile ? [php.profile] : []);
    const nav = (tab) => workspaceHash(site, tab);
    const link = (label, href, className = 'quiet-action') => el('a', { className, href }, label);
    const fileManagerLink = () => {
      const anchor = link('Open file manager', '/panel#files');
      anchor.addEventListener('click', () => window.StepanelPanel?.selectFilesSite(site));
      return anchor;
    };
    const statePill = (state, label) => el('span', { className: `lifecycle-state lifecycle-state-${state}`, role: 'status' }, label);
    const wordpressOutput = el('output', { id: 'lifecycleWordPressOutput', className: 'lifecycle-command-output', role: 'status', 'aria-live': 'polite' });
    const wordpressResetForm = wordpress.installed && ctx.can('site:deploy') && wordpress.wp_cli
      ? wordpressPasswordResetForm(site, ctx)
      : null;
    const wordpressResetUnavailable = wordpress.installed && ctx.can('site:deploy') && !wordpress.wp_cli
      ? el('p', { className: 'import-note wordpress-password-reset-unavailable', role: 'status' }, 'WordPress password reset is unavailable because WP-CLI is not installed. Ask your hosting provider to install or repair the managed WordPress tools.')
      : null;
    const step = (number, title, state, stateLabel, description, actions = []) => el('article', { className: `lifecycle-step lifecycle-step-${state}` }, [
      el('div', { className: 'lifecycle-step-marker', 'aria-hidden': 'true' }, String(number)),
      el('div', { className: 'lifecycle-step-content' }, [
        el('div', { className: 'lifecycle-step-heading' }, [el('h3', {}, title), statePill(state, stateLabel)]),
        el('p', {}, description),
        actions.length ? el('div', { className: 'workspace-panel-actions' }, actions) : null,
      ]),
    ]);
    // StePanel has service and WP-CLI checks here, but no universal live HTTP
    // probe for every site's public route. Keep application health explicitly
    // unverified even when a process or wp-config.php is present.
    const applicationState = apps.length || wordpress.installed ? 'attention' : 'unknown';
    const tlsProblem = tls.some((item) => ['expired', 'expiring', 'missing', 'hostname_mismatch', 'failed'].includes(item.status));
    const tlsUnknown = tls.some((item) => item.status === 'unknown') || !tls.length;
    const tlsState = routes.length === 0 ? 'next' : tlsProblem ? 'attention' : tlsUnknown ? 'unknown' : 'done';
    const recoveryState = recovery ? (recovery.confidence === 'high' || recovery.confidence === 'verified' ? 'done' : latest ? 'attention' : 'next') : 'unknown';
    const filesystemStatus = diagnostics.filesystem?.status;
    const databaseInventoryAvailable = diagnostics.database?.available;
    const databaseConnectivityStatus = diagnostics.database_connectivity?.status;
    const applicationDatabaseStatus = diagnostics.application_database_connectivity?.status;
    const siteDataFailed = filesystemStatus === 'failed' || databaseInventoryAvailable === false ||
      databaseConnectivityStatus === 'unavailable' || applicationDatabaseStatus === 'failed';
    const siteDataVerified = filesystemStatus === 'observed' && databaseInventoryAvailable === true &&
      databaseConnectivityStatus === 'connected' && ['connected', 'not_applicable'].includes(applicationDatabaseStatus);
    const siteDataState = diagnosticResult.error ? 'unknown' : siteDataFailed ? 'attention' : siteDataVerified ? 'done' : 'unknown';
    const siteDataLabel = siteDataState === 'attention' ? 'Needs review' : siteDataState === 'done' ? 'Checks passed at sample time' : 'Evidence incomplete';
    const siteDataDetails = [
      diagnostics.filesystem?.detail,
      diagnostics.database?.detail,
      diagnostics.database_connectivity?.detail,
      diagnostics.application_database_connectivity?.detail,
    ].filter(Boolean).join(' ');
    const phpPools = fpm.pools || [];
    const phpIssue = profiles.some((profile) => profile.state === 'pending' || profile.last_error) || phpPools.some((pool) => pool.state !== 'available');
    const recentLogsValue = el('span', {}, ctx.can('logs:read') ? 'Not loaded' : 'Not available to this role');
    const recentLogsDetail = el('small', {}, ctx.can('logs:read')
      ? 'Load a bounded web-server and PHP-FPM error sample when troubleshooting.'
      : 'Your role does not have permission to read site logs.');
    const recentLogsButton = ctx.can('logs:read') ? ctx.button('Load recent errors', async (event) => {
      const trigger = event.currentTarget;
      recentLogsValue.textContent = 'Loading…';
      recentLogsDetail.textContent = 'Reading a bounded sample from web-server and PHP-FPM logs.';
      try {
        const [webResult, phpLogResult] = await Promise.all([
          observe(ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?source=error&lines=40`)),
          observe(ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?source=php-fpm&lines=40`)),
        ]);
        if (webResult.error || phpLogResult.error) {
          recentLogsValue.textContent = 'Log query unavailable';
          recentLogsDetail.textContent = 'One or more log sources could not be read. Check the Logs tab for access and service details.';
          return;
        }
        const logLines = [...(webResult.value.lines || []), ...(phpLogResult.value.lines || [])]
          .map((line) => typeof line === 'string' ? line : (line.message || line.line || JSON.stringify(line)));
        const notableLogs = logLines.filter((line) => /error|critical|fatal|failed|denied|timeout|refused|upstream|database connection|ssl|tls/i.test(line)).slice(-3);
        recentLogsValue.textContent = `${notableLogs.length} notable line(s) in recent sample`;
        recentLogsDetail.textContent = notableLogs.length
          ? notableLogs.map((line) => line.slice(0, 240)).join(' · ')
          : 'No matching error indicators in this bounded sample; this is not proof that requests succeed.';
      } finally {
        if (trigger.isConnected) trigger.textContent = 'Refresh recent errors';
      }
    }) : null;

    if (overviewResult.error) {
      panel.replaceChildren(el('p', { className: 'error-state', role: 'alert' }, `Site workflow is unavailable: ${overviewResult.error.message || 'site overview request failed'}`));
      return;
    }

    // Customer accounts need an actionable hosting checklist. Keep migration,
    // service internals, and release diagnostics in the operator workflow.
    if (!ctx.isAdministrator) {
      const customerApplicationState = wordpressResult.error
        ? 'unknown'
        : wordpress.installed || apps.length ? 'unknown' : 'next';
      const customerApplicationLabel = wordpressResult.error
        ? 'Could not check'
        : wordpress.installed ? 'WordPress installed' : apps.length ? 'Website app found' : 'Add website files';
      const customerApplicationDetail = wordpressResult.error
        ? 'We could not identify your website software just now. Your files are still available from the Files page.'
        : wordpress.installed
          ? 'WordPress is installed. Open your domain to see the page visitors see, or use the Files page to manage your content.'
          : apps.length
            ? 'Your website application is present. Visit your domain to confirm the page looks right.'
            : 'No website application was detected yet. In Files, select this website from the Website list to upload its files, or ask your hosting provider for help getting started.';
      const customerTLSLabel = tlsState === 'done'
        ? 'Certificate looks current'
        : tlsState === 'attention' ? 'Connection needs attention'
          : tlsState === 'next' ? 'Connect a domain when ready' : 'Could not confirm connection';
      const customerTLSDetail = routes.length
        ? tlsState === 'done'
          ? `Your domain${routes.length === 1 ? '' : 's'} ${routes.map((route) => route.domain).join(', ')} ${routes.length === 1 ? 'has' : 'have'} a current certificate. Open the domain to confirm the site loads.`
          : tlsState === 'attention'
            ? 'Your domain’s secure connection needs attention. Check that it points to this server, then contact your hosting provider if the warning continues.'
            : 'The secure connection status is not available right now. Refresh later or contact your hosting provider if visitors see a browser warning.'
        : 'No domain is connected yet. When you are ready, connect one here and point it to this hosting account.';
      const customerRecoveryLabel = !recovery
        ? 'Status unavailable'
        : recoveryState === 'done' ? 'Recovery checked'
          : recoveryState === 'attention' ? 'Backup needs review'
            : recoveryState === 'next' ? 'No backup yet' : 'Status unavailable';
      const latestBackup = recovery?.last_backup;
      const lastPassedRehearsal = recovery?.last_passed_rehearsal;
      const latestBackupPassed = Boolean(latestBackup && lastPassedRehearsal && lastPassedRehearsal.backup === latestBackup.name);
      const customerRestoreEvidence = !latestBackup
        ? 'No restore test has been confirmed.'
        : latestBackupPassed
          ? lastPassedRehearsal.level === 'application'
            ? 'The latest backup passed a test of the restored website.'
            : 'The latest backup contents passed a restore test, but the website itself was not tested.'
          : lastPassedRehearsal
            ? `An earlier backup passed an ${lastPassedRehearsal.level === 'application' ? 'website' : 'archive-level'} restore test, but the latest backup has not been tested.`
            : 'No restore test has been confirmed.';
      const customerRecoveryDetail = recovery
        ? `${latestBackup ? `The latest backup is ${ctx.formatAge(latestBackup.created_at)} old.` : 'There is no backup yet.'} ${customerRestoreEvidence} Backups help recover your site if something goes wrong.`
        : 'We could not check your backup status right now. Refresh later or ask your hosting provider to check it.';
      const customerSteps = [
        step(1, 'Your website', 'done', 'Ready to manage', wordpress.installed
          ? 'Your website is set up in this hosting account. Use the steps below to check its domain, content, and backups.'
          : 'Your hosting account is ready for this website. Add your website files or install an application to publish content.', [
          fileManagerLink(),
        ]),
        step(2, 'Website files and data', siteDataState,
          siteDataState === 'done' ? 'Checks passed' : siteDataState === 'attention' ? 'Needs a closer look' : 'Could not confirm',
          diagnosticResult.error
            ? 'We could not check your website files and database just now. Refresh this page or ask your hosting provider to check again.'
            : siteDataState === 'done'
              ? 'Your website files and database were reachable when checked.'
              : siteDataState === 'attention'
                ? 'One or more website data checks need attention. Contact your hosting provider if your website is not working.'
                : 'We could not confirm all website data checks. This may need a hosting support review.', [
          link('View website status', nav('overview')),
        ]),
        step(3, 'Website software', customerApplicationState, customerApplicationLabel, customerApplicationDetail, [
          fileManagerLink(),
        ]),
        step(4, 'Domain and secure connection', tlsState, customerTLSLabel, customerTLSDetail, [
          link('Manage my domains', nav('domains')),
        ]),
        step(5, 'Backups and recovery', recovery ? recoveryState : 'unknown', customerRecoveryLabel, customerRecoveryDetail, [
          link('View my backups', nav('backups')),
        ]),
      ];

      panel.replaceChildren(
        el('p', { className: 'panel-intro' }, 'Use these checks to manage your website and see when your hosting provider may need to help.'),
        el('div', { className: 'lifecycle-summary' }, [
        el('div', {}, [el('p', { className: 'eyebrow' }, 'Your website'), el('h2', {}, site), el('p', {}, `${routes.length} ${routes.length === 1 ? 'domain' : 'domains'} connected · ${wordpressInspectionUnavailable ? 'WordPress status unavailable' : wordpress.installed ? 'WordPress installed' : 'Website files can be added'}`)]),
          link('Website status', nav('overview'), 'primary-action'),
        ]),
        el('ol', { className: 'lifecycle-steps', 'aria-label': 'Website setup and health checks' }, customerSteps.map((item) => el('li', {}, item))),
        wordpressResetForm,
        wordpressResetUnavailable,
        el('section', { className: 'import-note lifecycle-customer-help' }, [
          el('strong', {}, 'Need help?'),
          el('p', {}, 'If a check needs attention or your website does not look right, contact your hosting provider and include this website name and the message shown here. Never send your password.'),
        ]),
      );
      return;
    }

    const steps = [
      step(1, 'Import or create the site', 'done', 'Site registered', wordpressInspectionUnavailable
        ? 'This site is registered, but WordPress files could not be checked. Ask your hosting provider to inspect the website before changing its application.'
        : wordpress.installed
        ? 'WordPress files are detected. The origin and exact set of imported cPanel components are not inferred from the current site record.'
        : 'This site is registered in StePanel. Import history is not available as a lifecycle status, so confirm the intended files and data before cutover.', [
        ctx.isAdministrator ? link('Open migration center', '/#migrations', 'primary-action') : link('Site setup guidance', '/panel#websites', 'quiet-action'),
        wordpressInspectionUnavailable ? ctx.badge('WordPress check unavailable', 'warn') : wordpress.installed ? ctx.badge('WordPress detected', 'ok') : ctx.badge('WordPress not detected', 'off'),
      ]),
      step(2, 'Validate files, database, and application', siteDataState, siteDataLabel, diagnosticResult.error
        ? 'Site diagnostics did not return. Retry before relying on filesystem or database status.'
        : siteDataDetails || 'Filesystem and database evidence is incomplete. Retry diagnostics before relying on site readiness.', [
        link('Review health and diagnostics', nav('overview')),
        wordpressInspectionUnavailable ? ctx.badge('WordPress check unavailable', 'warn') : ctx.badge(wordpress.installed ? (wordpress.wp_cli ? 'WordPress + WP-CLI' : 'WordPress; WP-CLI missing') : 'No wp-config.php detected', wordpress.installed && wordpress.wp_cli ? 'ok' : 'warn'),
      ]),
      step(3, 'Deploy and verify the application', applicationState, applicationState === 'attention' ? 'Live application check needed' : 'No application detected', apps.length
        ? `${apps.length} managed application(s); latest deployment ${deployments[0] ? `${deployments[0].state} (${ctx.formatAge(deployments[0].created_at)})` : 'not recorded'}. Service state is not an HTTP health check.`
        : wordpressInspectionUnavailable ? 'WordPress status is unavailable. Ask your hosting provider to check file permissions and WP-CLI before making application changes.' : wordpress.installed ? 'WordPress configuration is present. Run WP-CLI status and verify a database-backed page over HTTPS after import or deployment.' : 'No managed application or WordPress configuration was detected. Choose the deployment workflow that matches the site.', [
        link('Deployments and release history', nav('deployments')),
        wordpress.installed && ctx.can('site:deploy') ? ctx.button('Run WordPress status', async (event) => {
          wordpressOutput.textContent = 'Running WP-CLI status as the site identity…';
          try {
            const result = await ctx.postJSON(`/api/wordpress/${encodeURIComponent(site)}`, { action: 'status' });
            wordpressOutput.textContent = result.output || 'WP-CLI completed without status output.';
          } catch (error) { wordpressOutput.textContent = error.message; }
        }) : null,
      ]),
      step(4, 'Secure the domain and troubleshoot HTTPS', tlsState, tlsState === 'done' ? 'TLS metadata looks good' : tlsState === 'attention' ? 'TLS needs attention' : 'TLS not verified', routes.length
        ? tls.map((item) => `${item.domain}: ${String(item.status || 'unknown').replaceAll('_', ' ')}${item.detail ? ` — ${item.detail}` : ''}`).join(' · ') || 'TLS status was not returned for connected routes.'
        : 'No web route is connected. Add the domain and confirm its DNS points to this host.', [
        link('Domains and TLS', nav('domains')),
        el('small', { className: 'lifecycle-guidance' }, ctx.webserver === 'caddy'
          ? 'For Caddy, check A/AAAA records, inbound ports 80/443, route status, and Caddy logs. This panel does not claim a live external TLS handshake.'
          : 'For Apache, confirm DNS and virtual-host routing, then use the certificate workflow. Check certificate hostname/expiry and test HTTPS externally.'),
      ]),
      step(5, 'Create and prove a recovery point', recoveryState, recovery ? `${String(recovery.confidence || 'unknown').replaceAll('_', ' ')} · ${evidenceLevelLabels[recovery.confidence_level] || 'evidence unknown'}` : 'Recovery evidence unavailable', recovery
        ? `${recovery.last_backup ? `Newest backup: ${recovery.last_backup.name} (${ctx.formatAge(recovery.last_backup.created_at)}).` : 'No backup recorded.'} ${recovery.last_passed_rehearsal ? `Latest passing proof: ${recovery.last_passed_rehearsal.level || 'archive'} for ${recovery.last_passed_rehearsal.backup}.` : 'An archive verification alone does not establish that the restored application works.'}`
        : 'Recovery status could not be loaded or this role cannot view it. Do not assume a backup or restore proof exists.', [
        link('Backups, restore rehearsals, and staging clones', nav('backups')),
        recovery ? ctx.badge(evidenceLevelLabels[recovery.confidence_level] || 'Evidence unknown', recovery.confidence === 'verified' ? 'ok' : recovery.confidence === 'failing' || recovery.confidence === 'no_backup' ? 'danger' : 'warn') : null,
        latest?.verified_at ? ctx.badge(`Latest integrity-verified backup ${ctx.formatAge(latest.verified_at)}`, 'ok') : ctx.badge(recoveryResult?.error ? 'Backup and recovery evidence unavailable' : 'No verified backup found', 'warn'),
      ]),
      step(6, 'Clone to staging and promote safely', 'next', 'Optional before cutover', 'Create an isolated clone, validate WordPress and database-backed behavior there, and use the guarded promotion preview when ready. Staging is not a substitute for an independent backup.', [
        link('Open staging and clone actions', nav('backups')),
      ]),
      ...(ctx.isAdministrator ? [step(7, 'Retire the site safely', 'next', 'Destructive action', 'The settings workflow first requests a termination preview, checks prerequisites, and requires an explicit confirmation. Review the final backup and affected resources before queueing retirement.', [link('Review site settings and termination preview', nav('settings'), 'danger')])] : []),
    ];

    const diagnosticCards = [
      el('article', { className: 'lifecycle-diagnostic' }, [el('strong', {}, 'WordPress'), el('span', {}, wordpressInspectionUnavailable ? 'Status unavailable' : wordpress.installed ? `Detected${wordpress.wp_cli ? ' · WP-CLI available' : ' · WP-CLI unavailable'}` : 'Not detected'), el('small', {}, wordpressInspectionUnavailable ? (wordpress.detail || 'WordPress files could not be inspected. Ask your hosting provider to check this website.') : 'Presence check uses wp-config.php; application login and HTTP behavior are not tested.')]),
      el('article', { className: 'lifecycle-diagnostic' }, [el('strong', {}, 'PHP-FPM'), el('span', {}, phpResult.error ? 'Diagnostics unavailable' : profiles.length ? `${profiles.map((profile) => `PHP ${profile.version} ${profile.state || 'configured'}`).join(' · ')}${phpIssue ? ' · attention' : ''}` : 'No PHP profile reported'), el('small', {}, phpPools.length ? phpPools.map((pool) => `${pool.php_version || 'default'}: ${pool.active_processes || 0}/${pool.max_children || '?'} active, queue ${pool.listen_queue || 0}, ${pool.slow_requests || 0} slow request(s)`).join(' · ') : (profiles.find((profile) => profile.last_error)?.last_error || 'Live worker counters unavailable; open Runtime for host-level details.'))]),
      el('article', { className: 'lifecycle-diagnostic' }, [el('strong', {}, 'Recent error logs'), recentLogsValue, recentLogsDetail, recentLogsButton]),
      el('article', { className: 'lifecycle-diagnostic' }, [el('strong', {}, 'Recent deployment'), el('span', {}, deploymentResult.error ? 'History unavailable' : deployments[0] ? `${deployments[0].stage || 'Deployment'} · ${deployments[0].state}` : 'No deployment recorded'), el('small', {}, deployments[0] ? `Updated ${ctx.formatAge(deployments[0].created_at)}. Compare with application and web-server logs.` : 'Use deployment history to publish a release or inspect migration activation.')]),
    ];

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, 'A practical path from import to retirement. Each step links to the existing site workflow; evidence marked unknown has not been verified.'),
      el('div', { className: 'lifecycle-summary' }, [
        el('div', {}, [el('p', { className: 'eyebrow' }, 'Website lifecycle'), el('h2', {}, site), el('p', {}, `${routes.length} domain route(s) · ${apps.length} managed app(s) · ${wordpress.installed ? 'WordPress detected' : 'WordPress not detected'}`)]),
        link('Open full incident overview', nav('overview'), 'primary-action'),
      ]),
      el('ol', { className: 'lifecycle-steps', 'aria-label': 'Website lifecycle steps' }, steps.map((item) => el('li', {}, item))),
      el('section', { className: 'lifecycle-diagnostics', 'aria-labelledby': 'lifecycle-diagnostics-heading' }, [
        el('div', { className: 'section-heading' }, [el('div', {}, [el('p', { className: 'eyebrow' }, 'Practical diagnostics'), el('h2', { id: 'lifecycle-diagnostics-heading' }, 'WordPress, PHP, and logs')]), link('Open PHP diagnostics', nav('runtime'))]),
        el('div', { className: 'lifecycle-diagnostic-grid' }, diagnosticCards),
        ctx.can('logs:read') ? link('Inspect site logs', nav('logs')) : el('p', { className: 'import-note' }, 'Your role does not have permission to read site logs.'),
        wordpressResetForm,
        wordpressResetUnavailable,
        wordpressOutput,
      ]),
      el('p', { className: 'import-note' }, 'A green service state is not equivalent to an application-level restore proof. For a production cutover, require a verified recovery point and validate a database-backed page over the target HTTPS route.'),
    );
  }

  // ---------------------------------------------------------------------
  // Overview tab
  // ---------------------------------------------------------------------

  async function renderOverviewTab(site, panel, ctx) {
    const observe = (promise) => promise.then((value) => ({ ok: true, value }), (error) => ({ ok: false, error }));
    const [overview, deploymentList, usage, php, recoveryResult, resourceResult, activityResult, databaseResult, siteDiagnosticResult, wordpressResult] = await Promise.all([
      ctx.getJSON(`/api/sites/overview/${encodeURIComponent(site)}`),
      observe(ctx.getJSON(`/api/deployments?site=${encodeURIComponent(site)}`)),
      observe(ctx.getJSON(`/api/sites/usage/${encodeURIComponent(site)}`)),
      observe(ctx.getJSON(`/api/sites/php/${encodeURIComponent(site)}`)),
      ctx.can('backup:read') ? observe(ctx.getJSON(`/api/sites/recovery/${encodeURIComponent(site)}`)) : Promise.resolve(null),
      observe(ctx.getJSON(`/api/sites/resources/${encodeURIComponent(site)}`)),
      ctx.isAdministrator ? observe(ctx.getJSON(`/api/audit/events?target=${encodeURIComponent(site)}&limit=8`)) : Promise.resolve(null),
      ctx.isAdministrator ? observe(ctx.getJSON('/api/database/diagnostics')) : Promise.resolve(null),
      observe(ctx.getJSON(`/api/sites/diagnostics/${encodeURIComponent(site)}`)),
      observe(ctx.getJSON(`/api/wordpress/status/${encodeURIComponent(site)}`)),
    ]);

    const routes = overview.routes || [];
    const apps = overview.applications || [];
    const deploymentData = deploymentList.ok ? deploymentList.value : null;
    const usageData = usage.ok ? usage.value : null;
    const phpData = php.ok ? php.value : null;
    const resourceData = resourceResult.ok ? resourceResult.value : null;
    const wordpress = wordpressResult.ok ? wordpressResult.value : null;
    const wordpressInspectionUnavailable = !wordpressResult.ok || wordpress?.state === 'unavailable';
    // Recovery status already carries the newest integrity-verified backup;
    // avoid enumerating up to 500 backup directories for this summary card.
    const backup = recoveryResult && recoveryResult.ok ? recoveryResult.value.last_backup : null;
    const deployments = (deploymentData?.deployments || []).slice().sort((a, b) => new Date(b.created_at) - new Date(a.created_at));
    const lastDeployment = deployments[0];

    const running = apps.some((app) => app.state === 'applied' || app.state === 'running');
    const statusBadge = apps.length === 0
      ? ctx.badge('No application deployed', 'off')
      : running ? ctx.badge('Running', 'ok') : ctx.badge('Needs attention', 'warn');
    const unavailable = (message) => ctx.badge(message, 'warn');
    const phpValue = !php.ok
      ? unavailable('Unavailable')
      : phpData && phpData.configured ? `PHP ${phpData.profile.version}` : 'Not configured';
    const phpNote = !php.ok
      ? 'PHP runtime API unavailable; retry to determine health.'
      : phpData && phpData.configured ? `OPcache ${phpData.profile.opcache ? 'on' : 'off'}` : 'Configure in Runtime';
    const backupValue = !ctx.can('backup:read') || !recoveryResult?.ok
      ? unavailable('Unavailable')
      : backup?.verified_at ? ctx.formatAge(backup.verified_at) : 'None verified';
    const backupNote = !ctx.can('backup:read')
      ? 'Backup evidence is not available to this role.'
      : !recoveryResult?.ok
        ? 'Recovery summary unavailable; retry to determine backup state.'
        : backup ? `${backup.name || 'Latest backup'} integrity verified; application recovery evidence is shown separately.` : 'No verified backup recorded; create one from the Backups tab';
    const deploymentValue = !deploymentList.ok
      ? unavailable('Unavailable')
      : lastDeployment ? `${lastDeployment.stage} · ${lastDeployment.state}` : 'None recorded';
    const deploymentNote = !deploymentList.ok
      ? 'Deployment history unavailable; retry to determine state.'
      : lastDeployment ? ctx.formatAge(lastDeployment.created_at) : 'Use the Deployments tab';
    const usageValue = !usage.ok ? unavailable('Unavailable') : usageData ? ctx.formatBytes(usageData.bytes) : 'Unavailable';
    const usageNote = !usage.ok
      ? 'Usage scan unavailable; retry to determine disk state.'
      : usageData ? `${usageData.files} files${usageData.complete ? '' : ' (partial scan)'}` : 'No usage data reported.';

    const stats = [
      ['Status', statusBadge, apps.length ? plural(apps.length, 'managed application') : 'Site files only, or PHP served directly'],
      ['Domains', routes.length ? routes.map((r) => r.domain).join(', ') : 'No domain connected', plural(routes.length, 'route')],
      ['PHP runtime', phpValue, phpNote],
      ['Last verified backup', backupValue, backupNote],
      ...(recoveryResult ? [[
        'Recovery',
        recoveryResult.ok ? recoveryBadge(recoveryResult.value, ctx) : unavailable('Unavailable'),
        recoveryResult.ok
          ? (recoveryResult.value.last_passed_rehearsal ? `Last proven ${ctx.formatAge(recoveryResult.value.last_passed_rehearsal.at)}` : 'Not yet proven by a rehearsal')
          : 'Recovery status unavailable; retry to determine state.',
      ]] : []),
      ['Last deployment', deploymentValue, deploymentNote],
      ['Disk usage', usageValue, usageNote],
    ];

    const grid = el('div', { className: 'overview-grid' }, stats.map(([label, value, note]) => el('article', { className: 'overview-stat' }, [
      el('span', { className: 'stat-label' }, label),
      value && value.nodeType ? value : el('strong', {}, value),
      note ? el('small', {}, note) : null,
    ])));
    const incidentSignals = {
      overview, phpData, phpAvailable: php.ok, resourceData, resourceAvailable: resourceResult.ok,
      usageData, usageAvailable: usage.ok,
      recovery: recoveryResult && recoveryResult.ok ? recoveryResult.value : null,
      recoveryAvailable: Boolean(recoveryResult && recoveryResult.ok),
      lastDeployment, deployments, webLogResult: null, phpLogResult: null, accessLogResult: null,
      canReadLogs: ctx.can('logs:read'),
      latestChange: activityResult && activityResult.ok ? (activityResult.value.events || [])[0] : null,
      databaseDiagnostics: databaseResult && databaseResult.ok ? databaseResult.value : null,
      databaseDiagnosticsAvailable: databaseResult && databaseResult.ok,
      siteDiagnostics: siteDiagnosticResult && siteDiagnosticResult.ok ? siteDiagnosticResult.value : null,
      siteDiagnosticsAvailable: siteDiagnosticResult && siteDiagnosticResult.ok,
    };
    const incidentMount = el('div', {}, renderIncidentAssessment(incidentSignals));
    const incidentLogStatus = el('span', { role: 'status', 'aria-live': 'polite' }, ctx.can('logs:read')
      ? 'Recent logs have not been sampled.'
      : 'Recent logs are not available to this role.');
    const incidentLogButton = ctx.can('logs:read') ? ctx.button('Load recent log evidence', async (event) => {
      const trigger = event.currentTarget;
      trigger.disabled = true;
      trigger.textContent = 'Loading recent logs…';
      incidentLogStatus.textContent = 'Reading bounded web-server, PHP-FPM, and access-log samples…';
      try {
        const [webLogResult, phpLogResult, accessLogResult] = await Promise.all([
          observe(ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?source=error&lines=100`)),
          observe(ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?source=php-fpm&lines=100`)),
          observe(ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?source=access&lines=100`)),
        ]);
        Object.assign(incidentSignals, { webLogResult, phpLogResult, accessLogResult });
        incidentMount.replaceChildren(renderIncidentAssessment(incidentSignals));
        incidentLogStatus.textContent = webLogResult.ok && phpLogResult.ok && accessLogResult.ok
          ? 'Recent log samples loaded. Their timestamps are shown with the evidence.'
          : 'One or more log samples could not be read. The incident view marks those sources unavailable.';
      } finally {
        if (trigger.isConnected) {
          trigger.disabled = false;
          trigger.textContent = 'Refresh recent log evidence';
        }
      }
    }) : null;
    const incidentSection = el('div', {}, [incidentMount, incidentLogButton, incidentLogStatus]);

    let wordpressRouteGuidance = null;
    if (wordpress?.installed) {
      let canonical;
      let installationURL;
      let route;
      let installationHostMatches = false;
      try {
        canonical = new URL(wordpress.canonical_url);
        installationURL = new URL(wordpress.site_url);
        if (canonical.protocol === 'https:' && installationURL.protocol === 'https:' &&
            !canonical.username && !canonical.password && !installationURL.username && !installationURL.password &&
            canonical.hostname.toLowerCase() === installationURL.hostname.toLowerCase()) {
          installationHostMatches = true;
          route = routes.find((item) => typeof item.domain === 'string' && item.domain.toLowerCase() === canonical.hostname.toLowerCase());
        }
      } catch (_) { /* Only a valid canonical HTTPS URL can be considered. */ }
      if (route && canonical) {
        // One server-side readiness verdict, derived from a single DNS and
        // certificate observation, drives the card; it is never rebuilt here
        // from separately collected snapshots.
        const adminURL = new URL('wp-admin/', `${installationURL.href.replace(/\/$/, '')}/`);
        const appDatabase = siteDiagnosticResult && siteDiagnosticResult.ok
          ? (siteDiagnosticResult.value.application_database_connectivity || null)
          : null;
        wordpressRouteGuidance = el('section', { className: 'wordpress-readiness', 'aria-label': 'WordPress website readiness' });
        await renderWordPressReadiness(wordpressRouteGuidance, { site, ctx, domain: route.domain, adminURL, appDatabase });
      } else {
        const detail = !wordpress.canonical_url
          ? 'StePanel could not read WordPress’s canonical home address. Ask your hosting provider to check WP-CLI and the WordPress site URL.'
          : !wordpress.site_url
            ? 'StePanel could not read WordPress’s installation address (siteurl). Ask your hosting provider to check WP-CLI and the WordPress installation settings.'
            : canonical && installationURL && !installationHostMatches
              ? 'WordPress’s home address and installation address use different hostnames or an unsupported URL. Ask your hosting provider to check both WordPress URL settings before using an administrator link.'
              : 'WordPress is installed, but its canonical domain is not connected to this website. Connect that domain before opening WordPress Admin.';
        wordpressRouteGuidance = el('div', { className: 'import-note wordpress-admin-guidance', role: 'status' }, [
          el('p', {}, detail),
          el('a', { href: workspaceHash(site, 'domains'), className: 'quiet-action' }, 'Review DNS and TLS'),
        ]);
      }
    }
    const wordpressQuickActions = wordpressResult.ok && wordpress?.installed
      ? el('section', { className: 'wordpress-quick-actions', 'aria-label': 'WordPress access and password recovery' }, [
        wordpressRouteGuidance,
        ctx.can('site:deploy') && wordpress.wp_cli
          ? wordpressPasswordResetForm(site, ctx)
          : ctx.can('site:deploy') && !wordpress.wp_cli
            ? el('p', { className: 'import-note wordpress-password-reset-unavailable', role: 'status' }, 'Password reset is unavailable because WP-CLI is not installed. Ask your hosting provider to install or repair the managed WordPress tools.')
            : null,
      ])
      : wordpressResult.ok && wordpress && !wordpressInspectionUnavailable && !wordpress.installed
        ? null
        : el('p', { className: 'import-note wordpress-status-unavailable', role: 'status' }, wordpress?.detail || 'WordPress files could not be inspected. Refresh the page or ask your hosting provider to check this website.');

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, 'A quick read on whether this site is healthy: what is deployed, when it last backed up, and what changed most recently.'),
      el('div', { className: 'workspace-panel-actions' }, [el('a', { className: 'primary-action', href: workspaceHash(site, 'journey') }, 'Open guided site workflow')]),
      wordpressQuickActions,
      grid,
      ctx.isAdministrator ? null : websiteCacheControls(site, routes, ctx),
      incidentSection,
    );

    if (ctx.isAdministrator) {
      if (activityResult && activityResult.ok) {
        const events = activityResult.value.events || [];
        panel.append(
          el('h4', {}, 'Recent activity'),
          events.length
            ? el('ul', { className: 'resource-list' }, events.map((event) => el('li', { className: 'resource-list-item' }, [
              el('div', { className: 'item-meta' }, [el('strong', {}, event.action), el('small', {}, event.detail || '')]),
              el('small', {}, new Date(event.time).toLocaleString()),
            ])))
            : el('p', { className: 'empty-state' }, 'No recorded activity yet.'),
        );
      } else {
        panel.append(el('h4', {}, 'Recent activity'), errorState('Audit trail', activityResult && activityResult.error));
      }
    }
  }

  function renderIncidentAssessment(signals) {
    const findings = [];
    const add = (level, title, evidence, next) => findings.push({ level, title, evidence, next });
    const safeExcerpt = (line) => String(line)
      .replace(/((?:password|passwd|token|secret|api[_-]?key)\s*[=:]\s*)[^\s&,;]+/ig, '$1[redacted]')
      .replace(/(authorization\s*[=:]\s*)[^,;]+/ig, '$1[redacted]')
      .slice(0, 260);
    const { overview, phpData, phpAvailable, resourceData, resourceAvailable, usageData, usageAvailable, recovery, recoveryAvailable, lastDeployment, deployments = [], webLogResult, phpLogResult, accessLogResult, canReadLogs, latestChange, databaseDiagnostics, databaseDiagnosticsAvailable, siteDiagnostics, siteDiagnosticsAvailable } = signals;
    const accessLines = accessLogResult && accessLogResult.ok ? (accessLogResult.value.lines || []) : [];
    const http503 = accessLines.filter((line) => /"[^\"]+"\s+503(?:\s|$)/.test(line));
    const applications = overview.applications || [];
    const unhealthy = applications.filter((app) => !['applied', 'running'].includes(String(app.state || '').toLowerCase()));
    if (unhealthy.length) add('critical', 'Application is not reported as running', unhealthy.map((app) => `${app.domain}: ${app.state || 'unknown state'}`).join('; '), 'Review the deployment history and application logs before retrying activation.');
    if (phpAvailable && phpData && phpData.configured && phpData.profile && (phpData.profile.state === 'pending' || phpData.profile.last_error)) {
      add('warning', 'PHP runtime changes need attention', phpData.profile.last_error || `Runtime profile is ${phpData.profile.state}.`, 'Open Runtime and reconcile the pending PHP-FPM configuration.');
    } else if (!phpAvailable) {
      add('unknown', 'PHP runtime state is unavailable', 'The site PHP profile endpoint did not return a usable result.', 'Retry the site overview and inspect the Runtime tab if this persists.');
    }
    if (resourceAvailable && resourceData) {
      const profile = resourceData.profile || {};
      const observed = resourceData.observed || {};
      if (resourceData.configured === false || profile.state === 'pending' || profile.filesystem_quota_state === 'apply-pending' || profile.filesystem_quota_state === 'clear-pending' || observed.state === 'failed' || observed.state === 'unavailable') {
        add('warning', 'Resource enforcement needs verification', `Desired profile: ${profile.state || 'not configured'}; observed unit: ${observed.state || 'unknown'}; quota: ${profile.filesystem_quota_state || 'unknown'}.`, 'Review the resource profile and host quota state before increasing workload.');
      }
      if (usageAvailable && usageData && Number.isFinite(Number(profile.disk_mb)) && Number(profile.disk_mb) > 0) {
        const limit = Number(profile.disk_mb) * 1024 * 1024;
        if (usageData.bytes >= limit * 0.9) add('warning', 'Site is near its configured disk allowance', `${formatBytes(usageData.bytes)} of ${formatBytes(limit)} in regular-file content (${Math.min(100, Math.round(usageData.bytes / limit * 100))}%).`, 'Review old releases, uploads, and backup policy before the site reaches its configured limit. Do not raise the limit until host free space and inode headroom are checked.');
        if (profile.filesystem_quota_state !== 'enforced') add('unknown', 'Disk quota enforcement is not confirmed', `Configured allowance is ${formatBytes(limit)}, but quota state is ${profile.filesystem_quota_state || 'unknown'}.`, 'Ask an administrator to verify the filesystem quota from the host; measured tree size alone does not prove enforcement.');
      }
      if (usageAvailable && usageData && usageData.quota) {
        const quota = usageData.quota;
        const byteHeadroom = Number.isFinite(Number(quota.estimated_remaining_bytes)) ? `${formatBytes(Number(quota.tree_bytes || 0))} used; up to ${formatBytes(Number(quota.estimated_remaining_bytes))} estimated bytes remain.` : 'Byte headroom is unknown.';
        const inodeHeadroom = Number.isFinite(Number(quota.estimated_remaining_inodes)) ? ` ${Number(quota.tree_inodes || 0).toLocaleString()} inodes measured; up to ${Number(quota.estimated_remaining_inodes).toLocaleString()} estimated account inodes remain.` : '';
        const quotaPressure = [];
        const byteLimit = Number(quota.limit_bytes);
        const treeBytes = Number(quota.tree_bytes);
        if (Number.isFinite(byteLimit) && byteLimit > 0 && Number.isFinite(treeBytes)) {
          const ratio = treeBytes / byteLimit;
          const usedPercent = Math.round(ratio * 100);
          if (ratio >= 0.9) quotaPressure.push({ label: 'storage', used: treeBytes, limit: byteLimit, percent: usedPercent, ratio });
        }
        const inodeLimit = Number(quota.inode_limit);
        const treeInodes = Number(quota.tree_inodes);
        if (Number.isFinite(inodeLimit) && inodeLimit > 0 && Number.isFinite(treeInodes)) {
          const ratio = treeInodes / inodeLimit;
          const usedPercent = Math.round(ratio * 100);
          if (ratio >= 0.9) quotaPressure.push({ label: 'inode', used: treeInodes, limit: inodeLimit, percent: usedPercent, ratio });
        }
        quotaPressure.forEach((item) => add(item.ratio >= 1 ? 'critical' : 'warning', `Site tree is ${item.ratio >= 1 ? 'at or above' : 'near'} its configured ${item.label} allowance`, `${item.label === 'storage' ? formatBytes(item.used) : item.used.toLocaleString()} of ${item.label === 'storage' ? formatBytes(item.limit) : item.limit.toLocaleString()} (${item.percent}%) measured in this site's tree. ${quota.enforced ? 'Account quota is marked enforced.' : 'Quota enforcement is not confirmed.'} ${quota.scope_note || ''}`, 'Review site files and other content owned by the hosting account, then verify kernel quota usage. The site-tree measurement is a lower bound on account usage; do not delete customer data automatically.'));
        if (Number.isFinite(Number(quota.estimated_remaining_bytes)) || inodeHeadroom) add('guidance', 'Measured filesystem usage and quota estimate', `${byteHeadroom}${inodeHeadroom} ${quota.enforced ? 'Kernel quota is marked enforced.' : 'Kernel enforcement is not confirmed.'} ${quota.scope_note || ''}`, 'Treat byte and inode headroom as upper bounds because other content owned by the hosting account can consume the same quota. Verify kernel quota usage before capacity changes.');
      }
      for (const key of ['Memory', 'Tasks']) {
        const current = Number(observed[`${key}Current`]);
        const maximum = Number(observed[`${key}Max`]);
        if (Number.isFinite(current) && Number.isFinite(maximum) && maximum > 0) {
          const ratio = current / maximum;
          if (ratio >= 0.9) add(ratio >= 1 ? 'critical' : 'warning', `Site ${key.toLowerCase()} limit ${ratio >= 1 ? 'reached' : 'near capacity'}`, `${key === 'Memory' ? formatBytes(current) : current.toLocaleString()} of ${key === 'Memory' ? formatBytes(maximum) : maximum.toLocaleString()} (${Math.min(100, Math.round(ratio * 100))}%) observed in the site systemd cgroup.`, "Review the site's measured workload and account plan. Check host headroom before changing an enforced limit.");
        }
      }
      const fpm = resourceData.fpm_status || {};
      const pools = Array.isArray(fpm.pools) ? fpm.pools : [];
      const fpmSample = fpm.collected_at ? ` Sampled ${new Date(fpm.collected_at).toLocaleString()}.` : ' Sample time was not supplied.';
      const livePools = pools.filter((pool) => pool.state === 'available');
      if (!fpm.available || livePools.length === 0) {
        add('unknown', 'Live PHP-FPM pool status is unavailable', fpm.detail || 'No current pool counters were returned.', 'Check the PHP-FPM service, managed pool configuration, and root-broker status probe.');
      } else {
        const saturated = livePools.filter((pool) => pool.saturated);
        if (saturated.length) {
          add('critical', 'PHP-FPM pool is currently saturated', saturated.map((pool) => `PHP ${pool.php_version || 'default'}: ${pool.active_processes}/${pool.max_children} active, queue ${pool.listen_queue}${Number(pool.slow_requests) ? `, ${pool.slow_requests} slow request(s)` : ''}`).join('; ') + fpmSample, 'Review slow requests and workload, then adjust the pool only after checking host memory headroom.');
        }
        const atCapacity = livePools.filter((pool) => pool.at_capacity && !pool.saturated);
        if (atCapacity.length) {
          add('warning', 'PHP-FPM pool is at its worker limit', atCapacity.map((pool) => `PHP ${pool.php_version || 'default'}: ${pool.active_processes}/${pool.max_children} active with no queued requests at the sample time.`).join('; ') + fpmSample, 'Check nearby samples and request latency; reaching the worker limit alone does not prove requests are waiting.');
        }
        const historical = livePools.filter((pool) => Number(pool.max_children_reached) > 0);
        if (historical.length) {
          add('warning', 'PHP-FPM has reached its worker limit since pool start', historical.map((pool) => `PHP ${pool.php_version || 'default'}: ${pool.max_children_reached} limit event(s), ${pool.slow_requests || 0} slow request(s)`).join('; '), 'This counter is historical, not proof of current saturation. Correlate it with traffic and recent changes.');
        }
        if (fpm.warnings && fpm.warnings.length) {
          add('unknown', 'Some PHP-FPM pools could not be sampled', fpm.warnings.join('; '), 'Check the affected PHP-FPM pool and socket before drawing conclusions from the available versions.');
        }
        (Array.isArray(fpm.performance_guidance) ? fpm.performance_guidance : []).forEach((guidance) => {
          add('guidance', guidance.title,
            `${guidance.php_version ? `PHP ${guidance.php_version} · ` : ''}${guidance.evidence} ${guidance.recommendation}`,
            guidance.operator_approval_needed ? 'Review the evidence and approve any PHP worker change separately. StePanel has not changed the pool.' : 'No configuration change was applied.');
        });
        livePools.filter((pool) => pool.worker_memory).forEach((pool) => {
          const memory = pool.worker_memory;
          const maxObservedProjection = Number(memory.projected_max_rss_at_max_children_bytes)
            || Number(memory.max_rss_bytes || 0) * Number(pool.max_children || 0);
          add('guidance', `Measured PHP-FPM memory · PHP ${pool.php_version || 'default'}`,
            `${memory.sampled_workers} workers sampled: mean ${formatBytes(memory.mean_rss_bytes)}, P95 ${formatBytes(memory.p95_rss_bytes)}, maximum ${formatBytes(memory.max_rss_bytes)}. At max_children ${pool.max_children}, estimated pool RSS is ${formatBytes(memory.projected_rss_at_max_children_bytes)} at P95 and ${formatBytes(maxObservedProjection)} using the largest observed worker; one more worker adds about ${formatBytes(memory.one_additional_worker_bytes)} at sampled P95. ${memory.estimate || ''}`,
            `${memory.estimated_worker_ceiling ? `A conservative planning ceiling is about ${memory.estimated_worker_ceiling} workers using current host headroom; ${memory.worker_ceiling_basis || ''} ` : ''}Compare multiple peak-period samples before adjusting PHP workers. RSS includes shared pages and is not an enforced per-site memory limit.`);
        });
      }
    } else if (!resourceAvailable) {
      add('unknown', 'Resource enforcement could not be inspected', 'The site resource status endpoint was unavailable.', 'Check the host broker and resource reconciliation status.');
    }
    if (lastDeployment && ['failed', 'dead-letter'].includes(String(lastDeployment.state || '').toLowerCase())) {
      add('warning', 'Most recent deployment failed', `${lastDeployment.stage || 'Deployment'} · ${lastDeployment.state}`, 'Open deployment history and inspect the associated durable job before retrying.');
    }
    if (siteDiagnosticsAvailable && siteDiagnostics) {
      for (const storage of (siteDiagnostics.host_storage || [])) {
        if (storage.status === 'pressure') {
          const bytePercent = Number(storage.total_bytes) > 0 ? Math.floor(Number(storage.available_bytes) / Number(storage.total_bytes) * 100) : null;
          const inodePercent = Number(storage.total_inodes) > 0 ? Math.floor(Number(storage.available_inodes) / Number(storage.total_inodes) * 100) : null;
          const reasons = Array.isArray(storage.pressure_reasons) ? storage.pressure_reasons : [];
          const constrained = reasons.length ? reasons.join(' and ') : 'free bytes or inodes below 10%';
          add('critical', `${storage.label || 'Host filesystem'} is under capacity pressure`, `${constrained}. ${formatBytes(storage.available_bytes)} of ${formatBytes(storage.total_bytes)} bytes available${bytePercent === null ? '' : ` (${bytePercent}%)`}; ${(Number(storage.available_inodes) || 0).toLocaleString()} of ${(Number(storage.total_inodes) || 0).toLocaleString()} inodes available${inodePercent === null ? '' : ` (${inodePercent}%)`}. Sampled ${storage.collected_at ? new Date(storage.collected_at).toLocaleString() : 'at an unknown time'}. ${storage.detail || ''}`, 'Free or expand the affected filesystem using the host runbook. Check both bytes and inodes before starting restores or deployments.');
        }
        else if (storage.status === 'unknown') add('unknown', `${storage.label || 'Host filesystem'} capacity not measured`, storage.detail || 'The filesystem capacity probe did not return measurements.', 'Check the configured storage path and panel permissions; do not infer capacity from site tree size.');
      }
      const siteDB = siteDiagnostics.database || {};
      if (!siteDB.available) {
        add('warning', 'Site database inventory could not be verified', siteDB.detail || 'The managed database probe did not complete.', 'Check the database service and helper status. After the engine is healthy, verify the application credentials with a read-only application health check.');
      } else if (!(siteDB.databases || []).length) {
        add('warning', 'No managed database is assigned to this site', `The ${siteDB.engine || 'database'} engine responded, but its inventory contains no database owned by this site.`, 'If this application needs a database, verify its intended database ownership and import state before changing wp-config.php.');
      }
      const dbConnection = siteDiagnostics.database_connectivity || {};
      if (dbConnection.status === 'unavailable') add('critical', 'Database engine connectivity probe failed', `${dbConnection.engine || 'Database'} diagnostic query did not complete${dbConnection.failure_code ? ` (${dbConnection.failure_code})` : ''}. ${dbConnection.detail || ''} Probe time: ${dbConnection.collected_at ? new Date(dbConnection.collected_at).toLocaleString() : 'unknown'}.`, "Check the diagnosed service, authentication, socket, or helper condition. This host probe does not test the site's own credentials.");
      else if (dbConnection.status === 'connected') add('guidance', 'Database engine connectivity verified', `${dbConnection.engine || 'Database'} answered the restricted host diagnostic query at ${dbConnection.collected_at ? new Date(dbConnection.collected_at).toLocaleString() : 'an unknown time'}. Application credentials and query latency are not established.`, 'If the application reports connection errors, validate its protected credential configuration and inspect database logs.');
      const appDB = siteDiagnostics.application_database_connectivity || {};
      if (appDB.status === 'failed') add('critical', 'WordPress database connection failed', `${appDB.detail || 'WP-CLI db check failed with the site-configured credentials.'} Probe time: ${appDB.collected_at ? new Date(appDB.collected_at).toLocaleString() : 'unknown'}.`, 'Verify the database host and managed username/password, confirm the target database exists, and rerun the read-only WordPress database check after correcting the cause.');
      else if (appDB.status === 'unknown') add('unknown', 'WordPress database connection not verified', `${appDB.detail || 'The application database probe did not complete.'} Probe time: ${appDB.collected_at ? new Date(appDB.collected_at).toLocaleString() : 'unknown'}.`, 'Check that WP-CLI and the site identity are available; retry diagnostics. This result is not evidence that application credentials work.');
      else if (appDB.status === 'connected') add('guidance', 'WordPress database connection verified', `${appDB.detail || 'WP-CLI db check succeeded.'} Probe time: ${appDB.collected_at ? new Date(appDB.collected_at).toLocaleString() : 'unknown'}.`, 'This confirms the configured credential path at the sample time; it does not measure ongoing database latency or application HTTP health.');
      const schedule = siteDiagnostics.backup_schedule || {};
      if (schedule.enabled) {
        const expectedMs = Number(schedule.interval_minutes) * 2 * 60 * 1000;
        const parsedSuccess = schedule.last_success ? new Date(schedule.last_success) : null;
        const lastSuccess = parsedSuccess && Number.isFinite(parsedSuccess.getTime()) ? parsedSuccess : null;
        const ageMs = lastSuccess ? Date.now() - lastSuccess.getTime() : Infinity;
        const lastRun = schedule.last_run ? new Date(schedule.last_run) : null;
        const nextRun = schedule.next_run ? new Date(schedule.next_run) : null;
        const hasValidLastRun = lastRun && Number.isFinite(lastRun.getTime());
        const hasValidNextRun = nextRun && Number.isFinite(nextRun.getTime());
        // A newly created schedule has no recovery point yet, but must not be
        // called stale before its first run is due. Once attempted, allow two
        // intervals for a slow backup/retry to finish before raising staleness.
        const noSuccessOverdue = !lastSuccess && (
          (hasValidLastRun && Date.now() - lastRun.getTime() > expectedMs)
          || (!hasValidLastRun && hasValidNextRun && Date.now() - nextRun.getTime() > expectedMs)
        );
        if (Number(schedule.consecutive_failures) > 0) add('warning', 'Scheduled backups are failing', `${schedule.consecutive_failures} consecutive failure(s); last attempt ${schedule.last_run ? new Date(schedule.last_run).toLocaleString() : 'time not recorded'}; latest success ${lastSuccess ? lastSuccess.toLocaleString() : 'none recorded'}. ${schedule.has_error_detail ? 'Failure detail is retained in the authorized backup job history.' : 'No failure detail was retained.'}`, 'Inspect the latest backup job and destination capacity/connectivity, then confirm a successful backup and restore rehearsal.');
        if (expectedMs > 0 && ((lastSuccess && ageMs > expectedMs) || noSuccessOverdue)) add('critical', 'Scheduled backup recovery point is stale', `Schedule interval ${schedule.interval_minutes} minutes; last successful backup ${lastSuccess ? `${Math.floor(ageMs / 3600000)} hours ago (${lastSuccess.toLocaleString()})` : 'has never succeeded'}${!lastSuccess && hasValidLastRun ? `; last attempt ${lastRun.toLocaleString()}` : ''}${!lastSuccess && hasValidNextRun ? `; next scheduled run ${nextRun.toLocaleString()}` : ''}. Stale threshold is twice the configured interval.`, 'Resolve the backup failure, produce a new verified backup, and run a restore rehearsal before treating this site as recoverable.');
      }
      if (recoveryAvailable && recovery) {
        const confidence = String(recovery.confidence || 'unknown').toLowerCase();
        const reasons = Array.isArray(recovery.reasons) ? recovery.reasons.map(safeExcerpt).filter(Boolean) : [];
        const reasonEvidence = reasons.length ? ` Evidence: ${reasons.join(' ')}` : '';
        const lastAttempt = recovery.last_rehearsal;
        if (confidence === 'failing') {
          add('critical', 'Latest restore rehearsal failed', `${recovery.summary || 'Recovery was not proven.'}${lastAttempt ? ` Backup ${lastAttempt.backup || 'unknown'}; outcome ${lastAttempt.outcome || 'failed'} at ${lastAttempt.at ? new Date(lastAttempt.at).toLocaleString() : 'an unknown time'}.` : ''}${reasonEvidence}`, 'Open the latest rehearsal record, correct its reported failure, then rerun the restore rehearsal and confirm the application-level proof result.');
        } else if (confidence === 'degraded') {
          add('warning', 'Recovery evidence has degraded', `${recovery.summary || 'Previously verified recovery evidence no longer meets the current policy.'}${reasonEvidence}`, 'Review the recovery checks and reasons, produce a fresh verified backup if it is stale, and rerun a rehearsal when the proof is outdated.');
        } else if (confidence === 'unverified') {
          add('warning', 'Application recovery is not proven', `${recovery.summary || 'No successful restore rehearsal is recorded.'}${recovery.last_backup ? ` Latest backup ${recovery.last_backup.name || 'unnamed'} was created ${recovery.last_backup.created_at ? new Date(recovery.last_backup.created_at).toLocaleString() : 'at an unknown time'}.` : ' No verified backup is recorded.'}${reasonEvidence}`, 'Run a restore rehearsal in disposable infrastructure and require database and application HTTP checks before relying on this recovery point.');
        } else if (confidence === 'no_backup') {
          add('critical', 'No verified recovery point is available', `${recovery.summary || 'The recovery status reports no usable backup.'}${reasonEvidence}`, 'Create and verify a backup, then run a restore rehearsal before making further destructive changes.');
        }
        if (!schedule.enabled) {
          const backupEvidence = recovery.last_backup
            ? `Latest recorded backup ${recovery.last_backup.name || 'unnamed'} was created ${recovery.last_backup.created_at ? new Date(recovery.last_backup.created_at).toLocaleString() : 'at an unknown time'}.`
            : 'No verified backup timestamp is available.';
          add('unknown', 'Backup freshness policy is not configured', `${backupEvidence} No enabled recurring backup schedule supplies a freshness threshold, so this snapshot cannot classify the recovery point as current or stale.`, 'Set a backup schedule that matches the required recovery point objective, or document and monitor the manual backup cadence.');
        }
      }
      if (recoveryAvailable && recovery && recovery.last_backup && recovery.last_backup.created_at && recovery.last_backup.verified_at) {
        add('guidance', 'Latest backup integrity evidence', `Backup ${recovery.last_backup.name || 'unnamed'} created ${new Date(recovery.last_backup.created_at).toLocaleString()}; verified ${new Date(recovery.last_backup.verified_at).toLocaleString()}.`, 'A verified archive does not by itself prove that the application can be restored; review the latest rehearsal result.');
      }
      const filesystem = siteDiagnostics.filesystem || {};
      if (filesystem.status === 'failed') add('critical', 'Site document root is unavailable', filesystem.detail, 'Restore the document root from a verified recovery point or correct its path through the managed site workflow. Do not run recursive chown as a first response.');
      else if (filesystem.status === 'observed') add('guidance', 'Filesystem permission evidence', `Document-root mode ${filesystem.mode}; owner UID ${filesystem.owner_uid ?? 'unknown'}, GID ${filesystem.owner_gid ?? 'unknown'}. ${filesystem.detail || ''}`, 'If logs show permission denied, compare these values with the configured web/PHP service identity and parent-directory traversal. Use the site permission repair workflow rather than broad recursive permission changes.');
      for (const cert of (siteDiagnostics.tls || [])) {
        if (cert.renewal === 'failed' || cert.renewal === 'dead-letter') add('critical', `Certificate renewal failed for ${cert.domain}`, `${cert.renewal_evidence || 'A certificate job failed.'}${cert.renewal_job_id ? ` Job: ${cert.renewal_job_id}.` : ''} Started ${cert.renewal_at ? new Date(cert.renewal_at).toLocaleString() : 'at an unknown time'}.`, 'Open the identified certificate job for its diagnostic output. Check DNS validation, port 80/443 reachability, and web-server configuration before retrying.');
        else if (cert.renewal === 'unknown') add('unknown', `Certificate renewal history unavailable for ${cert.domain}`, cert.renewal_evidence || 'The durable certificate job history could not be checked.', 'Check control-plane database health and retry diagnostics; do not interpret missing job evidence as a successful renewal.');
        if (['expired', 'expiring', 'missing', 'hostname_mismatch', 'failed'].includes(cert.status)) {
          add(cert.status === 'expired' || cert.status === 'hostname_mismatch' ? 'critical' : 'warning', `TLS ${cert.status.replace('_', ' ')} for ${cert.domain}`, `${cert.detail || ''}${cert.not_after ? ` Expires ${new Date(cert.not_after).toLocaleString()}.` : ''}`, 'Confirm DNS points to this host and the route is applied, then use the certificate workflow to renew or issue the certificate. Avoid deleting certificate files manually.');
        } else if (cert.status === 'unknown') add('unknown', `TLS status not verified for ${cert.domain}`, cert.detail || 'Certificate status is unavailable.', 'Check the live site over HTTPS from an external probe; this panel does not claim a successful handshake from local certificate metadata.');
      }
    } else {
      add('unknown', 'Site-specific host diagnostics are unavailable', 'Database ownership, document-root metadata, and certificate evidence could not be collected.', 'Check the panel service and managed database helper, then refresh this snapshot.');
    }
    if (databaseDiagnosticsAvailable && databaseDiagnostics && databaseDiagnostics.available) {
      const values = databaseDiagnostics.values || {};
      if (Number(values.blocked_sessions) > 0 || Number(values.long_transactions) > 0) {
        add('warning', 'Database contention is present on this host', `${values.blocked_sessions || 0} blocked session(s); ${values.long_transactions || 0} transaction(s) older than five minutes. This is host-wide evidence, not attribution to this site.`, 'Review database sessions and correlate their database names and start times with this site’s traffic.');
      }
    } else if (databaseDiagnosticsAvailable === false) {
      add('unknown', 'Database diagnostics are unavailable', 'The host database diagnostic probe did not return usable measurements.', 'Check database service health and its restricted diagnostic helper.');
    }
    const excerpts = [];
    const inspectLog = (result, label, saturation) => {
      if (!canReadLogs || result === null) return;
      if (!result || !result.ok) {
        add('unknown', `${label} log signal unavailable`, 'The bounded recent-log request did not complete.', 'Open Logs to inspect availability and retry.');
        return;
      }
      const lines = result.value.lines || [];
      const pattern = /\b(error|critical|crit|fatal|emerg|failed|denied|no space|timed? ?out|refused|unavailable|upstream|database connection|certificate|ssl|tls)\b|max_children|reached pm\.max_children|listen queue/i;
      const matches = lines.filter((line) => pattern.test(line));
      if (matches.length) {
        const evidence = matches.slice(-4).map(safeExcerpt);
        excerpts.push({ label, lines: evidence });
        const joined = matches.join('\n').toLowerCase();
        const pressure = saturation && /max_children|listen queue/.test(joined);
        let next = 'Compare the log timestamps with the latest configuration change and request failures; inspect the full bounded log tail before applying a change.';
        if (/no space|disk quota|quota exceeded|inode/.test(joined)) next = 'Check filesystem free bytes, inodes, and this site’s enforced quota. Free or archive known data safely; do not delete files based only on log messages.';
        else if (/permission denied|access denied/.test(joined)) next = 'Verify document-root ownership, directory traversal bits, ACLs, and the PHP/web service identity. Apply a narrow site-level permission repair; avoid recursive world-writable changes.';
        else if (/could not connect|connection refused|sqlstate|error establishing a database connection|too many connections/.test(joined)) next = 'Check database service availability and site database ownership/credentials. Test with the application’s protected credential path; never put passwords in a command line or diagnostic report.';
        else if (/certificate|ssl|tls|handshake/.test(joined)) next = 'Check route application, DNS, certificate hostname and expiry, then validate the live HTTPS handshake before renewing or changing TLS settings.';
        else if (/upstream|connect\(\) to unix|php-fpm|primary script unknown/.test(joined)) next = 'Check PHP-FPM pool state, socket path/permissions, and the selected PHP runtime. Validate the pool configuration before restarting the service.';
        add(pressure ? 'warning' : 'critical', pressure ? 'PHP-FPM log reports worker pressure' : `${label} log contains actionable errors`, `${matches.length} relevant line(s) in the latest ${lines.length}. Excerpts below preserve the observed message.`, next);
      }
    };
    inspectLog(webLogResult, 'Web-server', false);
    inspectLog(phpLogResult, 'PHP-FPM', true);
    if (accessLogResult && accessLogResult.ok) {
      const failures = accessLines.filter((line) => /"\s*[45]\d\d\s/.test(line));
      if (failures.length) excerpts.push({ label: 'Recent HTTP 4xx/5xx requests', lines: failures.slice(-4).map(safeExcerpt) });
    }
    const outageEvidence = [];
    let outageLevel = 'guidance';
    if (http503.length) {
      outageLevel = 'warning';
      const latest503Timestamp = http503[http503.length - 1].match(/\[([^\]]+)\]/);
      const apacheDate = http503[http503.length - 1].match(/\[(\d{2})\/([A-Za-z]{3})\/(\d{4}):(\d{2}:\d{2}:\d{2}) ([+-]\d{4})\]/);
      const latest503At = apacheDate ? Date.parse(`${apacheDate[1]} ${apacheDate[2]} ${apacheDate[3]} ${apacheDate[4]} ${apacheDate[5]}`) : NaN;
      outageEvidence.push({
        level: 'warning', label: 'Web requests',
        text: `${http503.length} HTTP 503 response(s) in the latest ${accessLines.length} access-log lines${latest503Timestamp ? `; latest logged at ${latest503Timestamp[1]}` : ''}. Request paths and client addresses are omitted here. This is a bounded sample, not a complete request history.`,
      });
      const observed = resourceData && resourceData.observed || {};
      const oomKills = Number(observed.OOMKillEvents);
      if (observed.state === 'unavailable' || observed.state === 'unknown') {
        outageEvidence.push({ level: 'unknown', label: 'systemd / cgroup', text: 'Site slice state and cgroup OOM counters could not be read.' });
      } else {
        const state = `${observed.ActiveState || observed.state}${observed.SubState ? ` (${observed.SubState})` : ''}${observed.Result && observed.Result !== 'success' ? `; last result ${observed.Result}` : ''}`;
        outageEvidence.push({
          level: observed.ActiveState && observed.ActiveState !== 'active' || observed.Result && observed.Result !== 'success' || Number.isFinite(oomKills) && oomKills > 0 ? 'warning' : 'guidance',
          label: 'systemd / cgroup',
          text: `Site resource slice ${state}. ${Number.isFinite(oomKills) ? `${oomKills} cgroup OOM kill(s) recorded since this cgroup was created` : 'OOM-kill count unavailable'}${observed.OOMEvidence === 'unavailable' ? '; kernel counter is not readable' : ''}. The counter is cumulative and does not identify which request or process was killed.`,
        });
      }
      const fpmPools = resourceData && resourceData.fpm_status && resourceData.fpm_status.pools || [];
      const saturated = fpmPools.filter((pool) => pool.state === 'available' && pool.saturated);
      const usablePools = fpmPools.filter((pool) => pool.state === 'available');
      outageEvidence.push(usablePools.length
        ? { level: saturated.length ? 'critical' : 'guidance', label: 'PHP-FPM', text: saturated.length ? saturated.map((pool) => `PHP ${pool.php_version || 'default'}: ${pool.active_processes}/${pool.max_children} workers active, queue ${pool.listen_queue}`).join('; ') + (resourceData.fpm_status.collected_at ? `; sampled ${new Date(resourceData.fpm_status.collected_at).toLocaleString()}` : '') : `No pool is saturated in the latest sample${resourceData.fpm_status.collected_at ? ` (${new Date(resourceData.fpm_status.collected_at).toLocaleString()})` : ''}. A point-in-time sample cannot rule out earlier saturation.` }
        : { level: 'unknown', label: 'PHP-FPM', text: 'Live FPM counters are unavailable; worker saturation cannot be confirmed or ruled out.' });
      const db = siteDiagnostics && siteDiagnostics.database_connectivity || {};
      const appDB = siteDiagnostics && siteDiagnostics.application_database_connectivity || {};
      outageEvidence.push({ level: db.status === 'unavailable' || appDB.status === 'failed' ? 'critical' : db.status === 'connected' && appDB.status === 'connected' ? 'guidance' : 'unknown', label: 'Database', text: `Host probe: ${db.status || 'not available'}${db.collected_at ? ` at ${new Date(db.collected_at).toLocaleString()}` : ''}; WordPress credentials: ${appDB.status || 'not verified'}${appDB.collected_at ? ` at ${new Date(appDB.collected_at).toLocaleString()}` : ''}.` });
      const quota = usageData && usageData.quota || {};
      const diskRatio = Number(quota.limit_bytes) > 0 ? Number(quota.tree_bytes) / Number(quota.limit_bytes) : NaN;
      const inodeRatio = Number(quota.inode_limit) > 0 ? Number(quota.tree_inodes) / Number(quota.inode_limit) : NaN;
      const hasQuotaEvidence = Number.isFinite(diskRatio) || Number.isFinite(inodeRatio);
      outageEvidence.push({ level: diskRatio >= 0.9 || inodeRatio >= 0.9 ? 'warning' : hasQuotaEvidence ? 'guidance' : 'unknown', label: 'Disk / quota', text: hasQuotaEvidence ? `Measured site tree: ${Number.isFinite(diskRatio) ? `${Math.round(diskRatio * 100)}% of byte allowance` : 'byte quota unknown'}; ${Number.isFinite(inodeRatio) ? `${Math.round(inodeRatio * 100)}% of inode allowance` : 'inode quota unknown'}. Tree usage may omit other account-owned files.` : 'Quota headroom is unavailable in this snapshot.' });
      const relevantWebErrors = webLogResult === null ? undefined : webLogResult && webLogResult.ok ? (webLogResult.value.lines || []).filter((line) => /\b(503|upstream|connect\(\)|no space|permission denied|failed|error)\b/i.test(line)).length : null;
      const webLogText = relevantWebErrors === undefined
        ? 'Not sampled yet. Load recent log evidence to inspect bounded web-server, PHP-FPM, and access-log output.'
        : relevantWebErrors === null
          ? 'Recent web-server error log could not be read or access is not authorized.'
          : `${relevantWebErrors} relevant upstream/error line(s) in the bounded web-server log sample${webLogResult.value.collected_at ? ` collected ${new Date(webLogResult.value.collected_at).toLocaleString()}` : ''}.`;
      outageEvidence.push({ level: relevantWebErrors === null || relevantWebErrors === undefined ? 'unknown' : relevantWebErrors ? 'warning' : 'guidance', label: 'Web server', text: webLogText });
      const tls = siteDiagnostics && siteDiagnostics.tls || [];
      const tlsProblems = tls.filter((cert) => ['expired', 'expiring', 'missing', 'hostname_mismatch', 'failed'].includes(cert.status) || ['failed', 'dead-letter'].includes(cert.renewal));
      const tlsUnknown = tls.filter((cert) => cert.status === 'unknown' || cert.renewal === 'unknown');
      outageEvidence.push({ level: tlsProblems.length ? 'warning' : tlsUnknown.length || !tls.length ? 'unknown' : 'guidance', label: 'TLS', text: tlsProblems.length ? tlsProblems.map((cert) => `${cert.domain}: ${cert.status}${cert.renewal ? `; renewal ${cert.renewal}` : ''}`).join('; ') : tlsUnknown.length ? `Not verified for ${tlsUnknown.map((cert) => cert.domain).join(', ')}. A missing TLS signal does not establish certificate health.` : tls.length ? `${tls.length} route certificate(s) have no reported expiry/renewal failure. TLS checks do not explain an origin-side 503 by themselves.` : 'Certificate state unavailable.' });
      if (lastDeployment && lastDeployment.created_at) {
        const deployedAt = new Date(lastDeployment.created_at);
        if (Number.isFinite(deployedAt.getTime())) {
          const candidates = deployments.map((deployment) => ({ deployment, at: new Date(deployment.created_at || deployment.started_at || '').getTime() })).filter((entry) => Number.isFinite(entry.at));
          const nearest = Number.isFinite(latest503At) ? candidates.sort((a, b) => Math.abs(a.at - latest503At) - Math.abs(b.at - latest503At))[0] : null;
          const nearDeployment = nearest && Math.abs(nearest.at - latest503At) <= 30 * 60 * 1000;
          const relation = nearDeployment
            ? `${nearest.deployment.stage || 'Deployment'} · ${nearest.deployment.state || 'unknown'} was recorded ${Math.round(Math.abs(nearest.at - latest503At) / 60000)} minute(s) ${nearest.at <= latest503At ? 'before' : 'after'} the latest parseable 503.`
            : Number.isFinite(latest503At) ? 'No recorded deployment falls within 30 minutes of the latest parseable 503.' : 'The access-log timestamp could not be parsed, so temporal correlation is unavailable.';
          outageEvidence.push({ level: nearDeployment && ['failed', 'dead-letter'].includes(String(nearest.deployment.state).toLowerCase()) ? 'warning' : 'guidance', label: 'Deployment history', text: `${relation} Latest recorded deployment overall: ${lastDeployment.stage || 'operation'} · ${lastDeployment.state || 'unknown'} at ${deployedAt.toLocaleString()}. Timing is correlation evidence, not proof the deployment caused the 503.` });
        }
      }
      if (outageEvidence.some((item) => item.level === 'critical')) outageLevel = 'critical';
    }
    const unknowns = ['Application-level database login and query latency are not tested with the customer’s credentials. The database inventory confirms helper access and ownership only.'];
    if (!canReadLogs) unknowns.push('Recent web-server and PHP-FPM logs are hidden because this account lacks logs:read.');
    else if (webLogResult === null || phpLogResult === null || accessLogResult === null) unknowns.push('Recent web-server, PHP-FPM, and access logs have not been sampled. Load recent log evidence before concluding that no log errors or HTTP 503 responses occurred.');
    if (!resourceAvailable || !resourceData || !resourceData.fpm_status || !resourceData.fpm_status.available) unknowns.push('Live PHP-FPM counters are unavailable unless the installed root broker can safely query a managed pool.');
    const levelLabel = { critical: 'Action needed', warning: 'Review', unknown: 'Not verified', guidance: 'Performance guidance' };
    return el('section', { className: 'incident-assessment', 'aria-label': 'Site incident assessment' }, [
      el('div', { className: 'section-heading' }, [el('h3', {}, 'Why this site may be failing'), el('small', {}, `Snapshot · ${siteDiagnostics && siteDiagnostics.collected_at ? new Date(siteDiagnostics.collected_at).toLocaleString() : new Date().toLocaleTimeString()}`)]),
      http503.length ? el('section', { className: `incident-503 incident-${outageLevel}`, 'aria-label': 'HTTP 503 diagnosis' }, [
        el('div', { className: 'incident-503-heading' }, [el('strong', {}, `${http503.length} HTTP 503 response(s) observed`), el('small', {}, `Access-log sample · ${accessLines.length} recent lines`)]),
        el('p', {}, 'Correlated host evidence is shown below. These signals are collected at different times; they indicate plausible contributors and do not establish causation unless timestamps and service behavior align.'),
        el('ul', {}, outageEvidence.map((item) => el('li', { className: `incident-${item.level}` }, [el('strong', {}, item.label), el('span', {}, item.text)]))),
      ]) : null,
      findings.length ? el('ul', { className: 'incident-findings' }, findings.map((finding) => el('li', { className: `incident-finding incident-${finding.level}` }, [
        el('strong', {}, `${levelLabel[finding.level]} · ${finding.title}`),
        el('p', {}, finding.evidence),
        el('small', {}, finding.next),
      ]))) : el('p', { className: 'incident-clear' }, 'No failing signal was found in the available snapshot. This does not establish application health by itself.'),
      excerpts.length ? el('div', { className: 'incident-evidence' }, [
        el('h4', {}, 'Relevant log evidence'),
        ...excerpts.map((group) => el('section', {}, [el('strong', {}, group.label), el('pre', {}, group.lines.join('\n'))])),
      ]) : null,
      latestChange ? el('div', { className: 'incident-recent-change' }, [
        el('strong', {}, 'Most recent recorded change'),
        el('span', {}, `${latestChange.action || 'Change'} · ${latestChange.detail || 'No additional detail recorded'}`),
        el('small', {}, latestChange.time ? new Date(latestChange.time).toLocaleString() : 'Timestamp unavailable'),
      ]) : null,
      el('details', { className: 'incident-limits' }, [
        el('summary', {}, 'Signals not established by this snapshot'),
        el('ul', {}, unknowns.map((item) => el('li', {}, item))),
      ]),
    ]);
  }


  Object.assign(shared, {
    renderLifecycleTab, renderOverviewTab, renderIncidentAssessment,
  });
})();
