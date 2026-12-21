// WordPress website readiness checklist and administrator password reset form.
// Loaded after sites-kit.js, which provides the shared helpers; see sites.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    CREDENTIAL_FIELD, button, detail, el, field, statusOutput,
    withGenerateButton, wordpressResetOperations, workspaceHash,
  } = shared;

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


  Object.assign(shared, {
    loadWordPressDatabase, renderWordPressReadiness,
    wordpressPasswordResetForm,
  });
})();
