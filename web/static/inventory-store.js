(() => {
  'use strict';
  const api = window.StepanelAPI;
  if (!api) return;

  const maxAge = 20000;
  const entries = new Map();
  const paths = Object.freeze({
    sites: '/api/sites/overview',
    backups: '/api/backups/summary',
  });

  const get = (name, { force = false } = {}) => {
    const path = paths[name];
    if (!path) return Promise.reject(new Error(`Unknown inventory: ${name}`));
    let entry = entries.get(name);
    if (!entry) {
      entry = { value: null, fetchedAt: 0, inFlight: null, revision: 0 };
      entries.set(name, entry);
    }
    if (force) {
      entry.fetchedAt = 0;
      entry.revision++;
      entry.inFlight = null;
    }
    if (entry.inFlight) return entry.inFlight;
    if (entry.value !== null && Date.now() - entry.fetchedAt < maxAge) return Promise.resolve(entry.value);
    const revision = entry.revision;
    const request = api.get(path, { cache: 'no-store' })
      .then((value) => {
        if (entry.revision === revision) {
          entry.value = value;
          entry.fetchedAt = Date.now();
        }
        return value;
      })
      .finally(() => { if (entry.inFlight === request) entry.inFlight = null; });
    entry.inFlight = request;
    return request;
  };

  const invalidate = (...names) => {
    const targets = names.length ? names : Object.keys(paths);
    for (const name of targets) {
      const entry = entries.get(name);
      if (entry) {
        entry.fetchedAt = 0;
        entry.revision++;
        entry.inFlight = null;
      }
    }
  };

  window.addEventListener('stepanel:job-completed', (event) => {
    const kind = event.detail?.kind || '';
    if ([
      'site.create', 'site.operation', 'site.delete', 'site.terminate',
      'site.suspend', 'site.resume', 'site.backup-restore', 'node.deployment', 'certificate.issue',
    ].includes(kind)) invalidate('sites', 'backups');
    else if ([
      'cpmove.restore', 'wordpress.restore', 'backup.restore', 'archive.import',
    ].includes(kind)) invalidate('sites', 'backups');
    else if (['site.backup', 'backup.rehearsal'].includes(kind)) invalidate('backups');
  });

  window.StepanelInventory = Object.freeze({
    getSites: (options) => get('sites', options),
    getBackupSummaries: (options) => get('backups', options),
    invalidate,
  });
})();
