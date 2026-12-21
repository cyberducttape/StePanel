// Site workspace: the tab list, the workspace router, the site grid, and the
// create form. The tabs and shared helpers come from the sites-*.js scripts,
// which the pages load before this one: sites-kit.js first, then
// sites-wordpress.js, sites-recovery.js, sites-hosting.js,
// sites-operations.js, and sites-overview.js.
(() => {
  'use strict';

  const shared = window.StepanelSiteWorkspace;
  if (!shared) return;
  const {
    accountRole, api, badge, button, can, confirmDangerous, deleteJSON, detail,
    el, field, formatAge, formatBytes, getJSON, grid, gridStatus,
    isAdministrator, patchJSON, plural, postJSON, publicIPv4, putJSON,
    renderBackupsTab, renderDatabasesTab, renderDeploymentsTab,
    renderDomainsTab, renderLifecycleTab, renderLogsTab, renderOverviewTab,
    renderRuntimeTab, renderSecurityTab, renderSettingsTab, renderTasksTab,
    renderWorkersTab, runOperation, statusOutput, webserver, withBusySubmit,
    workspaceHash,
  } = shared;
  // Every script has registered; nothing may replace a shared name now.
  Object.freeze(shared);

  let currentActiveSiteCount = null;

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
