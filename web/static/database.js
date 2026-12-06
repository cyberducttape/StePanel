(() => {
  'use strict';
  const form = document.querySelector('#databaseForm');
  const databaseSubmit = form?.querySelector('button[type="submit"]');
  let databaseLifecycleReady = Boolean(databaseSubmit && !databaseSubmit.disabled);
  const inventory = document.querySelector('#databaseInventory');
  const status = document.querySelector('#databaseStatus');
  const siteSelect = document.querySelector('#databaseSite');
  const siteStatus = document.querySelector('#databaseSiteStatus');
  const readinessStatus = document.querySelector('#databaseReadiness');
  const credentialResults = document.querySelector('#databaseCredentialResults');
  const api = window.StepanelAPI;
  let siteInventoryLoaded = false;
  let availableSiteCount = 0;
  let siteInventoryRequest = 0;
  const updateCreateButton = () => {
    if (databaseSubmit) {
      databaseSubmit.disabled = !databaseLifecycleReady || !siteInventoryLoaded || availableSiteCount === 0 || !siteSelect?.value;
    }
  };
  const refreshDatabaseReadiness = async () => {
    if (!databaseSubmit || !api) return;
    databaseLifecycleReady = false;
    updateCreateButton();
    if (readinessStatus) readinessStatus.textContent = 'Checking the database service and managed credentials…';
    try {
      const result = await api.get('/api/database', { cache: 'no-store', timeout: 15000 });
      const database = result.database || {};
      databaseLifecycleReady = database.lifecycle_ready === true && database.readiness_state === 'ready';
      if (readinessStatus) readinessStatus.textContent = database.readiness_detail || 'Database readiness could not be confirmed.';
    } catch (error) {
      databaseLifecycleReady = false;
      if (readinessStatus) readinessStatus.textContent = `Database readiness check failed: ${error.message}. Database changes are disabled until the check succeeds.`;
    }
    updateCreateButton();
  };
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
  const showCreatedCredentials = (values, created) => {
    if (!credentialResults) return;
    const panel = document.createElement('section');
    panel.className = 'import-note';
    panel.tabIndex = -1;
    panel.setAttribute('aria-label', `New credentials for ${values.name}`);
    const heading = document.createElement('strong');
    heading.textContent = `Database ${values.name} is ready`;
    const instructions = document.createElement('p');
    instructions.textContent = 'Save these connection details in your password manager before leaving this page. The password is shown only once.';
    const facts = document.createElement('dl');
    facts.className = 'recovery-facts';
    const entries = [
      ['Database', values.name],
      ['Database user', values.user],
      ['Owning site', values.site],
      ['Database engine', created?.connection_engine || 'Not reported'],
      ['Database host', created?.connection_host || 'Not reported'],
      ['Encoding', values.encoding || created?.encoding || 'Not reported'],
    ];
    for (const [label, value] of entries) {
      const row = document.createElement('div');
      const term = document.createElement('dt');
      term.textContent = label;
      const description = document.createElement('dd');
      const code = document.createElement('code');
      code.textContent = value;
      description.append(code);
      row.append(term, description);
      facts.append(row);
    }
    const passwordDetails = document.createElement('details');
    const passwordSummary = document.createElement('summary');
    passwordSummary.textContent = 'Show database password';
    const passwordValue = document.createElement('p');
    const passwordCode = document.createElement('code');
    passwordCode.textContent = values.password;
    passwordValue.append(passwordCode);
    passwordDetails.append(passwordSummary, passwordValue);
    const copy = document.createElement('button');
    copy.type = 'button';
    copy.className = 'quiet-action';
    copy.textContent = 'Copy database password';
    const copyStatus = document.createElement('output');
    copyStatus.setAttribute('role', 'status');
    copyStatus.setAttribute('aria-live', 'polite');
    copy.addEventListener('click', async () => {
      try {
        await navigator.clipboard.writeText(values.password);
        copyStatus.textContent = 'Password copied. Save it in your password manager.';
      } catch (_) {
        passwordDetails.open = true;
        copyStatus.textContent = 'Clipboard access is unavailable. Select and copy the visible password manually.';
      }
    });
    panel.append(heading, instructions, facts, passwordDetails, copy, copyStatus);
    credentialResults.prepend(panel);
    panel.focus();
  };
  const loadSiteOptions = async (force = false) => {
    if (!siteSelect || !form) return;
    const requestID = ++siteInventoryRequest;
    siteInventoryLoaded = false;
    updateCreateButton();
    try {
      const data = await (window.StepanelInventory?.getSites({ force }) || api.get('/api/sites/overview', { cache: 'no-store' }));
      if (requestID !== siteInventoryRequest) return;
      const sites = Array.isArray(data.sites) ? data.sites.filter((site) => !site.deleted && typeof site.site === 'string' && site.site) : [];
      siteSelect.replaceChildren(new Option('Choose a website…', ''));
      sites.forEach((site) => {
        const domain = site.primary_domain || site.domain || (site.routes || []).find((route) => route.domain)?.domain;
        const option = new Option(domain ? `${site.site} · ${domain}` : site.site, site.site);
        siteSelect.add(option);
      });
      if (siteStatus) siteStatus.textContent = sites.length
        ? `${window.StepanelUI.plural(sites.length, 'website')} available. Choose the website that will use this database.`
        : 'No websites are available yet. Create a website before adding its database.';
      siteSelect.disabled = false;
      availableSiteCount = sites.length;
      siteInventoryLoaded = true;
      updateCreateButton();
    } catch (error) {
      if (requestID !== siteInventoryRequest) return;
      siteSelect.replaceChildren(new Option('Website list unavailable', ''));
      siteSelect.disabled = true;
      availableSiteCount = 0;
      updateCreateButton();
      if (siteStatus) siteStatus.textContent = `Could not load websites: ${error.message}. Refresh the page after site inventory is available.`;
    }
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
        refreshDatabaseReadiness();
      }
    };
    diagnostics.addEventListener('toggle', () => {
      if (diagnostics.open && !diagnosticsLoaded) renderDiagnostics();
    });
    diagnosticsRefresh.addEventListener('click', renderDiagnostics);
  }

  if (!form || !inventory || !status) return;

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
      const values = Object.fromEntries(new FormData(form));
      const created = await api.post('/api/databases', values);
      showCreatedCredentials(values, created);
      form.reset();
      resetPasswordControls(form.querySelector('input[name="password"]'));
      try {
        await load();
        status.textContent = 'Database created. Save the connection details shown below before leaving this page.';
      } catch (error) {
        status.textContent = `Database created and credentials are shown below, but the inventory could not be refreshed: ${error.message}`;
      }
    } catch (error) {
      status.textContent = error.message;
    } finally {
      updateCreateButton();
    }
  });

  const createPassword = form.querySelector('input[name="password"]');
  if (createPassword) addPasswordControls(createPassword);
  siteSelect?.addEventListener('change', updateCreateButton);
  window.addEventListener('stepanel:job-completed', (event) => {
    if (event.detail?.kind === 'site.create') loadSiteOptions(true);
  });

  load().catch((error) => {
    status.textContent = error.message;
  });
  refreshDatabaseReadiness();
  loadSiteOptions();
})();
