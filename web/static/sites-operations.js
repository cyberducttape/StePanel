// Logs, Workers, Tasks, Security, and Settings tabs.
// Loaded after sites-kit.js, which provides the shared helpers; see sites.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    badge, detail, el, errorState, field, formatBytes, plural,
  } = shared;

  // ---------------------------------------------------------------------
  // Logs tab
  // ---------------------------------------------------------------------

  const LOG_SOURCES = ['access', 'error', 'php-fpm', 'php', 'application', 'deployment', 'build', 'cron', 'worker'];

  async function renderLogsTab(site, panel, ctx) {
    const sourceField = field({ label: 'Source', tag: 'select', name: 'source', value: 'error', options: LOG_SOURCES.map((s) => ({ value: s, label: s })) });
    const filterField = field({ label: 'Filter (optional)', name: 'filter', placeholder: 'search text' });
    const viewer = el('pre', { className: 'log-viewer' });
    const output = ctx.statusOutput();

    const load = async () => {
      const source = sourceField.querySelector('select').value;
      const filter = filterField.querySelector('input').value.trim();
      output.textContent = 'Loading…';
      try {
        const params = new URLSearchParams({ source, lines: '200' });
        if (filter) params.set('filter', filter);
        const data = await ctx.getJSON(`/api/sites/logs/${encodeURIComponent(site)}?${params}`);
        viewer.textContent = data.available ? (data.lines || []).join('\n') : 'This log has not been written yet.';
        output.textContent = '';
      } catch (error) { output.textContent = error.message; }
    };

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, "The most recent lines from this site's logs."),
      el('div', { className: 'log-controls' }, [sourceField, filterField, el('button', { type: 'button', className: 'primary-action', onClick: load }, 'Load')]),
      output,
      viewer,
    );
    load();
  }

  // ---------------------------------------------------------------------
  // Workers tab
  // ---------------------------------------------------------------------

  const WORKER_TYPES = ['laravel', 'horizon', 'node', 'celery', 'rq'];

  async function renderWorkersTab(site, panel, ctx) {
    const data = await ctx.getJSON(`/api/workers/${encodeURIComponent(site)}`).catch((error) => ({ __error: error, workers: [] }));
    const workers = data.workers || [];
    const output = ctx.statusOutput();

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, 'Background queue workers for this site (Laravel queues, Horizon, Celery, RQ, or a Node worker process).'),
      data.__error ? errorState('Worker inventory', data.__error) : el('ul', { className: 'resource-list' }, workers.length ? workers.map((worker) => el('li', { className: 'resource-list-item' }, [
        el('div', { className: 'item-meta' }, [el('strong', {}, worker.name), el('small', {}, `${worker.type} · ${worker.processes} process(es) · ${worker.state || 'unknown'}`)]),
        el('div', { className: 'item-actions' }, [
          ctx.button('Restart', async () => { output.textContent = 'Restarting…'; try { await ctx.postJSON(`/api/workers/${encodeURIComponent(site)}/${encodeURIComponent(worker.name)}/restart`); output.textContent = 'Restarted.'; } catch (error) { output.textContent = error.message; } }),
          ctx.button('Stop', async () => { output.textContent = 'Stopping…'; try { await ctx.postJSON(`/api/workers/${encodeURIComponent(site)}/${encodeURIComponent(worker.name)}/stop`); output.textContent = 'Stopped.'; } catch (error) { output.textContent = error.message; } }),
          ctx.button('Delete', async () => {
            const confirmed = await ctx.confirmDangerous({ title: `Delete worker ${worker.name}?`, message: 'The worker service is stopped and removed.', confirmText: worker.name, actionLabel: 'Delete worker' });
            if (!confirmed) return;
            output.textContent = 'Deleting…';
            try { await ctx.deleteJSON(`/api/workers/${encodeURIComponent(site)}/${encodeURIComponent(worker.name)}`); output.textContent = 'Deleted.'; renderWorkersTab(site, panel, ctx); } catch (error) { output.textContent = error.message; }
          }, { className: 'danger' }),
        ]),
      ])) : [el('li', { className: 'empty-state' }, 'No workers configured for this site.')]),
      output,
    );

    const nameField = field({ label: 'Name', name: 'name', pattern: '[A-Za-z0-9_\\-]{1,32}', required: true });
    const typeField = field({ label: 'Type', tag: 'select', name: 'type', value: 'laravel', options: WORKER_TYPES.map((t) => ({ value: t, label: t })) });
    const processesField = field({ label: 'Processes', name: 'processes', type: 'number', value: 1, min: 1, max: 64 });
    const memoryField = field({ label: 'Memory (MB)', name: 'memory_mb', type: 'number', value: 256, min: 64, max: 65536 });
    const retriesField = field({ label: 'Retries', name: 'retries', type: 'number', value: 3, min: 0, max: 20 });
    const createOutput = ctx.statusOutput();
    panel.append(el('h4', {}, 'Add a worker'), el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        const name = nameField.querySelector('input').value;
        createOutput.textContent = 'Saving…';
        try {
          await ctx.putJSON(`/api/workers/${encodeURIComponent(site)}/${encodeURIComponent(name)}`, {
            type: typeField.querySelector('select').value,
            processes: Number(processesField.querySelector('input').value),
            memory_mb: Number(memoryField.querySelector('input').value),
            retries: Number(retriesField.querySelector('input').value),
          });
          createOutput.textContent = 'Worker created.';
          renderWorkersTab(site, panel, ctx);
        } catch (error) { createOutput.textContent = error.message; }
      },
    }, [el('div', { className: 'field-row' }, [nameField, typeField, processesField, memoryField, retriesField]), el('button', { type: 'submit', className: 'primary-action' }, 'Add worker'), createOutput]));
    if (!ctx.can('site:deploy')) panel.querySelectorAll('button').forEach((node) => { node.disabled = true; });
  }

  // ---------------------------------------------------------------------
  // Tasks tab (scheduled jobs)
  // ---------------------------------------------------------------------

  const TASK_RUNTIMES = ['php', 'node', 'python', 'shell'];

  async function renderTasksTab(site, panel, ctx) {
    let data;
    let apiError = null;
    try {
      data = await ctx.getJSON(`/api/tasks/${encodeURIComponent(site)}`);
    } catch (error) {
      apiError = error;
      data = { tasks: [] };
    }
    const tasks = data.tasks || [];
    const output = ctx.statusOutput();
    const taskScheduleLabel = (value) => ({
      hourly: 'Hourly',
      daily: 'Daily at midnight',
      weekly: 'Weekly on Monday at midnight',
      monthly: 'Monthly on the first day at midnight',
    })[value] || `Custom schedule (${value})`;

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, ctx.isAdministrator
        ? 'Scheduled commands run at the times you choose under the site’s isolated account.'
        : 'Most websites do not need scheduled tasks. Add one only if your website software provides a command to run automatically. Tasks run from this website’s main folder.'),
      apiError ? el('div', { className: 'error-message' }, [
        el('strong', {}, 'Unable to load scheduled tasks'),
        el('p', {}, ctx.isAdministrator
          ? `API error: ${apiError.message}. Retry when the API becomes available.`
          : 'Refresh this page to try again. Contact your hosting provider if the task list stays unavailable.'),
      ]) : null,
      el('ul', { className: 'resource-list' }, tasks.length ? tasks.map((task) => el('li', { className: 'resource-list-item' }, [
        el('div', { className: 'item-meta' }, [el('strong', {}, task.name), el('small', {}, ctx.isAdministrator
          ? `${task.on_calendar} · ${task.runtime} · ${task.enabled ? 'enabled' : 'disabled'} · ${task.current_run_count ? 'running' : 'idle'} · ${task.consecutive_failures || 0} consecutive failures · timeout ${task.timeout_sec}s · min interval ${task.min_interval_seconds || 60}s`
          : `${taskScheduleLabel(task.on_calendar)} · ${task.enabled ? (task.current_run_count ? 'Running now' : 'Waiting for next run') : 'Off'}${task.consecutive_failures ? ' · Needs attention' : ''}`)]),
        el('div', { className: 'item-actions' }, [
          ctx.button('History', async () => {
            try {
              const details = await ctx.getJSON(`/api/tasks/${encodeURIComponent(site)}/${encodeURIComponent(task.name)}`);
              const executions = details.executions || [];
              const pending = details.disable_pending
                ? 'Disable is pending because systemd did not confirm the timer stopped. The task may still run; an administrator should inspect systemd and retry reconciliation.\n'
                : '';
              output.textContent = pending + (executions.length
                ? `${plural(details.consecutive_failures || 0, 'consecutive failure')}; ${executions.map((run) => `${new Date(run.started_at * 1000).toLocaleString()} · ${run.result} (${run.duration_seconds}s)`).join('\n')}`
                : 'No recorded executions yet.');
            } catch (error) { output.textContent = error.message; }
          }),
          ctx.button('Stop run', async () => {
            try {
              const details = await ctx.getJSON(`/api/tasks/${encodeURIComponent(site)}/${encodeURIComponent(task.name)}`);
              if (!details.current_run_count) { output.textContent = 'Task is not currently running.'; return; }
              const confirmed = await ctx.confirmDangerous({ title: `Stop task ${task.name}?`, message: 'The active task process will receive SIGTERM.', confirmText: task.name, actionLabel: 'Stop task' });
              if (!confirmed) return;
              await ctx.postJSON(`/api/tasks/${encodeURIComponent(site)}/${encodeURIComponent(task.name)}/kill`);
              output.textContent = 'Stop requested.';
            } catch (error) { output.textContent = error.message; }
          }, { className: 'danger' }),
          ctx.button('Delete', async () => {
            const confirmed = await ctx.confirmDangerous({
              title: `Delete task ${task.name}?`,
              message: ctx.isAdministrator
                ? 'The scheduled timer is removed immediately.'
                : 'This scheduled task will be removed and will not run again.',
              confirmText: task.name,
              actionLabel: 'Delete task',
            });
            if (!confirmed) return;
            output.textContent = 'Deleting…';
            try {
              await ctx.deleteJSON(`/api/tasks/${encodeURIComponent(site)}/${encodeURIComponent(task.name)}`);
              await renderTasksTab(site, panel, ctx);
              panel.prepend(el('p', { className: 'import-note', role: 'status' }, `Scheduled task ${task.name} was deleted.`));
            } catch (error) { output.textContent = error.message; }
          }, { className: 'danger' }),
        ]),
      ])) : [el('li', { className: 'empty-state' }, 'No scheduled tasks yet.')]),
      output,
    );

    const nameField = field({ label: 'Name', name: 'name', placeholder: 'daily-report', pattern: '[A-Za-z0-9_\\-]{1,32}', required: true, hint: 'Choose a short name you will recognize later.' });
    const runtimeLabels = { php: 'PHP', node: 'Node.js', python: 'Python', shell: 'Shell command' };
    const runtimeField = field({ label: 'Task category', tag: 'select', name: 'runtime', value: 'shell', options: TASK_RUNTIMES.map((r) => ({ value: r, label: runtimeLabels[r] || r })) });
    const calendarField = field({
      label: ctx.isAdministrator ? 'Schedule (systemd OnCalendar)' : 'When to run',
      name: 'on_calendar',
      value: ctx.isAdministrator ? '*-*-* *:00:00' : 'daily',
      hint: ctx.isAdministrator
        ? 'e.g. *-*-* *:00:00 for hourly.'
        : 'Use hourly (on the hour), daily (midnight), weekly (Monday at midnight), or monthly (first day at midnight). Times use the server’s time zone.',
    });
    const commandField = field({
      label: 'Command', tag: 'textarea', name: 'command', required: true,
      hint: ctx.isAdministrator
        ? 'Runs as a single shell command, e.g. php artisan schedule:run.'
        : 'Enter the command provided by your website software, for example php artisan schedule:run. It runs from this website’s main folder.',
      rows: 3,
    });
    const timeoutField = field({ label: 'Timeout (seconds)', name: 'timeout_sec', type: 'number', value: 300, min: 1, max: 86400 });
    const minIntervalField = field({ label: 'Minimum interval (seconds)', name: 'min_interval_seconds', type: 'number', value: 60, min: 60, max: 31536000, hint: 'The calendar schedule must not run more frequently than this.' });
    const missedPolicyField = field({ label: 'Missed-run policy', tag: 'select', name: 'missed_run_policy', value: 'run_once', options: [{ value: 'run_once', label: 'Run once after downtime' }, { value: 'skip', label: 'Skip missed runs' }] });
    const cpuField = field({ label: 'CPU quota (%)', name: 'cpu_percent', type: 'number', value: 100, min: 25, max: 6400 });
    const memoryField = field({ label: 'Memory limit (MiB)', name: 'memory_mb', type: 'number', value: 1024, min: 64, max: 1048576 });
    const tasksField = field({ label: 'Process limit', name: 'tasks_max', type: 'number', value: 256, min: 16, max: 100000 });
    const webhookField = field({ label: 'Completion webhook (HTTPS)', name: 'notify_webhook', type: 'url', hint: 'Receives a small JSON result notification after each run.' });
    const enabledField = field({ label: 'Enabled', tag: 'checkbox-field', name: 'enabled', checked: true });
    const advancedTaskSettings = el('details', { className: 'site-create-advanced' }, [
      el('summary', {}, 'Advanced settings'),
      el('div', { className: 'field-row' }, [timeoutField, minIntervalField]),
      el('div', { className: 'field-row' }, [missedPolicyField, cpuField, memoryField, tasksField]),
      webhookField,
    ]);
    const createOutput = ctx.statusOutput();
    panel.append(el('h4', {}, 'Add a scheduled task'), el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        const name = nameField.querySelector('input').value;
        createOutput.textContent = 'Saving…';
        try {
          await ctx.putJSON(`/api/tasks/${encodeURIComponent(site)}/${encodeURIComponent(name)}`, {
            runtime: ctx.isAdministrator ? runtimeField.querySelector('select').value : 'shell',
            on_calendar: calendarField.querySelector('input').value,
            command: commandField.querySelector('textarea').value,
            timeout_sec: Number(timeoutField.querySelector('input').value),
            min_interval_seconds: Number(minIntervalField.querySelector('input').value),
            max_concurrent_runs: 1,
            missed_run_policy: missedPolicyField.querySelector('select').value,
            cpu_percent: Number(cpuField.querySelector('input').value),
            memory_mb: Number(memoryField.querySelector('input').value),
            tasks_max: Number(tasksField.querySelector('input').value),
            notify_webhook: webhookField.querySelector('input').value,
            enabled: enabledField.querySelector('input').checked,
          });
          await renderTasksTab(site, panel, ctx);
          panel.prepend(el('p', { className: 'import-note', role: 'status' }, ctx.isAdministrator
            ? 'Task created.'
            : 'Scheduled task added. Check History after it runs to see the result.'));
        } catch (error) { createOutput.textContent = error.message; }
      },
    }, [
      nameField,
      ctx.isAdministrator ? runtimeField : null,
      calendarField,
      commandField,
      enabledField,
      ctx.isAdministrator
        ? el('div', {}, [timeoutField, minIntervalField, missedPolicyField, cpuField, memoryField, tasksField, webhookField])
        : advancedTaskSettings,
      el('button', { type: 'submit', className: 'primary-action' }, 'Add task'),
      createOutput,
    ]));
    if (!ctx.can('site:deploy')) panel.querySelectorAll('button').forEach((node) => { node.disabled = true; });
  }

  // ---------------------------------------------------------------------
  // Security tab (SSH/SFTP access, keys, suspicious PHP heuristic scan)
  // ---------------------------------------------------------------------

  async function renderSecurityTab(site, panel, ctx) {
    const access = await ctx.getJSON(`/api/sites/access/${encodeURIComponent(site)}`).catch((error) => ({ __error: error, sftp_enabled: false, shell_enabled: false, keys: [] }));
    if (access.__error) {
      panel.replaceChildren(errorState('SSH access status', access.__error));
      return;
    }
    const output = ctx.statusOutput();

    const sftpField = field({ label: 'SFTP access', tag: 'checkbox-field', name: 'sftp_enabled', checked: access.sftp_enabled });
    const shellField = field({ label: 'Shell (SSH) access', tag: 'checkbox-field', name: 'shell_enabled', checked: access.shell_enabled });
    const accessForm = el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        output.textContent = 'Updating access policy…';
        try {
          await ctx.patchJSON(`/api/sites/access/${encodeURIComponent(site)}`, {
            sftp_enabled: sftpField.querySelector('input').checked,
            shell_enabled: shellField.querySelector('input').checked,
          });
          output.textContent = 'Access policy updated.';
        } catch (error) { output.textContent = error.message; }
      },
    }, [el('h4', {}, 'SFTP & shell access'), sftpField, shellField, el('button', { type: 'submit', className: 'primary-action' }, 'Save access policy'), output]);

    const keyOutput = ctx.statusOutput();
    const keys = access.keys || [];
    const keyList = el('ul', { className: 'resource-list' }, keys.length ? keys.map((key) => el('li', { className: 'resource-list-item' }, [
      el('div', { className: 'item-meta' }, [el('strong', {}, key.label), el('small', {}, key.fingerprint)]),
      el('div', { className: 'item-actions' }, [ctx.button('Remove', async () => {
        const confirmed = await ctx.confirmDangerous({
          title: `Remove key "${key.label}"?`,
          message: 'Anyone who authenticates with this key immediately loses SFTP/shell access to this site.',
          facts: [['Key', key.label], ['Fingerprint', key.fingerprint], ['Site', site]],
          confirmText: key.label,
          actionLabel: 'Remove key',
        });
        if (!confirmed) return;
        keyOutput.textContent = 'Removing…';
        try { await ctx.deleteJSON(`/api/sites/access/${encodeURIComponent(site)}/${encodeURIComponent(key.label)}`); keyOutput.textContent = 'Removed.'; renderSecurityTab(site, panel, ctx); } catch (error) { keyOutput.textContent = error.message; }
      }, { className: 'danger' })]),
    ])) : [el('li', { className: 'empty-state' }, 'No SSH keys added yet.')]);

    const labelField = field({ label: 'Key label', name: 'label', pattern: '[A-Za-z0-9_.\\-]{1,64}', required: true });
    const keyField = field({ label: 'Public key', tag: 'textarea', name: 'public_key', required: true, hint: 'ssh-ed25519 AAAA… (DSA keys are not permitted).', rows: 3 });
    const keyForm = el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        keyOutput.textContent = 'Adding key…';
        try {
          await ctx.postJSON(`/api/sites/access/${encodeURIComponent(site)}`, { label: labelField.querySelector('input').value, public_key: keyField.querySelector('textarea').value });
          keyOutput.textContent = 'Key added.';
          renderSecurityTab(site, panel, ctx);
        } catch (error) { keyOutput.textContent = error.message; }
      },
    }, [labelField, keyField, el('button', { type: 'submit', className: 'primary-action' }, 'Add SSH key'), keyOutput]);

    panel.replaceChildren(accessForm, el('h4', {}, 'SSH keys'), keyList, keyForm);

    if (!ctx.can('ssh:write')) panel.querySelectorAll('button, input').forEach((node) => { node.disabled = true; });

    if (ctx.isAdministrator) {
      const scanOutput = ctx.statusOutput();
      panel.append(el('h4', {}, 'Suspicious PHP / webshell heuristic scan'), el('p', { className: 'panel-intro' }, 'Defense-in-depth review only; this is not authoritative malware detection.'), el('div', { className: 'workspace-panel-actions' }, [
        ctx.button('Scan site files', async () => {
          scanOutput.textContent = 'Scanning PHP files for suspicious webshell indicators…';
          try {
            const result = await ctx.postJSON('/api/security/scan', { site, quarantine: false });
            const scan = result.scan || {};
            scanOutput.textContent = `Heuristic review complete: ${plural((result.findings || []).length, 'finding')}, ${plural(scan.large_files_skipped || 0, 'large file')} skipped.`;
          } catch (error) { scanOutput.textContent = error.message; }
        }),
      ]), scanOutput);
    }
  }

  // ---------------------------------------------------------------------
  // Settings tab (environment variables, resources, Redis, danger zone)
  // ---------------------------------------------------------------------

  async function renderSettingsTab(site, panel, ctx) {
    panel.replaceChildren(el('p', { className: 'panel-intro' }, 'Environment variables, resource limits, and site-wide settings.'));

    // Environment variables
    const envOutput = ctx.statusOutput();
    const env = await ctx.getJSON(`/api/sites/environment/${encodeURIComponent(site)}`).catch((error) => ({ __error: error, environment: {} }));
    // Each row keeps an explicit model: its original name and secrecy come from
    // the API, and secrecy is an explicit checkbox, never inferred from the
    // input type. Redacted secrets are sent as "preserve", removals as
    // "delete"; a blank secret never implies deletion.
    const envRows = [];
    const rows = el('div', {});
    const addEnvRow = (name = null, value = '') => {
      const existingSecret = name !== null && typeof value === 'object' && value !== null && value.secret === true;
      const nameField = field({ label: 'Name', name: 'env-name', value: name || '' });
      const valueField = field({
        label: 'Value', name: 'env-value',
        value: existingSecret ? '' : String(value ?? ''),
        type: existingSecret ? 'password' : 'text',
        placeholder: existingSecret ? 'Unchanged (leave blank to keep)' : '',
      });
      const secretField = field({ tag: 'checkbox-field', label: 'Secret', name: 'env-secret', checked: existingSecret });
      const row = {
        original: name,
        originalSecret: existingSecret,
        removed: false,
        nameInput: nameField.querySelector('input'),
        valueInput: valueField.querySelector('input'),
        secretInput: secretField.querySelector('input'),
      };
      row.secretInput.addEventListener('change', () => { row.valueInput.type = row.secretInput.checked ? 'password' : 'text'; });
      const node = el('div', { className: 'field-row' }, [nameField, valueField, secretField, el('button', {
        type: 'button', className: 'quiet-action', onClick: () => { row.removed = true; node.remove(); },
      }, 'Remove')]);
      envRows.push(row);
      rows.append(node);
    };
    Object.entries(env.environment || {}).forEach(([name, value]) => addEnvRow(name, value));
    const buildEnvironmentPayload = () => {
      const payload = {};
      const put = (name, update) => {
        if (payload[name] && payload[name].operation !== 'delete') throw new Error(`Variable ${name} is listed more than once.`);
        payload[name] = update;
      };
      // Deletions first so a rename onto a removed name is not a duplicate.
      envRows.forEach((row) => {
        const name = row.nameInput.value.trim();
        if (row.original !== null && (row.removed || name !== row.original)) payload[row.original] = { operation: 'delete' };
      });
      envRows.forEach((row) => {
        if (row.removed) return;
        const name = row.nameInput.value.trim();
        const value = row.valueInput.value;
        const secret = row.secretInput.checked;
        if (!name) {
          if (row.original === null && value) throw new Error('Every variable with a value needs a name.');
          return;
        }
        const redacted = row.originalSecret && value === '';
        if (redacted && name === row.original && secret) {
          put(name, { operation: 'preserve', secret: true });
        } else if (redacted) {
          throw new Error(`Enter a new value for ${row.original} to rename it or make it non-secret.`);
        } else {
          put(name, { operation: 'set', value, secret });
        }
      });
      return payload;
    };
    const addRowButton = el('button', {
      type: 'button', className: 'quiet-action', onClick: () => addEnvRow(),
    }, '+ Add variable');
    panel.append(el('h4', {}, 'Environment variables'), env.__error ? errorState('Environment status', env.__error) : env.environment ? el('div', {}, [rows, addRowButton, el('div', { className: 'workspace-panel-actions' }, [el('button', {
      type: 'button', className: 'primary-action', onClick: async () => {
        let payload;
        try { payload = buildEnvironmentPayload(); } catch (error) { envOutput.textContent = error.message; return; }
        envOutput.textContent = 'Saving…';
        try {
          await ctx.putJSON(`/api/sites/environment/${encodeURIComponent(site)}`, payload);
          envOutput.textContent = 'Environment applied.';
          renderSettingsTab(site, panel, ctx);
        } catch (error) { envOutput.textContent = error.message; }
      },
    }, 'Save environment')]), envOutput]) : el('p', { className: 'import-note' }, 'Environment management requires STEPANEL_ENVIRONMENT_KEY to be configured.'));

    // Resource profiles are administrator-configured but tenant-readable so
    // customers can see the envelope their plan is actually enforcing.
    const [resources, usage] = await Promise.all([
      ctx.getJSON(`/api/sites/resources/${encodeURIComponent(site)}`).catch((error) => ({ __error: error })),
      ctx.getJSON(`/api/sites/usage/${encodeURIComponent(site)}`).catch((error) => ({ __error: error })),
    ]);
    if (resources.__error) {
      panel.append(errorState('Resource profile', resources.__error));
    } else if (resources) {
      const profile = resources.profile || resources;
      const configured = resources.configured !== false;
      const value = (key, suffix = '') => profile[key] === undefined || profile[key] === null ? '—' : `${profile[key]}${suffix}`;
      const observedState = resources.observed?.state || 'unavailable';
      panel.append(
        el('h4', {}, ctx.isAdministrator ? 'Resource profile' : 'Plan resource envelope'),
        el('p', { className: 'import-note' }, configured
          ? `Host enforcement: ${observedState}. These limits are managed by your plan.`
          : 'No resource profile has been applied yet; the administrator will reconcile it.'),
        el('div', { className: 'overview-grid' }, [
          el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'CPU'), el('strong', {}, value('cpu_percent', '%'))]),
          el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Memory'), el('strong', {}, value('memory_mb', ' MB'))]),
          el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Tasks'), el('strong', {}, value('tasks_max'))]),
          el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'PHP workers'), el('strong', {}, value('php_workers'))]),
        ]),
      );
      const observedValue = (key) => resources.observed?.[key] || 'unknown';
      const memoryCurrent = Number(observedValue('MemoryCurrent'));
      const memoryMax = Number(observedValue('MemoryMax'));
      const cpuNS = Number(observedValue('CPUUsageNSec'));
      const tasksCurrent = observedValue('TasksCurrent');
      const fpm = resources.fpm_status || {};
      const memoryCards = [];
      if (ctx.isAdministrator && fpm.host_memory && Number.isFinite(Number(fpm.host_memory.available_bytes))) {
        memoryCards.push(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Host memory available'), el('strong', {}, formatBytes(fpm.host_memory.available_bytes)), el('small', {}, `Host-wide MemAvailable sample${fpm.host_memory.collected_at ? ` · ${new Date(fpm.host_memory.collected_at).toLocaleTimeString()}` : ''}; other workloads can consume it.`)]));
      }
      if (Number.isFinite(memoryCurrent) && memoryCurrent >= 0) {
        memoryCards.push(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Managed service memory now'), el('strong', {}, formatBytes(memoryCurrent)), el('small', {}, Number.isFinite(memoryMax) && memoryMax > 0 ? `of ${formatBytes(memoryMax)} cgroup limit; PHP-FPM is reported separately below` : 'cgroup limit unavailable; PHP-FPM is reported separately below')]));
      }
      if (tasksCurrent !== 'unknown') memoryCards.push(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Tasks now'), el('strong', {}, `${tasksCurrent} / ${observedValue('TasksMax')}`)]));
      if (Number.isFinite(cpuNS) && cpuNS >= 0) memoryCards.push(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Managed service CPU time'), el('strong', {}, `${(cpuNS / 1e9).toFixed(1)} s`), el('small', {}, 'cumulative since slice start; not a utilization percentage')]));
      if (memoryCards.length) panel.append(el('h5', {}, 'Observed site resource use'), el('div', { className: 'overview-grid' }, memoryCards));
      if (usage && !usage.__error && usage.quota) {
        const quota = usage.quota;
        const accountUsage = quota.account_usage;
        const siteTreeDetails = `${formatBytes(Number(usage.bytes || 0))} measured in this website's files${usage.complete === false ? '; the scan reached its safety bound' : ''}.`;
        const usageCards = [el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Selected website'), el('strong', {}, formatBytes(Number(usage.bytes || 0))), el('small', {}, siteTreeDetails)])];
        if (accountUsage?.state === 'available') {
          const inodeNote = Number(accountUsage.inodes_limit) > 0 ? ` Inodes: ${Number(accountUsage.inodes_used).toLocaleString()} / ${Number(accountUsage.inodes_limit).toLocaleString()} (${Number(accountUsage.inodes_remaining).toLocaleString()} remaining).` : '';
          const measuredAt = accountUsage.measured_at && Number.isFinite(Date.parse(accountUsage.measured_at)) ? ` Measured ${new Date(accountUsage.measured_at).toLocaleString()}.` : ' Measurement time unavailable.';
          usageCards.unshift(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Entire hosting account'), el('strong', {}, Number(accountUsage.bytes_limit) > 0 ? `${formatBytes(Number(accountUsage.bytes_used))} / ${formatBytes(Number(accountUsage.bytes_limit))}` : `${formatBytes(Number(accountUsage.bytes_used))} used`), el('small', {}, (Number(accountUsage.bytes_limit) > 0 ? `${formatBytes(Number(accountUsage.bytes_remaining))} remaining across all websites and account files.` : `Current kernel usage is available; no byte limit was reported.`) + inodeNote + measuredAt)]));
        } else {
          usageCards.unshift(el('article', { className: 'overview-stat' }, [el('span', { className: 'stat-label' }, 'Entire hosting account'), el('strong', {}, 'Usage unavailable'), el('small', {}, `${accountUsage?.detail || 'The restricted host quota check could not read current account usage.'} Website usage below does not include other account files; contact your hosting provider for help.`) ]));
        }
        panel.append(el('h5', {}, 'Disk space'), el('div', { className: 'overview-grid' }, usageCards), el('small', {}, `${quota.scope_note || 'Website file usage and hosting-account quota usage have different scopes.'} The plan limit applies to the entire account.`));
      } else if (usage && usage.__error) {
        panel.append(el('p', { className: 'import-note' }, `Filesystem usage could not be measured: ${usage.__error.message || 'request failed'}. Quota headroom is unknown.`));
      }
      const pools = (fpm.pools || []).filter((pool) => pool.state === 'available');
      if (pools.length) {
        const sampledAt = fpm.collected_at && Number.isFinite(Date.parse(fpm.collected_at))
          ? new Date(fpm.collected_at).toLocaleString()
          : 'time unavailable';
        panel.append(el('h5', {}, 'PHP-FPM measurements'), el('p', { className: 'import-note' }, `Live pool counters and process RSS sampled ${sampledAt}. Worker RSS includes shared mappings and is an instantaneous estimate, not private-memory accounting or a sustained-load forecast. Host MemAvailable is sampled separately and is not reserved for this site.`), el('div', { className: 'resource-list' }, pools.map((pool) => {
          const memory = pool.worker_memory;
          const maxObservedProjection = memory && (Number(memory.projected_max_rss_at_max_children_bytes)
            || Number(memory.max_rss_bytes || 0) * Number(pool.max_children || 0));
          const details = memory
            ? `${memory.sampled_workers} worker(s) sampled · current summed RSS ${formatBytes(memory.total_rss_bytes)} · mean ${formatBytes(memory.mean_rss_bytes)} · P95 ${formatBytes(memory.p95_rss_bytes)} · projected ${formatBytes(memory.projected_rss_at_max_children_bytes)} at P95 or ${formatBytes(maxObservedProjection)} using the largest observed worker, at max_children ${pool.max_children}${memory.estimated_worker_ceiling ? ` · conservative planning ceiling ${memory.estimated_worker_ceiling} workers from current host headroom` : ''}`
            : 'Worker RSS unavailable; FPM queue and slow-request counters remain available.';
          const slowThreshold = pool.slow_request_threshold || 'not configured';
          return el('article', { className: 'resource-list-item' }, [el('div', { className: 'item-meta' }, [el('strong', {}, `PHP ${pool.php_version || 'default'} · ${pool.active_processes} active / ${pool.idle_processes} idle / ${pool.max_children} max`), el('small', {}, details)]), el('small', {}, `Request queue now ${pool.listen_queue} (historical peak ${pool.max_listen_queue || 0}); slow requests since FPM start ${pool.slow_requests} (threshold ${slowThreshold}); max-children events ${pool.max_children_reached}. A nonzero historical counter is evidence to investigate, not proof of current pressure. ${memory?.worker_ceiling_basis || ''}`)]);
        })));
      }
      const guidance = Array.isArray(fpm.performance_guidance) ? fpm.performance_guidance : [];
      if (guidance.length) {
        panel.append(el('h5', {}, 'PHP-FPM recommendations'), el('div', { className: 'resource-list' }, guidance.map((item) => el('article', { className: 'resource-list-item' }, [
          el('div', { className: 'item-meta' }, [
            el('strong', {}, `${item.php_version ? `PHP ${item.php_version} · ` : ''}${item.title}`),
            el('small', {}, item.evidence || 'No supporting sample was returned.'),
          ]),
          el('small', {}, `${item.recommendation || 'Review the pool measurements.'}${item.operator_approval_needed ? ' Any configuration change requires administrator approval and a separate preview.' : ''}`),
        ]))));
      }
      if (!fpm.available) panel.append(el('p', { className: 'import-note' }, fpm.detail || 'Live PHP-FPM measurements are unavailable.'));
      if (ctx.isAdministrator && configured) {
        const workers = field({ label: 'PHP-FPM max children', name: 'php-workers', type: 'number', min: 1, max: 512, value: profile.php_workers, hint: 'Preview includes measured worker RSS where available.' });
        const workerOutput = ctx.statusOutput();
        const workerForm = el('form', {
          className: 'import-form',
          onSubmit: async (event) => {
            event.preventDefault();
            const desiredWorkers = Number(workers.querySelector('input').value);
            if (!Number.isInteger(desiredWorkers) || desiredWorkers < 1 || desiredWorkers > 512) {
              workerOutput.textContent = 'Enter a whole number from 1 to 512.';
              return;
            }
            const change = {
              cpu_percent: Number(profile.cpu_percent), cpu_weight: Number(profile.cpu_weight),
              memory_high_mb: Number(profile.memory_high_mb), memory_mb: Number(profile.memory_mb),
              io_weight: Number(profile.io_weight), tasks_max: Number(profile.tasks_max),
              php_workers: desiredWorkers, disk_mb: Number(profile.disk_mb || 0), inodes: Number(profile.inodes || 0),
            };
            workerOutput.textContent = 'Measuring current PHP-FPM workers and preparing a preview…';
            try {
              const preview = await ctx.postJSON(`/api/sites/resources/${encodeURIComponent(site)}`, change);
              const confirmed = await ctx.confirmDangerous({
                title: 'Review PHP-FPM worker change',
                message: 'The change updates this site’s PHP-FPM max_children and reapplies its resource profile. The RSS projection is an estimate, not reserved memory.',
                facts: [
                  ['Current PHP workers', String(profile.php_workers)],
                  ['Proposed PHP workers', String(desiredWorkers)],
                  ...((preview.effects || []).map((effect, index) => [`Effect ${index + 1}`, effect])),
                  ...((preview.recovery_plan || []).map((step, index) => [`Recovery ${index + 1}`, step])),
                  ['Preview expires', new Date(preview.expires_at).toLocaleString()],
                ],
                plan: preview,
                confirmText: site,
                actionLabel: 'Apply worker change',
              });
              if (!confirmed) { workerOutput.textContent = 'PHP-FPM worker change cancelled.'; return; }
              workerOutput.textContent = 'Applying the reviewed PHP-FPM worker change…';
              const applied = await ctx.putJSON(`/api/sites/resources/${encodeURIComponent(site)}`, { ...change, preview_token: preview.preview_token });
              workerOutput.textContent = applied.state === 'applied'
                ? `Desired profile reached applied state at ${applied.applied_at || 'an unreported time'}; PHP workers ${applied.php_workers}, memory.max ${applied.memory_mb} MiB, quota ${applied.filesystem_quota_state || 'unknown'}. The broker helper succeeded and applied state was persisted.`
                : `Resource profile is ${applied.state || 'unverified'}; inspect host enforcement before treating the change as complete.`;
              renderSettingsTab(site, panel, ctx);
            } catch (error) { workerOutput.textContent = error.message; }
          },
        }, [el('h5', {}, 'Tune PHP-FPM workers'), workers, el('button', { type: 'submit', className: 'primary-action' }, 'Preview worker change'), workerOutput]);
        panel.append(workerForm);
      }
    }

    // Suspension (ADR-0008): reversible, administrator-only, with a reason.
    if (ctx.isAdministrator) {
      const suspensionOutput = ctx.statusOutput();
      const suspensionData = await ctx.getJSON('/api/sites/suspensions').catch((error) => ({ __error: error, suspensions: [] }));
      const suspension = (suspensionData.suspensions || []).find((item) => item.site === site);
      const reasonField = { label: 'Reason (recorded in the audit log, never shown to visitors)', placeholder: 'For example: unpaid invoice 1042' };
      const runSuspension = async (resume) => {
        const verb = resume ? 'resume' : 'suspend';
        const result = await ctx.confirmDangerous({
          title: resume ? `Resume ${site}` : `Suspend ${site}`,
          message: resume
            ? 'Resuming unlocks database logins and site account access, restarts the applications, workers and tasks that were running, re-enables PHP-FPM, and restores the site’s routes.'
            : 'Suspending serves a generic 503 page on every route, disables PHP-FPM, stops applications, workers and scheduled tasks, revokes SSH/SFTP/FTPS for a site with its own account, and locks its database logins. Files, databases and backups are kept, and other changes to the site are refused until it is resumed.',
          confirmText: site,
          actionLabel: resume ? 'Queue resume' : 'Queue suspension',
          extraField: reasonField,
        });
        if (!result || !result.confirmed) { suspensionOutput.textContent = `The ${verb} request was cancelled; nothing changed.`; return; }
        try {
          suspensionOutput.textContent = `Queuing ${verb}…`;
          await ctx.postJSON(`/api/sites/${verb}`, { site, reason: result.value });
          suspensionOutput.textContent = `${resume ? 'Resume' : 'Suspension'} queued. Track progress in Activity, then reopen this tab.`;
        } catch (error) { suspensionOutput.textContent = error.message; }
      };
      const children = [el('h4', {}, 'Suspension')];
      if (suspensionData.__error) {
        children.push(el('p', { className: 'import-note' }, `Suspension state is unavailable: ${suspensionData.__error.message}`));
      } else if (suspension) {
        children.push(
          el('p', {}, [badge(suspension.state === 'suspended' ? 'Suspended' : suspension.state === 'resuming' ? 'Resuming' : 'Suspending', 'warn'), ` Requested by ${suspension.actor} on ${new Date(suspension.requested_at).toLocaleString()}.`]),
          el('p', {}, `Reason: ${suspension.reason}`),
          suspension.last_error ? el('p', { className: 'import-note' }, `Last error: ${suspension.last_error}`) : null,
          ctx.button('Resume site', () => runSuspension(true)),
        );
        if (suspension.state === 'suspending') children.push(ctx.button('Retry suspension', () => runSuspension(false)));
      } else {
        children.push(
          el('p', { className: 'import-note' }, 'Suspension takes the site offline reversibly without deleting anything. Use it instead of termination for non-payment, abuse reports or an investigation.'),
          ctx.button('Suspend site', () => runSuspension(false), { className: 'danger' }),
        );
      }
      children.push(suspensionOutput);
      panel.append(...children.filter(Boolean));
    }

    // Danger zone
    if (ctx.isAdministrator) {
      const dangerOutput = ctx.statusOutput();
      panel.append(
        el('h4', {}, 'Danger zone'),
        el('p', { className: 'import-note' }, 'Terminating a site removes its files, databases, routes, and services after taking a final verified backup. This cannot be undone from the panel.'),
        ctx.button('Terminate site', async () => {
          try {
            dangerOutput.textContent = 'Inspecting proposed changes…';
            const previewResponse = await ctx.postJSON('/api/sites/terminate', { site, confirmation: `DELETE ${site}`, dry_run: true });
            const plan = previewResponse?.plan;
            if (!plan) throw new Error('The server did not return a termination preview.');
            const blockers = (plan.preconditions || []).filter((check) => check.status === 'blocker');
            if (!plan.ready || blockers.length) {
              dangerOutput.textContent = `Termination is blocked: ${blockers.map((check) => `${check.name}: ${check.detail}`).join('; ') || 'preconditions are not satisfied'}.`;
              return;
            }
            const facts = (plan.changes || []).map((change) => {
              const targets = (change.targets || []).join(', ') || 'none found';
              return [change.resource, `${change.action}: ${targets}${change.detail ? ` (${change.detail})` : ''}`];
            });
            facts.push(['Rollback', plan.rollback || 'No rollback guidance is available.']);
            const warning = (plan.preconditions || []).filter((check) => check.status === 'warning').map((check) => `${check.name}: ${check.detail}`).join(' ');
            const confirmed = await ctx.confirmDangerous({
              title: `Review termination of ${site}`,
              message: `${plan.preview_note || 'Review the proposed changes before continuing.'}${warning ? ` ${warning}` : ''}`,
              facts,
              confirmText: `DELETE ${site}`,
              actionLabel: 'Queue termination',
            });
            if (!confirmed) { dangerOutput.textContent = 'Termination cancelled; no changes were made.'; return; }
            dangerOutput.textContent = 'Termination queued…';
            await ctx.postJSON('/api/sites/terminate', { site, confirmation: `DELETE ${site}` });
            dangerOutput.textContent = 'Termination queued. Track progress in Activity.';
          } catch (error) { dangerOutput.textContent = error.message; }
        }, { className: 'danger' }),
        dangerOutput,
      );
    }
    if (!ctx.can('environment:write')) panel.querySelectorAll('button, input, textarea, select').forEach((node) => { node.disabled = true; });
  }

  Object.assign(shared, {
    LOG_SOURCES, renderLogsTab, WORKER_TYPES, renderWorkersTab, TASK_RUNTIMES,
    renderTasksTab, renderSecurityTab, renderSettingsTab,
  });
})();
