// Shared helpers for the site workspace scripts: API calls, element builders, form fields, formatting, and the account role checks.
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

  // Shared with the other site workspace scripts, which load after this one
  // (see sites.js). It exists only when the workspace elements are present.
  // Reading a name no script has registered throws, so a script loaded out
  // of order fails at once instead of leaving a tab broken until opened.
  window.StepanelSiteWorkspace = new Proxy({
    grid, gridStatus, detail, isAdministrator, accountRole,
    wordpressResetOperations, CREDENTIAL_FIELD, clearCredentialFields,
    attachedResetForms, cleanupDetachedWordPressResetForms,
    wordpressResetInFlight, webserver, publicIPv4, caddyCacheStatus,
    roleScopes, can, api, getJSON, postJSON, putJSON, patchJSON, deleteJSON,
    runOperation, withBusyClick, withBusySubmit, el, button, statusOutput,
    errorState, generateSecret, withGenerateButton, field, badge, plural,
    formatAge, formatBytes, confirmDangerous, websiteCacheControls,
    workspaceHash,
  }, {
    get(target, name) {
      if (typeof name === 'string' && !Object.prototype.hasOwnProperty.call(target, name)) {
        throw new Error(`site workspace: ${name} is not loaded; check the order of the sites-*.js scripts`);
      }
      return target[name];
    },
  });
})();
