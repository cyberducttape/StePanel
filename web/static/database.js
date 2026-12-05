(() => {
  'use strict';
  const form = document.querySelector('#databaseForm');
  const inventory = document.querySelector('#databaseInventory');
  const status = document.querySelector('#databaseStatus');
  const api = window.StepanelAPI;
  const databasePasswordAlphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-';
  const generateDatabasePassword = () => {
    if (!window.crypto || typeof window.crypto.getRandomValues !== 'function') {
      throw new Error('Secure password generation is unavailable in this browser. Enter a password manually.');
    }
    const password = [];
    const limit = Math.floor(256 / databasePasswordAlphabet.length) * databasePasswordAlphabet.length;
    while (password.length < 28) {
      const random = new Uint8Array(64);
      window.crypto.getRandomValues(random);
      for (const byte of random) {
        if (byte < limit) password.push(databasePasswordAlphabet[byte % databasePasswordAlphabet.length]);
        if (password.length === 28) break;
      }
    }
    return password.join('');
  };
  const resetPasswordControls = (input) => {
    if (!input) return;
    input.type = 'password';
    input.value = '';
    input.dispatchEvent(new Event('input', { bubbles: true }));
    const actions = input.parentElement?.querySelector('.site-create-password-actions');
    const toggle = actions?.querySelector('[data-password-toggle]');
    if (toggle) {
      toggle.textContent = 'Show';
      toggle.setAttribute('aria-pressed', 'false');
    }
  };
  const addPasswordControls = (input) => {
    const actions = document.createElement('div');
    actions.className = 'site-create-password-actions';
    const generate = document.createElement('button');
    generate.type = 'button';
    generate.className = 'quiet-action';
    generate.textContent = 'Generate password';
    generate.disabled = !window.crypto || typeof window.crypto.getRandomValues !== 'function';
    generate.title = generate.disabled ? 'Secure password generation is unavailable in this browser.' : '';
    generate.addEventListener('click', () => {
      try {
        input.value = generateDatabasePassword();
        input.type = 'text';
        input.dispatchEvent(new Event('input', { bubbles: true }));
        toggle.textContent = 'Hide';
        toggle.setAttribute('aria-pressed', 'true');
      } catch (error) { status.textContent = error.message; }
    });
    const toggle = document.createElement('button');
    toggle.type = 'button';
    toggle.className = 'quiet-action';
    toggle.textContent = 'Show';
    toggle.setAttribute('aria-pressed', 'false');
    toggle.dataset.passwordToggle = 'true';
    toggle.setAttribute('aria-label', 'Show or hide database password');
    toggle.addEventListener('click', () => {
      const visible = input.type === 'password';
      input.type = visible ? 'text' : 'password';
      toggle.textContent = visible ? 'Hide' : 'Show';
      toggle.setAttribute('aria-pressed', String(visible));
    });
    const copy = document.createElement('button');
    copy.type = 'button';
    copy.className = 'quiet-action';
    copy.textContent = 'Copy password';
    copy.disabled = !input.value;
    input.addEventListener('input', () => { copy.disabled = !input.value; });
    copy.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(input.value);
        status.textContent = 'Password copied. Save it in your password manager.';
      } catch (_) {
        input.type = 'text';
        toggle.textContent = 'Hide';
        toggle.setAttribute('aria-pressed', 'true');
        status.textContent = 'Clipboard access is unavailable. The password is visible; select and copy it manually.';
      }
    });
    actions.append(generate, toggle, copy);
    const field = input.parentElement?.classList.contains('field') ? input.parentElement : null;
    if (field) {
      field.append(actions);
      return field;
    }
    const wrapper = document.createElement('div');
    wrapper.className = 'database-password-control';
    wrapper.append(input, actions);
    return wrapper;
  };
  const formatBytes = (value) => {
    const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    let size = Number(value) || 0;
    let index = 0;
    while (size >= 1024 && index < units.length - 1) {
      size /= 1024;
      index++;
    }
    return `${size.toFixed(index ? 1 : 0)} ${units[index]}`;
  };

  const diagnostics = document.querySelector('#databaseDiagnostics');
  if (diagnostics && api) {
    const diagnosticsStatus = document.querySelector('#databaseDiagnosticsStatus');
    const diagnosticsValues = document.querySelector('#databaseDiagnosticsValues');
    const diagnosticsWarnings = document.querySelector('#databaseDiagnosticsWarnings');
    const diagnosticsRefresh = document.querySelector('#databaseDiagnosticsRefresh');
    const labels = {
      connections: ['Connections', 'count'],
      active_connections: ['Active connections', 'count'],
      blocked_sessions: ['Blocked sessions', 'count'],
      long_transactions: ['Transactions over five minutes', 'count'],
      deadlocks: ['Deadlocks', 'count'],
      database_bytes: ['Database storage', 'bytes'],
    };
    let diagnosticsLoaded = false;
    let diagnosticsLoading = false;
    const renderDiagnostics = async () => {
      if (diagnosticsLoading) return;
      diagnosticsLoading = true;
      diagnosticsRefresh.disabled = true;
      diagnosticsStatus.textContent = 'Checking database health…';
      diagnosticsValues.replaceChildren();
      diagnosticsWarnings.replaceChildren();
      try {
        const data = await api.get('/api/database/diagnostics', {
          expectedStatus: [200, 503], cache: 'no-store', timeout: 15000,
        });
        diagnosticsLoaded = true;
        if (!data.available) {
          diagnosticsStatus.textContent = data.detail || 'Database diagnostics are unavailable. Check the database service and its restricted helper.';
          diagnosticsStatus.dataset.state = 'unknown';
          return;
        }
        const values = data.values || {};
        for (const [key, [label, format]] of Object.entries(labels)) {
          if (!Number.isFinite(Number(values[key]))) continue;
          const term = document.createElement('dt');
          term.textContent = label;
          const value = document.createElement('dd');
          value.textContent = format === 'bytes'
            ? formatBytes(values[key])
            : Number(values[key]).toLocaleString();
          diagnosticsValues.append(term, value);
        }
        for (const warning of data.warnings || []) {
          const item = document.createElement('li');
          if (warning.includes('blocked database sessions') && Number(values.blocked_sessions) > 0) {
            item.textContent = `${Number(values.blocked_sessions).toLocaleString()} blocked database session(s) need investigation.`;
          } else if (warning.includes('transactions older') && Number(values.long_transactions) > 0) {
            item.textContent = `${Number(values.long_transactions).toLocaleString()} transaction(s) are older than five minutes.`;
          } else {
            item.textContent = warning;
          }
          diagnosticsWarnings.append(item);
        }
        const collected = data.collected_at ? new Date(data.collected_at) : null;
        diagnosticsStatus.textContent = data.stale
          ? `Showing the last known ${data.engine || 'database'} snapshot${collected && !Number.isNaN(collected.valueOf()) ? ` from ${collected.toLocaleString()}` : ''}. Refresh failed: ${data.refresh_error || 'the latest query did not complete'}.`
          : `Read-only ${data.engine || 'database'} snapshot${collected && !Number.isNaN(collected.valueOf()) ? ` · checked ${collected.toLocaleString()}` : ''}. This is host-wide evidence, not attribution to a particular site.`;
        diagnosticsStatus.dataset.state = data.stale || data.warnings?.length ? 'attention' : 'ready';
      } catch (error) {
        diagnosticsStatus.textContent = `Database health check could not be completed: ${error.message}. Retry after checking database service health.`;
        diagnosticsStatus.dataset.state = 'unknown';
      } finally {
        diagnosticsLoading = false;
        diagnosticsRefresh.disabled = false;
      }
    };
    diagnostics.addEventListener('toggle', () => {
      if (diagnostics.open && !diagnosticsLoaded) renderDiagnostics();
    });
    diagnosticsRefresh.addEventListener('click', renderDiagnostics);
  }

  if (!form || !inventory || !status || form.querySelector('button[type="submit"]')?.disabled) return;

  const field = (type, name, placeholder) => {
    const input = document.createElement('input');
    input.type = type;
    input.name = name;
    input.placeholder = placeholder;
    input.required = true;
    if (type === 'password') {
      input.pattern = api.DATABASE_PASSWORD_PATTERN;
      input.maxLength = 128;
      input.title = 'Use 20–128 characters: ASCII letters, digits, or !@#%^*_=+.,:-.';
    }
    return input;
  };

  // An inline form with one input and a submit button that stays disabled
  // while its request runs.
  const inlineForm = (input, label, className, onSubmit) => {
    const inline = document.createElement('form');
    inline.className = 'database-inline';
    const button = document.createElement('button');
    button.type = 'submit';
    button.className = className;
    button.textContent = label;
    inline.append(input, button);
    inline.addEventListener('submit', async (event) => {
      event.preventDefault();
      button.disabled = true;
      try {
        await onSubmit(new FormData(inline));
      } catch (error) {
        status.textContent = error.message;
      } finally {
        button.disabled = false;
      }
    });
    return inline;
  };

  const load = async () => {
    const data = await api.get('/api/databases');
    inventory.replaceChildren();
    for (const db of data.databases) {
      const row = document.createElement('article');
      row.className = 'database-record';
      const summary = document.createElement('div');
      const title = document.createElement('strong');
      title.textContent = db.name;
      const detail = document.createElement('small');
      detail.textContent = `${db.site} · ${db.user || 'import-managed'} · ${formatBytes(db.bytes)} · ${db.encoding}`;
      summary.append(title, detail);
      row.append(summary);
      if (db.user) {
        const rotatePassword = field('password', 'password', 'New password (20–128 supported characters)');
        const rotatePasswordControl = addPasswordControls(rotatePassword);
        const rotate = inlineForm(rotatePasswordControl, 'Rotate', 'quiet-action', async (values) => {
          await api.patch(`/api/databases/${encodeURIComponent(db.name)}/credentials`, { user: db.user, password: values.get('password') });
          rotate.reset();
          resetPasswordControls(rotate.querySelector('input[name="password"]'));
          status.textContent = `Credentials rotated for ${db.name}. Update the application secret now.`;
        });
        const drop = inlineForm(field('text', 'confirm', `DROP ${db.name}`), 'Delete', 'quiet-action danger', async (values) => {
          const path = `/api/databases/${encodeURIComponent(db.name)}`;
          const phrase = `DROP ${db.name}`;
          if (values.get('confirm') !== phrase) throw new Error(`Type ${phrase} to continue.`);
          status.textContent = `Loading a deletion preview for ${db.name}…`;
          const preview = await api.get(`${path}/deletion-preview`, { cache: 'no-store' });
          const confirmed = await window.StepanelUI.confirmDangerous({
            title: `Delete ${db.name}?`,
            message: [preview.database_effect, preview.backup_effect, preview.service_effect].join('\n\n'),
            facts: [['Database', preview.database.name], ['Engine', preview.engine], ['Size', formatBytes(preview.database.bytes)], ['Owning site', preview.database.site], ['Database user', preview.database.user]],
            confirmText: phrase,
            actionLabel: 'Create safety backup and delete',
          });
          if (!confirmed) { status.textContent = `Deletion of ${db.name} cancelled.`; return; }
          const deleted = await api.request(path, {
            method: 'DELETE',
            json: { user: db.user, confirm: phrase, preview_token: preview.preview_token },
          });
          await load();
          status.textContent = `Created and verified safety backup ${deleted.safety_backup?.path || '(path not reported)'}, then deleted ${db.name} and its managed user.`;
        });
        row.append(rotate, drop);
      }
      inventory.append(row);
    }
    status.textContent = data.databases.length ? `${window.StepanelUI.plural(data.databases.length, 'managed database')}.` : 'No managed databases yet.';
  };

  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = form.querySelector('button[type="submit"]');
    button.disabled = true;
    status.textContent = 'Creating database and least-privilege user…';
    try {
      await api.post('/api/databases', Object.fromEntries(new FormData(form)));
      form.reset();
      resetPasswordControls(form.querySelector('input[name="password"]'));
      await load();
      status.textContent = 'Database created. Store the credential in the application secret manager.';
    } catch (error) {
      status.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });

  const createPassword = form.querySelector('input[name="password"]');
  if (createPassword) addPasswordControls(createPassword);

  load().catch((error) => {
    status.textContent = error.message;
  });
})();
