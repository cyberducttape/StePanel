(() => {
  'use strict';
  const panel = document.querySelector('.account-panel');
  if (!panel) return;
  const status = document.querySelector('#accountStatus');
  const actionStatus = document.querySelector('#accountActionStatus');
  const api = window.StepanelAPI;
  const set = (id, value) => { const node = document.querySelector(`#${id}`); if (node) node.textContent = value; };
  const promptSignInAgain = () => {
    const prompt = document.querySelector('#accountReauthenticate');
    if (prompt) prompt.hidden = false;
  };
  const openRequiredCredentialSetup = (passwordRequired, mfaRequired) => {
    const passwordDetails = document.querySelector('#accountPasswordForm')?.closest('details');
    const mfaDetails = document.querySelector('#accountMFASetup');
    if (passwordRequired && passwordDetails) passwordDetails.open = true;
    if (mfaRequired && mfaDetails) mfaDetails.open = true;
  };
  openRequiredCredentialSetup(
    document.body.dataset.passwordResetRequired === 'true',
    document.body.dataset.mfaEnrollmentRequired === 'true',
  );
  const renderPlanResources = (data) => {
    const container = document.querySelector('#accountPlanResources');
    if (!container) return;
    const resources = [
      ['CPU allowance', `${data.cpu_percent}%`],
      ['Memory per website', `${data.memory_mb} MB`],
      ['Storage per website', `${data.disk_mb} MB`],
      ['Files and folders limit', Number(data.inodes || 0).toLocaleString()],
      ['Running process limit', Number(data.tasks_max || 0).toLocaleString()],
      ['Redis cache memory', `${data.redis_memory_mb} MB`],
    ];
    container.replaceChildren(...resources.map(([label, value]) => {
      const card = document.createElement('article'); card.className = 'account-resource-card';
      const labelNode = document.createElement('span'); labelNode.className = 'metric-label'; labelNode.textContent = label;
      const valueNode = document.createElement('strong'); valueNode.textContent = value;
      card.append(labelNode, valueNode);
      return card;
    }));
  };
  const load = async () => {
    try {
      const data = await api.get('/api/account/me', { errorMessage: 'Account details unavailable' });
      set('accountPlan', data.plan);
      set('accountRole', `Account ${data.role || 'owner'}`);
      const roleScopes = {
        developer: new Set(['site:read', 'site:deploy', 'deploy:write', 'environment:read', 'environment:write', 'logs:read', 'backup:read', 'backup:create', 'database:read', 'redis:read', 'files:read', 'files:write']),
        viewer: new Set(['site:read', 'environment:read', 'backup:read', 'database:read', 'redis:read', 'logs:read', 'files:read']),
      }[data.role];
      if (roleScopes) document.querySelectorAll('#accountTokenForm input[name="scope"]').forEach((input) => {
        input.disabled = !roleScopes.has(input.value);
        if (input.disabled) input.checked = false;
      });
      set('accountCreated', `Created ${new Date(data.created_at).toLocaleDateString()}`);
      set('accountSites', `${data.sites_used} / ${data.site_limit}`);
      set('accountSitesLimit', `${data.site_limit} site${data.site_limit === 1 ? '' : 's'} included · ${data.sites_percent || 0}% used`);
      set('accountDatabases', `${data.databases_used} / ${data.database_limit}`);
      const databaseLimit = `${data.database_limit} database${data.database_limit === 1 ? '' : 's'} included · ${data.databases_percent || 0}% used`;
      const inventoryUpdatedAt = data.database_inventory_updated_at
        ? new Date(data.database_inventory_updated_at).toLocaleString()
        : '';
      const databaseLimitNote = document.querySelector('#accountDatabasesLimit');
      if (databaseLimitNote) {
        databaseLimitNote.textContent = data.database_inventory_stale
          ? `Last known count${inventoryUpdatedAt ? ` · last checked ${inventoryUpdatedAt}` : ''} · ${databaseLimit}`
          : databaseLimit;
        databaseLimitNote.classList.toggle('warning', Boolean(data.database_inventory_stale));
      }
      const sitesBar = document.querySelector('#accountSitesBar');
      const databasesBar = document.querySelector('#accountDatabasesBar');
      const markUsage = (bar, percent, label) => {
        if (!bar) return;
        const value = Math.min(100, percent || 0);
        bar.style.width = `${value}%`;
        bar.parentElement.classList.toggle('warning', value >= (data.warning_threshold_percent || 80));
        bar.parentElement.classList.toggle('critical', value >= (data.critical_threshold_percent || 95));
        bar.parentElement.setAttribute('role', 'progressbar');
        bar.parentElement.setAttribute('aria-valuenow', String(value));
        bar.parentElement.setAttribute('aria-valuemin', '0');
        bar.parentElement.setAttribute('aria-valuemax', '100');
        bar.parentElement.setAttribute('aria-label', label);
      };
      markUsage(sitesBar, data.sites_percent, 'Sites used of plan limit');
      markUsage(databasesBar, data.databases_percent, 'Databases used of plan limit');
      renderPlanResources(data);
      set('accountMFA', data.mfa_enabled ? 'Two-step sign-in on' : 'Set up two-step sign-in');
      const mfaSummary = document.querySelector('#accountMFASetup > summary');
      const mfaInstructions = document.querySelector('#accountMFAInstructions');
      const mfaSetupButton = document.querySelector('#beginMFASetup');
      const mfaSubmitButton = document.querySelector('#accountMFAForm button[type="submit"]');
      if (mfaSummary) mfaSummary.textContent = data.mfa_enabled ? 'Replace authenticator app' : 'Set up two-step sign-in';
      if (mfaInstructions) mfaInstructions.textContent = data.mfa_enabled
        ? 'To switch apps, confirm your password and a current code from your existing app. Then scan the new QR code and enter its current code.'
        : 'Use an authenticator app to create a changing sign-in code. You’ll enter this code after your password when you sign in.';
      if (mfaSetupButton) mfaSetupButton.textContent = data.mfa_enabled ? 'Replace authenticator app' : 'Set up authenticator app';
      if (mfaSubmitButton) mfaSubmitButton.textContent = data.mfa_enabled
        ? 'Verify and replace authenticator app'
        : 'Verify and turn on two-step sign-in';
      const passwordResetRequired = data.password_reset_required || document.body.dataset.passwordResetRequired === 'true';
      const mfaEnrollmentRequired = data.mfa_enrollment_required || document.body.dataset.mfaEnrollmentRequired === 'true';
      set('accountSecurityNote', passwordResetRequired ? 'Password update required.' : (mfaEnrollmentRequired ? 'Set up your authenticator to secure sign-in.' : 'Your sign-in protects this hosting account.'));
      openRequiredCredentialSetup(passwordResetRequired, mfaEnrollmentRequired);
      ['accountPasswordCurrentTOTPField', 'accountMFACurrentTOTPField'].forEach((id) => {
        const field = document.querySelector(`#${id}`);
        if (field) {
          field.hidden = !data.mfa_enabled;
          const input = field.querySelector('input');
          if (input) input.required = Boolean(data.mfa_enabled);
        }
      });
      const recoveryTOTP = document.querySelector('#accountRecoveryCurrentTOTP');
      const recoveryTOTPField = document.querySelector('#accountRecoveryCurrentTOTPField');
      if (recoveryTOTP && recoveryTOTPField) {
        recoveryTOTPField.hidden = !data.mfa_enabled;
        recoveryTOTP.required = Boolean(data.mfa_enabled);
      }
      const recoveryDetails = document.querySelector('#accountRecoveryCodes');
      if (recoveryDetails) recoveryDetails.hidden = !data.mfa_enabled;
      if (team && data.role === 'owner') { team.hidden = false; loadMembers(); }
      if (status) status.textContent = data.suspended ? 'Account suspended' : 'Account active';
    } catch (error) { if (status) status.textContent = error.message; }
  };
  const tokenStatus = document.querySelector('#accountTokenStatus');
  const tokenList = document.querySelector('#accountTokenList');
  const activityList = document.querySelector('#accountActivityList');
  const team = document.querySelector('#accountTeam');
  const memberList = document.querySelector('#accountMemberList');
  const memberStatus = document.querySelector('#accountMemberStatus');
  const securityStatus = document.querySelector('#accountSecurityStatus');
  const loadMembers = async () => {
    if (!memberList) return;
    try {
      const data = await api.get('/api/account/members', { errorMessage: 'Team members unavailable' });
      memberList.replaceChildren();
      if (!(data.members || []).length) { memberList.textContent = 'No team members have been added.'; return; }
      data.members.forEach((member) => {
        const row = document.createElement('div'); row.className = 'token-row';
        const detail = document.createElement('span'); detail.textContent = `${member.username} · ${member.role} · ${member.mfa_enabled ? 'Two-step sign-in set up' : 'Authenticator setup needed'}${member.suspended ? ' · suspended' : ''}`;
        const actions = document.createElement('span'); actions.className = 'account-inventory-actions';
        const role = document.createElement('select'); role.className = 'member-role'; role.setAttribute('aria-label', `Role for ${member.username}`);
        ['manager', 'developer', 'viewer'].forEach((value) => {
          const option = document.createElement('option'); option.value = value; option.textContent = value[0].toUpperCase() + value.slice(1); option.selected = value === member.role; role.append(option);
        });
        const saveRole = document.createElement('button'); saveRole.type = 'button'; saveRole.className = 'quiet-action'; saveRole.textContent = 'Save role';
        saveRole.addEventListener('click', async () => {
          saveRole.disabled = true;
          try {
            await api.request(`/api/account/members/${encodeURIComponent(member.username)}`, { method: 'PATCH', json: { role: role.value }, errorMessage: 'Could not update member role' });
            await loadMembers();
          } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
          finally { saveRole.disabled = false; }
        });
        const suspend = document.createElement('button'); suspend.type = 'button'; suspend.className = 'quiet-action'; suspend.textContent = member.suspended ? 'Unsuspend' : 'Suspend';
        suspend.addEventListener('click', async () => {
          suspend.disabled = true;
          try {
            await api.request(`/api/account/members/${encodeURIComponent(member.username)}`, { method: 'PATCH', json: { suspended: !member.suspended }, errorMessage: 'Could not update member' });
            await loadMembers();
          } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
          finally { suspend.disabled = false; }
        });
        const remove = document.createElement('button'); remove.type = 'button'; remove.className = 'quiet-action danger'; remove.textContent = 'Remove';
        remove.addEventListener('click', async () => {
          const confirmed = await window.StepanelUI.confirmDangerous({
            title: `Remove ${member.username}?`,
            message: 'This person will immediately lose access to every website assigned to this account. Their sign-in sessions and automation tokens will stop working.',
            facts: [['Member', member.username], ['Role', member.role || 'member']],
            confirmText: member.username,
            actionLabel: 'Remove member',
          });
          if (!confirmed) return;
          remove.disabled = true;
          try {
            await api.request(`/api/account/members/${encodeURIComponent(member.username)}`, { method: 'DELETE', errorMessage: 'Could not remove member' });
            await loadMembers();
          } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
          finally { remove.disabled = false; }
        });
        actions.append(role, saveRole, suspend, remove); row.append(detail, actions); memberList.append(row);
      });
    } catch (error) { memberList.textContent = error.message; }
  };
  const loadSecurity = async () => {
    if (!securityStatus) return;
    try {
      const data = await api.get('/api/account/security', { errorMessage: 'Token security unavailable' });
      if (data.has_legacy_tokens) {
        securityStatus.textContent = `${data.legacy_count} legacy token${data.legacy_count === 1 ? '' : 's'} need regeneration.`;
        securityStatus.classList.add('warning');
      } else {
        securityStatus.textContent = 'Token security is compliant.';
      }
    } catch (error) { securityStatus.textContent = error.message; }
  };
  const reviewSecurity = document.querySelector('#reviewTokenSecurity');
  if (reviewSecurity) reviewSecurity.addEventListener('click', () => {
    const tokenDetails = document.querySelector('.account-tokens');
    if (tokenDetails) tokenDetails.open = true;
    document.querySelector('.account-tokens')?.scrollIntoView({ behavior: 'smooth', block: 'center' });
    loadTokens();
  });
  const renderTokens = (items) => {
    if (!tokenList) return;
    tokenList.replaceChildren();
    if (!items.length) { tokenList.textContent = 'No automation tokens have been created.'; return; }
    items.forEach((token) => {
      const row = document.createElement('div'); row.className = 'token-row';
      const expiry = token.expires_at ? ` · expires ${new Date(token.expires_at * 1000).toLocaleDateString()}` : ' · no expiry';
      const state = token.revoked_at ? ' · revoked' : '';
      const detail = document.createElement('span'); detail.textContent = `${token.name} · ${token.prefix}… · ${(token.scopes || []).join(', ') || 'legacy'}${expiry}${state}`;
      const revoke = document.createElement('button'); revoke.type = 'button'; revoke.className = 'quiet-action danger'; revoke.textContent = 'Revoke';
      revoke.addEventListener('click', async () => {
        revoke.disabled = true;
        try {
          await api.request(`/api/account/tokens/${encodeURIComponent(token.id)}`, { method: 'DELETE', errorMessage: 'Could not revoke token' });
          await loadTokens();
        } catch (error) { if (tokenStatus) tokenStatus.textContent = error.message; }
        finally { revoke.disabled = false; }
      });
      row.append(detail, revoke); tokenList.append(row);
    });
  };
  const loadTokens = async () => {
    if (!tokenList) return;
    try {
      const data = await api.get('/api/account/tokens', { errorMessage: 'Token list unavailable' });
      renderTokens(data.tokens || []);
    } catch (error) { tokenList.textContent = error.message; }
  };
  const loadActivity = async () => {
    if (!activityList) return;
    try {
      const data = await api.get('/api/account/activity?limit=8', { errorMessage: 'Activity unavailable' });
      activityList.replaceChildren();
      if (!(data.events || []).length) { activityList.textContent = 'No account activity recorded yet.'; return; }
      data.events.slice().reverse().forEach((event) => {
        const row = document.createElement('div'); row.className = 'token-row';
        const when = new Date(event.time).toLocaleString();
        row.textContent = `${when} · ${event.action} · ${event.target}`;
        activityList.append(row);
      });
    } catch (error) { activityList.textContent = error.message; }
  };
  const tokenForm = document.querySelector('#accountTokenForm');
  const expiryInput = document.querySelector('#accountTokenExpiry');
  if (expiryInput) expiryInput.min = new Date().toISOString().slice(0, 10);
  if (tokenForm) tokenForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = tokenForm.querySelector('button[type="submit"]'); button.disabled = true;
    if (tokenStatus) tokenStatus.textContent = 'Creating token…';
    try {
      const form = new FormData(tokenForm);
      const expiry = form.get('expires_at');
      const expiresAt = expiry ? Math.floor(new Date(`${expiry}T23:59:59Z`).getTime() / 1000) : null;
      const data = await api.request('/api/account/tokens', { method: 'POST', json: { name: form.get('name'), expires_at: expiresAt, scopes: form.getAll('scope') }, errorMessage: 'Could not create token' });
      tokenForm.reset();
      if (tokenStatus) tokenStatus.textContent = `Copy this token now; it will not be shown again: ${data.token}`;
      await loadTokens();
    } catch (error) { if (tokenStatus) tokenStatus.textContent = error.message; }
    finally { button.disabled = false; }
  });
  const tokenDetails = document.querySelector('.account-tokens');
  if (tokenDetails) tokenDetails.addEventListener('toggle', () => { if (tokenDetails.open) loadTokens(); });
  const memberForm = document.querySelector('#accountMemberForm');
  if (memberForm) {
    const memberPassword = memberForm.querySelector('#accountMemberPassword');
    const memberTOTP = memberForm.querySelector('#accountMemberTOTP');
    const generatePassword = memberForm.querySelector('#generateMemberPassword');
    const togglePassword = memberForm.querySelector('#toggleMemberPassword');
    const copyPassword = memberForm.querySelector('#copyMemberPassword');
    const generateTOTP = memberForm.querySelector('#generateMemberTOTP');
    const toggleTOTP = memberForm.querySelector('#toggleMemberTOTP');
    const copyTOTP = memberForm.querySelector('#copyMemberTOTP');
    api.bindPasswordPolicy(memberPassword, 20, 72);
    const setCopyAvailability = () => {
      if (copyPassword) copyPassword.disabled = !memberPassword.value;
      if (copyTOTP) copyTOTP.disabled = !memberTOTP.value;
    };
    const generateSecret = (input, length, alphabet) => {
      if (!window.crypto || typeof window.crypto.getRandomValues !== 'function') {
        throw new Error('Secure random generation is unavailable in this browser. Enter a value from your password manager.');
      }
      const bytes = window.crypto.getRandomValues(new Uint8Array(length));
      if (!alphabet) {
        input.value = window.btoa(String.fromCharCode(...bytes));
        input.dispatchEvent(new Event('input', { bubbles: true }));
        return;
      }
      let output = '';
      let buffer = 0;
      let bits = 0;
      for (const byte of bytes) {
        buffer = (buffer << 8) | byte;
        bits += 8;
        while (bits >= 5) {
          output += alphabet[(buffer >>> (bits - 5)) & 31];
          bits -= 5;
        }
      }
      if (bits) output += alphabet[(buffer << (5 - bits)) & 31];
      input.value = output;
      input.dispatchEvent(new Event('input', { bubbles: true }));
    };
    if (generatePassword) generatePassword.addEventListener('click', () => {
      try {
        generateSecret(memberPassword, 24);
        memberPassword.type = 'text';
        if (togglePassword) {
          togglePassword.textContent = 'Hide';
          togglePassword.setAttribute('aria-pressed', 'true');
        }
      } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
    });
    if (generateTOTP) generateTOTP.addEventListener('click', () => {
      try { generateSecret(memberTOTP, 20, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'); }
      catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
    });
    [[togglePassword, memberPassword], [toggleTOTP, memberTOTP]].forEach(([toggle, input]) => {
      if (!toggle) return;
      toggle.addEventListener('click', () => {
        const reveal = input.type === 'password';
        input.type = reveal ? 'text' : 'password';
        toggle.textContent = reveal ? 'Hide' : 'Show';
        toggle.setAttribute('aria-pressed', String(reveal));
      });
    });
    [[memberPassword, copyPassword, 'temporary password'], [memberTOTP, copyTOTP, 'authenticator setup key']].forEach(([input, copy, label]) => {
      if (!copy) return;
      copy.addEventListener('click', async () => {
        try {
          if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') throw new Error('Clipboard access is unavailable. Show and copy the value manually.');
          await navigator.clipboard.writeText(input.value);
          if (memberStatus) memberStatus.textContent = `${label[0].toUpperCase()}${label.slice(1)} copied. Share it with the member using a secure channel.`;
        } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
      });
    });
    memberPassword.addEventListener('input', setCopyAvailability);
    memberTOTP.addEventListener('input', setCopyAvailability);
    setCopyAvailability();
    memberForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = memberForm.querySelector('button[type="submit"]'); button.disabled = true;
    if (memberStatus) memberStatus.textContent = 'Adding team member…';
    try {
      const values = Object.fromEntries(new FormData(memberForm));
      const data = await api.request('/api/account/members', { method: 'POST', json: values, errorMessage: 'Could not add team member' });
      memberForm.reset();
      memberPassword.type = 'password';
      memberTOTP.type = 'password';
      if (togglePassword) {
        togglePassword.textContent = 'Show';
        togglePassword.setAttribute('aria-pressed', 'false');
      }
      if (toggleTOTP) {
        toggleTOTP.textContent = 'Show';
        toggleTOTP.setAttribute('aria-pressed', 'false');
      }
      setCopyAvailability();
      if (memberStatus) memberStatus.textContent = `${data.username} added as ${data.role}. Sign-in details were cleared; only the copies you saved can be shared with them.`;
      await loadMembers();
    } catch (error) { if (memberStatus) memberStatus.textContent = error.message; }
    finally { button.disabled = false; }
    });
  }
  const passwordForm = document.querySelector('#accountPasswordForm');
  if (passwordForm) {
    const passwordInput = passwordForm.querySelector('#accountPassword');
    const generatePassword = passwordForm.querySelector('#generateAccountPassword');
    const togglePassword = passwordForm.querySelector('#toggleAccountPassword');
    const copyPassword = passwordForm.querySelector('#copyAccountPassword');
    const passwordOutput = document.querySelector('#accountPasswordStatus');
    api.bindPasswordPolicy(passwordInput, 20, 72);
    if (generatePassword) {
      generatePassword.disabled = !window.crypto || typeof window.crypto.getRandomValues !== 'function' || typeof window.btoa !== 'function';
      generatePassword.title = generatePassword.disabled
        ? 'Secure password generation is unavailable in this browser context.'
        : 'Generate a random password in this browser.';
      generatePassword.addEventListener('click', () => {
        try {
          const bytes = window.crypto.getRandomValues(new Uint8Array(24));
          passwordInput.value = window.btoa(String.fromCharCode(...bytes));
          passwordInput.dispatchEvent(new Event('input', { bubbles: true }));
          passwordInput.type = 'text';
          togglePassword.textContent = 'Hide';
          togglePassword.setAttribute('aria-pressed', 'true');
          copyPassword.disabled = false;
          if (passwordOutput) passwordOutput.textContent = 'A strong password was generated. Save it in your password manager before changing your password.';
        } catch (_) {
          if (passwordOutput) passwordOutput.textContent = 'Could not generate a password. Enter one from your password manager instead.';
        }
      });
    }
    if (passwordInput && copyPassword) passwordInput.addEventListener('input', () => {
      copyPassword.disabled = !passwordInput.value;
    });
    if (togglePassword && passwordInput) togglePassword.addEventListener('click', () => {
      const reveal = passwordInput.type === 'password';
      passwordInput.type = reveal ? 'text' : 'password';
      togglePassword.textContent = reveal ? 'Hide' : 'Show';
      togglePassword.setAttribute('aria-pressed', String(reveal));
    });
    if (copyPassword && passwordInput) copyPassword.addEventListener('click', async () => {
      try {
        if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') throw new Error('Clipboard access is unavailable. Show and copy the password manually.');
        await navigator.clipboard.writeText(passwordInput.value);
        if (passwordOutput) passwordOutput.textContent = 'Password copied. Save it in your password manager.';
      } catch (error) {
        if (passwordOutput) passwordOutput.textContent = error.message;
      }
    });
    if (passwordForm) passwordForm.addEventListener('reset', () => window.setTimeout(() => {
      passwordInput.type = 'password';
      togglePassword.textContent = 'Show';
      togglePassword.setAttribute('aria-pressed', 'false');
      copyPassword.disabled = true;
    }, 0));
    passwordForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = passwordForm.querySelector('button[type="submit"]');
    const output = passwordOutput;
    button.disabled = true;
    if (output) output.textContent = 'Changing password…';
    try {
      const values = Object.fromEntries(new FormData(passwordForm));
      await api.request('/api/account/password', { method: 'POST', json: values, errorMessage: 'Could not change password' });
      passwordForm.reset();
      if (output) output.textContent = 'Password changed. Sign in again with your new password.';
      promptSignInAgain();
    } catch (error) { if (output) output.textContent = error.message; }
    finally { button.disabled = false; }
    });
  }
  const recoveryForm = document.querySelector('#accountRecoveryCodesForm');
  const recoveryResult = document.querySelector('#accountRecoveryCodesResult');
  const recoveryList = document.querySelector('#accountRecoveryCodesList');
  const recoveryOutput = document.querySelector('#accountRecoveryCodesStatus');
  if (recoveryForm) recoveryForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = recoveryForm.querySelector('button[type="submit"]');
    button.disabled = true;
    if (recoveryOutput) recoveryOutput.textContent = 'Generating new recovery codes…';
    try {
      const values = Object.fromEntries(new FormData(recoveryForm));
      const data = await api.request('/api/account/recovery-codes', { method: 'POST', json: values, errorMessage: 'Could not generate recovery codes' });
      if (!Array.isArray(data.recovery_codes) || data.recovery_codes.length !== 10) {
        if (recoveryResult) recoveryResult.hidden = true;
        throw new Error('The request may have replaced your codes, but the new codes were not received. Sign in again and generate another set.');
      }
      recoveryList.textContent = data.recovery_codes.join('\n');
      recoveryResult.hidden = false;
      recoveryForm.reset();
      if (recoveryOutput) recoveryOutput.textContent = 'New codes created. Save them before leaving this page.';
      promptSignInAgain();
    } catch (error) {
      if (recoveryOutput) {
        const existingCodesNote = recoveryResult && !recoveryResult.hidden
          ? ' Your previous codes remain visible, but we could not confirm whether they are still valid. Sign in with your authenticator and generate another set if needed.'
          : '';
        recoveryOutput.textContent = error.message + existingCodesNote;
      }
    }
    finally { button.disabled = false; }
  });
  const copyRecoveryCodes = document.querySelector('#copyAccountRecoveryCodes');
  if (copyRecoveryCodes) copyRecoveryCodes.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(recoveryList.textContent);
      if (recoveryOutput) recoveryOutput.textContent = 'Recovery codes copied. Store them somewhere private.';
    } catch (_) {
      if (recoveryOutput) recoveryOutput.textContent = 'Copy is unavailable. Select the codes and copy them manually.';
    }
  });
  const mfaSetupButton = document.querySelector('#beginMFASetup');
  const mfaEnrollment = document.querySelector('#accountMFAEnrollment');
  const mfaSecretInput = document.querySelector('#accountTOTPSecret');
  const mfaSecretDisplay = document.querySelector('#accountTOTPSecretDisplay');
  const mfaQRCode = document.querySelector('#accountMFAQRCode');
  const mfaCodeInput = document.querySelector('#accountTOTPCode');
  if (mfaSetupButton) mfaSetupButton.addEventListener('click', async () => {
    const output = document.querySelector('#accountMFAStatus');
    mfaSetupButton.disabled = true;
    if (output) output.textContent = 'Preparing a private authenticator setup…';
    try {
      const enrollment = await api.request('/api/account/mfa/setup', { method: 'POST', json: {}, errorMessage: 'Could not prepare authenticator setup' });
      if (!enrollment || !enrollment.secret || !enrollment.qr_data_url?.startsWith('data:image/png;base64,')) throw new Error('The authenticator setup response was incomplete. Try again.');
      mfaSecretInput.value = enrollment.secret;
      mfaSecretDisplay.textContent = enrollment.secret;
      mfaQRCode.src = enrollment.qr_data_url;
      mfaEnrollment.hidden = false;
      if (output) output.textContent = 'Scan this QR code with your authenticator app, then enter its current code to turn on two-step sign-in.';
      mfaCodeInput.focus();
    } catch (error) {
      if (output) output.textContent = error.message;
    } finally { mfaSetupButton.disabled = false; }
  });
  const copyMFASecret = document.querySelector('#copyAccountTOTPSecret');
  if (copyMFASecret) copyMFASecret.addEventListener('click', async () => {
    const output = document.querySelector('#accountMFAStatus');
    try {
      await navigator.clipboard.writeText(mfaSecretInput.value);
      if (output) output.textContent = 'Setup key copied. Keep it private.';
    } catch (_) {
      if (output) output.textContent = 'Copy is unavailable. Select the setup key and copy it manually.';
    }
  });
  const mfaForm = document.querySelector('#accountMFAForm');
  if (mfaForm) mfaForm.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = mfaForm.querySelector('button[type="submit"]');
    const output = document.querySelector('#accountMFAStatus');
    button.disabled = true;
    if (output) output.textContent = 'Saving authenticator setup…';
    try {
      const values = Object.fromEntries(new FormData(mfaForm));
      await api.request('/api/account/mfa', { method: 'POST', json: values, errorMessage: 'Could not configure MFA' });
      mfaForm.reset();
      mfaEnrollment.hidden = true;
      mfaQRCode.removeAttribute('src');
      mfaSecretDisplay.textContent = '';
      if (mfaSetupButton) mfaSetupButton.hidden = true;
      const mfaSetup = document.querySelector('#accountMFASetup');
      if (mfaSetup) mfaSetup.hidden = true;
      set('accountMFA', 'Two-step sign-in on');
      set('accountSecurityNote', 'Authenticator confirmed for this account.');
      if (output) output.textContent = 'Authenticator saved. Sign in again and enter a code from this app after your password. If you replaced an existing one, wait for its next code to appear; each 30-second code can be used only once.';
      promptSignInAgain();
    } catch (error) { if (output) output.textContent = error.message; }
    finally { button.disabled = false; }
  });
  const revoke = document.querySelector('#revokeOtherSessions');
  if (revoke) revoke.addEventListener('click', async () => {
    revoke.disabled = true;
    if (actionStatus) actionStatus.textContent = 'Signing out other sessions…';
    try {
      await api.request('/api/account/sessions/revoke', { method: 'POST', errorMessage: 'Could not revoke sessions' });
      if (actionStatus) actionStatus.textContent = 'Other sessions signed out.';
    } catch (error) { if (actionStatus) actionStatus.textContent = error.message; }
    finally { revoke.disabled = false; }
  });
  load();
  loadSecurity();
  loadActivity();
})();
