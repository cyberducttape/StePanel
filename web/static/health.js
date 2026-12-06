(() => {
  'use strict';
  const label = document.querySelector('#controlPlaneLabel');
  const pulse = document.querySelector('#controlPlanePulse');
  const toggle = document.querySelector('#controlPlaneDetailsToggle');
  const details = document.querySelector('#controlPlaneDetails');
  if (!label || !pulse || !toggle || !details) return;

  const isAdmin = document.body.dataset.isAdministrator === 'true';
  const read = (url) => window.StepanelAPI.get(url, { headers: { Accept: 'application/json' } });
  const serviceState = (services, names) => {
    for (const name of names) if (services && services[name]) return services[name];
    return null;
  };
  const status = (value) => {
    if (value === true || value === 'active' || value === 'healthy') return ['Healthy', 'ok'];
    if (value === false || value === 'failed' || value === 'degraded') return ['Degraded', 'warn'];
    return [value || 'Unknown', 'unknown'];
  };
  const add = (name, value, detail = '') => {
    const item = document.createElement('li');
    const [text, tone] = status(value);
    item.className = `control-plane-${tone}`;
    const strong = document.createElement('strong');
    strong.textContent = name;
    const state = document.createElement('span');
    state.textContent = text;
    item.append(strong, state);
    if (detail) {
      const note = document.createElement('small');
      note.textContent = detail;
      item.append(note);
    }
    details.append(item);
    return tone;
  };

  toggle.addEventListener('click', () => {
    details.hidden = !details.hidden;
    toggle.setAttribute('aria-expanded', String(!details.hidden));
  });

  (async () => {
    try {
      const health = await read('/api/health');
      const operational = isAdmin ? await read('/api/health/operational').catch((error) => ({ error })) : null;
      const operationalError = operational && operational.error;
      const checks = operationalError ? {} : (operational && operational.checks) || {};
      const services = health.services || {};
      const tones = [];
      tones.push(add('API', health.ok === true, 'HTTP health endpoint responded'));
      if (isAdmin) {
        const worker = checks.durable_worker;
        tones.push(add('Worker', operationalError ? 'Unavailable' : (worker ? worker.ready : true), operationalError ? operationalError.message : (worker ? worker.detail : 'In-process job execution')));
        const queue = checks.dead_letter_jobs;
        tones.push(add('Job queue', operationalError ? 'Unavailable' : (queue ? queue.ready : true), operationalError ? operationalError.message : (queue ? queue.detail : 'Queue health is not exposed')));
        tones.push(add('Database', serviceState(services, ['mariadb', 'mysql', 'postgresql']), 'Database service probe'));
        const broker = checks.root_broker;
        tones.push(add('Host broker', operationalError ? 'Unavailable' : (broker ? broker.ready : 'Not configured'), operationalError ? operationalError.message : (broker ? broker.detail : 'Root broker health probe is not configured')));
        try {
          const backups = await (window.StepanelInventory?.getBackupSummaries() || read('/api/backups/summary'));
          const latestSummary = (backups.summaries || []).filter((summary) => summary.last_verified_backup)
            .sort((a, b) => Date.parse(b.last_verified_backup.verified_at) - Date.parse(a.last_verified_backup.verified_at))[0];
          const latest = latestSummary?.last_verified_backup;
          const current = latestSummary?.verification_state === 'verified';
          tones.push(add('Backups', current, latest ? `${current ? 'Last verified' : 'Verification needs attention'} ${new Date(latest.verified_at).toLocaleString()}` : 'Create and verify a backup'));
        } catch (error) {
          tones.push(add('Backups', 'Unavailable', error.message));
        }
        const offsite = checks.offsite_backup;
        tones.push(add('Offsite', offsite ? offsite.ready : 'Not configured', offsite ? offsite.detail : 'No required offsite target configured'));
        const notifications = checks.operator_notifications;
        tones.push(add('Operator alerts', notifications ? notifications.ready : 'Unavailable', notifications ? notifications.detail : 'Alert delivery status is unavailable'));
        const mail = serviceState(services, ['dovecot', 'exim', 'exim4', 'postfix']);
        tones.push(add('Mail', mail || 'Not configured', mail ? 'Mail service probe' : 'No mail service detected'));
      }
      const degraded = tones.some((tone) => tone !== 'ok');
      label.textContent = isAdmin
        ? (degraded ? 'Control plane needs attention' : 'Control plane healthy')
        : (tones[0] === 'ok' ? 'Control plane reachable' : 'Control plane unavailable');
      pulse.classList.toggle('control-plane-warning', degraded);
    } catch (error) {
      label.textContent = 'Control plane unavailable';
      pulse.classList.add('control-plane-warning');
      details.replaceChildren();
      add('API', 'Unavailable', error.message);
    }
  })();
})();
