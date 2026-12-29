(() => {
  'use strict';
  const form = document.querySelector('#cpmoveForm');
  if (!form) return;
  const status = document.querySelector('#cpmoveStatus');
  const result = document.querySelector('#cpmoveResult');
  const label = document.querySelector('#cpmoveFileLabel');
  const button = form.querySelector('button[type="submit"]');
  const file = form.querySelector('input[name="backup"]');
  const user = form.querySelector('input[name="username"]');
  const userHint = document.querySelector('#cpmoveUsernameHint');
  const database = form.querySelector('input[name="restore_databases"]');
  const importConfirmation = form.querySelector('#cpmoveConfirm');
  const importConfirmationLabel = form.querySelector('#cpmoveConfirmLabel');
  let inspection;
  let archiveSelectionRevision = 0;
  let resumeUpload;
  let uploadID = '';
  let currentPreview;
  let destinationPlan;
  let destinationToken = '';
  let destinationPlanRevision = 0;
  let destinationPlanning;
  let sourceScanning;
  const activeImports = new Map();
  const submittedPlans = new Set();
  let detectedAccountPrefill = '';
  const accountOverrides = new Map();
  const accountOverrideStorageKey = (id) => `stepanel:cpmove:destination:${encodeURIComponent(document.body.dataset.operator || 'unknown')}:${encodeURIComponent(id)}`;
  const clearAccountOverride = (id) => {
    accountOverrides.delete(id);
    try { localStorage.removeItem(accountOverrideStorageKey(id)); } catch (_) { /* browser storage may be disabled */ }
  };
  const preview = document.createElement('section');
  preview.className = 'migration-preview';
  preview.setAttribute('aria-label', 'Migration preview');
  status.after(preview);

  const cancelUpload = document.createElement('button');
  cancelUpload.type = 'button';
  cancelUpload.className = 'import-upload-cancel';
  cancelUpload.textContent = 'Cancel upload';
  cancelUpload.hidden = true;
  file.closest('.file-input').after(cancelUpload);

  const formatBytes = (bytes) => {
    if (!Number.isFinite(bytes) || bytes < 0) return 'unknown size';
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let value = bytes;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++; }
    return `${value.toFixed(unit ? 1 : 0)} ${units[unit]}`;
  };
  const sha256Hex = async (blob) => {
    if (!window.crypto?.subtle) throw new Error('Secure browser checksum support is required to upload migration archives. Open StePanel over HTTPS.');
    const digest = await window.crypto.subtle.digest('SHA-256', await blob.arrayBuffer());
    return Array.from(new Uint8Array(digest), (byte) => byte.toString(16).padStart(2, '0')).join('');
  };
  const buildChunkManifest = async (source, chunkSize, signal) => {
    const chunks = [];
    for (let offset = 0; offset < source.size; offset += chunkSize) {
      if (signal.aborted) throw { kind: 'aborted', message: 'Archive fingerprinting was cancelled.' };
      chunks.push(await sha256Hex(source.slice(offset, Math.min(offset + chunkSize, source.size))));
      const checked = Math.min(offset + chunkSize, source.size);
      StepanelUI.setStatus(status, `Fingerprinting archive for safe resumable upload… ${Math.floor(checked * 100 / source.size)}% (${formatBytes(checked)} of ${formatBytes(source.size)} read before transfer). You can cancel this preparation.`, 'pending');
    }
    return chunks;
  };

  const stagedSection = document.createElement('section');
  stagedSection.className = 'staged-migrations';
  stagedSection.setAttribute('aria-label', 'Staged migration uploads');
  const stagedHeading = document.createElement('h3');
  stagedHeading.textContent = 'Staged uploads';
  const stagedDescription = document.createElement('p');
  stagedDescription.textContent = 'Interrupted transfers are kept for up to seven days (subject to the server retention setting); completed archives are kept for 24 hours. Both survive a page refresh or sign-in renewal.';
  const stagedStatus = document.createElement('p');
  stagedStatus.className = 'import-note';
  stagedStatus.setAttribute('role', 'status');
  stagedStatus.setAttribute('aria-live', 'polite');
  const stagedRefresh = document.createElement('button');
  stagedRefresh.type = 'button';
  stagedRefresh.className = 'quiet-action';
  stagedRefresh.textContent = 'Refresh staged uploads';
  const stagedSearch = document.createElement('input');
  stagedSearch.type = 'search'; stagedSearch.placeholder = 'Filter by archive name'; stagedSearch.setAttribute('aria-label', 'Filter staged uploads by archive name');
  const stagedMore = document.createElement('button');
  stagedMore.type = 'button'; stagedMore.className = 'quiet-action'; stagedMore.textContent = 'Load more uploads'; stagedMore.hidden = true;
  const stagedList = document.createElement('ul');
  stagedList.setAttribute('aria-live', 'polite');
  stagedSection.append(stagedHeading, stagedDescription, stagedSearch, stagedRefresh, stagedStatus, stagedList, stagedMore);
  form.prepend(stagedSection);

  const operationResults = document.createElement('section');
  operationResults.className = 'migration-operations';
  operationResults.setAttribute('aria-label', 'Migration operations');
  result.after(operationResults);

  const syncImportButton = () => {
    const activeForSelection = uploadID && [...activeImports.values()].some((operation) => operation.uploadID === uploadID);
    const planWasSubmitted = uploadID && submittedPlans.has(`${uploadID}:${destinationPlanRevision}`);
    button.disabled = !uploadID || !destinationPlan || destinationPlan.status !== 'ready' ||
      !destinationToken || !importConfirmation.checked || Boolean(activeForSelection) || Boolean(planWasSubmitted);
  };

  const formatAgeSeconds = (seconds) => {
    if (!Number.isFinite(seconds) || seconds < 0) return 'unknown';
    if (seconds < 60) return `${Math.floor(seconds)} seconds`;
    if (seconds < 3600) return `${Math.floor(seconds / 60)} minutes`;
    if (seconds < 86400) return `${Math.floor(seconds / 3600)} hours`;
    return `${Math.floor(seconds / 86400)} days`;
  };

  const awaitCPMoveInspection = async (result, signal) => {
    if (result?.inspection) return result.inspection;
    if (!result?.inspection_job_id) throw new Error('StePanel did not return a durable archive verification job. Refresh Staged uploads and try again.');
    const job = await StepanelJobs.wait(result.inspection_job_id, { signal });
    if (job.state !== 'completed') throw new Error(job.error || `Archive verification ${job.state}. Check Operations before retrying.`);
    if (job.output?.success === false) throw Object.assign(new Error(job.output.error || 'Backup archive could not be inspected.'), { status: 422 });
    const inspection = job.output;
    if (!inspection || !inspection.upload_id) throw new Error('Archive verification completed without an inspection result. Refresh Staged uploads.');
    return inspection;
  };

  const cancellableDelay = (milliseconds, signal) => new Promise((resolve, reject) => {
    if (signal?.aborted) return reject(Object.assign(new Error('The request was cancelled.'), { kind: 'aborted' }));
    const timer = setTimeout(() => {
      signal?.removeEventListener('abort', abort);
      resolve();
    }, milliseconds);
    const abort = () => {
      clearTimeout(timer);
      signal?.removeEventListener('abort', abort);
      reject(Object.assign(new Error('The request was cancelled.'), { kind: 'aborted' }));
    };
    signal?.addEventListener('abort', abort, { once: true });
  });

  const requestWithRetryAfter = async (path, options, signal, onRetry) => {
    for (let attempt = 0; ; attempt += 1) {
      try {
        return await StepanelAPI.request(path, { ...options, signal });
      } catch (error) {
        if (error.status !== 409 || error.retryAfter === null || error.retryAfter === undefined || attempt >= 5) throw error;
        onRetry?.(attempt + 1, error);
        const retryAfter = Math.min(30, Math.max(1, Number(error.retryAfter) || 1));
        await cancellableDelay(retryAfter * 1000, signal);
      }
    }
  };

  const finalizeCPMoveUpload = async (id, signal) => requestWithRetryAfter(
    `/api/cpmove/uploads/${encodeURIComponent(id)}`,
    { method: 'POST', json: {}, timeout: 31 * 60 * 1000 },
    signal,
    (attempt) => StepanelUI.setStatus(status, `Upload complete. Waiting for the archive verification slot (${attempt}/5)…`, 'pending'),
  );

  const summary = (info) => [
    info.has_home ? 'website files found' : 'no website files detected',
    window.StepanelUI.plural(info.database_count || 0, 'database dump'),
    window.StepanelUI.plural(info.mailbox_count || 0, 'mailbox', 'mailboxes'),
    window.StepanelUI.plural(info.dns_zone_count || 0, 'DNS zone file'),
    window.StepanelUI.plural(info.cron_job_count || 0, 'cron schedule'),
  ].join(', ');

  const applyDetectedAccount = (info) => {
    const detected = String(info?.detected_user || '');
    const upload = String(info?.upload_id || '');
    let savedOverride = upload ? accountOverrides.get(upload) : '';
    if (upload && !savedOverride) {
      try { savedOverride = localStorage.getItem(accountOverrideStorageKey(upload)) || ''; } catch (_) { savedOverride = ''; }
      if (!/^[a-z0-9_-]{1,32}$/.test(savedOverride)) savedOverride = '';
      if (savedOverride) accountOverrides.set(upload, savedOverride);
    }
    if (upload && savedOverride) {
      user.value = savedOverride;
      detectedAccountPrefill = '';
      if (userHint) userHint.textContent = `Saved in this browser for this archive: ${user.value}. Change it if needed.`;
      return;
    }
    if (!/^[a-z0-9_-]{1,32}$/.test(detected)) return;
    if (user.value && user.value !== detectedAccountPrefill) {
      if (userHint) userHint.textContent = `Backup account “${detected}” detected. Keep “${user.value}” to use another account on this server.`;
      return;
    }
    user.value = detected;
    detectedAccountPrefill = detected;
    if (userHint) userHint.textContent = `Suggested from the backup: ${detected}. Change it only if this migration should use a different account on this server.`;
  };

  const renderMigrationEvidence = (items) => {
    const section = document.createElement('section');
    section.className = 'migration-evidence';
    const heading = document.createElement('h3');
    heading.textContent = 'Migration evidence';
    section.append(heading);
    (items || []).forEach((item) => {
      const article = document.createElement('article');
      article.className = `migration-evidence-item migration-evidence-${item.status || 'unknown'}`;
      const title = document.createElement('strong');
      title.textContent = `${String(item.category || 'component').replaceAll('_', ' ')} · ${item.status || 'unknown'}`;
      article.append(title);
      [['Source', item.source_items], ['Imported', item.imported_items], ['Skipped', item.skipped_items]].forEach(([labelText, values]) => {
        if (!values || !values.length) return;
        const labelNode = document.createElement('small');
        labelNode.textContent = `${labelText}:`;
        const list = document.createElement('ul');
        values.forEach((value) => {
          const row = document.createElement('li');
          row.textContent = value;
          list.append(row);
        });
        article.append(labelNode, list);
      });
      if (item.omitted_item_count) {
        const omitted = document.createElement('small');
        omitted.textContent = `${item.omitted_item_count} additional item(s) omitted from this bounded job summary.`;
        article.append(omitted);
      }
      if (item.details) {
        const detail = document.createElement('p');
        detail.textContent = item.details;
        article.append(detail);
      }
      section.append(article);
    });
    return section;
  };

  const renderPreview = (info) => {
    preview.replaceChildren();
    const heading = document.createElement('h3'); heading.textContent = 'Transfer plan'; preview.append(heading);
    const checks = document.createElement('ul'); checks.className = 'migration-checks';
    (info.compatibility || []).forEach((check) => {
      const row = document.createElement('li'); row.dataset.state = check.status || 'unknown';
      const title = document.createElement('strong'); title.textContent = `${check.status || 'unknown'} · ${check.name}`;
      const detail = document.createElement('span'); detail.textContent = check.details || '';
      row.append(title, detail); checks.append(row);
    });
    preview.append(checks);
    const list = document.createElement('ul'); list.className = 'migration-plan';
    (info.components || []).forEach((component) => {
      const row = document.createElement('li'); row.dataset.disposition = component.planned_disposition;
      const name = document.createElement('strong'); name.textContent = `${component.planned_disposition} · ${component.category.replaceAll('_', ' ')}`;
      const source = document.createElement('span'); source.textContent = component.source;
      const details = document.createElement('small'); details.textContent = component.details || '';
      row.append(name, source, details); list.append(row);
    });
    preview.append(list);
    const destination = document.createElement('section'); destination.className = 'migration-destination-plan';
    const destinationHeading = document.createElement('h4'); destinationHeading.textContent = 'Destination and recovery plan'; destination.append(destinationHeading);
    const destinationStatus = document.createElement('p'); destinationStatus.setAttribute('role', 'status'); destination.append(destinationStatus);
    const planButton = document.createElement('button'); planButton.type = 'button'; planButton.className = 'button-secondary'; planButton.textContent = 'Check destination and build plan';
    const planDetails = document.createElement('div'); destination.append(planButton, planDetails); preview.append(destination);
    const renderDestinationPlan = (plan) => {
      planDetails.replaceChildren();
      const summary = document.createElement('p'); summary.textContent = `${plan.status === 'ready' ? 'Ready for review' : 'Blocked'} · target account ${plan.target_account} · ${formatBytes(plan.archive_bytes)} compressed · ${formatBytes(plan.expanded_bytes)} expanded · estimated free space required ${formatBytes(plan.required_free_bytes || 0)}${plan.restore_databases ? ` · database growth estimate ${formatBytes(plan.database_bytes || 0)}` : ' · database dumps will not be restored'}`; planDetails.append(summary);
      renderTable(planDetails, 'Resolved destination mappings', plan.domain_mappings, [['Source domain', 'source_domain'], ['Type', 'kind'], ['Source document root', 'source_document_root'], ['Destination', 'destination'], ['Status', 'status'], ['Notes', 'details']]);
      [['Blockers', plan.blockers], ['Review before cutover', plan.warnings], ['Rollback and recovery', plan.rollback_plan]].forEach(([title, items]) => { if (!items?.length) return; const section = document.createElement('section'); const h = document.createElement('h5'); h.textContent = title; section.append(h); const ul = document.createElement('ul'); items.forEach((item) => { const li = document.createElement('li'); li.textContent = item; ul.append(li); }); section.append(ul); planDetails.append(section); });
      destinationToken = plan.preview_token || '';
      importConfirmation.checked = false;
      importConfirmation.disabled = plan.status !== 'ready' || !destinationToken;
      importConfirmationLabel.textContent = plan.status === 'ready'
        ? `I reviewed the plan and authorize importing this backup to hosting account ${plan.target_account}. I understand its files may be replaced.`
        : 'Review the destination plan before authorizing this import.';
      syncImportButton();
      destinationStatus.textContent = plan.status === 'ready' ? 'Plan is signed for these current inputs and expires shortly. Rebuild it after changing the target or database option.' : 'Resolve the blockers before importing.';
      const report = { generated_at: new Date().toISOString(), phase: 'destination_plan', source: currentPreview, destination_plan: plan };
      addReportDownloads(report, planDetails);
    };
    planButton.addEventListener('click', async () => {
      if (!uploadID) return;
      if (!user.reportValidity()) return;
      const revision = ++destinationPlanRevision;
      const selectedUpload = uploadID;
      destinationPlanning?.abort();
      const controller = new AbortController();
      destinationPlanning = controller;
      planButton.disabled = true; button.disabled = true; destinationToken = '';
      importConfirmation.checked = false; importConfirmation.disabled = true;
      destinationStatus.textContent = 'Checking account ownership, site-name collisions, database support, and disk capacity…';
      try {
        let plan;
        for (let attempt = 0; attempt < 5; attempt += 1) {
          plan = await requestWithRetryAfter('/api/cpmove/plan', {
            method: 'POST',
            json: { upload_id: selectedUpload, username: user.value.trim(), restore_databases: database.checked && !database.disabled },
          }, controller.signal, (retry) => {
            if (revision === destinationPlanRevision && selectedUpload === uploadID) {
              destinationStatus.textContent = `Destination check is busy. Retrying safely (${retry}/5)…`;
            }
          });
          if (plan?.inspection_state !== 'pending') break;
          destinationStatus.textContent = 'Verifying the uploaded archive before building its destination plan…';
          await awaitCPMoveInspection(plan, controller.signal);
          if (revision !== destinationPlanRevision || selectedUpload !== uploadID) return;
        }
        if (plan?.inspection_state === 'pending') throw new Error('Archive verification is still running. Retry building the destination plan in a moment.');
        if (revision !== destinationPlanRevision || selectedUpload !== uploadID) return;
        destinationPlan = plan;
        renderDestinationPlan(destinationPlan);
      } catch (error) {
        if (revision === destinationPlanRevision && selectedUpload === uploadID) destinationStatus.textContent = `Could not build destination plan: ${error.message}`;
      } finally {
        if (destinationPlanning === controller) destinationPlanning = null;
        if (revision === destinationPlanRevision) planButton.disabled = false;
        syncImportButton();
      }
    });
    const report = { generated_at: new Date().toISOString(), phase: 'pre_migration', ...info };
    addReportDownloads(report, preview);
    renderTable(preview, 'Domain mapping', info.domain_mappings, [
      ['Source domain', 'source_domain'], ['Type', 'kind'], ['Source document root', 'source_document_root'], ['Destination plan', 'destination'], ['Status', 'status'], ['Notes', 'details'],
    ]);
    renderTable(preview, 'Database version checks', info.database_versions, [
      ['Database', 'database'], ['Source family/version', (item) => [item.source_family, item.source_version].filter(Boolean).join(' ') || 'unknown'], ['Destination version', 'destination_version'], ['Assessment', 'status'], ['Notes', 'details'],
    ]);
    renderTable(preview, 'Mailbox validation', info.mailbox_validation, [
      ['Mailbox', 'address'], ['Maildir layout', 'maildir_layout'], ['Messages', 'message_files'], ['Data size', (item) => formatBytes(item.bytes || 0)], ['Assessment', 'status'], ['Notes', 'details'],
    ]);
    renderTable(preview, 'DNS cutover checklist', info.dns_cutover_checklist, [
      ['Step', 'step'], ['Status', 'status'], ['Action', 'detail'],
    ]);
    renderTable(preview, 'DNS source and destination comparison', info.dns_comparisons, [
      ['Zone', 'zone'], ['Source evidence', 'source_status'], ['Destination comparison', 'destination_status'], ['Details', 'details'],
    ]);
    renderTable(preview, 'TLS certificate differences (metadata only)', info.tls_certificates, [
      ['Hostnames', (item) => (item.domains || []).join(', ') || 'unknown'], ['Source status', 'status'], ['Expires', (item) => item.not_after ? new Date(item.not_after).toLocaleDateString() : 'unknown'], ['Destination', 'destination_status'], ['SHA-256 fingerprint', 'fingerprint_sha256'], ['Details', 'details'],
    ]);
    if (info.tls_certificate_omitted_count) {
      const omitted = document.createElement('p'); omitted.className = 'migration-report-summary';
      omitted.textContent = `${info.tls_certificate_omitted_count} additional TLS certificate file(s) were omitted by inspection limits.`;
      preview.append(omitted);
    }
    if (info.source_scan_recommended) renderSourceScanForm(preview, report);
  };

  let stagedLoadRevision = 0;
  let stagedOffset = 0;
  let stagedTotal = 0;
  const loadStagedUploads = async (append = false) => {
    const revision = ++stagedLoadRevision;
    if (!append) stagedOffset = 0;
    stagedRefresh.disabled = true;
    stagedStatus.textContent = 'Checking for staged migration uploads…';
    try {
      const query = new URLSearchParams({ limit: '20', offset: String(stagedOffset), q: stagedSearch.value.trim() });
      const data = await StepanelAPI.get(`/api/cpmove/uploads?${query}`, { cache: 'no-store' });
      if (revision !== stagedLoadRevision) return;
      const uploads = Array.isArray(data.uploads) ? data.uploads : [];
      if (!append) stagedList.replaceChildren();
      stagedTotal = Number.isFinite(data.total) ? data.total : uploads.length;
      stagedOffset = Number.isFinite(data.next_offset) ? data.next_offset : stagedOffset + uploads.length;
      stagedStatus.textContent = stagedTotal
        ? `Showing ${Math.min(stagedOffset, stagedTotal)} of ${stagedTotal} staged upload${stagedTotal === 1 ? '' : 's'}.`
        : 'No staged migration uploads are available.';
      uploads.forEach((upload) => {
        const row = document.createElement('li');
        const resume = document.createElement('button');
        resume.type = 'button';
        resume.className = 'button-secondary';
        resume.textContent = upload.complete
          ? upload.inspection_state === 'pending'
            ? `View verification ${upload.filename}`
            : upload.inspection_state === 'failed'
              ? `Verification failed: ${upload.filename}`
              : upload.inspection_state === 'retryable'
                ? `Retry verification ${upload.filename}`
              : upload.inspection_state === 'unavailable'
                ? `Status unavailable: ${upload.filename}`
              : `Continue ${upload.filename} · ${formatBytes(upload.size)}`
          : upload.restart_required
            ? `Restart ${upload.filename} · previous transfer needs verification`
            : `Resume ${upload.filename} · ${formatBytes(upload.uploaded_bytes)} of ${formatBytes(upload.size)}`;
        const expires = document.createElement('small');
        expires.textContent = upload.inspection_state === 'pending'
          ? ` Verifying archive contents; it will remain available until verification finishes. ${upload.inspection_job_id ? `Operation ${upload.inspection_job_id}.` : ''}`
          : upload.inspection_state === 'failed'
            ? ` Archive verification failed${upload.inspection_error ? `: ${upload.inspection_error}` : ''}. Discard this archive and upload a valid backup.`
            : upload.inspection_state === 'retryable'
              ? ` Verification stopped before producing a result${upload.inspection_error ? `: ${upload.inspection_error}` : ''}. Retry verification; the archive remains unchanged.`
              : upload.inspection_state === 'unavailable'
                ? ` Verification status is unavailable${upload.inspection_error ? `: ${upload.inspection_error}` : ''}. Keep this archive and refresh later; do not discard it while the operation state is unknown.`
            : upload.inspection_state === 'ready'
              ? ` Verified and ready to import. Available until ${new Date(upload.expires_at).toLocaleString()}.`
              : ` Available until ${new Date(upload.expires_at).toLocaleString()}.`;
        const discard = document.createElement('button');
        discard.type = 'button'; discard.className = 'quiet-action'; discard.textContent = 'Discard';
        discard.setAttribute('aria-label', `Discard ${upload.filename}`);
        discard.addEventListener('click', async () => {
          discard.disabled = true;
          try {
            await StepanelAPI.request(`/api/cpmove/uploads/${encodeURIComponent(upload.id)}`, { method: 'DELETE' });
            clearAccountOverride(upload.id);
            if (uploadID === upload.id) {
              clearSelectedArchive();
              resumeUpload = null;
              file.value = '';
              file.required = true;
              label.textContent = 'Choose cPanel backup (.tar.gz)';
              StepanelUI.setStatus(status, 'The selected staged archive was discarded. Choose another archive to continue.');
            } else if (resumeUpload?.id === upload.id) {
              resumeUpload = null;
            }
            await loadStagedUploads();
          }
          catch (error) { stagedStatus.textContent = `Could not discard ${upload.filename}: ${error.message}`; discard.disabled = false; }
        });
        resume.disabled = upload.inspection_state === 'failed' || upload.inspection_state === 'unavailable';
        resume.addEventListener('click', async () => {
          if (upload.inspection_state === 'failed') return;
          resume.disabled = true;
          if (!upload.complete) {
            clearSelectedArchive();
            resumeUpload = upload;
            file.click();
            resume.disabled = false;
            return;
          }
          const revision = clearSelectedArchive();
          resumeUpload = null;
          label.textContent = `Staged: ${upload.filename}`;
          StepanelUI.setStatus(status, 'Checking the saved archive before continuing…', 'pending');
          const controller = new AbortController();
          inspection = controller;
          try {
            const inspectionResult = await requestWithRetryAfter('/api/cpmove/inspect', {
              method: 'POST', json: { upload_id: upload.id },
            }, controller.signal, (attempt) => StepanelUI.setStatus(status, `Archive verification is busy. Retrying safely (${attempt}/5)…`, 'pending'));
            const info = await awaitCPMoveInspection(inspectionResult, controller.signal);
            if (revision !== archiveSelectionRevision) return;
            uploadID = info.upload_id;
            currentPreview = info;
            info.archive = upload.filename;
            applyDetectedAccount(info);
            file.required = false;
            renderPreview(info);
            if (!database.disabled && info.database_count > 0) database.checked = true;
            StepanelUI.setStatus(status, `Saved archive ready: ${summary(info)}. Build the destination plan to continue.`, 'success');
          } catch (error) {
            if (revision === archiveSelectionRevision) StepanelUI.setStatus(status, `Could not continue this staged upload: ${error.message}`, 'error');
            resume.disabled = false;
          } finally {
            if (inspection === controller) inspection = null;
            resume.disabled = false;
          }
        });
        row.append(resume, expires, discard);
        stagedList.append(row);
      });
      stagedMore.hidden = stagedOffset >= stagedTotal;
    } catch (error) {
      if (revision !== stagedLoadRevision) return;
      stagedList.replaceChildren();
      stagedStatus.textContent = `Staged-upload inventory is unavailable: ${error.message}. Select Refresh staged uploads to try again.`;
    } finally {
      if (revision === stagedLoadRevision) stagedRefresh.disabled = false;
    }
  };
  stagedRefresh.addEventListener('click', () => loadStagedUploads(false));
  stagedMore.addEventListener('click', () => loadStagedUploads(true));
  let stagedSearchTimer;
  stagedSearch.addEventListener('input', () => { clearTimeout(stagedSearchTimer); stagedSearchTimer = setTimeout(() => loadStagedUploads(false), 200); });
  loadStagedUploads();
  let lastMigrationNavigationRefresh = 0;
  const refreshStagedUploadsOnNavigation = () => {
    const now = Date.now();
    if (now - lastMigrationNavigationRefresh < 100) return;
    lastMigrationNavigationRefresh = now;
    loadStagedUploads();
  };
  window.addEventListener('hashchange', () => {
    if (location.hash === '#migrations') refreshStagedUploadsOnNavigation();
  });
  document.querySelectorAll('.workspace-nav a[href="#migrations"]').forEach((link) => {
    link.addEventListener('click', refreshStagedUploadsOnNavigation);
  });

  const renderTable = (parent, titleText, rows, columns) => {
    if (!rows || !rows.length) return;
    const section = document.createElement('section'); section.className = 'migration-preview';
    const title = document.createElement('h3'); title.textContent = titleText; section.append(title);
    const table = document.createElement('table'); table.className = 'migration-report-table';
    const thead = document.createElement('thead'); const head = document.createElement('tr');
    columns.forEach(([labelText]) => { const th = document.createElement('th'); th.scope = 'col'; th.textContent = labelText; head.append(th); });
    thead.append(head); table.append(thead);
    const tbody = document.createElement('tbody');
    rows.forEach((item) => {
      const row = document.createElement('tr');
      columns.forEach(([, value]) => { const cell = document.createElement('td'); const content = typeof value === 'function' ? value(item) : item[value]; cell.textContent = content == null || content === '' ? '—' : String(content); row.append(cell); });
      tbody.append(row);
    });
    table.append(tbody); section.append(table); parent.append(section);
  };

  const markdownReport = (report) => {
    const safeLine = (value) => String(value || '').replace(/[\r\n|]/g, ' ').trim();
    const lines = [`# StePanel migration evidence`, ``, `- Phase: ${safeLine(report.phase || 'pre_migration')}`, `- Generated: ${safeLine(report.generated_at || new Date().toISOString())}`, `- Archive: ${safeLine(report.source_archive || report.archive || 'uploaded cPanel archive')}`, `- SHA-256: ${safeLine(report.archive_sha256 || 'not calculated in preview')}`, ''];
    const addTable = (title, rows, columns) => {
      if (!rows || !rows.length) return;
      lines.push(`## ${title}`, '', `| ${columns.map(([, label]) => label).join(' | ')} |`, `| ${columns.map(() => '---').join(' | ')} |`);
      rows.forEach((row) => lines.push(`| ${columns.map(([key]) => String(typeof key === 'function' ? key(row) : (row[key] ?? '—')).replaceAll('|', '\\|').replaceAll('\n', ' ')).join(' | ')} |`));
      lines.push('');
    };
    addTable('Compatibility', report.compatibility, [['status', 'Status'], ['name', 'Check'], ['details', 'Details']]);
    addTable('Domain mapping', report.domain_mappings, [['source_domain', 'Source'], ['kind', 'Type'], ['source_document_root', 'Source root'], ['destination', 'Destination'], ['status', 'Status'], ['details', 'Notes']]);
    addTable('Database versions', report.database_versions, [[(r) => `${r.source_family || ''} ${r.source_version || 'unknown'}`.trim(), 'Source'], ['database', 'Database'], ['destination_version', 'Destination'], ['status', 'Status'], ['details', 'Notes']]);
    addTable('Mailbox validation', report.mailbox_validation, [['address', 'Mailbox'], ['maildir_layout', 'Layout'], ['message_files', 'Messages'], ['status', 'Status'], ['details', 'Notes']]);
    addTable('DNS cutover checklist', report.dns_cutover_checklist, [['step', 'Step'], ['status', 'Status'], ['detail', 'Action']]);
    addTable('DNS source/destination comparison', report.dns_comparisons, [['zone', 'Zone'], ['source_status', 'Source evidence'], ['destination_status', 'Destination comparison'], ['details', 'Details']]);
    addTable('TLS certificate differences (public metadata only)', report.tls_certificates, [[(r) => (r.domains || []).join(', ') || 'unknown', 'Hostnames'], ['status', 'Source status'], ['not_after', 'Source expiry'], ['destination_status', 'Destination'], ['fingerprint_sha256', 'SHA-256 fingerprint'], ['details', 'Details']]);
    addTable('Rollback and recovery checkpoints', report.rollback_checkpoints, [['name', 'Checkpoint'], ['status', 'State'], ['at', 'Recorded'], ['journal_id', 'Recovery journal'], ['details', 'Recovery guidance']]);
    addTable('Post-migration verification', report.post_migration_checks, [['status', 'Status'], ['name', 'Check'], ['details', 'Details']]);
    if (report.destination_plan) {
      lines.push('## Destination plan', '', `- Status: ${safeLine(report.destination_plan.status)}`, `- Target account: ${safeLine(report.destination_plan.target_account)}`, `- Required free space: ${safeLine(formatBytes(report.destination_plan.required_free_bytes || 0))}`, '');
      addTable('Resolved domain destinations', report.destination_plan.domain_mappings, [['source_domain','Source'],['kind','Type'],['destination','Destination'],['status','Status'],['details','Notes']]);
      for (const [heading, values] of [['Blockers', report.destination_plan.blockers], ['Warnings', report.destination_plan.warnings], ['Rollback plan', report.destination_plan.rollback_plan]]) if (values?.length) lines.push(`### ${heading}`, '', ...values.map((item) => `- ${safeLine(item)}`), '');
    }
    if (report.site_recovery_status) {
      const recovery = report.site_recovery_status;
      lines.push('## Site recovery evidence', '', `- Confidence: ${safeLine(recovery.confidence_level || 'unknown')}`, `- Measured recovery time (observed RTO): ${recovery.measured_recovery_ms ? `${(recovery.measured_recovery_ms / 1000).toFixed(1)} seconds` : 'not measured'}`, `- Observed recovery-point age (RPO indicator): ${Number.isFinite(recovery.recovery_point_age_seconds) ? `${recovery.recovery_point_age_seconds} seconds; not an RPO guarantee` : 'not measured'}`, `- Automatic rehearsal: ${recovery.automatic_rehearsals_enabled ? `${recovery.rehearsal_interval_hours} hour interval` : 'disabled'}`, `- Automatic application proof: ${recovery.automatic_application_proof_enabled ? 'configured' : 'not configured'}`, '');
    }
    addTable('Component dispositions', report.components, [['category', 'Component'], ['source', 'Source'], ['target', 'Destination'], ['disposition', 'Disposition'], ['details', 'Notes']]);
    if (report.source_scan) {
      const source = report.source_scan.source_inventory || {};
      const destination = report.source_scan.destination_inventory || {};
      lines.push('## Live source scan', '', `- Source host: ${source.hostname || 'unknown'}`, `- Source OS: ${[source.os?.name, source.os?.version].filter(Boolean).join(' ') || 'unknown'}`, `- Source PHP CLI: ${source.php?.version || 'unknown'} (${(source.php?.extensions || []).join(', ') || 'no extensions reported'})`, `- Destination PHP CLI: ${destination.php?.version || 'unknown'} (${(destination.php?.extensions || []).join(', ') || 'no extensions reported'})`, `- PHP-FPM note: PHP CLI extension/version comparison does not establish per-site PHP-FPM configuration.`, `- Source database: ${[source.database?.type, source.database?.version].filter(Boolean).join(' ') || 'unknown'}; version evidence: ${source.database?.version_source || 'unknown'}`, `- Destination database configuration: ${[destination.database?.type, destination.database?.version].filter(Boolean).join(' ') || 'unknown'}`, `- Ready for migration: ${report.source_scan.ready_for_migration ? 'yes, based on collected checks' : 'no or unknown'}`, '');
      addTable('Source scan findings', [...(report.source_scan.blockers || []), ...(report.source_scan.warnings || [])], [['severity', 'Severity'], ['title', 'Finding'], ['description', 'Details'], ['solution', 'Suggested action']]);
    }
    if (report.application_rehearsal) lines.push('## Application rehearsal', '', `**${report.application_rehearsal.status}** — ${report.application_rehearsal.details || ''}`, '');
    return `${lines.join('\n')}\n`;
  };

  const addReportDownloads = (report, parent) => {
    const links = document.createElement('div'); links.className = 'migration-report-downloads';
    const stem = `stepanel-migration-${String(report.user || 'report').replace(/[^a-z0-9_-]/gi, '-')}-${new Date().toISOString().replaceAll(':', '-')}`;
    [[`${stem}.json`, JSON.stringify(report, null, 2) + '\n', 'application/json', 'Download evidence (JSON)'], [
      `${stem}.md`, markdownReport(report), 'text/markdown;charset=utf-8', 'Download evidence (Markdown)',
    ]].forEach(([filename, content, type, text]) => {
      const link = document.createElement('a'); link.className = 'quiet-action'; link.textContent = text;
      link.href = URL.createObjectURL(new Blob([content], { type })); link.download = filename;
      link.addEventListener('click', () => setTimeout(() => URL.revokeObjectURL(link.href), 60000), { once: true }); links.append(link);
    });
    parent.append(links);
  };

  const renderSourceScanForm = (parent, report) => {
    const section = document.createElement('section'); section.className = 'migration-preview migration-source-scan';
    const heading = document.createElement('h3'); heading.textContent = 'Optional live source compatibility scan'; section.append(heading);
    const note = document.createElement('p'); note.textContent = 'Read-only SSH scan compares source PHP version/extensions, database server/client versions, OS, resources, and WordPress roots. It requires administrator access and a trusted SSH host key. PHP CLI may differ from site PHP-FPM.'; section.append(note);
    const fields = document.createElement('div'); fields.className = 'migration-scan-fields';
    const addInput = (name, labelText, type = 'text', required = false, placeholder = '') => {
      const labelNode = document.createElement('label'); labelNode.textContent = labelText;
      const input = document.createElement('input'); input.name = name; input.type = type; input.required = required; input.placeholder = placeholder; labelNode.append(input); fields.append(labelNode); return input;
    };
    const host = addInput('source_ssh_host', 'Source SSH host', 'text', true, 'source.example.com');
    const port = addInput('source_ssh_port', 'SSH port', 'number', false, '22'); port.value = '22';
    const username = addInput('source_ssh_user', 'SSH user', 'text', false, 'root'); username.value = 'root';
    const key = addInput('source_ssh_key', 'Private key (optional)', 'password', false, 'Key is sent only to this panel request');
    const known = document.createElement('label'); known.textContent = 'Trusted known_hosts entry (required when panel host has no preinstalled host key)';
    const knownInput = document.createElement('textarea'); knownInput.name = 'source_ssh_known_hosts'; knownInput.rows = 2; knownInput.autocomplete = 'off'; known.append(knownInput); fields.append(known);
    const run = document.createElement('button'); run.type = 'button'; run.className = 'button-secondary'; run.textContent = 'Run read-only source scan';
    const scanStatus = document.createElement('p'); scanStatus.setAttribute('role', 'status');
    const scanOutput = document.createElement('div');
    run.addEventListener('click', async () => {
      if (!host.value.trim()) { scanStatus.textContent = 'Enter the source SSH host.'; return; }
      // Bind this scan to the archive selection that started it. Selecting
      // another archive aborts the waiter, and a result that arrives anyway
      // is attached only if the same archive is still selected.
      const binding = { uploadID, revision: archiveSelectionRevision, preview: currentPreview };
      const stillSelected = () => binding.uploadID && binding.uploadID === uploadID &&
        binding.revision === archiveSelectionRevision && binding.preview === currentPreview &&
        String(report.upload_id || '') === binding.uploadID;
      if (!stillSelected()) { scanStatus.textContent = 'Select the archive again before scanning its source server.'; return; }
      sourceScanning?.abort();
      const controller = new AbortController();
      sourceScanning = controller;
      run.disabled = true; scanStatus.textContent = 'Queueing secure source scan…';
      try {
        const payload = { source_ssh_host: host.value.trim(), source_ssh_port: Number(port.value || 22), source_ssh_user: username.value.trim() || 'root', source_ssh_known_hosts: knownInput.value.trim() };
        if (key.value) payload.source_ssh_key = btoa(unescape(encodeURIComponent(key.value)));
        key.value = '';
        const operation = await StepanelAPI.postOperation('/api/admin/migration-doctor', payload, { signal: controller.signal });
        payload.source_ssh_key = undefined;
        const queued = operation.data;
        let job;
        try {
          job = await StepanelJobs.wait(queued.job_id, { signal: controller.signal });
        } finally {
          await operation.clear();
        }
        if (controller.signal.aborted || !stillSelected()) return;
        const analysis = job.output?.analysis;
        if (job.state !== 'completed' || !analysis) throw new Error(job.error || `Source scan ${job.state}. Check Operations before retrying.`);
        const evidence = { ...analysis, archive_upload_id: binding.uploadID };
        report.source_scan = evidence;
        binding.preview.source_scan = evidence;
        preview.querySelectorAll('.migration-report-downloads').forEach((downloads) => downloads.remove());
        scanOutput.replaceChildren();
        renderTable(scanOutput, 'Live source comparison', analysis.readiness_checks || [], [['status', 'Status'], ['category', 'Area'], ['title', 'Finding'], ['detail', 'Evidence']]);
        const summary = document.createElement('p'); summary.textContent = `Scan completed ${analysis.source?.scan_time ? new Date(analysis.source.scan_time).toLocaleString() : ''}. ${analysis.blockers?.length || 0} blocker(s), ${analysis.warnings?.length || 0} warning(s).`; scanOutput.prepend(summary);
        addReportDownloads(report, scanOutput);
        scanStatus.textContent = 'Source compatibility scan completed. Review the findings and download the updated evidence.';
      } catch (error) {
        if (!controller.signal.aborted && stillSelected()) scanStatus.textContent = error.message;
      } finally {
        if (sourceScanning === controller) sourceScanning = null;
        run.disabled = false;
      }
    });
    section.append(fields, run, scanStatus, scanOutput); parent.append(section);
  };

  const renderReportComponents = (items) => {
    const section = document.createElement('section'); section.className = 'migration-evidence';
    const heading = document.createElement('h3'); heading.textContent = 'Component disposition'; section.append(heading);
    const table = document.createElement('table'); table.className = 'migration-report-table';
    const head = document.createElement('tr');
    ['Component', 'Source', 'Destination', 'Disposition', 'Notes'].forEach((labelText) => { const th = document.createElement('th'); th.scope = 'col'; th.textContent = labelText; head.append(th); });
    const thead = document.createElement('thead'); thead.append(head); table.append(thead);
    const tbody = document.createElement('tbody');
    (items || []).forEach((item) => {
      const row = document.createElement('tr'); row.dataset.disposition = item.disposition || 'failed';
      [String(item.category || '').replaceAll('_', ' '), item.source || '', item.target || '—', item.disposition || 'failed', item.details || ''].forEach((value) => { const td = document.createElement('td'); td.textContent = value; row.append(td); });
      tbody.append(row);
    });
    table.append(tbody); section.append(table); return section;
  };

  const renderReportChecks = (checks) => {
    const section = document.createElement('section'); section.className = 'migration-preview migration-report-checks';
    const heading = document.createElement('h3'); heading.textContent = 'Compatibility and cutover checks'; section.append(heading);
    const list = document.createElement('ul'); list.className = 'migration-checks';
    (checks || []).forEach((check) => {
      const row = document.createElement('li'); row.dataset.state = check.status || 'unknown';
      const title = document.createElement('strong'); title.textContent = `${check.status || 'unknown'} · ${check.name}`;
      const detail = document.createElement('span'); detail.textContent = check.details || '';
      row.append(title, detail); list.append(row);
    });
    section.append(list); return section;
  };

  const clearSelectedArchive = () => {
    if (uploadID && user.value.trim() && user.value.trim() !== detectedAccountPrefill) {
      accountOverrides.set(uploadID, user.value.trim());
    }
    if (inspection) inspection.abort();
    destinationPlanning?.abort();
    destinationPlanning = null;
    sourceScanning?.abort();
    sourceScanning = null;
    inspection = null;
    cancelUpload.hidden = true;
    archiveSelectionRevision++;
    destinationPlanRevision++;
    uploadID = '';
    destinationToken = '';
    destinationPlan = null;
    currentPreview = null;
    importConfirmation.checked = false;
    importConfirmation.disabled = true;
    importConfirmationLabel.textContent = 'Review the destination plan before authorizing this import.';
    user.value = '';
    detectedAccountPrefill = '';
    database.checked = false;
    if (userHint) userHint.textContent = 'StePanel will suggest the account name from the backup. You can change it if this migration should use a different account on this server.';
    preview.replaceChildren();
    syncImportButton();
    StepanelUI.setStatus(result, '');
    return archiveSelectionRevision;
  };

  file.addEventListener('change', async () => {
    const revision = clearSelectedArchive();
    const chosen = file.files && file.files[0];
    const resume = resumeUpload;
    resumeUpload = null;
    if (!chosen) {
      file.required = true;
      label.textContent = 'Choose cPanel backup (.tar.gz)';
      StepanelUI.setStatus(status, 'Choose a backup to inspect it before restoring.');
      return;
    }
    if (resume && (chosen.name !== resume.filename || chosen.size !== resume.size)) {
      StepanelUI.setStatus(status, `Choose the same archive (${resume.filename}, ${formatBytes(resume.size)}) to resume its saved transfer.`, 'error');
      file.value = '';
      return;
    }
    const controller = new AbortController();
    inspection = controller;
    file.value = '';
    file.required = false;
    button.disabled = true;
    cancelUpload.hidden = false;
    label.textContent = chosen.name;
    let uploadIDForResume = resume?.id || '';
    let currentOffset = resume?.uploaded_bytes || 0;
    let uploadExpiresAt = resume?.expires_at || '';
    try {
      const chunkSize = 32 * 1024 * 1024;
      StepanelUI.setStatus(status, `Fingerprinting the local archive for safe resumable upload… 0% (0 B of ${formatBytes(chosen.size)} read before transfer).`, 'pending');
      const chunkSHA256 = await buildChunkManifest(chosen, chunkSize, controller.signal);
      const transfer = await StepanelAPI.request('/api/cpmove/uploads', {
        method: 'POST',
        json: { filename: chosen.name, size: chosen.size, chunk_sha256: chunkSHA256, ...(uploadIDForResume ? { upload_id: uploadIDForResume } : {}) },
        signal: controller.signal,
      });
      if (revision !== archiveSelectionRevision) return;
      uploadIDForResume = transfer.upload_id;
      currentOffset = transfer.uploaded_bytes;
      uploadExpiresAt = transfer.expires_at || uploadExpiresAt;
      const restartNotice = transfer.restarted_unverified
        ? 'This older transfer needs verification, so StePanel is restarting it from the beginning. '
        : '';
      for (; currentOffset < chosen.size;) {
        const end = Math.min(currentOffset + chunkSize, chosen.size);
        const chunk = chosen.slice(currentOffset, end);
        const checksum = chunkSHA256[Math.floor(currentOffset / chunkSize)];
        StepanelUI.setStatus(status, `${restartNotice}Uploading backup… ${Math.floor(currentOffset * 100 / chosen.size)}% (${formatBytes(currentOffset)} of ${formatBytes(chosen.size)}). You can leave and resume this transfer later.`, transfer.restarted_unverified ? 'warning' : 'pending');
        const result = await StepanelAPI.request(`/api/cpmove/uploads/${encodeURIComponent(uploadIDForResume)}`, {
          method: 'PUT', body: chunk, headers: { 'Upload-Offset': String(currentOffset), 'Upload-Checksum': checksum }, signal: controller.signal,
          timeout: 10 * 60 * 1000,
          onUploadProgress: (progress) => {
            const sent = Math.min(progress.loaded, chunk.size);
            StepanelUI.setStatus(status, `Uploading backup… ${Math.floor((currentOffset + sent) * 100 / chosen.size)}% (${formatBytes(currentOffset + sent)} of ${formatBytes(chosen.size)}).`, 'pending');
          },
        });
        if (revision !== archiveSelectionRevision) return;
        currentOffset = result.uploaded_bytes;
      }
      StepanelUI.setStatus(status, 'Upload received; validating archive contents…', 'pending');
      const finalized = await finalizeCPMoveUpload(uploadIDForResume, controller.signal);
      const info = await awaitCPMoveInspection(finalized, controller.signal);
      if (revision !== archiveSelectionRevision) return;
      uploadID = info.upload_id;
      info.archive = chosen.name;
      currentPreview = info;
      applyDetectedAccount(info);
      if (!database.disabled && info.database_count > 0) database.checked = true;
      renderPreview(info);
      loadStagedUploads();
      button.disabled = true;
      StepanelUI.setStatus(status, `Ready: ${summary(info)}. DNS records and scheduled task commands are not imported; the result will show observed schedules and cutover work.`, 'warning');
    } catch (error) {
      if (revision !== archiveSelectionRevision) return;
      file.required = true;
      if (error.kind === 'aborted') {
        const expiry = uploadExpiresAt ? new Date(uploadExpiresAt).toLocaleString() : 'the displayed transfer expiry';
        StepanelUI.setStatus(status, `Upload paused at ${formatBytes(currentOffset)}. Reopen Staged uploads and choose the same archive to resume; received bytes are kept until ${expiry}.`, 'warning');
      } else if (error.status === 422) {
        StepanelUI.setStatus(status, `This file is not a valid supported cPanel backup. Choose a different .tar.gz archive.`, 'error');
      } else if (uploadIDForResume) {
        StepanelUI.setStatus(status, `${error.message} Reopen Staged uploads and choose the same archive to resume from the last saved chunk.`, 'error');
      } else {
        StepanelUI.setStatus(status, `${error.message} Resolve this issue, then select the archive to start the upload.`, 'error');
      }
      loadStagedUploads();
    } finally {
      if (inspection === controller) {
        inspection = null;
        cancelUpload.hidden = true;
        syncImportButton();
      }
    }
  });
  file.addEventListener('cancel', () => { resumeUpload = null; });

  cancelUpload.addEventListener('click', () => inspection?.abort());

  const invalidateDestinationPlan = () => {
    destinationPlanRevision++;
    destinationPlanning?.abort();
    destinationPlanning = null;
    destinationToken = ''; destinationPlan = null; syncImportButton();
    importConfirmation.checked = false; importConfirmation.disabled = true;
    importConfirmationLabel.textContent = 'Review the destination plan before authorizing this import.';
    const rebuildButton = preview.querySelector('.migration-destination-plan button');
    if (rebuildButton) rebuildButton.disabled = false;
    const note = preview.querySelector('.migration-destination-plan [role="status"]');
    if (note && uploadID) note.textContent = 'Destination inputs changed. Rebuild the plan before import.';
  };
  user.addEventListener('input', () => {
    if (uploadID) {
      const entered = user.value.trim();
      const detected = String(currentPreview?.detected_user || '');
      if (entered && entered !== detected && /^[a-z0-9_-]{1,32}$/.test(entered)) {
        accountOverrides.set(uploadID, entered);
        try { localStorage.setItem(accountOverrideStorageKey(uploadID), entered); } catch (_) { /* use the in-memory draft */ }
      } else if (!entered || entered === detected) {
        clearAccountOverride(uploadID);
      }
    }
    if (user.value !== String(currentPreview?.detected_user || '')) {
      detectedAccountPrefill = '';
      if (userHint) userHint.textContent = 'You chose a different hosting account name for this migration.';
    } else {
      detectedAccountPrefill = user.value;
      if (userHint) userHint.textContent = `Suggested from the backup: ${user.value}. Change it only if this migration should use a different account on this server.`;
    }
    invalidateDestinationPlan();
  });
  database.addEventListener('change', invalidateDestinationPlan);
  importConfirmation.addEventListener('change', syncImportButton);

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (!uploadID) { StepanelUI.setStatus(result, 'Inspect the selected backup before importing.', 'warning'); return; }
    if (!destinationToken) { StepanelUI.setStatus(result, 'Build and review the destination plan before importing.', 'warning'); return; }
    if (!importConfirmation.checked) { StepanelUI.setStatus(result, 'Review and authorize the destination plan before importing.', 'warning'); return; }
    if (submittedPlans.has(`${uploadID}:${destinationPlanRevision}`)) { StepanelUI.setStatus(result, 'This destination plan has already been submitted. Build a fresh plan before starting another import.', 'warning'); return; }
    if (!user.reportValidity()) return;
    // Keep the displayed report bound to the archive and plan the operator
    // actually approved, even if they select another archive while this job
    // is running.
    const operationSnapshot = Object.freeze({
      uploadID,
      destination: user.value.trim(),
      restoreDatabases: !database.disabled && database.checked,
      preview: currentPreview ? JSON.parse(JSON.stringify(currentPreview)) : null,
      plan: destinationPlan ? JSON.parse(JSON.stringify(destinationPlan)) : null,
      previewToken: destinationToken,
      planRevision: destinationPlanRevision,
      selectionRevision: archiveSelectionRevision,
      archiveName: String(currentPreview?.archive || currentPreview?.filename || uploadID),
    });
    const localKey = `pending-${operationSnapshot.uploadID}-${operationSnapshot.selectionRevision}-${Date.now()}`;
    const operationPanel = document.createElement('article');
    operationPanel.className = 'migration-operation-result';
    operationPanel.dataset.uploadId = operationSnapshot.uploadID;
    operationPanel.dataset.planRevision = String(operationSnapshot.planRevision);
    const operationHeading = document.createElement('h3');
    operationHeading.textContent = `Migration: ${operationSnapshot.archiveName} → ${operationSnapshot.destination}`;
    const operationStatus = document.createElement('p');
    operationStatus.setAttribute('role', 'status');
    operationStatus.setAttribute('aria-live', 'polite');
    const operationContent = document.createElement('div');
    operationPanel.append(operationHeading, operationStatus, operationContent);
    operationResults.prepend(operationPanel);
    const activeOperation = { uploadID: operationSnapshot.uploadID, jobID: '', panel: operationPanel, status: operationStatus, snapshot: operationSnapshot };
    activeImports.set(localKey, activeOperation);
    syncImportButton();
    StepanelUI.setStatus(operationStatus, 'Queueing import…', 'pending');
    const body = new FormData(form);
    body.delete('backup'); body.set('username', operationSnapshot.destination);
    body.set('upload_id', operationSnapshot.uploadID);
    body.set('restore_databases', operationSnapshot.restoreDatabases ? 'on' : '');
    body.append('destination_preview_token', operationSnapshot.previewToken);
    try {
      const operation = await StepanelAPI.postOperation('/api/cpmove/import', body);
      const data = operation.data;
      if (typeof data?.job_id !== 'string' || !data.job_id) throw new Error('The import request was accepted without a durable operation ID. Check Operations before retrying.');
      submittedPlans.add(`${operationSnapshot.uploadID}:${operationSnapshot.planRevision}`);
      activeImports.delete(localKey);
      activeOperation.jobID = data.job_id;
      activeImports.set(data.job_id, activeOperation);
      syncImportButton();
      StepanelUI.setStatus(operationStatus, `Import queued as operation ${data.job_id}. Follow it in Operations.`, 'pending');
      const job = await StepanelJobs.wait(data.job_id);
      await operation.clear();
      await loadStagedUploads();
      const value = job.result || {};
      if (job.state === 'completed' && value.user) {
        try {
          value.site_recovery_status = await StepanelAPI.request(`/api/sites/recovery/${encodeURIComponent(value.user)}`);
        } catch (error) {
          value.site_recovery_status = { evidence_unavailable: error.message };
        }
      }
      const evidence = value.migration_evidence || [];
      const dispositions = value.components || [];
      const needsReview = job.state !== 'completed' || dispositions.some((item) => ['skipped', 'unsupported', 'failed'].includes(item.disposition)) || evidence.some((item) => ['partial', 'not_inspected'].includes(item.status)) || (value.application_rehearsal && value.application_rehearsal.status !== 'passed');
      const databaseTotal = value.databases_restored_total ?? (value.databases_restored || []).length;
      const mailboxTotal = value.mailboxes_staged_total ?? (value.mailboxes_staged || []).length;
      const completionLabel = job.state === 'completed' ? (needsReview ? 'Import operation completed; review required' : 'Import completed') : `Import ${job.state}`;
      StepanelUI.setStatus(operationStatus, `${completionLabel}: files ${value.files_restored ? 'restored' : 'not present'}, ${window.StepanelUI.plural(databaseTotal, 'database')}, ${window.StepanelUI.plural(mailboxTotal, 'mailbox', 'mailboxes')} staged.`, needsReview ? 'warning' : 'success');
      if (value.source_archive) {
        const summaryLine = document.createElement('p'); summaryLine.className = 'migration-report-summary';
        summaryLine.textContent = `Source: ${value.source_archive} · ${formatBytes(value.archive_bytes)} compressed / ${formatBytes(value.expanded_bytes)} expanded · SHA-256 ${value.archive_sha256 || 'not recorded'}${value.finished_at ? ` · finished ${new Date(value.finished_at).toLocaleString()}` : ''}`;
        operationContent.append(summaryLine);
      }
      if (value.compatibility) operationContent.append(renderReportChecks(value.compatibility));
      renderTable(operationContent, 'DNS source and destination comparison', value.dns_comparisons, [
        ['Zone', 'zone'], ['Source evidence', 'source_status'], ['Destination comparison', 'destination_status'], ['Details', 'details'],
      ]);
      renderTable(operationContent, 'TLS certificate differences (metadata only)', value.tls_certificates, [
        ['Hostnames', (item) => (item.domains || []).join(', ') || 'unknown'], ['Source status', 'status'], ['Expires', (item) => item.not_after ? new Date(item.not_after).toLocaleDateString() : 'unknown'], ['Destination', 'destination_status'], ['SHA-256 fingerprint', 'fingerprint_sha256'], ['Details', 'details'],
      ]);
      renderTable(operationContent, 'Rollback and recovery checkpoints', value.rollback_checkpoints, [
        ['Checkpoint', 'name'], ['State', 'status'], ['Recorded', (item) => item.at ? new Date(item.at).toLocaleString() : 'unknown'], ['Recovery journal', 'journal_id'], ['Recovery guidance', 'details'],
      ]);
      if (value.site_recovery_status) {
        const recovery = value.site_recovery_status;
        const section = document.createElement('section'); section.className = 'migration-recovery-evidence';
        const title = document.createElement('h3'); title.textContent = 'Site recovery evidence after import'; section.append(title);
        const facts = document.createElement('ul');
        const rows = [
          ['Last verified recovery point', recovery.last_backup?.verified_at || recovery.last_backup?.created_at ? new Date(recovery.last_backup.verified_at || recovery.last_backup.created_at).toLocaleString() : 'No verified backup is recorded'],
          ['Measured recovery time (observed RTO)', recovery.measured_recovery_ms ? `${(recovery.measured_recovery_ms / 1000).toFixed(1)} seconds` : 'Not measured by a passing rehearsal'],
          ['Observed recovery-point age (RPO indicator)', Number.isFinite(recovery.recovery_point_age_seconds) ? `${formatAgeSeconds(recovery.recovery_point_age_seconds)}; observed backup age, not a guarantee` : 'Not measured'],
          ['Automatic rehearsal', recovery.automatic_rehearsals_enabled ? `Enabled at ${recovery.rehearsal_interval_hours} hour interval` : 'Not enabled'],
          ['Automatic application proof', recovery.automatic_application_proof_enabled ? 'Configured; verify the recorded proof level below' : 'Not configured; scheduled drills may prove archive recovery only'],
          ['Automatic drill cadence', recovery.scheduled_backups ? 'A site backup schedule exists; restore rehearsals follow produced backups subject to the server interval' : 'No recurring backup schedule is configured for this site'],
          ['Evidence status', recovery.confidence_level || recovery.evidence_unavailable || 'No recovery evidence recorded'],
        ];
        rows.forEach(([labelText, valueText]) => { const li = document.createElement('li'); const strong = document.createElement('strong'); strong.textContent = `${labelText}: `; li.append(strong, document.createTextNode(String(valueText))); facts.append(li); });
        section.append(facts); operationContent.append(section);
      }
      if (job.state === 'completed') operationContent.append(renderMigrationEvidence(evidence));
      if (dispositions.length) operationContent.append(renderReportComponents(dispositions));
      if (value.application_rehearsal) {
        const rehearsal = document.createElement('p'); rehearsal.className = 'migration-rehearsal';
        rehearsal.textContent = `Application rehearsal: ${value.application_rehearsal.status}. ${value.application_rehearsal.details || ''}${value.application_rehearsal.duration_ms ? ` (${Math.ceil(value.application_rehearsal.duration_ms / 1000)} seconds)` : ''}`;
        operationContent.append(rehearsal);
      }
      addReportDownloads({ ...(operationSnapshot.preview || {}), ...value, source_upload_id: operationSnapshot.uploadID, destination_plan_revision: operationSnapshot.planRevision, destination_plan: operationSnapshot.plan, phase: 'post_migration', generated_at: new Date().toISOString() }, operationContent);
    } catch (error) {
      StepanelUI.setStatus(operationStatus, error.message, 'error');
    } finally {
      activeImports.delete(localKey);
      if (activeOperation.jobID) activeImports.delete(activeOperation.jobID);
      syncImportButton();
    }
  });
})();
