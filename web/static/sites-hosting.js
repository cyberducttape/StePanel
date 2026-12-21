// Domains, Runtime, Deployments, and Databases tabs.
// Loaded after sites-kit.js, which provides the shared helpers; see sites.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    api, el, errorState, field, formatBytes, runOperation, webserver,
    withGenerateButton,
  } = shared;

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


  Object.assign(shared, {
    vhostConfigName, renderDomainsTab, renderDomainConnectionCheck,
    renderRuntimeTab, renderDeploymentsTab, renderDatabasesTab,
  });
})();
