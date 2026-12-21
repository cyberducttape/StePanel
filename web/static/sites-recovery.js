// Recovery status (shared by the Overview and Backups tabs) and the Backups tab.
// Loaded after sites-kit.js, which provides the shared helpers; see sites.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    badge, el, errorState,
  } = shared;

  // ---------------------------------------------------------------------
  // Recovery status (shared by the Overview and Backups tabs)
  // ---------------------------------------------------------------------

  const confidenceBadges = {
    verified: ['Verified', 'ok'],
    degraded: ['Degraded', 'warn'],
    unverified: ['Unverified', 'warn'],
    failing: ['Failing', 'danger'],
    no_backup: ['No backup', 'danger'],
  };
  const offsiteLabels = {
    verified: 'Upload confirmed',
    pending: 'Not yet uploaded',
    untracked: 'Not tracked',
    not_configured: 'Not configured',
  };
  const evidenceLevelLabels = {
    none: 'No recovery evidence',
    archive_verified: 'Archive verified',
    database_restored: 'Database restored',
    application_booted: 'Application booted',
    synthetic_transaction_passed: 'Synthetic transaction passed (database write/read)',
  };

  const formatDuration = (ms) => {
    if ((ms || 0) < 1000) return 'Under 1s';
    const seconds = Math.round(ms / 1000);
    if (seconds < 60) return `${seconds}s`;
    return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
  };

  const recoveryBadge = (status, ctx) => {
    const [label, tone] = confidenceBadges[status.confidence] || ['Unknown', 'off'];
    return ctx.badge(label, tone);
  };

  const recoveryProcedure = (status) => {
    const backup = status.last_backup;
    if (!backup) return [
      'No recovery point is available. Create a verified backup that includes the site files and required database dumps.',
      'Configure and verify an offsite destination before relying on this host as the only copy.',
      'Run a restore rehearsal and an application HTTP check before declaring the site recoverable.',
    ];
    const passed = status.last_passed_rehearsal;
    const latestBackupProven = Boolean(passed && passed.backup === backup.name);
    const applicationProvenForLatest = latestBackupProven && passed.level === 'application';
    const steps = [
      `Select recovery point ${backup.name}, created ${new Date(backup.created_at).toLocaleString()}.`,
      status.offsite?.state === 'verified'
        ? 'Retrieve the confirmed offsite copy; retain the local copy until recovery is verified.'
        : 'Use the local backup. No confirmed offsite copy is recorded for the newest recovery point.',
      backup.integrity === 'verified'
        ? 'Verify the signed manifest and archive checksums, then decrypt with the configured backup key if encrypted.'
        : 'Validate the unsigned backup manifest and archive carefully; its authenticity is not established by a signature.',
      'Restore the site files and import the required database dump into the destination database service.',
      applicationProvenForLatest
        ? 'Recreate the tested PHP-FPM and virtual-host configuration, then run the application HTTP probe.'
        : 'Recreate PHP-FPM and virtual-host configuration, verify database credentials, and run an application HTTP probe; this application recovery has not been proven by the latest passing rehearsal.',
      'Review DNS, mail routing, cron commands, and external integrations before cutover; these may require separate migration steps.',
    ];
    return steps;
  };

  const recoveryEstimate = (status) => {
    const passed = status.last_passed_rehearsal;
    if (!passed) return 'No successful rehearsal is available to estimate recovery time.';
    const duration = formatDuration(status.measured_recovery_ms);
    if (passed.level === 'application' && passed.backup === status.last_backup?.name) return `Latest recovery point passed application-level proof in ${duration} (${ctxAgeLabel(passed.at)}). This is an observed run, not an RTO guarantee.`;
    if (passed.level === 'application') return `A previous backup passed application-level proof in ${duration} (${ctxAgeLabel(passed.at)}), but the latest recovery point differs; its full-site recovery time is unknown.`;
    return `Last archive-level rehearsal: ${duration}. This excludes database import, service activation, and application HTTP verification, so a full-site recovery estimate is unknown.`;
  };

  const ctxAgeLabel = (timestamp) => {
    const date = new Date(timestamp);
    return Number.isNaN(date.getTime()) ? 'time unavailable' : date.toLocaleString();
  };

  const automaticRehearsalNote = (status) => {
    if (!status.automatic_rehearsals_enabled) return 'Automatic rehearsals are turned off on this server.';
    if (!status.scheduled_backups) return 'Automatic rehearsals start once scheduled backups are enabled for this site.';
    return `Rehearsed automatically after scheduled backups, at most every ${status.rehearsal_interval_hours}h.`;
  };

  function renderRecoveryStatus(status, ctx) {
    const last = status.last_backup;
    const latest = status.last_rehearsal;
    const passed = status.last_passed_rehearsal;
    const passingProofMatchesLatest = Boolean(last && passed && passed.backup === last.name);
    const latestAttemptMatchesLatest = Boolean(last && latest && latest.backup === last.name);
    let restoreability = 'Unknown — no passing restore test is recorded.';
    let restoreabilityDetail = 'The presence of a backup does not prove it can be restored.';
    if (passingProofMatchesLatest) {
      restoreability = passed.level === 'application'
        ? 'Yes — application recovery passed'
        : 'Yes — archive recovery passed';
      restoreabilityDetail = `${last.name} passed ${passed.level || 'archive'}-level recovery on ${ctx.formatAge(passed.at)}. ${passed.level_description || ''}`;
      if (latestAttemptMatchesLatest && latest.outcome === 'failed') {
        restoreabilityDetail += ` A later attempt failed: ${latest.error || 'failure details unavailable'}.`;
      }
    } else if (latestAttemptMatchesLatest && latest.outcome === 'failed') {
      restoreability = 'Not proven — latest restore test failed';
      restoreabilityDetail = `${last.name}: ${latest.error || 'failure details unavailable'}`;
    } else if (passed) {
      restoreability = 'Newest backup is untested';
      restoreabilityDetail = `The newest backup is ${last?.name || 'unavailable'}; the most recent proven recovery point is ${passed.backup} (${passed.level || 'archive'} level).`;
    }
    if (!ctx.isAdministrator) {
      let badge = last ? ['Not tested', 'warn'] : ['No backup yet', 'danger'];
      if (status.confidence === 'high' || status.confidence === 'verified') badge = ['Backup checked', 'ok'];
      else if (status.confidence === 'degraded') badge = ['Needs attention', 'warn'];
      else if (status.confidence === 'unverified') badge = ['Not tested', 'warn'];
      else if (status.confidence === 'failing') badge = ['Restore test failed', 'danger'];
      let restoreLabel = 'No backup yet';
      let restoreDetail = 'Create a backup before you make important changes to your website.';
      if (last) {
        restoreLabel = 'Not tested';
        restoreDetail = 'A backup exists, but no restore test has confirmed it can be used.';
      }
      if (passingProofMatchesLatest) {
        restoreLabel = passed.level === 'application' ? 'Website restore test passed' : 'Backup contents were restored';
        restoreDetail = passed.level === 'application'
          ? `The latest backup passed a test of the restored website ${ctx.formatAge(passed.at)}.`
          : `The latest backup's contents passed a restore test ${ctx.formatAge(passed.at)}. The website itself was not tested.`;
      } else if (latestAttemptMatchesLatest && latest.outcome === 'failed') {
        restoreLabel = 'Restore test needs attention';
        restoreDetail = 'The latest backup did not pass its most recent restore test. Contact your hosting provider before relying on it.';
      } else if (passed) {
        restoreLabel = 'Newest backup not tested';
        restoreDetail = 'An older backup passed a restore test, but the newest backup has not been tested yet.';
      }
      const offsiteState = status.offsite?.state;
      const offsiteLabel = offsiteState === 'verified' ? 'Separate copy confirmed'
        : offsiteState === 'pending' ? 'Separate copy uploading'
          : offsiteState === 'not_configured' ? 'No separate copy set up' : 'Separate copy not confirmed';
      const offsiteDetail = offsiteState === 'verified'
        ? 'A backup copy was saved outside this server.'
        : offsiteState === 'pending'
          ? 'The extra copy has not finished uploading yet.'
          : 'Ask your hosting provider whether another copy of your backups is configured.';
      return el('section', { className: 'recovery-status', 'aria-label': 'Backup status' }, [
        el('div', { className: 'section-heading' }, [el('h3', {}, 'Backup status'), ctx.badge(badge[0], badge[1])]),
        el('p', { className: 'panel-intro' }, 'A backup is a saved copy of your website and its database. A restore test checks whether that copy can be used.'),
        el('dl', { className: 'recovery-facts' }, [
          ['Latest backup', last ? ctx.formatAge(last.created_at || last.verified_at) : 'None', last ? last.verified_at ? `Integrity check passed ${ctx.formatAge(last.verified_at)}.` : 'Integrity check has not been confirmed.' : 'Create a backup to save a copy of this website.'],
          ['Restore test', restoreLabel, restoreDetail],
          ['Copy outside this server', offsiteLabel, offsiteDetail],
        ].map(([label, value, note]) => el('div', {}, [
          el('dt', {}, label), el('dd', {}, [el('strong', {}, value), el('small', {}, note)]),
        ]))),
      ]);
    }
    const facts = [
      ['Evidence level', evidenceLevelLabels[status.confidence_level] || 'Unknown',
        passed ? `Strongest proof for ${passed.backup}; the offsite restore step is tracked separately.` : 'No successful restore test is recorded.'],
      ['Last successful backup', last ? ctx.formatAge(last.verified_at || last.created_at) : 'None',
        last ? `${last.name} · ${last.integrity === 'verified' ? 'signed' : 'unsigned manifest'} · archive verified${last.encrypted ? ' · encrypted' : ''}` : 'No validated backup is available'],
      ['Observed recovery-point age (RPO indicator)', Number.isFinite(status.recovery_point_age_seconds) ? `${Math.floor(status.recovery_point_age_seconds / 3600)}h ${Math.floor((status.recovery_point_age_seconds % 3600) / 60)}m` : 'Not measured', 'Age of the newest verified backup at this check; this is observed evidence, not an RPO guarantee.'],
      ['Last successful test', passed ? ctxAgeLabel(passed.at) : 'Never',
        passed ? `${passed.backup} · ${formatDuration(passed.duration_ms || status.measured_recovery_ms)} · ${passed.level === 'application' ? 'application proof' : 'archive-level rehearsal'}` : 'No successful restore test is recorded'],
      ['Can this backup be restored?', last ? restoreability : 'No — no successful backup', restoreabilityDetail],
      ['Offsite copy', offsiteLabels[status.offsite.state] || status.offsite.state,
        status.offsite.uploaded_at ? `Uploaded ${ctx.formatAge(status.offsite.uploaded_at)}; remote access is not being probed live.` : 'No confirmed upload for this backup.',
      ],
      ['Last successful remote restore', status.offsite.restore_verified_at ? ctx.formatAge(status.offsite.restore_verified_at) : 'Not recorded',
        status.offsite.restore_verified_at ? 'A files or database restore completed from the offsite copy; this does not by itself prove application health.' : 'No successful restore from this offsite copy is recorded.'],
      ['Last restore rehearsal', latest ? ctx.formatAge(latest.at) : 'Never',
        latest ? `${latest.outcome === 'passed' ? 'Passed' : 'Failed'} · ${latest.trigger} · ${latest.backup} · ${latest.level || 'level unavailable'}` : 'Use “Rehearse restore” on a backup below'],
      ['Measured recovery time (observed RTO)', passed ? formatDuration(passed.duration_ms || status.measured_recovery_ms) : '—',
        passed ? (passed.level === 'application' && status.last_backup?.name === passed.backup ? 'Application proof for the newest backup' : passed.level === 'application' ? 'Proof was for a different backup' : 'Archive-only rehearsal; full-site time unknown') : 'No passing rehearsal yet'],
      ['Proven recovery point', passed ? passed.backup : 'None proven',
        passed ? `${passed.level || 'archive'}-level recovery passed ${ctx.formatAge(passed.at)}. ${passed.level_description || ''}${last && passed.backup !== last.name ? ` Newest backup ${last.name} is not covered by this proof.` : ''}` : 'No backup has passed a restore rehearsal.'],
      ['Encryption key', status.encryption_key === 'healthy' ? 'Proven' : 'Not proven',
        status.encryption_key === 'healthy' ? 'A rehearsal decrypted an encrypted backup' : 'No encrypted backup has been rehearsed'],
    ];
    const proof = (passed || latest || {}).level_description;
    const evidenceChecks = Array.isArray(status.checks) ? status.checks : [];
    const evidenceLabel = (state) => state === 'pass' ? 'Verified' : state === 'warning' ? 'Needs attention' : 'Not tested';
    return el('section', { className: 'recovery-status', 'aria-label': 'Recovery status' }, [
      el('div', { className: 'section-heading' }, [el('h3', {}, 'Recovery status'), el('div', { className: 'recovery-badges' }, [
        recoveryBadge(status, ctx),
        el('span', { className: 'recovery-level' }, evidenceLevelLabels[status.confidence_level] || 'Evidence level unknown'),
      ])]),
      el('p', { className: 'panel-intro' }, status.summary),
      el('dl', { className: 'recovery-facts' }, facts.map(([label, value, note]) => el('div', {}, [
        el('dt', {}, label),
        el('dd', {}, [el('strong', {}, value), note ? el('small', {}, note) : null]),
      ]))),
      evidenceChecks.length ? el('div', { className: 'recovery-evidence' }, [
        el('h4', {}, 'Recovery evidence'),
        el('ol', { 'aria-label': 'Recovery evidence steps' }, evidenceChecks.map((check) => {
          const proof = [check.backup ? `Recovery point: ${check.backup}` : '', check.at ? `Tested ${ctxAgeLabel(check.at)}` : '', check.duration_ms ? `Elapsed ${formatDuration(check.duration_ms)}` : ''].filter(Boolean).join(' · ');
          return el('li', { 'data-state': check.status }, [
            el('span', { className: 'recovery-evidence-state' }, evidenceLabel(check.status)),
            el('strong', {}, check.name.replaceAll('_', ' ')),
            el('small', {}, check.detail),
            proof ? el('small', {}, proof) : null,
          ]);
        })),
      ]) : null,
      status.reasons.length ? el('ul', { className: 'resource-list', 'aria-label': 'Recovery findings' }, status.reasons.map((reason) => el('li', { className: 'resource-list-item' }, [
        el('div', { className: 'item-meta' }, [el('small', {}, reason)]),
      ]))) : null,
      el('details', { className: 'recovery-procedure' }, [
        el('summary', {}, 'Estimated recovery procedure'),
        el('p', { className: 'import-note' }, recoveryEstimate(status)),
        el('ol', {}, recoveryProcedure(status).map((step) => el('li', {}, step))),
      ]),
      proof ? el('p', { className: 'import-note' }, `${passed && status.last_backup?.name !== passed.backup ? `An earlier backup passed a rehearsal. ${passed.level_description}` : `What the passing rehearsal proves: ${proof}`}`) : null,
      el('p', { className: 'import-note' }, automaticRehearsalNote(status)),
    ]);
  }

  // ---------------------------------------------------------------------
  // Backups tab
  // ---------------------------------------------------------------------

  async function renderBackupsTab(site, panel, ctx) {
    const [data, recoveryStatus] = await Promise.all([
      ctx.getJSON(`/api/backups?site=${encodeURIComponent(site)}&limit=100`).catch((error) => ({ __error: error, backups: [] })),
      ctx.can('backup:read') ? ctx.getJSON(`/api/sites/recovery/${encodeURIComponent(site)}`).catch((error) => ({ __error: error })) : Promise.resolve(null),
    ]);
    const backups = (data.backups || []).sort((a, b) => new Date(b.created_at || b.verified_at) - new Date(a.created_at || a.verified_at));
    const output = ctx.statusOutput();
    const showActivityLink = (message, jobID, nextStep) => {
      output.replaceChildren(
        document.createTextNode(`${message}${jobID ? ` (job ${jobID})` : ''}. `),
        el('a', { href: '#activity', className: 'text-action' }, 'View Activity'),
        document.createTextNode(` ${nextStep}`),
      );
    };
    const cloneToStaging = async () => {
      try {
        const [overview, inventory] = await Promise.all([
          ctx.getJSON(`/api/sites/overview/${encodeURIComponent(site)}`),
          ctx.getJSON('/api/databases'),
        ]);
        const databases = (inventory.databases || []).filter((item) => item.site === site);
        if (!databases.length) throw new Error('No managed production database is registered to this site.');
        const confirmation = await ctx.confirmDangerous({
          title: `Clone ${site} to staging?`,
          message: 'StePanel creates a separate site identity and database, rewrites WordPress URLs, protects the route with Basic Auth and noindex, and records the production origin for later guarded promotion. Production files and database are read-only during cloning.',
          facts: [['Source site', site], ['Production databases', databases.map((item) => item.name).join(', ')]],
          confirmText: `CLONE ${site}`,
          actionLabel: 'Create staging clone',
          extraFields: [
            { name: 'staging_site', label: 'New staging site name', placeholder: `${site}-stage` },
            { name: 'domain', label: 'Staging domain', placeholder: 'staging.example.com' },
            { name: 'source_database', label: 'Production database', options: databases.map((item) => ({ value: item.name, label: item.name })) },
            { name: 'target_database', label: 'New staging database name', placeholder: `${site}_stage` },
            { name: 'target_user', label: 'New staging database user', placeholder: `${site}_stage` },
            { name: 'target_password', label: 'Staging database password', type: 'password', placeholder: '20–128 supported characters', pattern: window.StepanelAPI.DATABASE_PASSWORD_PATTERN, maxlength: 128, title: 'Use 20–128 characters: ASCII letters, digits, or !@#%^*_=+.,:-.' },
            { name: 'auth_user', label: 'Staging Basic Auth username', placeholder: 'reviewer' },
            { name: 'auth_password', label: 'Staging Basic Auth password', type: 'password', placeholder: '12–72 UTF-8 bytes', minBytes: 12, maxBytes: 72 },
          ],
        });
        if (!confirmation.confirmed) return;
        const values = confirmation.values;
        const stagingSite = values.staging_site.toLowerCase();
        if (!/^[a-z0-9_\-]{1,32}$/.test(stagingSite)) throw new Error('Staging site name must use lowercase letters, digits, dashes, or underscores.');
        output.textContent = 'Creating an isolated staging site and PHP-FPM pool…';
        const created = await ctx.runOperation('/api/sites', {
          site: stagingSite,
          template: 'php',
          account: overview.account || '',
          kind: overview.account ? 'addon' : '',
          domain: values.domain.toLowerCase(),
        }, (jobID) => showActivityLink('Staging site setup started', jobID, 'The same operation can be safely resumed if this page loses its connection.'));
        output.textContent = 'Copying WordPress files and cloning the database into the isolated staging account…';
        const result = await ctx.runOperation('/api/staging', {
          source: site,
          site: stagingSite,
          domain: values.domain.toLowerCase(),
          files: true,
          environment: true,
          database: true,
          source_database: values.source_database,
          target_database: values.target_database.toLowerCase(),
          target_user: values.target_user.toLowerCase(),
          target_password: values.target_password,
          no_index: true,
          basic_auth: true,
          auth_user: values.auth_user,
          auth_password: values.auth_password,
        });
        output.textContent = result.wordpress_promotion_ready
          ? `Staging is live at https://${result.domain}. Basic Auth and noindex are enabled. Its database is isolated, and promotion back to ${site} is available with a pre-promotion backup and retained prior database.`
          : `Staging site created at https://${result.domain}.`;
      } catch (error) {
        output.textContent = error.message;
      }
    };
    const promoteFromStaging = async () => {
      const sourceInput = await ctx.confirmDangerous({
        title: `Prepare promotion to ${site}`,
        message: 'Enter the StePanel staging site name. The preview checks the recorded production relationship and both managed database ownership records.',
        facts: [['Production site', site]],
        confirmText: site,
        actionLabel: 'Build promotion preview',
        extraFields: [{ name: 'source', label: 'Staging site name', placeholder: `${site}-stage` }],
      });
      if (!sourceInput.confirmed) return;
      const source = sourceInput.values.source.toLowerCase();
      output.textContent = 'Checking staging relationship and database ownership…';
      try {
        const preview = await ctx.postJSON('/api/staging/promote/preview', { source, site });
        const confirm = await ctx.confirmDangerous({
          title: `Promote ${source} to ${site}?`,
          message: `${preview.effects.join(' ')} ${preview.recovery_plan.join(' ')}`,
          facts: [['Production domain', preview.proposed.production_domain], ['Staging database', preview.proposed.source_database], ['Current production database', preview.before.active_production_database]],
          plan: preview,
          confirmText: `PROMOTE ${site}`,
          actionLabel: 'Queue guarded promotion',
        });
        if (!confirm.confirmed) return;
        output.textContent = 'Creating the production safety backup, candidate database, and transactional file cutover…';
        const result = await ctx.runOperation('/api/staging/promote', { source, site, preview_token: preview.preview_token });
        output.textContent = `Promotion completed for https://${result.domain}. Database ${result.database} passed WP-CLI validation. Previous database ${result.previous_database_retained} remains intact; safety backup ${result.safety_backup} is retained. Validate the public site before removing either recovery copy.`;
      } catch (error) {
        output.textContent = error.message;
      }
    };
    const restoreToStaging = async (backup, includeDatabase) => {
      const backupName = backup.name || backup.path;
      const databaseNames = (backup.databases || []).filter((name) => /^[A-Za-z0-9_]+$/.test(name));
      const fields = [
        { name: 'domain', label: 'Staging domain to activate', placeholder: 'staging.example.com', hint: 'Must already resolve to this server.' },
      ];
      if (includeDatabase) {
        fields.push(
          { name: 'database', label: 'Database dump', tag: 'select', options: databaseNames.map((name) => ({ value: name, label: name })), hint: 'Select the verified dump to import.' },
          { name: 'target_database', label: 'New database name', placeholder: `${site}_staging` },
          { name: 'target_user', label: 'New database user', placeholder: `${site}_staging` },
          { name: 'target_password', label: 'New database password', type: 'password', placeholder: '20–128 supported characters', pattern: window.StepanelAPI.DATABASE_PASSWORD_PATTERN, maxlength: 128, title: 'Use 20–128 characters: ASCII letters, digits, or !@#%^*_=+.,:-.' },
        );
      }
      const confirmation = await ctx.confirmDangerous({
        title: includeDatabase ? 'Restore files and database to staging?' : 'Restore to staging?',
        message: 'Files are restored into an isolated, no-index staging route. The live site is not touched.',
        facts: [['Backup', backupName], ['Site', site]],
        confirmText: `RESTORE ${site}`,
        actionLabel: includeDatabase ? 'Restore files + database' : 'Restore to staging',
        extraFields: fields,
      });
      if (!confirmation.confirmed) return;
      const values = confirmation.values || {};
      output.textContent = includeDatabase ? 'Restoring files and database to staging…' : 'Restoring to staging…';
      try {
        const result = await ctx.runOperation('/api/backups/restore-to-staging', {
          site, backup: backupName, domain: values.domain,
          ...(includeDatabase ? {
            database: values.database,
            target_database: values.target_database,
            target_user: values.target_user,
            target_password: values.target_password,
          } : {}),
        });
        output.textContent = `Staging restore is ready at ${result.domain || values.domain}. Production was not changed.`;
      } catch (error) { output.textContent = error.message; }
    };

    panel.replaceChildren(
      recoveryStatus && recoveryStatus.__error ? errorState('Recovery status', recoveryStatus.__error) : recoveryStatus ? renderRecoveryStatus(recoveryStatus, ctx) : null,
      el('p', { className: 'panel-intro' }, ctx.isAdministrator
        ? 'Backups are checksummed and, when a signing key is configured, cryptographically signed and verified before they are trusted for restore.'
        : 'Create a backup before important changes. A file check confirms the backup can be read; it does not test restoring your whole website. You can preview a restore on a separate test site without changing the live website.'),
      el('div', { className: 'workspace-panel-actions' }, [
        ctx.isAdministrator && ctx.can('site:deploy') ? ctx.button('Clone WordPress to staging', cloneToStaging) : null,
        ctx.isAdministrator && ctx.can('site:deploy') ? ctx.button('Promote staging to production', promoteFromStaging, { className: 'danger' }) : null,
        !ctx.isAdministrator && ctx.can('site:deploy') ? el('details', { className: 'recovery-procedure' }, [
          el('summary', {}, 'Advanced staging tools'),
          el('div', { className: 'workspace-panel-actions' }, [
            ctx.button('Clone WordPress to a test site', cloneToStaging),
            ctx.button('Promote a test site to production', promoteFromStaging, { className: 'danger' }),
          ]),
        ]) : null,
        ctx.can('backup:create') ? ctx.button(ctx.isAdministrator ? 'Create verified backup' : 'Create backup now', async () => {
          output.textContent = 'Creating a verified backup…';
          try {
            await ctx.runOperation('/api/backups', { site, include_databases: true }, (jobID) => {
              showActivityLink(
                ctx.isAdministrator ? 'Backup queued' : 'The backup of your website and database has started',
                jobID,
                'Return to Backups after it finishes to see the result.',
              );
            });
            output.textContent = 'Backup completed. Refresh Backups to review the verified result.';
          } catch (error) { output.textContent = error.message; }
        }) : null,
      ]),
      output,
      data.__error ? errorState('Backup inventory', data.__error) : el('ul', { className: 'resource-list' }, backups.length ? backups.map((backup) => el('li', { className: 'resource-list-item' }, [
        el('div', { className: 'item-meta' }, [
          el('strong', {}, backup.name || (backup.path || '').split('/').pop() || 'Backup'),
          el('small', {}, ctx.isAdministrator
            ? backup.verified_at ? `Verified ${ctx.formatAge(backup.verified_at)}` : 'Not yet verified'
            : backup.verified_at ? `File check passed ${ctx.formatAge(backup.verified_at)}` : 'File check not completed'),
        ]),
        el('div', { className: 'item-actions' }, [
          ctx.isAdministrator && ctx.can('backup:read') ? ctx.button('Verify', async () => {
            output.textContent = 'Verifying…';
            try { await ctx.postJSON('/api/backups/verify', { site, backup: backup.name || backup.path }); output.textContent = 'Backup verified.'; } catch (error) { output.textContent = error.message; }
          }) : null,
          ctx.can('backup:restore') ? ctx.button(ctx.isAdministrator ? 'Test restore' : 'Check backup files', async () => {
            output.textContent = ctx.isAdministrator ? 'Testing restore…' : 'Checking backup files…';
            try {
              await ctx.runOperation('/api/backups/rehearse', { site, backup: backup.name || backup.path }, (jobID) => {
                showActivityLink(
                  ctx.isAdministrator ? 'Restore test queued' : 'Backup file check started. Your live website was not changed',
                  jobID,
                  ctx.isAdministrator
                    ? 'Return to Backups to review recovery status.'
                    : 'Return to Backups to see whether the backup files could be read. This does not test restoring the website or database.',
                );
              });
              output.textContent = 'Backup check completed. Refresh Backups to review recovery status.';
            } catch (error) { output.textContent = error.message; }
          }) : null,
          ctx.can('backup:restore') ? ctx.button(ctx.isAdministrator ? 'Restore to staging' : 'Preview files on a test site', () => restoreToStaging(backup, false)) : null,
          (backup.databases || []).length && ctx.can('backup:restore') ? ctx.button(ctx.isAdministrator ? 'Restore files + database' : 'Preview site + database on a test site', () => restoreToStaging(backup, true)) : null,
        ]),
      ])) : [el('li', { className: 'empty-state' }, 'No backups yet. Create one above.')]),
    );
  }


  Object.assign(shared, {
    confidenceBadges, offsiteLabels, evidenceLevelLabels, formatDuration,
    recoveryBadge, recoveryProcedure, recoveryEstimate, ctxAgeLabel,
    automaticRehearsalNote, renderRecoveryStatus, renderBackupsTab,
  });
})();
