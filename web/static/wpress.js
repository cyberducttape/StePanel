(() => {
  'use strict';
  const form = document.querySelector('#wpressForm');
  if (!form) return;
  const status = document.querySelector('#wpressStatus');
  const dependencyStatus = document.querySelector('#wpressDependencies');
  const button = form.querySelector('button[type="submit"]');
  const file = form.querySelector('input[name="backup"]');
  const siteSelect = form.elements.site;
  let upload;
  let dependenciesReady = false;
  let sitesReady = false;
  button.disabled = true;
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

  const alphabet = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#%^*_=+.,:-';
  const suffixAlphabet = 'abcdefghijklmnopqrstuvwxyz0123456789';
  const passwordInput = form.elements.db_password;
  const generateSuffix = () => {
    const sitePrefix = (siteSelect.value || '').replaceAll('-', '_');
    const length = Math.max(1, Math.min(6, sitePrefix ? 31 - sitePrefix.length : 6));
    const random = new Uint32Array(length);
    window.crypto.getRandomValues(random);
    const suffix = Array.from(random, (value) => suffixAlphabet[value % suffixAlphabet.length]).join('');
    form.elements.db_name.value = `wp_${suffix}`;
    form.elements.db_user.value = `wp_${suffix}`;
  };
  if (window.crypto?.getRandomValues) {
    const random = new Uint32Array(32);
    window.crypto.getRandomValues(random);
    passwordInput.value = Array.from(random, (value) => alphabet[value % alphabet.length]).join('');
    generateSuffix();
  } else {
    button.disabled = true;
    StepanelUI.setStatus(status, 'This browser cannot securely create a database password. Update your browser or contact your hosting provider.', 'warning');
  }
  const updateButton = () => { button.disabled = !dependenciesReady || !sitesReady || !passwordInput.value; };
  siteSelect.addEventListener('change', generateSuffix);
  Promise.all([
    StepanelAPI.request('/api/wpress/preflight'),
    StepanelAPI.request('/api/sites/overview'),
  ]).then(([preflight, inventory]) => {
    const checks = preflight.checks || {};
    const requirements = preflight.requirements || {};
    const missing = Object.entries(requirements).filter(([, requirement]) => !requirement.ready);
    dependenciesReady = preflight.ready === true;
    dependencyStatus.textContent = dependenciesReady
      ? 'Migration tools are ready. StePanel will validate the archive before changing the selected website.'
      : `Migration cannot start yet. ${missing.map(([, item]) => `${item.issue} ${item.next_step}`).join(' ')}`;
    if (!dependenciesReady) dependencyStatus.dataset.state = 'warning';
    const sites = Array.isArray(inventory.sites) ? inventory.sites : [];
    siteSelect.replaceChildren(new Option(sites.length ? 'Choose a website' : 'No websites available', ''));
    for (const item of sites) {
      const name = typeof item === 'string' ? item : item.site;
      if (typeof name === 'string' && /^[a-z0-9_-]{1,32}$/.test(name)) {
        const option = new Option(name, name);
        if (name.replaceAll('-', '_').length >= 31) {
          option.disabled = true;
          option.textContent = `${name} (database user name is too long)`;
        }
        siteSelect.add(option);
      }
    }
    sitesReady = Array.from(siteSelect.options).some((option) => option.value && !option.disabled);
    if (!sitesReady) dependencyStatus.textContent += ' Create a website before starting a migration.';
    updateButton();
  }).catch((error) => {
    button.disabled = true;
    dependencyStatus.textContent = `StePanel could not check migration tools or available websites: ${error.message}. Refresh the page or contact your hosting provider.`;
    dependencyStatus.dataset.state = 'warning';
  });

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (upload) upload.abort();
    const archive = file.files?.[0];
    if (!archive || !siteSelect.value) return;
    const confirmed = await StepanelUI.confirmDangerous({
      title: `Replace ${siteSelect.value} with this WordPress backup?`,
      message: 'StePanel will inspect the archive, prepare the database automatically, and keep a recovery copy of the current website during the change. Confirm only if this is the intended destination.',
      facts: [['Backup file', archive.name], ['File size', formatBytes(archive.size)], ['Destination website', siteSelect.value], ['Database', 'Generated automatically; table prefix detected from the imported database']],
      confirmText: 'WPRESTORE',
      actionLabel: 'Start migration',
    });
    if (!confirmed) return;
    const controller = new AbortController();
    upload = controller;
    button.disabled = true;
    cancelUpload.hidden = false;
    StepanelUI.setStatus(status, 'Uploading WordPress archive…', 'pending');
    try {
      // The server validates every field before accepting archive bytes,
      // so the archive must be the last multipart part.
      const body = new FormData(form);
      body.set('confirm', 'WPRESTORE');
      const selectedArchive = body.get('backup');
      body.delete('backup');
      if (selectedArchive) body.append('backup', selectedArchive);
      const operation = await StepanelAPI.postOperation('/api/wpress/import', body, {
        signal: controller.signal,
        onUploadProgress: (progress) => {
          if (progress.complete) {
            StepanelUI.setStatus(status, 'Upload received; validating archive…', 'pending');
          } else if (progress.percent !== null) {
            StepanelUI.setStatus(status, `Uploading WordPress archive… ${progress.percent}% (${formatBytes(progress.loaded)} of ${formatBytes(progress.total)})`, 'pending');
          } else {
            StepanelUI.setStatus(status, `Uploading WordPress archive… ${formatBytes(progress.loaded)} transferred`, 'pending');
          }
        },
      });
      const data = operation.data;
      StepanelUI.setStatus(status, 'Restore queued; follow it in Operations.', 'pending');
      const job = await StepanelJobs.wait(data.job_id);
      await operation.clear();
      if (job.state === 'completed') StepanelUI.setStatus(status, 'WordPress restore completed; verify the site before switching traffic.', 'success');
      else throw new Error(job.error || 'WordPress restore failed');
    } catch (error) {
      if (error.kind === 'aborted') {
        StepanelUI.setStatus(status, 'Upload cancelled. If the restore was accepted, check Operations before submitting it again.', 'warning');
      } else if (/insufficient free space/i.test(error.message || '')) {
        const numbers = (error.message.match(/(\d+) bytes available,?\s*(\d+)?(?: more needed beyond \d+ already reserved| required)?/i) || []);
        const available = numbers[1] ? formatBytes(Number(numbers[1])) : 'unknown';
        const required = numbers[2] ? formatBytes(Number(numbers[2])) : 'more space than is currently free';
        StepanelUI.setStatus(status, `There is not enough free storage to safely migrate this backup. ${available} is available; ${required} is needed in addition to StePanel's safety reserve. Remove unrelated files or ask your hosting provider to add storage, then retry.`, 'error');
      } else if (!error.status || error.status === 409 || error.status >= 500) {
        StepanelUI.setStatus(status, `${error.message} Check Operations before retrying; the server may already have accepted the restore.`, 'error');
      } else {
        StepanelUI.setStatus(status, `${error.message} Correct the problem, then submit again.`, 'error');
      }
    } finally {
      if (upload === controller) {
        upload = null;
        cancelUpload.hidden = true;
        updateButton();
      }
    }
  });

  cancelUpload.addEventListener('click', () => upload?.abort());
})();
