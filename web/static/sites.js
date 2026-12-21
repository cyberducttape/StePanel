(() => {
  'use strict';

  const grid = document.querySelector('#siteOverview');
  const gridStatus = document.querySelector('#siteOverviewStatus');
  const detail = document.querySelector('#siteDetail');
  if (!grid || !gridStatus || !detail) return;

  const isAdministrator = document.body.dataset.isAdministrator === 'true';
  const accountRole = document.body.dataset.accountRole || 'owner';
  // WordPress password resets follow the same rule as WordPress setup: the
  // customer saves the new password before it is sent, so a refresh or lost
  // response can never leave the only copy in this page. Each site's state is
  // shared by every rendered reset form so a re-rendered tab shows the
  // in-flight request or its outcome.
  const wordpressResetOperations = new Map();
  // Credential inputs are found by this attribute, not by their current
  // type: a revealed password is an input[type="text"].
  const CREDENTIAL_FIELD = 'data-credential-field';
  const clearCredentialFields = (root) => {
    root.querySelectorAll(`[${CREDENTIAL_FIELD}]`).forEach((input) => { input.value = ''; });
  };
  // A form is built before its tab is attached, so only a form that was in
  // the document and has left it counts as detached.
  const attachedResetForms = new WeakSet();
  const cleanupDetachedWordPressResetForms = () => {
    for (const [site, state] of wordpressResetOperations) {
      for (const [render, form] of state.forms) {
        if (form.isConnected) { attachedResetForms.add(form); continue; }
        if (!attachedResetForms.has(form)) continue;
        clearCredentialFields(form);
        state.forms.delete(render);
      }
      if (!state.forms.size && !state.inFlight) wordpressResetOperations.delete(site);
    }
  };
  new MutationObserver(cleanupDetachedWordPressResetForms).observe(detail, { childList: true, subtree: true });
  // Secondary protection only: the password was saved before submission, but
  // leaving mid-request hides whether WordPress accepted it.
  const wordpressResetInFlight = () => [...wordpressResetOperations.values()].some((operation) => operation.inFlight);
  window.addEventListener('beforeunload', (event) => {
    if (!wordpressResetInFlight()) return;
    event.preventDefault();
    event.returnValue = '';
  });
  document.addEventListener('click', (event) => {
    if (!wordpressResetInFlight()) return;
    const anchor = event.target.closest?.('a[href]');
    if (!anchor || !anchor.href || anchor.href === window.location.href) return;
    if (!window.confirm('A WordPress password change is still being applied. If you leave now, StePanel cannot show whether it finished. Leave anyway?')) event.preventDefault();
  }, true);
  const webserver = document.body.dataset.webserver || 'caddy';
  const publicIPv4 = document.body.dataset.publicIpv4 || '';
  const caddyCacheStatus = document.body.dataset.caddyCacheStatus || 'unknown';
  let currentActiveSiteCount = null;
  const roleScopes = {
    developer: new Set(['site:read', 'site:deploy', 'deploy:write', 'environment:read', 'environment:write', 'logs:read', 'backup:read', 'backup:create', 'database:read', 'redis:read', 'files:read', 'files:write']),
    viewer: new Set(['site:read', 'environment:read', 'backup:read', 'database:read', 'redis:read', 'logs:read', 'files:read']),
  };
  const can = (scope) => isAdministrator || accountRole === 'owner' || accountRole === 'manager' || (roleScopes[accountRole] || new Set()).has(scope);

  // ---------------------------------------------------------------------
  // Shared request helpers
  // ---------------------------------------------------------------------

  const api = window.StepanelAPI;
  const getJSON = (path) => api.get(path);
  // Mutations without a payload send an empty JSON object, as the handlers
  // expect a body.
  const postJSON = (path, body) => api.post(path, body ?? {});
  const putJSON = (path, body) => api.put(path, body ?? {});
  const patchJSON = (path, body) => api.patch(path, body ?? {});
  const deleteJSON = (path, body) => api.delete(path, body === undefined ? {} : { json: body });
  // Builds, deployments, dependency installs, and staging restores answer
  // with a durable job. Follow it to the end and return the operation's
  // result, or throw its error, so callers read like a synchronous request.
  // The job keeps running if this page is closed; Activity shows it.
  const runOperation = async (path, body, onQueued) => {
    const operation = await api.postOperation(path, body);
    const queued = operation.data;
    if (!queued || !queued.job_id) { await operation.clear(); return queued; }
    if (onQueued) onQueued(queued.job_id);
    const job = await window.StepanelJobs.wait(queued.job_id);
    await operation.clear();
    if (job.state === 'completed') return job.output || {};
    throw new Error(job.error || `The operation was ${job.state}.`);
  };

  // ---------------------------------------------------------------------
  // Small DOM helpers
  // ---------------------------------------------------------------------

  // Disables the clicked button for the duration of an async handler so a
  // slow request (or an impatient double-click) cannot fire the same
  // mutation twice. Re-enabling is skipped if the handler already replaced
  // or removed the button from the document.
  const withBusyClick = (node, onClick) => async (event) => {
    if (node.disabled) return;
    node.disabled = true;
    try {
      await onClick(event);
    } finally {
      if (node.isConnected) node.disabled = false;
    }
  };

  // Same guard for form submissions: disables the form's own submit button
  // rather than the form itself, so labels/inputs stay interactive.
  const withBusySubmit = (onSubmit) => async (event) => {
    const submitButton = event.currentTarget.querySelector('button[type="submit"]');
    if (submitButton && submitButton.disabled) { event.preventDefault(); return; }
    if (submitButton) submitButton.disabled = true;
    try {
      await onSubmit(event);
    } finally {
      if (submitButton && submitButton.isConnected) submitButton.disabled = false;
    }
  };

  const el = (tag, props = {}, children = []) => {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
      if (key === 'className') node.className = value;
      else if (key === 'dataset') Object.assign(node.dataset, value);
      else if (key === 'onClick' && typeof value === 'function') node.addEventListener('click', withBusyClick(node, value));
      else if (key === 'onSubmit' && typeof value === 'function') node.addEventListener('submit', withBusySubmit(value));
      else if (key.startsWith('on') && typeof value === 'function') node.addEventListener(key.slice(2).toLowerCase(), value);
      else if (value !== undefined && value !== null) node.setAttribute(key, value);
    }
    for (const child of [].concat(children)) {
      if (child === null || child === undefined) continue;
      node.append(child.nodeType ? child : document.createTextNode(String(child)));
    }
    return node;
  };

  const button = (text, onClick, props = {}) => el('button', { type: 'button', onClick, ...props }, text);

  const statusOutput = () => el('output', { role: 'status', 'aria-live': 'polite' });

  const errorState = (label, error) => el('p', { className: 'error-state', role: 'alert' }, `${label} unavailable: ${error?.message || 'request failed'}`);

  // A high-entropy password so a 20+ character requirement isn't something
  // the person has to type by hand. crypto.getRandomValues works without a
  // secure context, unlike crypto.subtle, so this has no HTTPS dependency.
  const generateSecret = (length = 28) => {
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-';
    const bytes = new Uint8Array(length);
    crypto.getRandomValues(bytes);
    return Array.from(bytes, (b) => alphabet[b % alphabet.length]).join('');
  };

  // Adds a "Generate" button next to a password field created by field(),
  // filling it with generateSecret() and switching it to plain text so the
  // person can see (and copy) what was generated.
  const withGenerateButton = (passwordFieldNode) => {
    const input = passwordFieldNode.querySelector('input');
    const copyButton = button('Copy', async () => {
      try {
        await navigator.clipboard.writeText(input.value);
        copyButton.textContent = 'Copied';
        window.setTimeout(() => { if (copyButton.isConnected) copyButton.textContent = 'Copy'; }, 1500);
      } catch (_) {
        copyButton.textContent = 'Select to copy';
        copyButton.title = 'Clipboard access is unavailable. Select the visible password and copy it manually.';
        window.setTimeout(() => {
          if (!copyButton.isConnected) return;
          copyButton.textContent = 'Copy';
          copyButton.title = '';
        }, 3000);
      }
    }, { className: 'quiet-action', dataset: { passwordCopy: 'true' }, disabled: true });
    input.addEventListener('input', () => { copyButton.disabled = !input.value; });
    passwordFieldNode.append(button('Generate', () => {
      input.value = generateSecret();
      input.type = 'text';
      input.dispatchEvent(new Event('input', { bubbles: true }));
    }, { className: 'quiet-action' }));
    passwordFieldNode.append(copyButton);
    return passwordFieldNode;
  };

  // A labeled field: replaces placeholder-only inputs so the field's purpose
  // stays visible once the user has typed a value.
  const field = ({ label, tag = 'input', name, type = 'text', value = '', placeholder = '', hint = '', required = false, pattern, min, max, minlength, maxlength, title, options, checked, rows, autocomplete }) => {
    const wrap = el('div', { className: tag === 'checkbox-field' ? 'field field-check' : 'field' });
    const id = `field-${name}-${Math.random().toString(36).slice(2, 8)}`;
    let input;
    if (tag === 'select') {
      input = el('select', { id, name });
      for (const option of options || []) {
        input.append(el('option', { value: option.value }, option.label));
      }
      if (value) input.value = value;
    } else if (tag === 'textarea') {
      input = el('textarea', { id, name, placeholder, required: required || undefined, rows: rows || 6 }, value);
    } else if (tag === 'checkbox-field') {
      input = el('input', { id, name, type: 'checkbox', checked: checked || undefined });
      wrap.append(input, el('label', { for: id }, label));
      if (hint) wrap.append(el('small', { className: 'hint' }, hint));
      return wrap;
    } else {
      input = el('input', {
        id, name, type, value, placeholder, autocomplete,
        required: required || undefined,
        pattern, min, max, minlength, maxlength, title,
      });
    }
    wrap.append(el('label', { for: id }, label));
    wrap.append(input);
    if (hint) wrap.append(el('small', { className: 'hint' }, hint));
    return wrap;
  };

  const badge = (text, kind = 'off') => el('span', { className: `badge badge-${kind}` }, [el('i', { 'aria-hidden': 'true' }), text]);

  const plural = window.StepanelUI.plural;

  const formatAge = (value) => {
    if (!value) return 'Never';
    const age = Math.max(0, Date.now() - new Date(value).getTime());
    const minutes = Math.floor(age / 60000);
    if (minutes < 1) return 'Just now';
    if (minutes < 60) return `${minutes}m ago`;
    const hours = Math.floor(minutes / 60);
    if (hours < 48) return `${hours}h ago`;
    return `${Math.floor(hours / 24)}d ago`;
  };

  const formatBytes = (value) => {
    if (!value) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let size = value, unit = 0;
    while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit += 1; }
    return `${size.toFixed(unit === 0 ? 0 : 1)} ${units[unit]}`;
  };

  // Shared typed-confirmation dialog for destructive actions (web/static/ui.js).
  const confirmDangerous = window.StepanelUI.confirmDangerous;

  // ---------------------------------------------------------------------
  // Site workspace: tabbed detail view
  // ---------------------------------------------------------------------

  const TABS = [
    { id: 'overview', label: 'Overview', render: renderOverviewTab },
    { id: 'journey', label: 'Guided workflow', render: renderLifecycleTab },
    { id: 'domains', label: 'Domains', render: renderDomainsTab },
    { id: 'runtime', label: 'Runtime', render: renderRuntimeTab },
    { id: 'deployments', label: 'Deployments', render: renderDeploymentsTab },
    { id: 'databases', label: 'Databases', render: renderDatabasesTab },
    { id: 'backups', label: 'Backups', render: renderBackupsTab },
    { id: 'logs', label: 'Logs', render: renderLogsTab },
    { id: 'workers', label: 'Workers', render: renderWorkersTab },
    { id: 'tasks', label: 'Tasks', render: renderTasksTab },
    { id: 'security', label: 'Security', render: renderSecurityTab },
    { id: 'settings', label: 'Settings', render: renderSettingsTab },
  ];

  function websiteCacheControls(site, routes, ctx) {
    if (webserver !== 'caddy' || caddyCacheStatus !== 'enabled') return null;
    const status = el('p', { role: 'status', 'aria-live': 'polite' }, 'Clear cached files if visitors still see an older version after you update it.');
    return el('section', { className: 'import-note lifecycle-customer-help' }, [
      el('strong', {}, 'Website file cache'),
      el('p', {}, 'This clears cached images, stylesheets, scripts, and fonts for this website’s connected domains. Other websites are not affected.'),
      ctx.can('site:deploy') && routes.length
        ? ctx.button('Clear this website’s cache', async () => {
          status.textContent = 'Clearing this website’s cache…';
          try {
            await ctx.postJSON('/api/sites/cache/clear', { site });
            status.textContent = 'The cache for this website was cleared.';
          } catch (error) {
            status.textContent = error.message || 'The website cache could not be cleared.';
          }
        })
        : el('p', {}, ctx.can('site:deploy') ? 'Connect a domain before clearing the website cache.' : 'Ask your account owner or hosting provider to clear the website cache.'),
      status,
    ]);
  }

  // The open workspace's site/tab is reflected in the URL hash so a refresh,
  // a bookmark, or the browser back/forward buttons behave the way they do
  // for any other page instead of always dropping back to the site grid.
  const workspaceHash = (site, tab) => `#site=${encodeURIComponent(site)}&tab=${encodeURIComponent(tab)}`;

  const parseWorkspaceHash = () => {
    if (!location.hash.startsWith('#site=')) return null;
    const params = new URLSearchParams(location.hash.slice(1));
    const site = params.get('site');
    if (!site) return null;
    return { site, tab: params.get('tab') || TABS[0].id };
  };

  function openWorkspace(site, initialTabId, { pushHistory = true } = {}) {
    detail.hidden = false;
    detail.replaceChildren();

    const heading = el('h3', {}, `${site} workspace`);
    const closeButton = button('Close', () => {
      detail.hidden = true;
      detail.replaceChildren();
      history.pushState(null, '', location.pathname + location.search);
    }, { className: 'quiet-action' });
    const headingRow = el('div', { className: 'section-heading' }, [heading, closeButton]);

    // Keep the everyday workflow visible together: operators and customers
    // routinely inspect databases alongside domains and recovery points.
    // Specialist controls remain available under Advanced administration.
    const primaryTabIDs = new Set(['overview', 'journey', 'domains', 'databases', 'backups']);
    const primaryTabs = TABS.filter((tab) => primaryTabIDs.has(tab.id));
    const advancedTabs = TABS.filter((tab) => !primaryTabIDs.has(tab.id));
    const tablist = el('div', { className: 'workspace-tablist', role: 'tablist', 'aria-label': isAdministrator ? `${site} sections` : `${site} everyday sections` });
    const advancedTablist = advancedTabs.length
      ? el('div', { className: 'workspace-tablist', role: 'tablist', 'aria-label': `${site} advanced sections` })
      : null;
    const advancedDetails = advancedTabs.length
      ? el('details', { className: 'workspace-advanced' }, [
        el('summary', {}, `Advanced administration · ${advancedTabs.length} tools`),
        advancedTablist,
      ])
      : null;
    const panel = el('div', { className: 'workspace-tabpanel', role: 'tabpanel', tabindex: '0' });
    const tabButtons = Array(TABS.length);
    const startIndex = Math.max(0, TABS.findIndex((tab) => tab.id === initialTabId));
    let requestToken = 0;
    let activeIndex = -1;
    const formDrafts = new Map();
    const formBaselines = new Map();
    const captureFormValues = (root) => {
      let sensitiveValuePresent = false;
      const forms = [...root.querySelectorAll('form')].map((form) => [...form.elements].flatMap((control, index) => {
        const type = String(control.type || '').toLowerCase();
        if (['button', 'submit', 'reset', 'image', 'hidden'].includes(type) || control.disabled) return [];
        const key = String(control.name || control.id || index);
        if (type === 'file' || type === 'password' || /password|secret|token|credential|private[_-]?key|api[_-]?key/i.test(key)) {
          if (type === 'file' ? Boolean(control.files?.length) : Boolean(control.value)) sensitiveValuePresent = true;
          return [];
        }
        let value;
        if (type === 'checkbox' || type === 'radio') value = control.checked;
        else if (control instanceof HTMLSelectElement && control.multiple) value = [...control.selectedOptions].map((option) => option.value);
        else value = control.value;
        return [{ index, key, type, value }];
      }));
      return { forms, sensitiveValuePresent };
    };
    const restoreFormValues = (root, draft) => {
      const forms = [...root.querySelectorAll('form')];
      if (forms.length !== draft.forms.length) return false;
      const assignments = [];
      for (const [formIndex, values] of draft.forms.entries()) {
        const controls = [...forms[formIndex].elements];
        for (const saved of values) {
          const control = controls[saved.index];
          const key = control && String(control.name || control.id || saved.index);
          if (!control || key !== saved.key || String(control.type || '').toLowerCase() !== saved.type) return false;
          assignments.push({ control, saved });
        }
      }
      assignments.forEach(({ control, saved }) => {
        if (saved.type === 'checkbox' || saved.type === 'radio') control.checked = saved.value;
        else if (control instanceof HTMLSelectElement && control.multiple) {
          const selected = new Set(saved.value);
          [...control.options].forEach((option) => { option.selected = selected.has(option.value); });
        } else control.value = saved.value;
      });
      return true;
    };

    const activate = async (index) => {
      if (activeIndex >= 0) {
        const previousID = TABS[activeIndex].id;
        const baseline = formBaselines.get(previousID);
        if (baseline) {
          const current = captureFormValues(panel);
          if (current.forms.length) {
            const changed = JSON.stringify(current.forms) !== JSON.stringify(baseline.forms);
            if (current.sensitiveValuePresent && !window.confirm('This section has a password, token, or selected file. StePanel will not retain those sensitive values when you leave. Continue?')) {
              tabButtons[activeIndex]?.focus();
              return false;
            }
            if (changed || current.sensitiveValuePresent) {
              formDrafts.set(previousID, { forms: current.forms, sensitiveValuePresent: current.sensitiveValuePresent });
            } else formDrafts.delete(previousID);
          }
        }
      }
      tabButtons.forEach((tabButton, i) => {
        const selected = i === index;
        tabButton.setAttribute('aria-selected', String(selected));
        tabButton.tabIndex = selected ? 0 : -1;
      });
      activeIndex = index;
      if (advancedDetails && advancedTabs.some((tab) => tab.id === TABS[index].id)) advancedDetails.open = true;
      panel.setAttribute('aria-labelledby', `tab-${TABS[index].id}`);
      history.replaceState({ site, tab: TABS[index].id }, '', workspaceHash(site, TABS[index].id));
      const token = ++requestToken;
      panel.replaceChildren(el('p', { className: 'import-note' }, 'Loading…'));
      const renderPanel = document.createElement('div');
      try {
        await TABS[index].render(site, renderPanel, { isAdministrator, accountRole, can, webserver, getJSON, postJSON, runOperation, putJSON, patchJSON, deleteJSON, field, button, badge, formatAge, formatBytes, el, confirmDangerous, statusOutput });
        if (token !== requestToken) return;
        const tabID = TABS[index].id;
        const baseline = captureFormValues(renderPanel);
        formBaselines.set(tabID, baseline);
        panel.replaceChildren(...renderPanel.childNodes);
        const draft = formDrafts.get(tabID);
        if (draft) {
          const restored = restoreFormValues(panel, draft);
          if (restored) {
            const afterRestore = captureFormValues(panel);
            const stillChanged = JSON.stringify(afterRestore.forms) !== JSON.stringify(baseline.forms);
            if (stillChanged || draft.sensitiveValuePresent) {
              const reminder = 'Form entries from this browser session were restored. Review them and verify the current site state before applying. Passwords, tokens, and selected files must be entered again.';
              panel.prepend(el('p', { className: 'import-note', role: 'status' }, reminder));
            }
            formDrafts.delete(tabID);
          } else {
            panel.prepend(el('p', { className: 'import-note', role: 'status' }, 'This section changed while it was away, so its previous form values could not be restored. Review the current fields before continuing.'));
          }
        }
      } catch (error) {
        if (token === requestToken) panel.replaceChildren(el('p', { className: 'import-note' }, error.message));
      }
    };

    const buildTabGroup = (tabs, targetList) => {
      tabs.forEach((tab, groupIndex) => {
        const index = TABS.indexOf(tab);
        const tabButton = el('button', {
          type: 'button',
          role: 'tab',
          className: 'workspace-tab',
          id: `tab-${tab.id}`,
          'aria-selected': String(index === startIndex),
          'aria-controls': 'workspace-panel',
          tabindex: index === startIndex ? '0' : '-1',
          onClick: () => activate(index),
          onKeydown: (event) => {
            let target = null;
            if (event.key === 'ArrowRight') target = (groupIndex + 1) % tabs.length;
            else if (event.key === 'ArrowLeft') target = (groupIndex - 1 + tabs.length) % tabs.length;
            else if (event.key === 'Home') target = 0;
            else if (event.key === 'End') target = tabs.length - 1;
            if (target === null) return;
            event.preventDefault();
            const targetIndex = TABS.indexOf(tabs[target]);
            tabButtons[targetIndex].focus();
            activate(targetIndex);
          },
        }, tab.label);
        tabButtons[index] = tabButton;
        targetList.append(tabButton);
      });
    };
    buildTabGroup(primaryTabs, tablist);
    if (advancedTablist) buildTabGroup(advancedTabs, advancedTablist);
    panel.id = 'workspace-panel';

    detail.append(headingRow, tablist);
    if (advancedDetails) detail.append(advancedDetails);
    detail.append(panel);
    if (pushHistory) {
      history.pushState({ site, tab: TABS[startIndex].id }, '', workspaceHash(site, TABS[startIndex].id));
    }
    activate(startIndex);
    detail.scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  window.addEventListener('popstate', (event) => {
    if (event.state && event.state.site) {
      openWorkspace(event.state.site, event.state.tab, { pushHistory: false });
    } else if (!detail.hidden && !parseWorkspaceHash()) {
      detail.hidden = true;
      detail.replaceChildren();
    }
  });
  // A followed #site=NAME&tab=TAB link (the customer panel links straight
  // to a site's tab) opens that workspace.
  window.addEventListener('hashchange', () => {
    const target = parseWorkspaceHash();
    if (target) openWorkspace(target.site, target.tab, { pushHistory: false });
  });

  // A site lifecycle guide that brings the existing migration, deployment,
  // diagnostics, TLS, recovery, staging, and termination workflows together.
  // Every status is based on a named API observation; unavailable evidence is
  // rendered as unknown instead of being treated as a successful check.
  // renderWordPressReadiness fills container with the WordPress website
// checklist for one connected domain. Each row reports only what the server
// established; a configured website is not presented as publicly reachable
// until a browser confirmation is current. A failed diagnostic request is
// reported as such, never as a DNS or certificate problem.
// loadWordPressDatabase reads the WordPress database check from the site
// diagnostics; refresh asks the server for a new check rather than its
// briefly cached one. An unavailable result is "not verified" (null).
async function loadWordPressDatabase(ctx, site, refresh) {
  try {
    const diagnostics = await ctx.getJSON(`/api/sites/diagnostics/${encodeURIComponent(site)}${refresh ? '?refresh=database' : ''}`);
    return diagnostics.application_database_connectivity || null;
  } catch (_) {
    return null;
  }
}

async function renderWordPressReadiness(container, { site, ctx, domain, adminURL, appDatabase }) {
  // Retrying re-checks everything the verdict depends on: the WordPress
  // database as well as the domain connection.
  const retry = async () => {
    container.replaceChildren(el('p', { className: 'import-note', role: 'status' }, 'Checking WordPress and the domain connection…'));
    const refreshedDatabase = await loadWordPressDatabase(ctx, site, true);
    renderWordPressReadiness(container, { site, ctx, domain, adminURL, appDatabase: refreshedDatabase });
  };
  let connection;
  try {
    connection = await ctx.getJSON(`/api/sites/domain-connection/${encodeURIComponent(site)}?domain=${encodeURIComponent(domain)}`);
  } catch (_) {
    container.replaceChildren(el('div', { className: 'import-note wordpress-admin-guidance wordpress-check-failed', role: 'status' }, [
      el('p', {}, 'StePanel could not complete the domain connection check. Retry the check before changing your DNS or HTTPS configuration.'),
      button('Retry the check', retry, { className: 'quiet-action' }),
    ]));
    return;
  }
  const readiness = connection.readiness || {};
  const proxied = (connection.network_mode || 'direct') !== 'direct';
  const routePublished = readiness.route_state === 'applied';
  const row = (state, label, detail) => el('li', { className: `wordpress-readiness-item is-${state}` }, [
    el('span', { className: 'wordpress-readiness-marker', 'aria-hidden': 'true' }, state === 'done' ? '✓' : state === 'problem' ? '!' : '–'),
    el('span', {}, [el('strong', {}, label), detail ? el('small', {}, detail) : null]),
  ]);
  // Three separate verdicts: application health (the WordPress database),
  // server configuration (route, DNS, certificate) and public access (a
  // browser confirmation). Only all three together are reported as ready.
  const databaseState = appDatabase && appDatabase.status === 'connected' ? 'connected'
    : appDatabase && appDatabase.status === 'failed' ? 'failed' : 'unverified';
  const rows = [row('done', 'WordPress installation complete')];
  if (databaseState === 'connected') rows.push(row('done', 'Database connected'));
  else if (databaseState === 'failed') rows.push(row('problem', 'Database connection failed', appDatabase.detail || 'WordPress could not connect to its database.'));
  else rows.push(row('unknown', 'Database connection not verified', (appDatabase && appDatabase.detail) || 'StePanel could not check WordPress’s database connection.'));
  rows.push(routePublished
    ? row('done', 'Web server route published')
    : row('problem', 'Web server route not published', `StePanel has not finished publishing the web-server route for ${domain} (state: ${readiness.route_state || 'unknown'}).`));
  if (readiness.dns === 'ready') rows.push(row('done', 'DNS configuration verified'));
  else if (readiness.dns === 'unverified') rows.push(row('unknown', 'IPv4 verified; IPv6 not verified', 'The IPv4 address points to this server. StePanel has no expected IPv6 address to compare the AAAA record with. Your browser test confirms that the website is reachable from your current network; IPv6 connectivity has not been independently verified.'));
  else if (readiness.dns_problem === 'resolver_failure') rows.push(row('unknown', 'DNS could not be checked', 'This server’s DNS resolver did not answer. This does not mean your DNS records are wrong; retry the check in a few minutes before changing DNS.'));
  else if (readiness.dns_problem === 'no_records') rows.push(row('problem', 'No usable DNS address records', 'No usable A or AAAA records were returned for this domain. Check your DNS configuration: the domain needs an A record (or AAAA record) pointing to this server.'));
  else if (readiness.dns === 'failed') rows.push(row('problem', 'DNS does not point to this server', 'Check the A and AAAA records with your hosting provider before changing DNS.'));
  else rows.push(row('unknown', proxied ? 'DNS managed by your proxy or load balancer' : 'DNS not verified', proxied
    ? 'This server cannot compare your provider’s addresses with its own.'
    : 'StePanel could not confirm the A and AAAA records for this domain.'));
  if (proxied) {
    // Whether the origin certificate matters depends on how the proxy
    // connects; the server decides (readiness.origin_problem).
    const origin = readiness.origin_certificate;
    const transport = readiness.origin_transport;
    if (origin === 'valid' || origin === 'expiring') rows.push(row('done', 'Origin HTTPS certificate ready'));
    else if (readiness.origin_problem === 'certificate_rejected') rows.push(row('problem', 'Origin HTTPS certificate rejected', 'Your proxy verifies this server’s certificate, and the certificate is missing, expired, or does not cover this domain. Fix the certificate, or change how the proxy connects.'));
    else if (readiness.origin_problem === 'transport_unknown') rows.push(row('problem', 'Origin HTTPS certificate needs attention', 'The certificate on this server has a problem. Whether visitors are affected depends on how your proxy connects. Choose the proxy’s connection type under Domains, then check again.'));
    else if (origin && origin !== 'unknown' && transport === 'http') rows.push(row('done', 'Proxy connects over HTTP', 'The origin certificate is not used, so its problem does not affect visitors. Connecting over HTTPS with certificate verification is more secure.'));
    else if (origin && origin !== 'unknown' && transport === 'https') rows.push(row('done', 'Proxy connects over HTTPS without verifying the certificate', 'The origin certificate has a problem, but your proxy does not verify it. Verifying the certificate is more secure.'));
  } else if (readiness.certificate === 'ready') rows.push(row('done', 'Local HTTPS certificate ready'));
  else if (readiness.certificate === 'failed') rows.push(row('problem', 'Local HTTPS certificate needs attention', 'The certificate on this server is missing, expired, or does not cover this domain.'));
  else if (readiness.certificate === 'uninspected') rows.push(row('unknown', 'Local HTTPS certificate managed by the web server', 'StePanel does not read this certificate; your browser test confirms it.'));
  else rows.push(row('problem', 'Local HTTPS certificate could not be checked', 'Retry the check, or ask your hosting provider to review the certificate.'));
  // A browser confirmation is historical: it says visitors could open the
  // website then, not that they can now (readiness.availability).
  const confirmedAt = connection.visitor_access_verified_at ? new Date(connection.visitor_access_verified_at).toLocaleString() : '';
  rows.push(readiness.visitor_access === 'confirmed'
    ? row('done', 'HTTPS access confirmed from a browser', `Confirmed${confirmedAt ? ` on ${confirmedAt}` : ''}. StePanel does not monitor public availability continuously.`)
    : row('unknown', 'HTTPS access not yet confirmed from a browser'));

  const testLink = el('a', { href: workspaceHash(site, 'domains'), className: 'quiet-action' }, 'Test website connection');
  let summary;
  let actions;
  const tryAdmin = (label) => el('a', { className: 'quiet-action', href: adminURL.href, target: '_blank', rel: 'noopener noreferrer' }, label);
  if (databaseState === 'failed') {
    // A working domain does not make a working WordPress: repair comes first.
    summary = 'WordPress cannot connect to its database, so visitors will see a database error even if the domain and HTTPS work. Check the database credentials in wp-config.php and that the database server is running, then retry the check.';
    actions = [
      el('a', { className: 'primary-action', href: workspaceHash(site, 'databases') }, 'Review the database'),
      button('Retry the check', retry, { className: 'quiet-action' }),
    ];
  } else if (readiness.ready === true && databaseState === 'connected') {
    summary = 'Your website is configured, and a browser confirmed that visitors could open it over HTTPS. That confirmation is not live monitoring: if visitors report problems, check the domain again.';
    actions = [el('a', { className: 'primary-action', href: adminURL.href, target: '_blank', rel: 'noopener noreferrer' }, 'Open WordPress Admin')];
  } else if (readiness.ready === true) {
    summary = 'Your domain is configured and a browser confirmed that visitors could open it over HTTPS, but StePanel could not verify WordPress’s database connection. Open your website to check that WordPress loads.';
    actions = [tryAdmin('Try WordPress Admin'), button('Retry the check', retry, { className: 'quiet-action' })];
  } else if (readiness.configured === true) {
    summary = databaseState === 'connected'
      ? 'Your website is configured. Open your website from your browser to confirm that visitors can access it.'
      : 'Your domain is configured, but StePanel could not verify WordPress’s database connection. Open your website from your browser to confirm that visitors can access it.';
    actions = [testLink, tryAdmin('Try WordPress Admin')];
  } else {
    summary = 'Your website is not fully configured yet. Fix the items marked above before opening WordPress Admin.';
    actions = [el('a', { href: workspaceHash(site, 'domains'), className: 'quiet-action' }, 'Review DNS and TLS')];
  }
  container.replaceChildren(
    el('h4', {}, 'Your WordPress website'),
    el('ul', { className: 'wordpress-readiness-list' }, rows),
    el('p', { className: 'wordpress-readiness-summary', role: 'status' }, summary),
    el('div', { className: 'workspace-panel-actions' }, actions),
  );
}

function wordpressPasswordResetForm(site, ctx) {
    const adminUsername = field({ label: 'WordPress administrator username', name: 'wordpress-reset-username', required: true, pattern: '[A-Za-z0-9_.-]{1,60}', title: 'Enter the WordPress username (letters, numbers, dots, underscores, or dashes).', autocomplete: 'username', hint: 'Enter the administrator username used to sign in to WordPress.' });
    const newPassword = withGenerateButton(field({ label: 'New WordPress password', name: 'wordpress-reset-password', type: 'password', minlength: 20, maxlength: 72, pattern: '[A-Za-z0-9!@#%^*_=+.,:\\-]{20,72}', title: 'Use 20–72 supported characters.', required: true, autocomplete: 'new-password', hint: 'Use 20–72 characters. Generate a strong password and save it in your password manager before resetting. StePanel does not retain a readable copy.' }));
    const passwordInput = newPassword.querySelector('input');
    passwordInput.setAttribute(CREDENTIAL_FIELD, '');
    const passwordSaved = field({ tag: 'checkbox-field', label: 'I saved this password in my password manager. If I refresh or lose connection, I can still sign in.', name: 'wordpress-reset-saved-confirmation' });
    const savedInput = passwordSaved.querySelector('input');
    savedInput.required = true;
    // A changed password is a different credential; confirm saving it again.
    passwordInput.addEventListener('input', () => { savedInput.checked = false; });
    const resetOutput = statusOutput();
    let resetState = wordpressResetOperations.get(site);
    if (!resetState) {
      resetState = { inFlight: null, outcome: null, forms: new Map() };
      wordpressResetOperations.set(site, resetState);
    }
    const updateAll = () => {
      resetState.forms.forEach((_form, update) => update());
      if (!resetState.forms.has(renderResetState)) renderResetState();
    };
    const form = el('form', { className: 'import-form wordpress-password-reset', onSubmit: async (event) => {
      event.preventDefault();
      if (resetState.inFlight) return;
      const username = adminUsername.querySelector('input').value.trim();
      const password = passwordInput.value;
      if (!form.reportValidity()) return;
      if (!savedInput.checked) {
        resetOutput.textContent = 'Save this password in your password manager, then confirm below before resetting.';
        savedInput.focus();
        return;
      }
      resetState.inFlight = { username };
      resetState.outcome = null;
      // The customer already holds the password; drop the page's copy now.
      passwordInput.value = '';
      savedInput.checked = false;
      updateAll();
      try {
        await ctx.postJSON(`/api/wordpress/${encodeURIComponent(site)}`, { action: 'reset_admin_password', username, password });
        resetState.outcome = { kind: 'success', username };
      } catch (error) {
        // A 4xx answer is WordPress or StePanel refusing the change. Anything
        // else (lost connection, timeout, gateway or server error) may have
        // arrived after the password was already changed.
        const confirmedFailure = error?.status >= 400 && error.status < 500;
        resetState.outcome = { kind: confirmedFailure ? 'failed' : 'uncertain', username, message: error?.message || 'request failed' };
      } finally {
        resetState.inFlight = null;
        updateAll();
      }
    } }, []);

    const editControls = [
      el('h3', {}, 'Forgot your WordPress password?'),
      el('p', { className: 'import-note' }, 'Create a new password for a WordPress administrator. StePanel applies it to this website only and never emails or stores it. Save the password in your password manager before you reset it.'),
      adminUsername, newPassword, passwordSaved,
      el('button', { type: 'submit', className: 'primary-action' }, 'Reset WordPress password'), resetOutput,
    ];
    const outcomeMessage = (outcome) => {
      if (!outcome) return '';
      if (outcome.kind === 'success') return `The WordPress password for ${outcome.username} was changed. Sign in with the password you saved.`;
      if (outcome.kind === 'failed') return `The WordPress password was not changed: ${outcome.message} Your previous password still works.`;
      return `StePanel could not confirm whether the password for ${outcome.username} changed (${outcome.message}). It may already be active: try signing in with the password you saved. If that does not work, your previous password still applies; reset it again.`;
    };
    const renderResetState = () => {
      form.replaceChildren();
      if (resetState.inFlight) {
        form.append(el('h3', {}, 'Updating WordPress password'), el('p', { role: 'status', 'aria-live': 'polite' }, 'A password update is already in progress for this website. Keep this page open until it finishes. You saved the new password before it was sent.'));
        return;
      }
      form.append(...editControls);
      // Keep the username of the last attempt so "reset it again" after an
      // uncertain outcome does not require retyping it.
      const usernameInput = adminUsername.querySelector('input');
      if (!usernameInput.value && resetState.outcome?.username) usernameInput.value = resetState.outcome.username;
      resetOutput.className = resetState.outcome?.kind === 'success' ? '' : resetState.outcome ? 'error-state' : '';
      resetOutput.textContent = outcomeMessage(resetState.outcome);
    };
    resetState.forms.set(renderResetState, form);
    renderResetState();
    return form;
  }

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

  // ---------------------------------------------------------------------
  // Domains tab
  // ---------------------------------------------------------------------

  function vhostConfigName(site, domain) {
    const extension = webserver === 'caddy' ? '.caddy' : '.conf';
    return `site-${site}-${domain.toLowerCase().replace(/\./g, '_')}${extension}`;
  }

  async function renderDomainsTab(site, panel, ctx) {
    const overview = await ctx.getJSON(`/api/sites/overview/${encodeURIComponent(site)}`);
    const routes = overview.routes || [];
    const output = ctx.statusOutput();

    const previewAndConnect = async (domain) => {
      const preview = await ctx.postJSON('/api/sites/deploy', { site, domain });
      const operatorReview = ctx.isAdministrator;
      const confirmed = await ctx.confirmDangerous({
        title: `Review domain change for ${domain}`,
        message: operatorReview
          ? 'This writes a virtual-host configuration and reloads the web server. DNS is not changed by StePanel.'
          : 'This connects the domain to your website. StePanel does not change DNS settings, website files, databases, or email.',
        facts: operatorReview ? [
          ['Site', site],
          ['Domain', domain],
          ['Vhost file', preview.proposed.vhost_path],
          ['Effects', preview.effects.join(' ')],
          ['Recovery', preview.recovery_plan.join(' ')],
          ['Preview expires', new Date(preview.expires_at).toLocaleString()],
        ] : [
          ['Website', site],
          ['Domain to connect', domain],
          ['DNS changes', 'You will make these separately with your domain provider'],
        ],
        plan: operatorReview ? preview : null,
        confirmText: domain,
        typedConfirmation: operatorReview,
        actionLabel: operatorReview ? 'Apply domain change' : 'Connect domain',
      });
      if (!confirmed) return false;
      const result = await ctx.postJSON('/api/sites/deploy', { site, domain, preview_token: preview.preview_token });
      output.textContent = `Domain route reached ${result.verification?.desired_state || 'unverified'} state. ${(result.verification?.checks || []).join('; ') || 'No verification evidence returned.'} ${result.recovery_snapshot ? `Recovery snapshot: ${result.recovery_snapshot}.` : ''} Verify public DNS and HTTPS separately.`;
      return result;
    };

    const list = el('ul', { className: 'resource-list' }, routes.length ? routes.map((route) => el('li', { className: 'resource-list-item' }, [
      el('div', { className: 'item-meta' }, [el('strong', {}, route.domain), el('small', {}, 'Connected to this website')]),
      renderDomainConnectionCheck(site, route.domain, ctx),
      ctx.can('site:deploy') ? el('div', { className: 'item-actions' }, [ctx.button('Remove', async () => {
        try {
          const name = vhostConfigName(site, route.domain);
          const preview = await ctx.postJSON('/api/sites/route-delete-preview', { name });
          const operatorReview = ctx.isAdministrator;
          const confirmed = await ctx.confirmDangerous({
            title: `Review removal of ${route.domain}`,
            message: operatorReview
              ? 'The route will stop serving this domain and the web server will reload. DNS, site files, databases, and mail are not changed.'
              : 'This disconnects the domain from your website. Your website files, databases, email, and DNS records will not be deleted or changed. Visitors may no longer reach your website using this domain.',
            facts: operatorReview ? [
              ['Domain', route.domain], ['Site', site],
              ['Vhost file', preview.proposed.vhost_path],
              ['Effects', preview.effects.join(' ')],
              ['Recovery', preview.recovery_plan.join(' ')],
              ['Preview expires', new Date(preview.expires_at).toLocaleString()],
            ] : [
              ['Website', site],
              ['Domain to disconnect', route.domain],
              ['DNS records', 'Not changed'],
            ],
            plan: operatorReview ? preview : null,
            confirmText: route.domain,
            actionLabel: operatorReview ? 'Remove domain route' : 'Disconnect domain',
          });
          if (!confirmed) return;
          const result = await ctx.deleteJSON(`/api/sites/${encodeURIComponent(name)}`, { preview_token: preview.preview_token });
          output.textContent = `${route.domain} reached ${result.verification?.desired_state || 'unverified'} state. ${(result.verification?.checks || []).join('; ')}${result.recovery_snapshot ? ` Recovery snapshot: ${result.recovery_snapshot}` : ''}`;
          renderDomainsTab(site, panel, ctx);
        } catch (error) { output.textContent = error.message; }
      }, { className: 'danger' })]) : null,
    ])) : [el('li', { className: 'empty-state' }, 'No domains connected yet.')]);

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, ctx.isAdministrator
        ? 'Add a domain to this website. StePanel updates its web server route; the domain provider manages where visitors are sent.'
        : 'Connect a domain to this website. First prove you control it, then point it to your hosting account. StePanel will show you what to ask your domain provider to change.'),
      list,
    );

    if (ctx.isAdministrator) {
      const domainInput = field({ label: 'Domain', name: 'domain', placeholder: 'www.example.com', required: true });
      panel.append(el('form', {
        className: 'import-form', onSubmit: async (event) => {
          event.preventDefault();
          const domain = domainInput.querySelector('input').value.trim();
          output.textContent = 'Adding domain route…';
          try {
            const result = await previewAndConnect(domain);
            if (!result) { output.textContent = 'Domain change cancelled.'; return; }
            output.textContent = `Route added.${result.recovery_snapshot ? ` Recovery snapshot: ${result.recovery_snapshot}` : ''}`;
            renderDomainsTab(site, panel, ctx);
          } catch (error) { output.textContent = error.message; }
        },
      }, [domainInput, el('button', { type: 'submit', className: 'primary-action' }, 'Add domain'), output]));
      return;
    }

    if (!ctx.can('site:deploy')) {
      panel.append(el('p', { className: 'import-note' }, 'Your role can review domains but cannot change routes. Ask a tenant owner or manager to make this change.'));
      return;
    }

    // Customers must prove domain ownership with a DNS TXT record before a
    // route can activate, matching the server-side enforcement in siteDeploy.
    let claim = null;
    const claimOutput = el('div', {});
    const domainInput = field({ label: 'Domain', name: 'domain', placeholder: 'www.example.com', required: true, hint: "Enter the domain you want to connect. You’ll add a TXT record in the DNS settings where this domain’s nameservers are managed." });
    const claimButton = el('button', { type: 'submit', className: 'primary-action' }, 'Start domain verification');
    const claimForm = el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        const domain = domainInput.querySelector('input').value.trim();
        output.textContent = 'Requesting a verification token…';
        try {
          claim = await ctx.postJSON('/api/sites/domains/claim', { site, domain });
          const zone = String(claim.domain || domain).trim().toLowerCase().replace(/\.$/, '');
          const fullTXTName = String(claim.txt_name || `_stepanel.${zone}`).trim().toLowerCase().replace(/\.$/, '');
          const zoneSuffix = `.${zone}`;
          const hostLabel = fullTXTName.endsWith(zoneSuffix)
            ? fullTXTName.slice(0, -zoneSuffix.length)
            : fullTXTName;
          const copyDNSValue = async (value, label) => {
            try {
              await navigator.clipboard.writeText(value);
              output.textContent = `${label} copied.`;
            } catch (_) {
              output.textContent = `Clipboard access is unavailable. Select and copy the ${label.toLowerCase()}.`;
            }
          };
          claimOutput.replaceChildren(
            el('p', {}, 'At the company that manages this domain’s DNS (often your domain registrar), add the TXT record below. Keep your existing website and email records. If the DNS form asks for Host or Name, use the host label; if it asks for the full record name, use the full DNS name.'),
            el('dl', { className: 'site-domain-proof-record' }, [
              el('dt', {}, 'Type'), el('dd', {}, el('code', {}, 'TXT')),
              el('dt', {}, 'Host / name'), el('dd', {}, [el('code', {}, hostLabel), ctx.button('Copy host name', () => copyDNSValue(hostLabel, 'Host name'))]),
              el('dt', {}, 'Full DNS name'), el('dd', {}, [el('code', {}, fullTXTName), ctx.button('Copy full name', () => copyDNSValue(fullTXTName, 'Full DNS name'))]),
              el('dt', {}, 'Value'), el('dd', {}, [el('code', {}, claim.txt_value), ctx.button('Copy TXT value', () => copyDNSValue(claim.txt_value, 'TXT value'))]),
            ]),
            el('button', {
              type: 'button', className: 'primary-action', onClick: async () => {
                output.textContent = 'Checking for the TXT record… DNS updates can take a little while to appear.';
                try {
                  await ctx.postJSON('/api/sites/domains/verify', { site, domain: claim.domain });
                  const result = await previewAndConnect(claim.domain);
                  if (!result) { output.textContent = 'Domain route change cancelled.'; return; }
                  const activePanel = panel.isConnected ? panel : document.getElementById('workspace-panel');
                  if (activePanel) {
                    await renderDomainsTab(site, activePanel, ctx);
                    activePanel.prepend(el('p', { className: 'import-note', role: 'status' }, `Domain ownership is verified and the domain is connected here. Your domain provider still controls where visitors are sent. Set the domain’s IPv4 address to the server address from your hosting provider. If you do not have that address, ask them for the website’s IP address. Changes can take a little while to reach visitors.`));
                  }
                } catch (error) { output.textContent = error.message; }
              },
            }, "I’ve added the record — verify and connect"),
            el('p', {}, 'After connecting, point your domain to the server using the IPv4 address from your hosting provider. Ask them for the address if you do not have it. Domain-provider changes can take a little while to reach visitors.'),
          );
          output.textContent = '';
        } catch (error) { output.textContent = error.message; }
      },
    }, [domainInput, claimButton, claimOutput, output]);
    panel.append(claimForm);
  }

  function renderDomainConnectionCheck(site, domain, ctx) {
    const details = el('details', { className: 'domain-connection-wizard' });
    const summary = el('summary', {}, 'Check domain connection');
    const content = el('div', { className: 'domain-connection-content' });
    const results = el('div', { className: 'domain-connection-results' });
    const canSave = ctx.can('site:deploy');
    const MODES = ['direct', 'proxy', 'nat'];
    // An explicit "not chosen" option: when the saved setup is unknown the
    // selector must not silently show (and offer to save) a default.
    const unchosen = el('option', { value: '' }, 'Choose your network setup');
    const networkMode = el('select', { 'aria-label': 'Domain network setup', disabled: true }, [
      unchosen,
      el('option', { value: 'direct' }, 'Domain points directly to this server'),
      el('option', { value: 'proxy' }, 'CDN or reverse proxy in front of this server'),
      el('option', { value: 'nat' }, 'NAT gateway or load balancer in front of this server'),
    ]);
    networkMode.value = '';
    // Behind a proxy, how it reaches this server decides whether the origin
    // certificate matters; '' means not chosen yet.
    const TRANSPORTS = ['', 'http', 'https', 'https_verified'];
    const originTransport = el('select', { 'aria-label': 'How your proxy connects to this server', disabled: true, hidden: true }, [
      el('option', { value: '' }, 'Not sure how the proxy connects to this server'),
      el('option', { value: 'http' }, 'Proxy connects to this server over HTTP'),
      el('option', { value: 'https' }, 'Proxy connects over HTTPS without verifying the certificate'),
      el('option', { value: 'https_verified' }, 'Proxy connects over HTTPS and verifies the certificate (recommended)'),
    ]);
    originTransport.value = '';
    const proxiedSelection = () => ['proxy', 'nat'].includes(networkMode.value);
    const modeHint = el('p', { className: 'import-note' }, 'Loading the saved network setup…');
    const defaultHint = canSave
      ? 'Choose the option that matches your hosting provider, then save it. For a proxy or load balancer, StePanel will not tell you to change DNS addresses it cannot verify.'
      : 'This is the saved network setup. Ask the account owner to change it if it does not match your hosting provider.';
    // Checking is read-only (site:read) and always uses the saved setup.
    // Saving the setup and confirming visitor access are separate,
    // authorized changes. All three run through runOperation() below: one at
    // a time, and a response from a superseded operation is discarded.
    let savedMode = null;
    let savedTransport = '';
    let loading = true;
    let busy = null;
    let revision = 0;
    let confirmButton = null;
    const dirty = () => (savedMode === null ? networkMode.value !== '' : networkMode.value !== savedMode)
      || (proxiedSelection() && originTransport.value !== savedTransport);
    // These buttons take their enabled state from sync(), so they are not
    // wrapped by the busy-click helper (it re-enables a button when done).
    const checkButton = el('button', { type: 'button' }, 'Check DNS and TLS setup');
    const saveButton = canSave ? el('button', { type: 'button', className: 'button-secondary' }, 'Save network setup') : null;
    const sync = () => {
      unchosen.hidden = savedMode !== null;
      networkMode.disabled = !canSave || loading || Boolean(busy);
      originTransport.hidden = !proxiedSelection();
      originTransport.disabled = networkMode.disabled;
      checkButton.disabled = loading || Boolean(busy) || dirty();
      if (saveButton) {
        saveButton.hidden = !dirty();
        saveButton.disabled = loading || Boolean(busy) || !MODES.includes(networkMode.value);
      }
      if (confirmButton) confirmButton.disabled = Boolean(busy);
      if (!loading) {
        modeHint.textContent = dirty()
          ? 'Save this network setup before checking. Saving a different setup clears an earlier visitor-access confirmation.'
          : savedMode === null
            ? `The saved network setup could not be loaded, so none is selected. ${canSave ? 'Check again, or choose the option that matches your hosting provider and save it.' : 'Check again in a moment.'}`
            : defaultHint;
      }
    };
    const adoptSaved = (mode, transport) => {
      if (!MODES.includes(mode)) return;
      const keepSelection = dirty();
      savedMode = mode;
      savedTransport = TRANSPORTS.includes(transport) ? transport : '';
      if (!keepSelection) {
        networkMode.value = mode;
        originTransport.value = savedTransport;
      }
    };
    const runOperation = async (kind, operation) => {
      if (busy) return;
      busy = kind;
      const current = ++revision;
      sync();
      try {
        await operation(() => current === revision);
      } finally {
        busy = null;
        sync();
      }
    };
    const selectionChanged = () => {
      revision += 1; // results for another setup no longer apply
      confirmButton = null;
      results.replaceChildren();
      checkButton.textContent = 'Check DNS and TLS setup';
      sync();
    };
    networkMode.addEventListener('change', selectionChanged);
    originTransport.addEventListener('change', selectionChanged);
    const fetchConnection = () => ctx.getJSON(`/api/sites/domain-connection/${encodeURIComponent(site)}?domain=${encodeURIComponent(domain)}`);
    const statusLabel = (status) => ({
      ready: 'Ready', attention: 'Needs a change', pending: 'Waiting for DNS',
      unconfirmed: 'Needs an external check',
      unknown: 'Can’t confirm', not_tested: 'Not checked externally',
      not_applicable: 'Not applicable', valid: 'Certificate present',
      missing: 'Certificate missing', expired: 'Certificate expired',
      hostname_mismatch: 'Certificate name mismatch',
    }[status] || String(status || 'Unknown').replaceAll('_', ' '));
    const showError = (message) => {
      results.replaceChildren(el('p', { className: 'error-state', role: 'alert' }, message));
      details.open = true;
    };
    // Renders one complete diagnostic response; nothing from an earlier
    // response is kept on screen.
    const renderResult = (result, notice) => {
      confirmButton = null;
      const checks = (result.checks || []).map((check) => el('article', {
        className: `domain-connection-check ${['ready', 'valid'].includes(check.status) ? 'ready' : ['attention', 'expired', 'hostname_mismatch', 'missing'].includes(check.status) ? 'attention' : 'unknown'}`,
      }, [
        el('div', { className: 'domain-connection-check-heading' }, [
          el('strong', {}, check.label), el('span', {}, statusLabel(check.status)),
        ]),
        el('p', {}, check.detail || 'No additional details were returned.'),
        check.expected ? el('small', {}, `Expected: ${check.expected}`) : null,
        (check.records || []).length ? el('small', {}, `DNS records seen by this server: ${check.records.join(', ')}`) : null,
      ]));
      const readiness = result.readiness || {};
      let visitorAction;
      if (readiness.visitor_access === 'confirmed') {
        visitorAction = el('p', { className: 'domain-connection-observation', role: 'status' }, `Visitor access was confirmed on ${new Date(result.visitor_access_verified_at).toLocaleString()}. It stays valid for seven days while these DNS and certificate checks do not change.`);
      } else if (!canSave) {
        visitorAction = el('p', { className: 'domain-connection-observation' }, 'Ask the account owner to confirm visitor access after testing HTTPS in a browser.');
      } else if (result.can_confirm_visitor_access !== true) {
        // The server decides whether it would accept a confirmation of this
        // result; the panel never reconstructs its rules.
        visitorAction = el('p', { className: 'domain-connection-observation visitor-confirmation-blocked' }, result.confirmation_blocked_reason || 'Visitor access cannot be confirmed for this check. Check the domain again.');
      } else {
        // The confirmation names the evidence and setup of this exact result.
        const reviewed = { network_mode: result.network_mode, evidence: readiness.evidence || '' };
        confirmButton = el('button', { type: 'button' }, 'I confirmed HTTPS opens without a browser warning');
        confirmButton.addEventListener('click', () => runOperation('confirm', async (current) => {
          try {
            await ctx.postJSON(`/api/sites/domain-connection/${encodeURIComponent(site)}`, { domain, ...reviewed, visitor_access_verified: true });
          } catch (error) {
            if (!current()) return;
            results.append(el('p', { className: 'error-state', role: 'alert' }, `Could not save the browser check: ${error.message}`));
            return;
          }
          try {
            const refreshed = await fetchConnection();
            if (!current()) return;
            adoptSaved(refreshed.network_mode, refreshed.origin_transport);
            renderResult(refreshed, 'Your browser check was recorded.');
          } catch (error) {
            if (current()) showError(`Your browser check was recorded, but the refreshed checks could not be loaded: ${error.message || 'request failed'}`);
          }
        }));
        visitorAction = confirmButton;
      }
      results.replaceChildren(
        ...(notice ? [el('p', { className: 'domain-connection-observation', role: 'status' }, notice)] : []),
        el('p', { className: 'domain-connection-observation' }, `Checked ${new Date(result.collected_at).toLocaleString()}. DNS answers are from this server’s resolver and may differ from other locations while changes propagate. Network setup: ${result.network_mode}${result.network_mode !== 'direct' ? `; origin connection: ${({ http: 'HTTP', https: 'HTTPS without certificate verification', https_verified: 'HTTPS with certificate verification' })[result.origin_transport] || 'not chosen'}` : ''}.`),
        ...checks,
        el('div', { className: 'domain-connection-tests' }, [
          el('strong', {}, 'Test from your browser'),
          el('p', {}, 'These links test from your current network, not from an independent monitoring service. If either link does not load, contact your hosting provider and ask them to check the domain’s A/AAAA records and inbound ports 80 and 443.'),
          el('a', { href: result.http_url, target: '_blank', rel: 'noopener noreferrer' }, 'Open HTTP test'),
          el('a', { href: result.https_url, target: '_blank', rel: 'noopener noreferrer' }, 'Open HTTPS test'),
          visitorAction,
        ]),
      );
      details.open = true;
      sync();
    };
    checkButton.addEventListener('click', () => {
      if (checkButton.disabled || dirty()) return;
      runOperation('check', async (current) => {
        checkButton.textContent = 'Checking…';
        confirmButton = null;
        results.replaceChildren(el('p', { role: 'status' }, 'Checking the DNS records seen by this server and its local certificate inventory…'));
        try {
          const result = await fetchConnection();
          if (!current()) return;
          adoptSaved(result.network_mode, result.origin_transport);
          renderResult(result);
        } catch (error) {
          if (current()) showError(`Domain checks could not be loaded: ${error.message || 'request failed'}`);
        } finally {
          if (checkButton.isConnected) checkButton.textContent = 'Refresh domain checks';
        }
      });
    });
    saveButton?.addEventListener('click', () => {
      const mode = networkMode.value;
      if (saveButton.disabled || !MODES.includes(mode)) return;
      runOperation('save', async (current) => {
        confirmButton = null;
        results.replaceChildren(el('p', { role: 'status' }, 'Saving the network setup…'));
        try {
          const body = { domain, network_mode: mode };
          if (mode !== 'direct') body.origin_transport = originTransport.value;
          const saved = await ctx.postJSON(`/api/sites/domain-connection/${encodeURIComponent(site)}`, body);
          savedMode = MODES.includes(saved?.network_mode) ? saved.network_mode : mode;
          savedTransport = TRANSPORTS.includes(saved?.origin_transport) ? saved.origin_transport : '';
          if (!current()) return;
          networkMode.value = savedMode;
          originTransport.value = savedTransport;
          results.replaceChildren(el('p', { className: 'domain-connection-observation', role: 'status' }, 'Network setup saved. Check DNS and TLS to see the results for this setup.'));
        } catch (error) {
          if (current()) showError(`Could not save the network setup: ${error.message || 'request failed'}`);
        }
      });
    });
    sync();
    fetchConnection().then((saved) => {
      adoptSaved(saved.network_mode, saved.origin_transport);
    }).catch(() => { /* sync() explains that the saved setup is unknown */ }).finally(() => {
      loading = false;
      sync();
    });
    content.append(networkMode, originTransport, modeHint, ...(saveButton ? [saveButton] : []), checkButton, results);
    details.append(summary, content);
    return details;
  }

  // ---------------------------------------------------------------------
  // Runtime tab (PHP, Node, Python, Composer)
  // ---------------------------------------------------------------------

  async function renderRuntimeTab(site, panel, ctx) {
    panel.replaceChildren(el('p', { className: 'panel-intro' }, 'The application runtime serving this site.'));

    // PHP
    const php = await ctx.getJSON(`/api/sites/php/${encodeURIComponent(site)}`).catch((error) => ({ __error: error }));
    const phpOutput = ctx.statusOutput();
    if (php.__error) {
      panel.append(errorState('PHP runtime status', php.__error));
    } else if (php) {
      const versionOptions = (php.versions && php.versions.length ? php.versions : ['8.3']).map((v) => ({ value: v, label: `PHP ${v}` }));
      const current = php.configured ? php.profile : { version: versionOptions[0]?.value || '8.3', memory_limit: '256M', max_execution_time: 30, upload_max_filesize: '64M', post_max_size: '64M', max_input_vars: 3000, opcache: true, display_errors: false, error_reporting: 'E_ALL & ~E_DEPRECATED' };
      const versionField = field({ label: 'Version', tag: 'select', name: 'version', value: current.version, options: versionOptions });
      const memoryField = field({ label: 'Memory limit', name: 'memory_limit', value: current.memory_limit, pattern: '[1-9][0-9]{0,4}M', hint: 'e.g. 256M' });
      const timeoutField = field({ label: 'Max execution seconds', name: 'max_execution_time', type: 'number', value: current.max_execution_time, min: 1, max: 3600 });
      const uploadField = field({ label: 'Upload max filesize', name: 'upload_max_filesize', value: current.upload_max_filesize, pattern: '[1-9][0-9]{0,4}M' });
      const opcacheField = field({ label: 'OPcache enabled', tag: 'checkbox-field', name: 'opcache', checked: current.opcache });
      const form = el('form', {
        className: 'import-form', onSubmit: async (event) => {
          event.preventDefault();
          phpOutput.textContent = 'Preparing PHP change preview…';
          try {
            const change = {
              version: versionField.querySelector('select').value,
              memory_limit: memoryField.querySelector('input').value,
              max_execution_time: Number(timeoutField.querySelector('input').value),
              upload_max_filesize: uploadField.querySelector('input').value,
              post_max_size: current.post_max_size,
              max_input_vars: current.max_input_vars,
              opcache: opcacheField.querySelector('input').checked,
              display_errors: current.display_errors,
              error_reporting: current.error_reporting,
            };
            const preview = await ctx.postJSON(`/api/sites/php/${encodeURIComponent(site)}`, change);
            const confirmed = await ctx.confirmDangerous({
              title: 'Review PHP runtime change',
              message: 'StePanel will update the PHP-FPM pool and reload its service. Requests may briefly fail during activation.',
              facts: [
                ['Current PHP', preview.before.configured ? `PHP ${preview.before.profile.version}` : 'No saved profile'],
                ['Proposed PHP', `PHP ${preview.proposed.version}`],
              ['Profile changes', `memory ${preview.proposed.memory_limit}; execution ${preview.proposed.max_execution_time}s; upload ${preview.proposed.upload_max_filesize}; post ${preview.proposed.post_max_size}; input vars ${preview.proposed.max_input_vars}; OPcache ${preview.proposed.opcache ? 'on' : 'off'}; display errors ${preview.proposed.display_errors ? 'on' : 'off'}; reporting ${preview.proposed.error_reporting}`],
              ['Host changes', preview.effects.join(' ')],
                ['Recovery', preview.recovery_plan.join(' ')],
                ['Preview expires', new Date(preview.expires_at).toLocaleString()],
              ],
              plan: preview,
              confirmText: site,
              actionLabel: 'Apply PHP change',
            });
            if (!confirmed) { phpOutput.textContent = 'PHP change cancelled.'; return; }
            const applied = await ctx.putJSON(`/api/sites/php/${encodeURIComponent(site)}`, { ...change, preview_token: preview.preview_token });
            phpOutput.textContent = applied.state === 'applied'
              ? `Desired PHP-FPM profile reached: PHP ${applied.version}, memory ${applied.memory_limit}, max execution ${applied.max_execution_time}s, upload ${applied.upload_max_filesize}. The runtime helper succeeded and the applied profile was persisted. ${Array.isArray(applied.verification) ? applied.verification.join('; ') : ''}`
              : `PHP runtime is ${applied.state || 'unverified'}; do not treat this change as complete. ${applied.last_error || 'Inspect pending reconciliation and PHP-FPM state.'}`;
          } catch (error) { phpOutput.textContent = error.message; }
        },
      }, [
        el('h4', {}, 'PHP'),
        el('div', { className: 'field-row' }, [versionField, memoryField, timeoutField, uploadField]),
        opcacheField,
        el('button', { type: 'submit', className: 'primary-action' }, 'Apply PHP runtime'),
        phpOutput,
      ]);
      if (!ctx.can('site:deploy')) form.querySelectorAll('input, select, button').forEach((node) => { node.disabled = true; });
      panel.append(form);
    }

    // Node application status (read-only here; initial deployment happens
    // from the administrator "Deploy a Node app" panel).
    const overview = await ctx.getJSON(`/api/sites/overview/${encodeURIComponent(site)}`).catch((error) => ({ __error: error, applications: [] }));
    const nodeApp = (overview.applications || [])[0];
    panel.append(el('h4', {}, 'Node.js'), overview.__error ? errorState('Node application status', overview.__error) : nodeApp
      ? el('div', { className: 'overview-grid' }, [el('article', { className: 'overview-stat' }, [
        el('span', { className: 'stat-label' }, 'Application'),
        el('strong', {}, `Node ${nodeApp.node_version}`),
        el('small', {}, `${nodeApp.domain} · ${nodeApp.state}`),
      ])])
      : el('p', { className: 'empty-state' }, ctx.isAdministrator ? 'No Node application deployed. Use "Deploy a Node app" below to add one.' : 'No Node application deployed for this site.'));

    if (nodeApp) {
      const toolingOutput = ctx.statusOutput();
      panel.append(el('div', { className: 'workspace-panel-actions' }, ctx.can('site:deploy') ? [
        ctx.button('npm install', async () => { toolingOutput.textContent = 'Installing dependencies…'; try { await ctx.runOperation('/api/node/tooling', { site, action: 'install', package_manager: 'npm' }); toolingOutput.textContent = 'Dependencies installed.'; } catch (error) { toolingOutput.textContent = error.message; } }),
        ctx.button('npm run build', async () => { toolingOutput.textContent = 'Building…'; try { await ctx.runOperation('/api/node/tooling', { site, action: 'build', package_manager: 'npm' }); toolingOutput.textContent = 'Build completed.'; } catch (error) { toolingOutput.textContent = error.message; } }),
      ] : [el('span', { className: 'import-note' }, 'Your role can view this application but cannot run build commands.')]), toolingOutput);
    }

    // Python
    const pythonOutput = ctx.statusOutput();
    const pyManifest = { version: '3.13', entrypoint: 'app:app', port: 8001, workers: 2 };
    const pyForm = el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        const data = Object.fromEntries(new FormData(pyForm));
        pythonOutput.textContent = 'Deploying Python application…';
        try {
          await ctx.runOperation('/api/python/deploy', { site, version: data.version, entrypoint: data.entrypoint, port: Number(data.port), workers: Number(data.workers) });
          pythonOutput.textContent = 'Python application deployed.';
        } catch (error) { pythonOutput.textContent = error.message; }
      },
    }, [
      el('h4', {}, 'Python'),
      el('div', { className: 'field-row' }, [
        field({ label: 'Version', tag: 'select', name: 'version', value: pyManifest.version, options: [{ value: '3.12', label: 'Python 3.12' }, { value: '3.13', label: 'Python 3.13' }] }),
        field({ label: 'Entrypoint (module:app)', name: 'entrypoint', value: pyManifest.entrypoint, required: true }),
        field({ label: 'Port', name: 'port', type: 'number', value: pyManifest.port, min: 1024, max: 65535 }),
        field({ label: 'Gunicorn workers', name: 'workers', type: 'number', value: pyManifest.workers, min: 1, max: 64 }),
      ]),
      el('div', { className: 'workspace-panel-actions' }, [
        el('button', { type: 'submit', className: 'primary-action' }, 'Deploy / redeploy'),
        ctx.button('Restart', async () => { pythonOutput.textContent = 'Restarting…'; try { await ctx.postJSON(`/api/python/${encodeURIComponent(site)}/restart`); pythonOutput.textContent = 'Restarted.'; } catch (error) { pythonOutput.textContent = error.message; } }),
        ctx.button('Stop', async () => { pythonOutput.textContent = 'Stopping…'; try { await ctx.postJSON(`/api/python/${encodeURIComponent(site)}/stop`); pythonOutput.textContent = 'Stopped.'; } catch (error) { pythonOutput.textContent = error.message; } }),
      ]),
      pythonOutput,
    ]);
    if (!ctx.can('site:deploy')) pyForm.querySelectorAll('input, select, button').forEach((node) => { node.disabled = true; });
    panel.append(pyForm);

    // Composer
    const composerOutput = ctx.statusOutput();
    panel.append(el('h4', {}, 'Composer'), el('div', { className: 'workspace-panel-actions' }, ctx.can('site:deploy') ? [
      ctx.button('Run composer install', async () => {
        composerOutput.textContent = 'Running composer install…';
        try { await ctx.runOperation(`/api/composer/${encodeURIComponent(site)}/install`, { development: false, optimize_autoloader: true }); composerOutput.textContent = 'Composer install completed.'; } catch (error) { composerOutput.textContent = error.message; }
      }),
      ] : [el('span', { className: 'import-note' }, 'Your role can view this site but cannot run Composer operations.')]), composerOutput);
  }

  // ---------------------------------------------------------------------
  // Deployments tab
  // ---------------------------------------------------------------------

  async function renderDeploymentsTab(site, panel, ctx) {
    const [history, keyStatus] = await Promise.all([
      ctx.getJSON(`/api/deployments?site=${encodeURIComponent(site)}`).catch((error) => ({ __error: error, deployments: [] })),
      ctx.getJSON(`/api/sites/git-key/${encodeURIComponent(site)}`).catch((error) => ({ __error: error, configured: false })),
    ]);
    const deployments = (history.deployments || []).slice().sort((a, b) => new Date(b.created_at) - new Date(a.created_at)).slice(0, 20);

    const output = ctx.statusOutput();
    const keyOutput = ctx.statusOutput();

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, 'Deploy from a Git repository, review release history, and roll back if a release breaks the site.'),
      el('h4', {}, 'Deploy key'),
      keyStatus.__error ? errorState('Deploy key status', keyStatus.__error) : keyStatus.configured
        ? el('div', {}, [el('p', { className: 'import-note' }, 'A deploy key is configured for this site.'), ctx.can('ssh:write') ? ctx.button('Retire deploy key', async () => {
          keyOutput.textContent = 'Retiring…';
          try { await ctx.deleteJSON(`/api/sites/git-key/${encodeURIComponent(site)}`); keyOutput.textContent = 'Deploy key retired.'; renderDeploymentsTab(site, panel, ctx); } catch (error) { keyOutput.textContent = error.message; }
        }) : el('span', { className: 'import-note' }, 'Your role can view deployment history but cannot manage deploy keys.')])
        : el('div', {}, [ctx.can('ssh:write') ? ctx.button('Generate deploy key', async () => {
          keyOutput.textContent = 'Generating…';
          try {
            const key = await ctx.postJSON(`/api/sites/git-key/${encodeURIComponent(site)}`);
            const copyStatus = ctx.statusOutput();
            keyOutput.replaceChildren(
              el('p', {}, 'Add this public key to your Git provider as a read-only deploy key:'),
              el('pre', { className: 'log-viewer' }, key.public_key),
              el('div', { className: 'workspace-panel-actions' }, [ctx.button('Copy to clipboard', async () => {
                if (!navigator.clipboard) { copyStatus.textContent = 'Clipboard access is unavailable here — select the text above manually.'; return; }
                try { await navigator.clipboard.writeText(key.public_key); copyStatus.textContent = 'Copied.'; } catch (error) { copyStatus.textContent = 'Could not copy automatically — select the text above manually.'; }
              })]),
              copyStatus,
            );
          } catch (error) { keyOutput.textContent = error.message; }
        }) : el('span', { className: 'import-note' }, 'Your role can view deployment history but cannot manage deploy keys.')]),
      keyOutput,
    );

    if (ctx.isAdministrator || ctx.can('deploy:write')) {
      const repoField = field({ label: 'Repository', name: 'repository', placeholder: 'git@github.com:org/repo.git or https://…', required: true });
      const refField = field({ label: 'Branch or tag', name: 'ref', value: 'main', placeholder: 'main' });
      const deployForm = el('form', {
        className: 'import-form', onSubmit: async (event) => {
          event.preventDefault();
          const repository = repoField.querySelector('input').value.trim();
          const ref = refField.querySelector('input').value.trim() || 'main';
          output.textContent = 'Deploying…';
          try {
            await ctx.runOperation('/api/sites/git-deploy', { site, repository, ref });
            output.textContent = 'Deployment completed.';
            renderDeploymentsTab(site, panel, ctx);
          } catch (error) { output.textContent = error.message; }
        },
      }, [el('h4', {}, 'Deploy from Git'), repoField, refField, el('button', { type: 'submit', className: 'primary-action' }, 'Deploy'), output]);
      panel.append(deployForm);

      if (ctx.isAdministrator) panel.append(el('h4', {}, 'Roll back'), ctx.button('Preview rollback', async () => {
        output.textContent = 'Loading rollback preview…';
        try {
          const preview = await ctx.getJSON(`/api/sites/git-rollback/preview?site=${encodeURIComponent(site)}`);
          const formatBytes = (bytes) => `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
          const integrity = preview.content_integrity || 'unrecorded';
          const integrityDetail = preview.content_integrity_detail ? ` ${preview.content_integrity_detail}.` : '';
          if (integrity === 'modified' || integrity === 'unreadable') {
            const reason = integrity === 'modified' ? 'was modified after it was retired' : 'can no longer be read within the release limits';
            output.textContent = `Rollback unavailable: ${preview.target_release} ${reason}.${integrityDetail} Deploy the commit again instead.`;
            return;
          }
          const unverified = integrity !== 'verified';
          const integrityMessage = unverified
            ? `Warning: the contents of ${preview.target_release} cannot be verified (${integrity}).${integrityDetail} Rolling back activates it as it is now.`
            : `Content integrity: verified against the digest recorded when ${preview.target_release} was retired.`;
          const previewMessage = [
            integrityMessage,
            `Current release: ${preview.current_release} (${preview.current_files} files, ${formatBytes(preview.current_bytes)})`,
            `Target release: ${preview.target_release} (${preview.target_files} files, ${formatBytes(preview.target_bytes)})`,
            `Filesystem change: replace ${preview.document_root} with a verified copy of ${preview.target_release}.`,
            preview.service_effect,
            preview.preserved_release,
          ].join('\n\n');
          const confirmed = await ctx.confirmDangerous({
            title: `Roll back ${site}?`,
            message: previewMessage,
            plan: preview.change_plan,
            confirmText: `ROLLBACK ${site}`,
            actionLabel: unverified ? 'Roll back unverified release' : 'Roll back',
          });
          if (!confirmed) { output.textContent = 'Rollback cancelled.'; return; }
          output.textContent = 'Rolling back…';
          const result = await ctx.postJSON('/api/sites/git-rollback', { site, confirm: `ROLLBACK ${site}`, preview_token: preview.preview_token, accept_unverified: unverified });
          output.textContent = `Rollback outcome: ${result.outcome || 'committed'}; restored ${result.restored_release || 'not reported'} (content ${result.content_integrity || 'not reported'}); prior release ${result.replaced_release || 'not reported'} retained for recovery.`;
          renderDeploymentsTab(site, panel, ctx);
        } catch (error) { output.textContent = error.message; }
      }, { className: 'danger' }));
    }

    panel.append(
      el('h4', {}, 'Release history'),
      history.__error ? errorState('Deployment history', history.__error) : deployments.length
        ? el('ul', { className: 'resource-list' }, deployments.map((item) => el('li', { className: 'resource-list-item' }, [
          el('div', { className: 'item-meta' }, [el('strong', {}, `${item.stage} · ${item.state}`), el('small', {}, [item.repository, item.ref, item.commit ? item.commit.slice(0, 10) : ''].filter(Boolean).join(' · '))]),
          el('small', {}, ctx.formatAge(item.created_at)),
        ]))) : el('p', { className: 'empty-state' }, 'No deployments recorded yet.'),
    );
  }

  // ---------------------------------------------------------------------
  // Databases tab (site-scoped view of the managed database lifecycle)
  // ---------------------------------------------------------------------

  async function renderDatabasesTab(site, panel, ctx) {
    const all = await ctx.getJSON('/api/databases').catch((error) => ({ __error: error, databases: [] }));
    const owned = (all.databases || []).filter((db) => db.site === site);
    const output = ctx.statusOutput();
    output.id = 'siteDatabaseStatus';
    const databaseEngineLabel = (engine) => ({ mysql: 'MySQL', mariadb: 'MariaDB', postgresql: 'PostgreSQL' })[engine] || engine || 'Database';
    const livePanel = () => document.querySelector('#siteDetail .workspace-tabpanel') || panel;
    const databaseList = all.__error ? errorState('Database inventory', all.__error) : el('ul', { className: 'resource-list' }, owned.length ? owned.map((db) => el('li', { className: 'resource-list-item' }, [
      el('div', { className: 'item-meta' }, [el('strong', {}, db.name), el('small', {}, `${databaseEngineLabel(db.connection_engine)} · host ${db.connection_host || 'not reported'} · ${ctx.formatBytes(db.bytes)}${db.user ? ` · user ${db.user}` : ''}`)]),
      ctx.can('database:write') && db.user ? (() => {
        const password = withGenerateButton(field({ label: `New password for ${db.name}`, name: 'password', type: 'password', pattern: window.StepanelAPI.DATABASE_PASSWORD_PATTERN, maxlength: 128, title: 'Use 20–128 characters: ASCII letters, digits, or !@#%^*_=+.,:-.', required: true, hint: 'Generate a strong password, then update the application secret after rotation.' }));
        const rotationOutput = ctx.statusOutput();
        return el('form', { className: 'database-inline', onSubmit: async (event) => {
          event.preventDefault();
          const form = event.currentTarget;
          const buttonNode = form.querySelector('button[type="submit"]');
          buttonNode.disabled = true;
          rotationOutput.textContent = 'Rotating credentials…';
          try {
            await ctx.patchJSON(`/api/databases/${encodeURIComponent(db.name)}/credentials`, { user: db.user, password: password.querySelector('input').value });
            form.reset();
            password.querySelector('input').type = 'password';
            const copyButton = password.querySelector('[data-password-copy]');
            if (copyButton) { copyButton.disabled = true; copyButton.textContent = 'Copy'; copyButton.title = ''; }
            rotationOutput.textContent = `Credentials rotated for ${db.name}. Update the application secret now.`;
          } catch (error) { rotationOutput.textContent = error.message; }
          finally { buttonNode.disabled = false; }
        } }, [password, el('button', { type: 'submit', className: 'quiet-action' }, 'Rotate credentials'), rotationOutput]);
      })() : null,
      ctx.can('database:write') ? el('div', { className: 'item-actions' }, [
        ctx.button('Delete', async () => {
          output.textContent = 'Loading deletion preview…';
          let preview;
          try {
            preview = await ctx.getJSON(`/api/databases/${encodeURIComponent(db.name)}/deletion-preview`);
          } catch (error) {
            output.textContent = error.message;
            return;
          }
          const confirmed = await ctx.confirmDangerous({
            title: `Delete ${db.name}?`,
            message: [preview.database_effect, preview.backup_effect, preview.service_effect].join('\n\n'),
            facts: [['Database', preview.database.name], ['Engine', preview.engine], ['Size', ctx.formatBytes(preview.database.bytes)], ['Owning site', preview.database.site], ['Database user', preview.database.user]],
            confirmText: `DROP ${db.name}`,
            actionLabel: 'Create safety backup and delete',
          });
          if (!confirmed) return;
          output.textContent = 'Deleting…';
          try {
            const deleted = await api.request(`/api/databases/${encodeURIComponent(db.name)}`, { method: 'DELETE', json: { user: db.user, confirm: `DROP ${db.name}`, preview_token: preview.preview_token } });
            const targetPanel = livePanel();
            await renderDatabasesTab(site, targetPanel, ctx);
            const refreshedOutput = targetPanel.querySelector('#siteDatabaseStatus');
            if (refreshedOutput) refreshedOutput.textContent = `Created and verified safety backup ${deleted.safety_backup?.path || '(path not reported)'}, then deleted ${db.name}.`;
          } catch (error) { output.textContent = error.message; }
        }, { className: 'danger' }),
      ]) : null,
    ])) : el('li', { className: 'empty-state' }, 'No databases for this site yet.'));

    panel.replaceChildren(
      el('p', { className: 'panel-intro' }, "This site's managed databases. StePanel never displays stored passwords or runs arbitrary SQL." ),
      databaseList,
      output,
    );

    const suggestedDatabasePrefix = site.toLowerCase().replace(/[^a-z0-9_]/g, '_').replace(/^_+/, '') || 'site';
    const suggestedDatabaseUserPrefix = /^[a-z]/.test(suggestedDatabasePrefix) ? suggestedDatabasePrefix : `site_${suggestedDatabasePrefix}`;
    const nameField = field({ label: 'Database name', name: 'name', placeholder: `${suggestedDatabasePrefix}_db`, pattern: '[a-z0-9_]{1,63}', required: true, hint: 'Use lowercase letters, numbers, or underscores. Choose a name that is not already in use.' });
    const userField = field({ label: 'Database user', name: 'user', placeholder: `${suggestedDatabaseUserPrefix.slice(0, 24)}_user`, pattern: '[a-z][a-z0-9_]{0,31}', required: true, hint: 'Use lowercase letters, numbers, or underscores; start with a letter.' });
    const passwordField = withGenerateButton(field({ label: 'Password', name: 'password', type: 'password', pattern: window.StepanelAPI.DATABASE_PASSWORD_PATTERN, maxlength: 128, title: 'Use 20–128 characters: ASCII letters, digits, or !@#%^*_=+.,:-.', required: true, hint: 'Use 20–128 characters: English letters, numbers, and !@#%^*_=+.,:- only. Save this password when the database is created; StePanel cannot show it again later.' }));
    const createOutput = ctx.statusOutput();
    const createForm = el('form', {
      className: 'import-form', onSubmit: async (event) => {
        event.preventDefault();
        createOutput.textContent = 'Creating…';
        try {
          const databaseName = nameField.querySelector('input').value;
          const databaseUser = userField.querySelector('input').value;
          const databasePassword = passwordField.querySelector('input').value;
          const createdDatabase = await ctx.postJSON('/api/databases', {
            name: databaseName,
            user: databaseUser,
            site,
            password: databasePassword,
          });
          const targetPanel = livePanel();
          await renderDatabasesTab(site, targetPanel, ctx);
          const refreshedOutput = targetPanel.querySelector('#siteDatabaseStatus');
          if (refreshedOutput) {
            const copyStatus = el('span', { role: 'status', 'aria-live': 'polite' });
            refreshedOutput.textContent = `Database ${databaseName} created. Save the credentials shown below; the password is shown only once.`;
            const credentialPanel = el('section', { className: 'import-note', 'aria-label': 'New database credentials', tabindex: '-1' }, [
              el('p', {}, 'Use these details in your website application’s database settings.'),
              el('dl', { className: 'recovery-facts' }, [
                ['Database type', databaseEngineLabel(createdDatabase.connection_engine)],
                ['Database name', databaseName],
                ['Database user', databaseUser],
                ['Database host', createdDatabase.connection_host || 'Not reported; ask your hosting provider.'],
              ].map(([label, value]) => el('div', {}, [el('dt', {}, label), el('dd', {}, el('code', {}, value))]))),
              el('details', {}, [el('summary', {}, 'Show database password'), el('p', {}, el('code', {}, databasePassword))]),
              ctx.button('Copy database password', async () => {
                try {
                  await navigator.clipboard.writeText(databasePassword);
                  copyStatus.textContent = 'Database password copied.';
                } catch (_) {
                  copyStatus.textContent = 'Clipboard access is unavailable. Open “Show database password” to select and copy it.';
                }
              }),
              copyStatus,
            ]);
            targetPanel.append(credentialPanel);
            credentialPanel.focus();
          }
        } catch (error) { createOutput.textContent = error.message; }
      },
    }, [nameField, userField, passwordField, el('button', { type: 'submit', className: 'primary-action' }, 'Create database'), createOutput]);
    panel.append(...(ctx.can('database:write')
      ? [el('h4', {}, 'Create a database'), createForm]
      : [el('p', { className: 'import-note' }, 'Your role can inspect databases but cannot create or delete them.')]));
  }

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
              output.textContent = executions.length
                ? `${plural(details.consecutive_failures || 0, 'consecutive failure')}; ${executions.map((run) => `${new Date(run.started_at * 1000).toLocaleString()} · ${run.result} (${run.duration_seconds}s)`).join('\n')}`
                : 'No recorded executions yet.';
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

  // ---------------------------------------------------------------------
  // Site grid (list view)
  // ---------------------------------------------------------------------

  const showGridError = (error) => {
    const retry = button('Retry', async () => {
      gridStatus.textContent = 'Loading websites…';
      try {
        await refreshGrid();
      } catch (retryError) {
        showGridError(retryError);
      }
    }, { className: 'quiet-action' });
    gridStatus.replaceChildren(
      document.createTextNode(`Could not load websites: ${error?.message || 'request failed'}. Your sites may still exist. `),
      retry,
    );
  };

  async function loadGrid() {
    let siteData;
    let backupData;
    let suspensionData;
    try {
      [siteData, backupData, suspensionData] = await Promise.all([
        (window.StepanelInventory?.getSites() || getJSON('/api/sites/overview')),
        (window.StepanelInventory?.getBackupSummaries() || getJSON('/api/backups/summary')).catch((error) => ({ __error: error, summaries: [] })),
        // Suspension controls and status are administrator-only. Customer
        // pages should not make a request that can only be denied.
        isAdministrator
          ? getJSON('/api/sites/suspensions').catch(() => ({ suspensions: [] }))
          : Promise.resolve({ suspensions: [] }),
      ]);
    } catch (error) {
      showGridError(error);
      throw error;
    }
    const activeSites = (siteData.sites || []).filter((site) => !site.deleted);
    currentActiveSiteCount = activeSites.length;
    document.querySelector('#siteCreateKind')?.dispatchEvent(new Event('change', { bubbles: true }));
    const templateSelect = document.querySelector('#siteCreateTemplate');
    const wordpressCapability = siteData.wordpress_provisioning;
    if (templateSelect) {
      const wordpressOption = Array.from(templateSelect.options).find((option) => option.value === 'wordpress');
      const capabilityStatus = document.querySelector('#wordpressCapabilityStatus');
      const wordpressAvailable = wordpressCapability?.available === true;
      if (wordpressOption) {
        wordpressOption.disabled = !wordpressAvailable;
        wordpressOption.title = wordpressAvailable ? '' : (wordpressCapability?.reasons || ['Provisioning requirements could not be checked.']).join(' ');
      }
      if (capabilityStatus) {
        capabilityStatus.textContent = wordpressAvailable
          ? 'WordPress setup is available on this server.'
          : `WordPress setup is unavailable: ${(wordpressCapability?.reasons || ['server capability information is unavailable']).join(' ')}`;
      }
      if (!wordpressAvailable && templateSelect.value === 'wordpress') {
        templateSelect.value = 'php';
        templateSelect.dispatchEvent(new Event('change', { bubbles: true }));
      }
    }
    if (activeSites.length === 0 && templateSelect && wordpressCapability?.available === true &&
        templateSelect.dataset.userSelected !== 'true' &&
        templateSelect.value !== 'wordpress') {
      // Make the guided first-site path visible without requiring the
      // operator to discover and click the separate onboarding CTA first.
      templateSelect.value = 'wordpress';
      templateSelect.dispatchEvent(new Event('change', { bubbles: true }));
    }
    const createHeading = document.querySelector('#site-create-heading');
    if (createHeading) {
      createHeading.textContent = activeSites.length ? 'Create another website' : 'Create your first website';
    }
    const suspended = new Map((suspensionData.suspensions || []).map((item) => [item.site, item.state]));
    const backupSummaries = new Map((backupData.summaries || []).map((summary) => [summary.site, summary]));
    grid.replaceChildren();
    for (const site of activeSites) {
      const summary = backupSummaries.get(site.site);
      const backup = summary?.last_verified_backup;
      const backupLabel = backupData.__error ? 'Backup status unavailable'
        : backup && summary?.verification_state === 'verification_failed' ? 'The latest verified backup file is missing or changed'
          : backup && summary?.verification_state === 'verification_expired' ? `Last integrity check ${formatAge(backup.verified_at).toLowerCase()} · verification is due`
            : backup ? `Last integrity check ${formatAge(backup.verified_at).toLowerCase()}`
          : summary?.backup_count ? 'Backups exist, but none has been checked yet' : 'No backups yet';
      const running = (site.applications || []).some((app) => app.state === 'applied' || app.state === 'running');
      const appCount = (site.applications || []).length;
      const databaseCount = `${plural(site.database_count || 0, 'database')}${site.database_inventory_stale ? ' · last known count (inventory refresh failed)' : ''}`;
      const extraDomains = Math.max((site.routes || []).length - 1, 0);
      const card = el('article', { className: 'site-card' }, [
        el('div', { className: 'section-heading' }, [el('h3', {}, site.site), suspended.has(site.site) ? badge(suspended.get(site.site) === 'suspended' ? 'Suspended' : 'Suspension changing', 'warn') : isAdministrator && appCount ? badge(running ? 'Running' : 'Needs attention', running ? 'ok' : 'warn') : null]),
        el('code', {}, (site.routes || [])[0]?.domain ? `${site.routes[0].domain}${extraDomains ? ` +${extraDomains} more` : ''}` : 'No domain connected'),
        isAdministrator ? el('p', {}, `${plural(appCount, 'app')} · ${databaseCount}`) : null,
        el('p', { className: backup && !backupData.__error ? 'site-card-backup' : 'site-card-backup warning' }, backupLabel),
        el('div', { className: 'site-actions' }, [button('Manage site →', () => openWorkspace(site.site))]),
      ]);
      grid.append(card);
    }
    gridStatus.textContent = activeSites.length
      ? `${plural(activeSites.length, 'website')}. Select one to manage it.`
      : isAdministrator ? 'No websites yet. Create one above, or import a cPanel backup.' : 'No websites are assigned to this account yet.';
  }

  // Authorized administrators and tenant owners create sites through a
  // durable job; follow it until it finishes, then show the new site in the
  // grid. The API remains the authority for plan and role enforcement.
  const createForm = document.querySelector('#siteCreateForm');
  if (createForm) {
    const createStatus = createForm.querySelector('#siteCreateStatus');
    const createButton = createForm.querySelector('button[type="submit"]');
    const templateSelect = createForm.elements.template;
    const siteKindSelect = createForm.elements.kind;
    const wordpressFields = createForm.querySelector('#wordpressCreateFields');
    // Git and Node templates (operator dashboard only) queue a deployment
    // behind the creation job.
    const deploymentFieldsets = { git: createForm.querySelector('#gitCreateFields'), node: createForm.querySelector('#nodeCreateFields') };
    const deploymentRequired = { git: ['repository'], node: ['node_version', 'port', 'backend'] };
    if (wordpressFields && publicIPv4 && !isAdministrator) {
      const publicIPv4Status = el('output', { role: 'status', 'aria-live': 'polite' });
      wordpressFields.append(el('p', { className: 'import-note' }, [
        document.createTextNode('Use this as the DNS A record value for your website: '),
        el('code', {}, publicIPv4),
        document.createTextNode(' '),
        button('Copy IPv4 address', async () => {
          try {
            await navigator.clipboard.writeText(publicIPv4);
            publicIPv4Status.textContent = 'IPv4 address copied.';
          } catch (_) {
            publicIPv4Status.textContent = 'Clipboard access is unavailable. Select and copy the address shown here.';
          }
        }, { className: 'quiet-action' }),
        publicIPv4Status,
      ]));
    }
    const placementFields = [
      createForm.querySelector('#siteCreateAccount')?.closest('.field'),
      createForm.querySelector('#siteCreateKind')?.closest('.field'),
    ].filter(Boolean);
    if (placementFields.length) {
      const advanced = el('details', { id: 'siteCreateAdvanced', className: 'site-create-advanced' });
      createForm.insertBefore(advanced, placementFields[0]);
      advanced.append(el('summary', {}, 'Optional placement settings'), ...placementFields);
    }
    const domainInput = createForm.elements.domain;
    const domainHint = createForm.querySelector('#siteCreateDomainHint');
    const siteNameInput = createForm.elements.site;
    const siteTitleInput = createForm.elements.title;
    const wordpressInputs = ['title', 'admin_user', 'admin_email', 'admin_password'].map((name) => createForm.elements[name]).filter(Boolean);
    const suggestSiteName = () => {
      if (!siteNameInput || siteNameInput.dataset.manuallyEdited === 'true') return;
      const labels = domainInput.value.trim().toLowerCase().replace(/\.$/, '').split('.');
      if (labels[0] === 'www') labels.shift();
      const suggestion = labels[0] || '';
      if (suggestion && /^[a-z0-9_\-]{1,32}$/.test(suggestion)) {
        siteNameInput.value = suggestion;
        siteNameInput.dataset.autoSuggested = 'true';
      } else if (siteNameInput.dataset.autoSuggested === 'true') {
        siteNameInput.value = '';
        delete siteNameInput.dataset.autoSuggested;
      }
    };
    if (siteNameInput && domainInput) {
      siteNameInput.addEventListener('input', () => {
        siteNameInput.dataset.manuallyEdited = 'true';
        delete siteNameInput.dataset.autoSuggested;
      });
      domainInput.addEventListener('input', suggestSiteName);
      createForm.addEventListener('reset', () => {
        delete siteNameInput.dataset.manuallyEdited;
        delete siteNameInput.dataset.autoSuggested;
        window.setTimeout(suggestSiteName, 0);
      });
    }
    const suggestSiteTitle = () => {
      if (!siteTitleInput || siteTitleInput.dataset.manuallyEdited === 'true') return;
      const labels = domainInput.value.trim().toLowerCase().replace(/\.$/, '').split('.');
      if (labels[0] === 'www') labels.shift();
      const label = labels[0] || '';
      if (label && /^[a-z0-9_\-]{1,63}$/.test(label)) {
        siteTitleInput.value = label.split(/[-_]+/).filter(Boolean)
          .map((part) => part[0].toUpperCase() + part.slice(1)).join(' ');
        siteTitleInput.dataset.autoSuggested = 'true';
      } else if (siteTitleInput.dataset.autoSuggested === 'true') {
        siteTitleInput.value = '';
        delete siteTitleInput.dataset.autoSuggested;
      }
    };
    if (siteTitleInput && domainInput) {
      siteTitleInput.addEventListener('input', () => {
        siteTitleInput.dataset.manuallyEdited = 'true';
        delete siteTitleInput.dataset.autoSuggested;
      });
      domainInput.addEventListener('input', suggestSiteTitle);
      createForm.addEventListener('reset', () => {
        delete siteTitleInput.dataset.manuallyEdited;
        delete siteTitleInput.dataset.autoSuggested;
        window.setTimeout(suggestSiteTitle, 0);
      });
    }
    let domainClaim = null;
    let domainClaimKey = '';
    let verifiedDomainKey = '';
    const domainIdentity = () => `${siteNameInput.value.trim()}\n${domainInput.value.trim().toLowerCase().replace(/\.$/, '')}`;
    let domainProof;
    let domainProofOutput;
    let domainClaimButton;
    const resetDomainProof = (message = 'Add a DNS TXT record to prove you control this domain. StePanel checks that record before it creates the site.') => {
      if (!domainProof) return;
      domainProof.replaceChildren(
        el('strong', { id: 'siteDomainProofHeading' }, 'Verify this domain before creating WordPress'),
        el('p', {}, message),
        el('ol', { className: 'site-domain-proof-steps' }, [
          el('li', {}, 'Open DNS settings at the company that manages this domain’s nameservers. This is often your domain registrar.'),
          el('li', {}, 'Add the TXT record StePanel provides below. This proves ownership; it does not change your website, email, or nameservers.'),
          el('li', {}, 'Return here and choose “Check TXT record”. DNS updates can take a little while to appear.'),
        ]),
        domainClaimButton,
        domainProofOutput,
      );
      domainClaimButton.textContent = 'Get DNS verification record';
      domainProofOutput.textContent = '';
    };
    if (!isAdministrator && wordpressFields) {
      domainProofOutput = statusOutput();
      domainClaimButton = button('Get DNS verification record', async () => {
        const identity = domainIdentity();
        const [site, domain] = identity.split('\n');
        if (!siteNameInput.checkValidity() || !domainInput.checkValidity() || !domain) {
          domainProofOutput.textContent = 'Enter a valid domain and website name first.';
          (domainInput.checkValidity() ? siteNameInput : domainInput).focus();
          return;
        }
        if (domainClaim && domainClaimKey === identity) {
          domainProofOutput.textContent = 'Checking the DNS TXT record…';
          try {
            await postJSON('/api/sites/domains/verify', { site, domain });
            if (identity !== domainIdentity()) {
              domainProofOutput.textContent = 'The website name or domain changed during verification. Verify the current domain again.';
              return;
            }
            verifiedDomainKey = identity;
            domainProofOutput.textContent = `Domain ownership verified for ${domain}. Before creating your website, use your domain provider’s settings to point the domain to the IPv4 address from your hosting provider. Ask them for the address if you do not have it. Add an IPv6 address only if your hosting provider gave you one.`;
            domainClaimButton.textContent = 'Domain verified';
            updateTemplateFields();
          } catch (error) {
            domainProofOutput.textContent = `DNS verification did not pass: ${error.message} Add the exact TXT record above, wait for DNS to update, then check again.`;
          }
          return;
        }
        domainProofOutput.textContent = 'Requesting a verification record…';
        domainClaim = null;
        domainClaimKey = '';
        verifiedDomainKey = '';
        try {
          const result = await postJSON('/api/sites/domains/claim', { site, domain });
          if (identity !== domainIdentity()) {
            domainProofOutput.textContent = 'The website name or domain changed. Request a new verification record.';
            return;
          }
          domainClaim = result;
          domainClaimKey = identity;
          const zone = String(result.domain || domain).trim().toLowerCase().replace(/\.$/, '');
          const fullTXTName = String(result.txt_name || `_stepanel.${zone}`).trim().toLowerCase().replace(/\.$/, '');
          const zoneSuffix = `.${zone}`;
          const hostLabel = fullTXTName.endsWith(zoneSuffix)
            ? fullTXTName.slice(0, -zoneSuffix.length)
            : fullTXTName;
          const copyDNSValue = async (value, label) => {
            try {
              await navigator.clipboard.writeText(value);
              domainProofOutput.textContent = `${label} copied.`;
            } catch (_) {
              domainProofOutput.textContent = `Clipboard access is unavailable. Select and copy the ${label.toLowerCase()}.`;
            }
          };
          domainProof.replaceChildren(
            el('strong', { id: 'siteDomainProofHeading' }, 'Add this DNS TXT record'),
            el('ol', { className: 'site-domain-proof-steps' }, [
              el('li', {}, 'Open DNS settings at the company that manages this domain’s nameservers. Keep your existing website and email records.'),
              el('li', {}, 'Add one TXT record below. Use Host / name if the form asks for a host or name; use Full DNS name if it asks for the complete record name. Leave TTL at its default.'),
              el('li', {}, 'Return here and choose “Check TXT record”. The update may take a little while to appear.'),
            ]),
            el('dl', { className: 'site-domain-proof-record' }, [
              el('dt', {}, 'Type'), el('dd', {}, el('code', {}, 'TXT')),
              el('dt', {}, 'Host / name'), el('dd', {}, [el('code', {}, hostLabel), button('Copy host name', () => copyDNSValue(hostLabel, 'Host name'))]),
              el('dt', {}, 'Full DNS name'), el('dd', {}, [el('code', {}, fullTXTName), button('Copy full name', () => copyDNSValue(fullTXTName, 'Full DNS name'))]),
              el('dt', {}, 'Value'), el('dd', {}, [el('code', {}, result.txt_value), button('Copy TXT value', () => copyDNSValue(result.txt_value, 'TXT value'))]),
            ]),
            domainClaimButton,
            domainProofOutput,
          );
          domainClaimButton.textContent = 'Check TXT record';
          domainProofOutput.textContent = 'After adding the record, check it here. The site is not created until ownership is verified.';
        } catch (error) {
          domainProofOutput.textContent = `Could not prepare domain verification: ${error.message}`;
        }
      });
      domainProof = el('section', {
        className: 'import-note site-domain-proof',
        'aria-labelledby': 'siteDomainProofHeading',
      }, [
        el('strong', { id: 'siteDomainProofHeading' }, 'Verify this domain before creating WordPress'),
        el('p', {}, 'You’ll add one DNS TXT verification record to prove you control this domain. This does not change your existing website, email, or nameservers.'),
        el('ol', { className: 'site-domain-proof-steps' }, [
          el('li', {}, 'Open DNS settings at the company that manages this domain’s nameservers. This is often your domain registrar.'),
          el('li', {}, 'Add the TXT record StePanel provides below.'),
          el('li', {}, 'Return here and choose “Check TXT record”. DNS updates can take a little while to appear.'),
        ]),
        domainClaimButton,
        domainProofOutput,
      ]);
      wordpressFields.insertBefore(domainProof, wordpressInputs[0]?.closest('.field') || null);
      const invalidateDomainProof = () => {
        if (domainClaimKey && domainIdentity() !== domainClaimKey) {
          domainClaim = null;
          domainClaimKey = '';
          verifiedDomainKey = '';
          resetDomainProof('The website name or domain changed. Request and verify a new DNS TXT record.');
          updateTemplateFields();
        }
      };
      domainInput.addEventListener('input', invalidateDomainProof);
      siteNameInput.addEventListener('input', invalidateDomainProof);
      createForm.addEventListener('reset', () => window.setTimeout(() => {
        domainClaim = null;
        domainClaimKey = '';
        verifiedDomainKey = '';
        resetDomainProof();
        updateTemplateFields();
      }, 0));
    }
    const adminPassword = createForm.elements.admin_password;
    const passwordSaved = createForm.elements.password_saved;
    const validateAdminPassword = window.StepanelAPI.bindPasswordPolicy(adminPassword, 20, 72);
    const generatePasswordButton = createForm.querySelector('#generateWordPressPassword');
    const togglePasswordButton = createForm.querySelector('#toggleWordPressPassword');
    const copyPasswordButton = createForm.querySelector('#copyWordPressPassword');
    if (adminPassword && generatePasswordButton) {
      generatePasswordButton.disabled = !window.crypto || typeof window.crypto.getRandomValues !== 'function' || typeof window.btoa !== 'function';
      generatePasswordButton.title = generatePasswordButton.disabled
        ? 'Secure password generation is unavailable in this browser context.'
        : 'Generate a random 24-character password in this browser.';
      generatePasswordButton.addEventListener('click', () => {
        if (generatePasswordButton.disabled) return;
        const random = new Uint8Array(18);
        window.crypto.getRandomValues(random);
        adminPassword.value = window.btoa(String.fromCharCode(...random));
        adminPassword.dispatchEvent(new Event('input', { bubbles: true }));
        if (createStatus) createStatus.textContent = 'A strong password was generated. Show it and save it in your password manager before creating the site.';
      });
    }
    adminPassword?.addEventListener('input', () => {
      if (passwordSaved) passwordSaved.checked = false;
    });
    if (adminPassword && togglePasswordButton) {
      togglePasswordButton.addEventListener('click', () => {
        const reveal = adminPassword.type === 'password';
        adminPassword.type = reveal ? 'text' : 'password';
        togglePasswordButton.textContent = reveal ? 'Hide' : 'Show';
        togglePasswordButton.setAttribute('aria-pressed', String(reveal));
      });
    }
    if (adminPassword && copyPasswordButton) {
      copyPasswordButton.addEventListener('click', async () => {
        if (!adminPassword.value) {
          if (createStatus) createStatus.textContent = 'Generate or enter a password first.';
          return;
        }
        if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') {
          if (createStatus) createStatus.textContent = 'Clipboard access is unavailable here. Show the password and copy it manually.';
          return;
        }
        try {
          await navigator.clipboard.writeText(adminPassword.value);
          if (createStatus) createStatus.textContent = 'Password copied. Save it in your password manager before creating the site.';
        } catch (error) {
          if (createStatus) createStatus.textContent = 'Could not copy automatically. Show the password and copy it manually.';
        }
      });
    }
    const updateTemplateFields = () => {
      const wordpress = templateSelect.value === 'wordpress';
      if (passwordSaved) {
        passwordSaved.disabled = !wordpress;
      }
      if (createButton && !isAdministrator) createButton.textContent = wordpress ? 'Create WordPress site' : 'Create blank website';
      const kind = siteKindSelect?.value || '';
      const explicitAddon = kind === 'addon' || kind === 'subdomain';
      const automaticAddon = kind === '' && !isAdministrator && currentActiveSiteCount > 0;
      const placementNeedsDomain = explicitAddon || automaticAddon;
      // A hidden fieldset is also disabled, so its inputs never take part
      // in native validation for another template.
      if (wordpressFields) {
        wordpressFields.hidden = !wordpress;
        wordpressFields.disabled = !wordpress;
      }
      Object.entries(deploymentFieldsets).forEach(([name, fieldset]) => {
        if (!fieldset) return;
        const selected = templateSelect.value === name;
        fieldset.hidden = !selected;
        fieldset.disabled = !selected;
        deploymentRequired[name].forEach((field) => { if (createForm.elements[field]) createForm.elements[field].required = selected; });
      });
      domainInput.required = wordpress || templateSelect.value === 'node' || placementNeedsDomain;
      if (domainHint) {
        domainHint.textContent = wordpress
          ? 'Enter only the domain, such as example.com, without https:// or a path. Before creating WordPress, make sure the domain points to this server and web traffic is allowed.'
          : templateSelect.value === 'node'
            ? 'Required. Enter the domain visitors will use to reach the application, such as app.example.com, without https:// or a path. StePanel routes it to the application’s local port.'
          : placementNeedsDomain
            ? 'Required for this addon or subdomain. Enter only the domain, such as shop.example.com, without https:// or a path. After setup, point the domain to your hosting server.'
            : 'A domain is optional for a blank primary website. Leaving it empty means the new site does not connect a domain yet. Add one from the Domains tab later, or enter only a domain such as example.com without https:// or a path.';
      }
      const collectWordPressCredentials = wordpress && (isAdministrator || verifiedDomainKey === domainIdentity());
      if (passwordSaved) passwordSaved.required = collectWordPressCredentials;
      wordpressInputs.forEach((input) => {
        input.required = collectWordPressCredentials;
        const fieldNode = input.closest('.field');
        if (fieldNode) fieldNode.hidden = wordpress && !isAdministrator && !collectWordPressCredentials;
      });
      validateAdminPassword?.();
      if (domainProof) domainProof.hidden = !wordpress;
    };
    templateSelect.addEventListener('input', () => {
      templateSelect.dataset.userSelected = 'true';
    });
    templateSelect.addEventListener('change', updateTemplateFields);
    siteKindSelect?.addEventListener('change', updateTemplateFields);
    updateTemplateFields();
    createForm.addEventListener('submit', withBusySubmit(async (event) => {
      event.preventDefault();
      const site = createForm.elements.site.value.trim();
      const template = createForm.elements.template.value;
      // Where the site lives in its hosting account (ADR-0007).
      const optional = (name) => (createForm.elements[name] ? createForm.elements[name].value.trim() : '');
      const placement = { account: optional('account'), kind: optional('kind'), domain: optional('domain').toLowerCase() };
      const wordpress = template === 'wordpress' ? {
        title: optional('title'),
        admin_user: optional('admin_user'),
        admin_email: optional('admin_email'),
        admin_password: createForm.elements.admin_password.value,
      } : {};
      if (template === 'wordpress') {
        if (!isAdministrator && verifiedDomainKey !== domainIdentity()) {
          createStatus.textContent = 'Verify control of this domain first: add the DNS TXT record shown below, then check it before creating WordPress.';
          domainProof?.scrollIntoView({ behavior: 'smooth', block: 'center' });
          domainClaimButton?.focus();
          return;
        }
        if (passwordSaved && !passwordSaved.checked) {
          createStatus.textContent = 'Save this WordPress password in your password manager, then confirm below before starting installation.';
          passwordSaved.focus();
          return;
        }
        const confirmed = await confirmDangerous({
          title: isAdministrator ? `Create WordPress site ${site}?` : `Create WordPress site for ${placement.domain}?`,
          message: isAdministrator
            ? `StePanel will set up WordPress and its database for ${placement.domain}, connect the domain, enable HTTPS, and create the first backup of the website and database. Set the domain’s A record to the IPv4 address from your hosting provider; add an AAAA record only if your provider gave you an IPv6 address for this server. Make sure inbound ports 80 and 443 are reachable. StePanel verifies TXT ownership but cannot verify public routing or firewall reachability from this form.`
            : `StePanel will set up WordPress, its database, HTTPS, and the first backup for ${placement.domain}. Before visitors can reach the site, point the domain to the IPv4 address from your hosting provider. Add an IPv6 address only if they gave you one. Ask your hosting provider for the address or for help if the site does not open after the domain updates.`,
          confirmText: site,
          typedConfirmation: isAdministrator,
          actionLabel: 'Create WordPress site',
        });
        if (!confirmed) return;
      }
      createStatus.textContent = `Queuing ${site}…`;
      let queued = null;
      const deployment = template === 'git'
        ? { repository: optional('repository'), ...(optional('ref') ? { ref: optional('ref') } : {}) }
        : template === 'node'
          ? { node_version: optional('node_version'), port: Number(optional('port')), backend: optional('backend') }
          : {};
      const createRequest = { site, template, ...placement, ...wordpress, ...deployment };
      try {
        const operation = await api.postOperation('/api/sites', createRequest);
        // The customer confirms the password was saved before starting this
        // durable operation. Drop the plaintext as soon as the server accepts
        // the job; a browser refresh cannot lose the only copy.
        createRequest.admin_password = '';
        wordpress.admin_password = '';
        if (adminPassword) adminPassword.value = '';
        queued = operation.data;
        createStatus.textContent = `Creating ${site}: setting up your website…`;
        // Use the shared durable-job waiter: it reconciles events against the
        // authoritative API and retries transient status-read failures. A
        // status outage must never make an accepted create look rejected.
        const job = await window.StepanelJobs.wait(queued.job_id);
        await operation.clear();
        if (job.state !== 'completed') {
          const activityHref = isAdministrator ? '#jobs' : '#activity';
          const activityLabel = isAdministrator ? 'Recent jobs' : 'Activity';
          createStatus.replaceChildren(
            document.createTextNode(`StePanel could not finish setting up ${site} (${job.state}).${job.error ? ` ${job.error}.` : ''} Review `),
            el('a', { href: activityHref }, activityLabel),
            document.createTextNode(' before retrying. If the operation says recovery is required, ask your hosting provider to review it.'),
          );
          return;
        }
        const result = job.output || {};
        if (template === 'wordpress') {
          const domain = result.domain || placement.domain;
          const httpsStatus = isAdministrator
            ? 'Public access is a separate step. Check DNS and HTTPS in Domains, then confirm the page opens securely from your browser.'
            : 'Before visitors can reach the site, check DNS and HTTPS in Domains. Confirm the page opens without a browser warning; contact your hosting provider if it does not.';
          const backupStatus = result.recovery_verified_at
            ? `Your website and database backup is readable. It was checked on ${new Date(result.recovery_verified_at).toLocaleString()}. This check does not test restoring the full website.`
            : 'Check Backups for the status of your first website and database backup.';
          const scheduleStatus = result.backup_schedule
            ? 'Automatic daily backups are scheduled; the latest 7 are kept.'
            : 'Check Backups to confirm your automatic backup schedule.';
          createStatus.replaceChildren(
            document.createTextNode(`WordPress is installed for ${domain}. Your administrator password was saved before setup began. ${httpsStatus} ${backupStatus} ${scheduleStatus} `),
            el('a', { href: workspaceHash(site, 'domains') }, 'Manage domain setup'),
            document.createTextNode(' · '),
            el('a', { href: workspaceHash(site, 'overview') }, 'Open site overview for the verified WordPress login link'),
            document.createTextNode(' · '),
            el('a', { href: workspaceHash(site, 'backups') }, 'Review backups'),
            document.createTextNode('.'),
          );
        } else if (template === 'git' || template === 'node') {
          // The creation job queues the deployment before it commits and
          // names it in its result.
          let deploymentJob = null;
          if (result.deployment_job_id) {
            createStatus.textContent = `${site} exists. Deploying ${template === 'git' ? 'the repository' : 'the Node.js application'}…`;
            deploymentJob = await window.StepanelJobs.wait(result.deployment_job_id);
          }
          if (!deploymentJob) {
            createStatus.textContent = `${site} was created, but its result names no deployment job. Deploy the site from its workspace.`;
          } else if (deploymentJob.state === 'completed') {
            createStatus.replaceChildren(
              document.createTextNode(template === 'git' ? `${site} is ready and the repository is deployed. To connect a domain, open ` : `${site} is ready and its starter application is answering. Replace package.json and server.js with your application, then deploy again. Check its route in `),
              el('a', { href: workspaceHash(site, 'domains') }, 'Domains'),
              document.createTextNode('.'),
            );
          } else {
            createStatus.replaceChildren(
              document.createTextNode(`${site} was created, but its deployment did not finish (${deploymentJob.state}).${deploymentJob.error ? ` ${deploymentJob.error}.` : ''} Review `),
              el('a', { href: '#jobs' }, 'Recent jobs'),
              document.createTextNode(', then deploy again from the site.'),
            );
          }
        } else {
          createStatus.replaceChildren(
            document.createTextNode(`${site} is ready. `),
            el('a', { href: '#files', onClick: () => window.StepanelPanel?.selectFilesSite(site) }, 'Open Files'),
            document.createTextNode(' to upload your website files, or use SFTP. To connect a domain, '),
            el('a', { href: workspaceHash(site, 'domains') }, 'open Domains'),
            document.createTextNode('.'),
          );
        }
        createForm.reset();
        updateTemplateFields();
        try {
          if (!isAdministrator && window.StepanelPanel?.refreshHosting) {
            const filesReady = await window.StepanelPanel.refreshHosting(site);
            if (!filesReady) createStatus.append(document.createTextNode(' Files could not be refreshed for this website yet. Reload the page before uploading files.'));
          }
          await refreshGrid();
          openWorkspace(site, template === 'wordpress' ? 'domains' : 'journey');
        } catch (error) {
          createStatus.append(document.createTextNode(` The site was created, but its list could not refresh: ${error.message}`));
        }
      } catch (error) {
        if (!queued && error.status === 409 && error.data?.code === 'idempotency_conflict') {
          showCreationConflict(site, createRequest, createStatus);
          return;
        }
        // The job was accepted before waiting began. Preserve that fact and
        // give the operator a route to its durable record instead of implying
        // the site creation itself failed.
        createStatus.textContent = queued
          ? `Site creation was accepted as job ${queued.job_id}, but its status could not be confirmed. Check Operations before retrying. ${error.message}`
          : error.message;
      }
    }));
  }

  // A retry reuses its operation key so a lost response never queues a
  // duplicate. If the details changed (for example a new WordPress password),
  // the server refuses the key and names the request it already accepted.
  // Offer that request, or a deliberate new one; never drop the key silently.
  function showCreationConflict(site, createRequest, createStatus) {
    const activityHref = isAdministrator ? '#jobs' : '#activity';
    const restart = el('button', { type: 'button', className: 'secondary' }, 'Start a new request');
    restart.addEventListener('click', async () => {
      const confirmed = await confirmDangerous({
        title: `Start a new request for ${site}?`,
        message: `StePanel already accepted a request to create ${site}. Check it in ${isAdministrator ? 'Recent jobs' : 'Activity'} first. Start a new request only if that one failed or was cancelled; if it is still running or finished, the new request is refused because ${site} is busy or already exists.`,
        actionLabel: 'Start a new request',
        typedConfirmation: false,
      });
      if (!confirmed) return;
      await api.clearOperationKey('/api/sites', createRequest);
      createStatus.textContent = `Starting a new request for ${site}…`;
      createForm.requestSubmit();
    });
    createStatus.replaceChildren(
      document.createTextNode(`A request to create ${site} was already accepted with different details, such as another WordPress password. `),
      el('a', { href: activityHref }, 'Open the earlier request'),
      document.createTextNode(' to follow it, or '),
      restart,
      document.createTextNode('.'),
    );
  }

  let gridLoaded = false;
  let gridLoadPromise = null;
  const refreshGrid = () => {
    if (gridLoadPromise) return gridLoadPromise;
    gridLoadPromise = loadGrid()
      .then(() => { gridLoaded = true; })
      .catch((error) => {
        gridLoaded = false;
        showGridError(error);
        throw error;
      })
      .finally(() => { gridLoadPromise = null; });
    return gridLoadPromise;
  };
  const ensureGrid = () => gridLoaded ? Promise.resolve() : refreshGrid();
  const initialWorkspace = parseWorkspaceHash();
  if (initialWorkspace) openWorkspace(initialWorkspace.site, initialWorkspace.tab, { pushHistory: false });
  if (isAdministrator || (!initialWorkspace && location.hash === '#websites')) {
    ensureGrid().catch(() => {});
  }
  window.addEventListener('hashchange', () => {
    if (!isAdministrator && location.hash === '#websites') ensureGrid().catch(() => {});
  });
})();
