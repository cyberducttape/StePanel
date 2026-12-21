(() => {
  'use strict';

  const list = document.querySelector('#onboardingChecklist');
  const progress = document.querySelector('#onboardingProgress');
  const refreshButton = document.querySelector('#refreshOnboarding');
  const primaryAction = document.querySelector('#primarySetupAction');
  if (!list || !progress || !window.StepanelAPI) return;

  const isAdmin = document.body.dataset.isAdministrator === 'true';
  const readiness = document.querySelector('#recoveryReadiness');
  const readinessFacts = document.querySelector('#recoveryReadinessFacts');
  const readinessNext = document.querySelector('#recoveryReadinessNext');
  const canCreateSite = Boolean(document.querySelector('#siteCreateForm'));
  let requestGeneration = 0;
  let controller;

  const text = (tag, className, value) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    node.textContent = value;
    return node;
  };
  const message = (error) => error && error.message ? error.message : 'request failed';
  const formatBytes = (value) => {
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let size = Math.max(0, value);
    let unit = 0;
    while (size >= 1024 && unit < units.length - 1) {
      size /= 1024;
      unit += 1;
    }
    return `${size.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`;
  };
  const readinessFailure = (name, check) => {
    const labels = {
      backup_capacity: 'Backup storage',
      import_capacity: 'Import staging storage',
      job_capacity: 'Job state storage',
      recovery_capacity: 'Recovery journal storage',
      root_broker: 'Privileged helper',
      dead_letter_jobs: 'Jobs needing review',
      security_audit_outcomes: 'Audit reconciliation',
      capacity_ledger: 'Resource admission',
      control_plane_integrity: 'Control-plane database integrity',
    };
    const label = labels[name] || name.replace(/_/g, ' ').replace(/^./, (letter) => letter.toUpperCase());
    const detail = typeof check?.detail === 'string' ? check.detail : '';
    if (name === 'operator_notifications') {
      if (detail.includes('no SMTP or webhook alert destination is configured')) {
        return 'Server alerts are not set up yet. Configure an email address or webhook so important host problems can reach you.';
      }
      if (detail.includes('delivery failure')) {
        return `Operator alerts: ${detail}. Update the destination with sudo stepanelctl alerts configure email or sudo stepanelctl alerts configure webhook, send a test alert in Admin → Security, then refresh this check.`;
      }
      if (detail.includes('await delivery')) {
        return `Operator alerts: ${detail}. Check that stepanel-worker is running and can reach its configured destination. To change the destination, run sudo stepanelctl alerts configure email or sudo stepanelctl alerts configure webhook, then refresh this check.`;
      }
      return `${label}: ${detail || 'needs attention'}. Review alert delivery in Admin → Security and verify stepanel-worker is running. To change the destination, run sudo stepanelctl alerts configure email or sudo stepanelctl alerts configure webhook.`;
    }
    const capacity = detail.match(/^(\d+) bytes free; minimum is (\d+)$/);
    if (capacity) {
      return `${label}: ${formatBytes(Number(capacity[1]))} free; ${formatBytes(Number(capacity[2]))} required. Free space on this filesystem or expand it, then refresh the host checks.`;
    }
    return `${label}: ${detail || 'needs attention'}`;
  };
  const showHealthDetails = (event) => {
    const toggle = document.querySelector('#controlPlaneDetailsToggle');
    const details = document.querySelector('#controlPlaneDetails');
    if (!toggle || !details) return;
    event.preventDefault();
    details.hidden = false;
    toggle.setAttribute('aria-expanded', 'true');
    details.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
  };
  const selectSetupTemplate = (template) => {
    if (template !== 'wordpress') return;
    const selector = document.querySelector('#siteCreateTemplate');
    if (!selector || selector.value === template) return;
    selector.value = template;
    selector.dispatchEvent(new Event('change', { bubbles: true }));
  };
  if (primaryAction) {
    primaryAction.addEventListener('click', () => {
      selectSetupTemplate(primaryAction.dataset.setupTemplate);
    });
  }

  const load = async () => {
    if (controller) controller.abort();
    controller = new AbortController();
    const signal = controller.signal;
    const generation = ++requestGeneration;
    list.replaceChildren(text('li', 'empty-state', 'Checking your workspace…'));
    progress.textContent = 'Checking your workspace…';
    let notificationSetupIsOnlyHealthIssue = false;

    const [sitesResult, backupsResult, readinessResult, fleetResult] = await Promise.allSettled([
      window.StepanelInventory?.getSites() || StepanelAPI.get('/api/sites/overview', { cache: 'no-store', signal }),
      window.StepanelInventory?.getBackupSummaries() || StepanelAPI.get('/api/backups/summary', { cache: 'no-store', signal }),
      isAdmin
        ? StepanelAPI.get('/api/health/operational', { expectedStatus: [200, 503], cache: 'no-store', signal })
        : Promise.resolve(null),
      isAdmin && readiness
        ? StepanelAPI.get('/api/install/progress', { cache: 'no-store', signal })
        : Promise.resolve(null),
    ]);
    if (generation !== requestGeneration) return;

    const sites = sitesResult.status === 'fulfilled' && Array.isArray(sitesResult.value.sites)
      ? sitesResult.value.sites.filter((site) => !site.deleted)
      : null;
    const wordpressCapability = sitesResult.status === 'fulfilled'
      ? sitesResult.value.wordpress_provisioning
      : null;
    const backupSummaries = backupsResult.status === 'fulfilled' && Array.isArray(backupsResult.value.summaries)
      ? backupsResult.value.summaries
      : null;
    let recoverySite = null;
    let recoveryResult = null;
    if (isAdmin && sites && sites.length > 0) {
      const verifiedSiteNames = new Set((backupSummaries || [])
        .filter((summary) => summary.verification_state === 'verified' && summary.last_verified_backup?.verified_at && Number.isFinite(Date.parse(summary.last_verified_backup.verified_at)))
        .map((summary) => summary.site));
      recoverySite = sites.find((site) => verifiedSiteNames.has(site.site)) || sites[0];
      [recoveryResult] = await Promise.allSettled([
        StepanelAPI.get(`/api/sites/recovery/${encodeURIComponent(recoverySite.site)}`, { cache: 'no-store', signal }),
      ]);
    }
    if (generation !== requestGeneration) return;
    renderRecoveryReadiness(sites, fleetResult);
    const steps = [];
    let alertVerificationStep;

    if (isAdmin) {
      if (readinessResult.status !== 'fulfilled') {
        alertVerificationStep = {
          title: 'Verify operator alert delivery',
          detail: `Alert verification status could not be checked: ${message(readinessResult.reason)}. Refresh the checklist or open Security to review alert delivery.`,
          href: '#security', label: 'Review alert delivery', state: 'unknown',
        };
        steps.push({
          title: 'Check host and job health',
          detail: `Operational health could not be checked: ${message(readinessResult.reason)}.`,
          href: '#controlPlaneDetailsToggle', label: 'Show health details', state: 'unknown',
        });
      } else {
        const readiness = readinessResult.value;
        const checks = readiness.checks && typeof readiness.checks === 'object' && !Array.isArray(readiness.checks)
          ? Object.entries(readiness.checks)
          : [];
        const failed = checks.filter(([, check]) => !check || !check.ready);
        const alertTest = readiness.operator_alert_test;
        const notificationCheck = readiness.checks?.operator_notifications;
        const alertsNotConfigured = notificationCheck?.detail === 'no SMTP or webhook alert destination is configured';
        if (notificationCheck?.state === 'unavailable' || notificationCheck?.detail === 'notification outbox is unavailable') {
          alertVerificationStep = {
            title: 'Check operator alert service',
            detail: 'Alert delivery status is unavailable. Review host health details and confirm the StePanel control-plane database is healthy.',
            href: '#controlPlaneDetailsToggle', label: 'Show health details', state: 'unknown',
          };
        } else if (alertsNotConfigured) {
          alertVerificationStep = {
            title: 'Set up operator alerts',
            detail: 'Configure an email or webhook destination, then send a test alert from Security. The host health details include the required settings and restart steps.',
            href: '#controlPlaneDetailsToggle', label: 'Show setup instructions', state: 'attention',
          };
        } else if (alertTest?.complete) {
          alertVerificationStep = {
            title: 'Verify operator alert delivery',
            detail: alertTest.detail || 'Current alert settings passed a delivery test.',
            href: '#security', label: 'Review alert delivery', state: 'done',
          };
        } else if (alertTest) {
          alertVerificationStep = {
            title: 'Verify operator alert delivery',
            detail: `${alertTest.detail || 'Alert delivery has not been verified.'} Open Security and send a test alert; repeat after changing settings or when the test expires.`,
            href: '#security', label: 'Test alert delivery', state: alertTest.detail === 'alert delivery test status is unavailable' ? 'unknown' : 'next',
          };
        } else {
          alertVerificationStep = {
            title: 'Verify operator alert delivery',
            detail: 'Alert verification status was not returned. Refresh the checklist or open Security to review alert delivery.',
            href: '#security', label: 'Review alert delivery', state: 'unknown',
          };
        }
        const pendingWorkload = failed.filter(([, check]) => check?.state === 'pending_first_workload' || (
          !check?.state && /no successful backup recorded/i.test(check?.detail || '')
        ));
        const blockingFailures = failed.filter((entry) => !pendingWorkload.includes(entry));
        const ready = readiness.operational === true && checks.length > 0 && failed.length === 0;
        const onlyPendingFirstWorkload = failed.length > 0 && blockingFailures.length === 0 && pendingWorkload.length > 0;
        notificationSetupIsOnlyHealthIssue = blockingFailures.length > 0 && blockingFailures.every(([name, check]) => (
          name === 'operator_notifications' &&
          check?.detail === 'no SMTP or webhook alert destination is configured'
        ));
        const details = (onlyPendingFirstWorkload ? [] : blockingFailures).slice(0, 2).map(([name, check]) => readinessFailure(name, check));
        const remainingFailureCount = Math.max(0, blockingFailures.length - details.length);
        const alertSetupNeeded = blockingFailures.some(([name, check]) => (
          name === 'operator_notifications' &&
          check?.detail === 'no SMTP or webhook alert destination is configured'
        ));
        const unresolvedStates = blockingFailures.map(([, check]) => check?.state || 'failed');
        const healthState = ready ? 'done'
          : onlyPendingFirstWorkload ? 'next'
            : unresolvedStates.includes('failed') ? 'failed'
              : unresolvedStates.includes('unavailable') ? 'unknown'
                : unresolvedStates.includes('degraded') ? 'degraded'
                  : checks.length ? 'failed' : 'unknown';
        steps.push({
          title: 'Check host and job health',
          detail: ready
            ? 'The broker, durable queue, storage, audit, and required operational checks are passing.'
            : onlyPendingFirstWorkload
              ? sites?.length === 0
                ? 'The backup destination is ready. Create your first website, then make a backup and test restoring it from offsite storage.'
                : 'The backup destination is ready. Make an offsite backup for a website, then test restoring it from offsite storage.'
            : details.length
              ? `${details.join(' · ')}${remainingFailureCount ? ` · ${remainingFailureCount} more checks need attention. Open the health details below to see the full list.` : ''}`
              : checks.length === 0
                ? 'Health check details were not returned, so the host cannot be marked ready. Refresh or inspect the health details.'
                : 'The readiness endpoint responded, but did not report a ready state.',
          href: '#controlPlaneDetailsToggle', label: ready ? 'Review health checks' : checks.length ? onlyPendingFirstWorkload ? 'Review recovery setup' : 'Show what needs attention' : 'Show health details', state: healthState,
          help: alertSetupNeeded ? 'Configure alerts after installation with `sudo stepanelctl alerts configure email` or `sudo stepanelctl alerts configure webhook`. The guided prompts store credentials in a root-only settings file and restart the panel services. Then return here or open Admin → Security and send a test alert.' : '',
        });
      }
    }

    if (sites === null) {
      steps.push({
        title: isAdmin ? 'Create or migrate your first site' : 'Open your assigned site',
        detail: `Site inventory could not be loaded: ${message(sitesResult.reason)}. Your sites may still exist.`,
        href: '#sites', label: 'View site status', state: 'unknown',
      });
    } else if (sites.length === 0) {
      const wordpressAvailable = wordpressCapability?.available === true;
      const wordpressReasons = Array.isArray(wordpressCapability?.reasons) ? wordpressCapability.reasons : [];
      steps.push({
        id: 'first_site',
        title: canCreateSite ? 'Create your first site' : isAdmin ? 'Create or migrate your first site' : 'Open your assigned site',
        detail: canCreateSite
          ? wordpressAvailable
            ? 'Create a WordPress site or inspect a cPanel archive before importing it.'
            : isAdmin
              ? `WordPress setup is unavailable on this server. Create a blank PHP site instead.${wordpressReasons.length ? ` ${wordpressReasons.join(' ')}` : ''}`
              : 'WordPress is not available for this hosting account right now. You can create a blank website or contact your hosting provider to ask about WordPress.'
          : 'No sites are assigned to this account yet. Ask your hosting operator to assign one.',
        href: canCreateSite ? '#sites' : '#jobs',
        label: canCreateSite ? (wordpressAvailable ? 'Create WordPress site' : isAdmin ? 'Create blank PHP site' : 'Create blank website') : 'View activity', state: 'next',
        template: wordpressAvailable ? 'wordpress' : undefined,
      });
    } else {
      steps.push({
        title: isAdmin ? 'Manage your websites' : 'Open your assigned site',
        detail: isAdmin
          ? `${sites.length} ${sites.length === 1 ? 'site is' : 'sites are'} available. Open a site workspace to check its domain, runtime, and application health.`
          : `${sites.length} ${sites.length === 1 ? 'website is' : 'websites are'} available. Open a website to manage its domain, files, and backups.`,
        href: '#sites', label: 'Open sites', state: 'done',
      });
    }

    if (backupSummaries === null) {
      steps.push({
        title: 'Make and check a backup',
        detail: `Backup status could not be loaded: ${message(backupsResult.reason)}.`,
        href: '#sites', label: 'View backup status', state: 'unknown',
      });
    } else {
      const siteNames = sites === null ? null : new Set(sites.map((site) => site.site));
      const verified = siteNames
        ? backupSummaries.filter((summary) => siteNames.has(summary.site) && summary.verification_state === 'verified' && summary.last_verified_backup?.verified_at && Number.isFinite(Date.parse(summary.last_verified_backup.verified_at)))
        : [];
      const latest = verified.map((summary) => summary.last_verified_backup)
        .sort((a, b) => Date.parse(b.verified_at) - Date.parse(a.verified_at))[0];
      const summariesBySite = new Map(backupSummaries.map((summary) => [summary.site, summary]));
      const classification = sites ? window.StepanelInventory?.classifyBackupReadiness(sites, backupSummaries) : null;
      const missingSites = classification?.actionable.map((item) => item.site) || [];
      const unknownSites = classification?.unknown.map((item) => item.site) || (sites || []);
      const backupState = sites === null || unknownSites.length > 0
        ? 'unknown' : missingSites.length > 0 || sites.length === 0 ? 'next' : 'done';
      const firstMissing = missingSites[0];
      const firstUnknown = unknownSites[0];
      steps.push({
        title: 'Make and check a backup',
        detail: sites === null
            ? 'Site inventory is unavailable, so backup status cannot be matched to an active site.'
          : firstMissing
            ? summariesBySite.get(firstMissing.site)?.verification_state === 'verification_expired'
              ? `${firstMissing.site} has an older integrity check that is due for revalidation. Check a backup before making important changes.`
              : summariesBySite.get(firstMissing.site)?.verification_state === 'verification_failed'
                ? `${firstMissing.site}'s backup file is missing or changed since its last check. Create and verify another backup.`
                : summariesBySite.get(firstMissing.site)?.backup_count
                  ? `${firstMissing.site} has backups, but none has a recent integrity check. Check a backup before making important changes.`
              : `No backup is recorded for ${firstMissing.site}. Make and check one before making important changes.`
            : firstUnknown
              ? `StePanel could not confirm a valid integrity result for ${firstUnknown.site}. Refresh backup status or check the backup details; unknown evidence does not count as verified.`
            : latest
              ? `Every active site has a backup that StePanel checked for readability. The latest check was ${new Date(latest.verified_at).toLocaleString()}. This does not test restoring the whole website.`
              : 'After creating a site, make a backup and check that its files can be read.',
        href: firstMissing ? `#site=${encodeURIComponent(firstMissing.site)}&tab=backups` : firstUnknown ? `#site=${encodeURIComponent(firstUnknown.site)}&tab=backups` : '#sites',
        label: firstMissing ? `Review ${firstMissing.site} backups` : firstUnknown ? `Check ${firstUnknown.site} backups` : latest ? 'Review backups' : 'Review site backups',
        state: backupState,
      });
    }

    if (isAdmin && recoverySite) {
      const recovery = recoveryResult?.status === 'fulfilled' ? recoveryResult.value : null;
      const latestBackup = recovery?.last_backup;
      const latestPassed = recovery?.last_passed_rehearsal;
      const latestAttempt = recovery?.last_rehearsal;
      const applicationProven = Boolean(
        latestBackup && latestPassed && latestPassed.outcome === 'passed' &&
        latestPassed.level === 'application' && latestPassed.backup === latestBackup.name,
      );
      let state = 'next';
      let detail = 'No full restore test has passed yet. Make and check a backup, then test restoring the website and database and confirm the restored website loads.';
      if (!recovery) {
        state = 'unknown';
        detail = `Restore evidence for ${recoverySite.site} could not be checked: ${message(recoveryResult?.reason)}.`;
      } else if (applicationProven) {
        state = 'done';
        detail = `The latest backup for ${recoverySite.site} passed a full restore test in ${Math.max(0, Math.round((latestPassed.duration_ms || 0) / 1000))} seconds. A page check confirmed the website and database worked. This records a successful test; it does not guarantee a recovery time.`;
      } else if (!latestBackup) {
        detail = `${recoverySite.site} has no backup yet. Create and check one before testing a restore.`;
      } else if (latestAttempt?.backup === latestBackup.name && latestAttempt.outcome === 'failed') {
        state = 'attention';
        detail = `The latest restore test for ${latestBackup.name} failed: ${latestAttempt.error || 'failure detail unavailable'}. Resolve the reported issue and run the test again.`;
      } else if (latestPassed?.backup === latestBackup.name && latestPassed.level !== 'application') {
        detail = `${latestBackup.name} passed a basic file restore test, but the database import and website check have not passed yet. Run the full restore test.`;
      } else if (latestPassed) {
        detail = `The newest backup ${latestBackup.name} has not passed a full restore test. The most recent passing test was for ${latestPassed.backup}; test the newest backup.`;
      }
      steps.push({
        title: `Test restoring ${recoverySite.site}`,
        detail,
        href: `#site=${encodeURIComponent(recoverySite.site)}&tab=backups`,
        label: applicationProven ? 'Review restore test' : `Test ${recoverySite.site} restore`,
        state,
      });
    }

    // Alert delivery must be verified before relying on production workloads,
    // but it should not block the first website or its first recovery proof.
    if (isAdmin && alertVerificationStep) steps.push(alertVerificationStep);

    // Administrator sign-in protection is reported by installation progress;
    // without that answer the step is not shown rather than guessed.
    const fleet = fleetResult?.status === 'fulfilled' ? fleetResult.value : null;
    if (isAdmin && fleet && typeof fleet.administrator_mfa_enabled === 'boolean') {
      steps.push(fleet.administrator_mfa_enabled
        ? {
          title: 'Protect administrator sign-in',
          detail: 'Administrator sign-in requires an authenticator code.',
          href: '#security', label: 'Review security', state: 'done',
        }
        : {
          title: 'Protect administrator sign-in',
          detail: 'Administrator sign-in does not require an authenticator code. Set STEPANEL_ADMIN_TOTP_SECRET as described in the installation guide, add the secret to your authenticator app, and restart StePanel.',
          href: '#security', label: 'Review security', state: 'attention',
        });
    }

    // A first workload is needed to collect backup evidence. Let site creation
    // proceed when core health is ready, only first-workload checks are
    // pending, or alert configuration is the sole health blocker. Keep other
    // host failures ahead of customer-facing work.
    const hostHealthStep = steps.find((step) => step.title === 'Check host and job health');
    if (isAdmin && sites?.length === 0 && (
      notificationSetupIsOnlyHealthIssue ||
      hostHealthStep?.state === 'done' ||
      hostHealthStep?.state === 'next'
    )) {
      const siteStepIndex = steps.findIndex((step) => step.id === 'first_site');
      if (siteStepIndex > 0) steps.unshift(steps.splice(siteStepIndex, 1)[0]);
    }

    list.replaceChildren();
    steps.forEach((step, index) => {
      const item = document.createElement('li');
      item.className = `setup-step setup-step-${step.state}`;
      const marker = text('span', 'setup-step-marker', step.state === 'done' ? '✓' : String(index + 1));
      marker.setAttribute('aria-hidden', 'true');
      const body = document.createElement('div');
      body.className = 'setup-step-copy';
      body.append(text('strong', '', step.title));
      const statusLabels = {
        attention: 'Needs attention',
        degraded: 'Degraded',
        failed: 'Failed',
        unknown: 'Could not check',
      };
      if (statusLabels[step.state]) {
        body.append(text('span', `setup-step-status setup-step-status-${step.state}`, statusLabels[step.state]));
      }
      body.append(text('p', '', step.detail));
      if (step.help) {
        const help = document.createElement('details');
        help.className = 'setup-step-help';
        help.append(text('summary', '', 'Show alert setup instructions'), text('p', '', step.help));
        body.append(help);
      }
      const action = document.createElement('a');
      action.className = 'setup-step-action';
      action.href = step.href;
      action.textContent = step.label;
      if (step.href === '#controlPlaneDetailsToggle') {
        action.addEventListener('click', showHealthDetails);
      }
      if (step.template) action.addEventListener('click', () => selectSetupTemplate(step.template));
      item.append(marker, body, action);
      list.append(item);
    });

    const completed = steps.filter((step) => step.state === 'done').length;
    const attention = steps.filter((step) => ['attention', 'unknown', 'degraded', 'failed'].includes(step.state)).length;
    if (primaryAction) {
      const next = steps.find((step) => step.state !== 'done') || { href: '#sites', label: 'Open sites' };
      primaryAction.href = next.href;
      primaryAction.textContent = next.label;
      if (next.template) primaryAction.dataset.setupTemplate = next.template;
      else delete primaryAction.dataset.setupTemplate;
      primaryAction.removeEventListener('click', showHealthDetails);
      if (next.href === '#controlPlaneDetailsToggle') primaryAction.addEventListener('click', showHealthDetails);
    }
    progress.textContent = attention
      ? `${completed} of ${steps.length} essentials complete · ${attention} need attention or could not be checked.`
      : `${completed} of ${steps.length} essentials complete.`;
  };

  // Fleet-wide recovery readiness, kept apart from the first-site checklist:
  // the checklist is done once one website is protected, while every other
  // website may still lack a verified backup or a full restore test.
  const renderRecoveryReadiness = (sites, fleetResult) => {
    if (!readiness || !readinessFacts || !readinessNext) return;
    const fleet = fleetResult?.status === 'fulfilled' ? fleetResult.value : null;
    const hasAuthoritativeSiteCount = Number.isInteger(fleet?.site_count) && fleet.site_count >= 0;
    const siteCount = hasAuthoritativeSiteCount ? fleet.site_count : (Array.isArray(sites) ? sites.length : null);
    if (siteCount === 0) {
      readiness.hidden = true;
      return;
    }
    readiness.hidden = false;
    const recoveryEvidence = Array.isArray(fleet?.recovery_sites) ? fleet.recovery_sites : [];
    const recoveryBySite = new Map(recoveryEvidence.map((item) => [item.site, item]));
    const recoveryCoverageComplete = hasAuthoritativeSiteCount && recoveryBySite.size === siteCount;
    const verified = recoveryCoverageComplete
      ? [...recoveryBySite.values()].filter((item) => item.backup_integrity_state === 'verified' && item.latest_backup && item.latest_backup_verified_at && Number.isFinite(Date.parse(item.latest_backup_verified_at))).length
      : null;
    const tested = hasAuthoritativeSiteCount && Number.isInteger(fleet?.application_tested_site_count) ? Math.min(fleet.application_tested_site_count, siteCount) : null;
    const newestTested = hasAuthoritativeSiteCount && Number.isInteger(fleet?.latest_backup_restore_passed_site_count) ? Math.min(fleet.latest_backup_restore_passed_site_count, siteCount) : null;
    const offsiteTested = hasAuthoritativeSiteCount && Number.isInteger(fleet?.latest_backup_offsite_restore_passed_site_count) ? Math.min(fleet.latest_backup_offsite_restore_passed_site_count, siteCount) : null;
    const expired = hasAuthoritativeSiteCount && Number.isInteger(fleet?.recovery_evidence_expired_site_count) ? Math.min(fleet.recovery_evidence_expired_site_count, siteCount) : null;
    const fact = (label, value) => {
      const row = document.createElement('div');
      row.append(text('dt', '', label), text('dd', '', value));
      return row;
    };
    readinessFacts.replaceChildren(
      fact('Websites', siteCount === null ? 'Unavailable' : String(siteCount)),
      fact('Latest backup integrity verified', verified === null ? 'Unavailable' : `${verified} of ${siteCount}`),
      fact('Latest application restore attempt passed', tested === null ? 'Unavailable' : `${tested} of ${siteCount}`),
      fact('Latest backup restore passed', newestTested === null ? 'Unavailable' : `${newestTested} of ${siteCount}`),
      fact('Latest backup restored offsite', offsiteTested === null ? 'Unavailable' : `${offsiteTested} of ${siteCount}`),
      fact('Recovery evidence expired', expired === null ? 'Unavailable' : `${expired} of ${siteCount}`),
    );
    const link = (href, label) => {
      const anchor = document.createElement('a');
      anchor.href = href;
      anchor.textContent = label;
      return anchor;
    };
    if (tested === null) {
      readinessNext.replaceChildren(document.createTextNode(`Restore test status could not be checked: ${message(fleetResult?.reason)}. Refresh the status to try again.`));
      return;
    }
    const needBackup = verified === null ? null : siteCount - verified;
    const parts = [];
    if (needBackup === null) parts.push('Latest backup integrity evidence is unavailable');
    else if (needBackup > 0) parts.push(`${needBackup} ${needBackup === 1 ? 'latest backup is' : 'latest backups are'} not integrity verified`);
    if (newestTested !== null && newestTested < siteCount) parts.push(`${siteCount - newestTested} ${siteCount - newestTested === 1 ? 'latest backup has' : 'latest backups have'} not passed a full restore test`);
    if (newestTested === null) parts.push('Latest backup restore evidence is unavailable');
    if (offsiteTested !== null && offsiteTested < siteCount) parts.push(`${siteCount - offsiteTested} ${siteCount - offsiteTested === 1 ? 'latest backup has' : 'latest backups have'} not passed an offsite restore test`);
    if (offsiteTested === null) parts.push('Offsite restore evidence is unavailable');
    if (expired !== null && expired > 0) parts.push(`${expired} ${expired === 1 ? 'site has' : 'sites have'} recovery evidence older than its freshness policy`);
    if (expired === null) parts.push('Recovery evidence freshness could not be checked');
    if (parts.length === 0) parts.push('Every website has an integrity-verified latest backup, with restore evidence matching that backup and within the configured freshness policy.');
    readinessNext.replaceChildren(document.createTextNode(`${parts.join('; ')}. `), link('#backups', 'Open Backups'), document.createTextNode(' to review recovery evidence.'));
    const evidence = recoveryEvidence;
    const age = (value) => {
      const seconds = Math.max(0, Math.floor((Date.now() - Date.parse(value)) / 1000));
      if (!Number.isFinite(seconds)) return 'age unavailable';
      if (seconds < 3600) return `${Math.floor(seconds / 60)} min ago`;
      if (seconds < 86400) return `${Math.floor(seconds / 3600)} hr ago`;
      return `${Math.floor(seconds / 86400)} days ago`;
    };
    if (evidence.length) {
      const list = document.createElement('ul');
      for (const item of evidence) {
        const details = [];
        if (item.latest_backup) details.push(`latest backup ${item.latest_backup}${item.latest_backup_created_at ? ` created ${age(item.latest_backup_created_at)}` : ''}${item.latest_backup_verified_at ? ` verified ${age(item.latest_backup_verified_at)}` : ''}`);
        if (item.application_restore_backup) details.push(`application restore ${item.application_restore_backup}${item.application_restore_at ? ` passed ${age(item.application_restore_at)}` : ''}`);
        if (item.backup_integrity_state) details.push(`backup integrity ${item.backup_integrity_state}`);
        if (item.latest_backup_offsite_restore_passed && item.latest_backup) details.push(`offsite restore of ${item.latest_backup}${item.offsite_restore_at ? ` passed ${age(item.offsite_restore_at)}` : ''}`);
        if (details.length) {
          const row = document.createElement('li');
          row.textContent = `${item.site}: ${details.join('; ')}${item.latest_backup_restore_passed ? '; latest backup restore passed' : ''}${item.evidence_expired ? '; evidence expired' : ''}`;
          list.append(row);
        }
      }
      if (list.childElementCount) readinessNext.append(list);
    }
  };

  let refreshTimer;
  const start = () => {
    if (document.hidden || (('IntersectionObserver' in window) && !inView)) return;
    load();
    if (refreshTimer) window.clearInterval(refreshTimer);
    refreshTimer = window.setInterval(load, 60000);
  };
  let inView = !('IntersectionObserver' in window);
  if ('IntersectionObserver' in window) {
    const observer = new IntersectionObserver(([entry]) => {
      inView = entry.isIntersecting;
      if (inView) start(); else stop();
    });
    observer.observe(list.closest('#start') || list);
  }
  const stop = () => {
    if (refreshTimer) window.clearInterval(refreshTimer);
    refreshTimer = undefined;
    if (controller) controller.abort();
    requestGeneration++;
  };
  if (refreshButton) refreshButton.addEventListener('click', () => {
    window.StepanelInventory?.invalidate('sites', 'backups');
    load();
  });
  window.addEventListener('stepanel:operator-alert-test-updated', load);
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) stop();
    else start();
  });
  window.addEventListener('pageshow', (event) => {
    if (event.persisted) start();
  });
  start();
})();
