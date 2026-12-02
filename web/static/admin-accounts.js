(() => {
  'use strict';
  const inventory = document.querySelector('#accountInventory');
  if (!inventory) return;
  const status = document.querySelector('#adminAccountStatus');
  const { request } = window.StepanelAPI;
  const render = (accounts) => {
    inventory.replaceChildren();
    if (!accounts.length) { inventory.textContent = 'No customer accounts provisioned.'; return; }
    accounts.forEach((account) => {
      const row = document.createElement('article'); row.className = 'account-inventory-row';
      const info = document.createElement('div');
      const title = document.createElement('strong'); title.textContent = account.username;
      const usage = account.usage ? ` · ${account.usage.sites_used}/${account.usage.site_limit} sites · ${account.usage.databases_used}/${account.usage.database_limit} databases` : '';
      const membership = account.role && account.role !== 'owner' ? ` · ${account.role} member of ${account.tenant_id || 'tenant'}` : '';
      const detail = document.createElement('small'); detail.textContent = `${account.plan}${usage}${membership} · ${account.mfa_enabled ? 'MFA enabled' : 'MFA required'}`;
      info.append(title, detail);
      const actions = document.createElement('div'); actions.className = 'account-inventory-actions';
      const state = document.createElement('span'); state.className = account.suspended ? 'status status-warn' : 'status status-ok'; state.textContent = account.suspended ? 'Suspended' : 'Active';
      const button = document.createElement('button'); button.type = 'button'; button.className = 'quiet-action'; button.textContent = account.suspended ? 'Unsuspend' : 'Suspend';
      button.addEventListener('click', async () => {
        button.disabled = true;
        try {
          const endpoint = account.suspended ? '/api/admin/unsuspend' : '/api/admin/suspend';
          const body = account.suspended ? { username: account.username } : { username: account.username, reason: 'Operator action from tenant inventory', permanent: false };
          await request(endpoint, { method: 'POST', json: body });
          await load();
        } catch (error) { if (status) status.textContent = error.message; }
        finally { button.disabled = false; }
      });
      if (!account.role || account.role === 'owner') {
        const edit = document.createElement('details'); edit.className = 'account-edit';
        const editSummary = document.createElement('summary'); editSummary.textContent = 'Edit plan and sites'; edit.append(editSummary);
        const editForm = document.createElement('form'); editForm.className = 'account-edit-form';
        const plan = document.createElement('select'); plan.name = 'plan';
        ['starter', 'professional', 'agency'].forEach((value) => { const option = document.createElement('option'); option.value = value; option.textContent = value; option.selected = value === account.plan; plan.append(option); });
        const sites = document.createElement('input'); sites.name = 'sites'; sites.value = (account.sites || []).join(', '); sites.placeholder = 'Assigned sites'; sites.pattern = '[a-z0-9_-]*(,\\s*[a-z0-9_-]+)*';
        const save = document.createElement('button'); save.type = 'submit'; save.className = 'quiet-action'; save.textContent = 'Save assignment';
        const output = document.createElement('output'); output.setAttribute('role', 'status');
        editForm.append(plan, sites, save, output); edit.append(editForm);
        editForm.addEventListener('submit', async (event) => {
          event.preventDefault(); save.disabled = true; output.textContent = 'Saving…';
          try {
            await request(`/api/accounts/${encodeURIComponent(account.username)}`, { method: 'PATCH', json: { plan: plan.value, sites: sites.value.split(',').map((site) => site.trim()).filter(Boolean) } });
            output.textContent = 'Assignment saved.'; await load();
          } catch (error) { output.textContent = error.message; }
          finally { save.disabled = false; }
        });
        actions.append(edit);
      }
      actions.prepend(state, button); row.append(info, actions); inventory.append(row);
    });
  };
  const load = async () => {
    try {
      const data = await request('/api/accounts');
      const accounts = await Promise.all((data.accounts || []).map(async (account) => {
        try { account.usage = await request(`/api/admin/plan-status?account=${encodeURIComponent(account.username)}`); } catch (_) { /* inventory remains useful if one usage query fails */ }
        return account;
      }));
      render(accounts);
      if (status) status.textContent = window.StepanelUI.plural(accounts.length, 'customer account');
    }
    catch (error) { if (status) status.textContent = error.message; inventory.textContent = 'Account inventory unavailable.'; }
  };
  const form = document.querySelector('#accountCreateForm');
  if (form) {
    const password = form.querySelector('#newAccountPassword');
    const totp = form.querySelector('#newAccountTOTP');
    const output = document.querySelector('#accountCreateStatus');
    const credentialsSaved = form.querySelector('#accountCredentialsSaved');
    const randomAvailable = window.crypto && typeof window.crypto.getRandomValues === 'function';
    const generatePassword = form.querySelector('#generateAccountPassword');
    const togglePassword = form.querySelector('#toggleAccountPassword');
    const copyPassword = form.querySelector('#copyAccountPassword');
    const generateTOTP = form.querySelector('#generateAccountTOTP');
    const copyTOTP = form.querySelector('#copyAccountTOTP');

    if (generatePassword) {
      generatePassword.disabled = !randomAvailable || typeof window.btoa !== 'function';
      generatePassword.addEventListener('click', () => {
        if (generatePassword.disabled) return;
        const bytes = new Uint8Array(24);
        window.crypto.getRandomValues(bytes);
        password.value = window.btoa(String.fromCharCode(...bytes)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
        if (credentialsSaved) credentialsSaved.checked = false;
        if (output) output.textContent = 'A strong password was generated. Copy it before creating the account.';
      });
    }
    if (togglePassword) togglePassword.addEventListener('click', () => {
      const reveal = password.type === 'password';
      password.type = reveal ? 'text' : 'password';
      togglePassword.textContent = reveal ? 'Hide' : 'Show';
      togglePassword.setAttribute('aria-pressed', String(reveal));
    });
    const copySecret = async (input, label) => {
      if (!input.value) {
        if (output) output.textContent = `Generate or enter a ${label.toLowerCase()} first.`;
        return;
      }
      try {
        await navigator.clipboard.writeText(input.value);
        if (output) output.textContent = label === 'Temporary password'
          ? 'Temporary password copied. Deliver it privately and ask the customer to save it in their password manager.'
          : 'Authenticator setup key copied. Deliver it privately so the customer can add it to an authenticator app.';
      } catch (_) {
        input.focus();
        input.select();
        if (output) output.textContent = `Clipboard access is unavailable. The ${label.toLowerCase()} is selected; copy it manually before creating the account.`;
      }
    };
    if (copyPassword) copyPassword.addEventListener('click', () => copySecret(password, 'Temporary password'));
    if (generateTOTP) {
      generateTOTP.disabled = !randomAvailable;
      generateTOTP.addEventListener('click', () => {
        if (generateTOTP.disabled) return;
        const bytes = new Uint8Array(20);
        window.crypto.getRandomValues(bytes);
        const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
        let value = 0;
        let bits = 0;
        let secret = '';
        for (const byte of bytes) {
          value = (value << 8) | byte;
          bits += 8;
          while (bits >= 5) {
            secret += alphabet[(value >>> (bits - 5)) & 31];
            bits -= 5;
            value &= (1 << bits) - 1;
          }
        }
        if (bits > 0) secret += alphabet[(value << (5 - bits)) & 31];
        totp.value = secret;
        if (credentialsSaved) credentialsSaved.checked = false;
        if (output) output.textContent = 'An authenticator setup key was generated. Copy it before creating the account.';
      });
    }
    if (copyTOTP) copyTOTP.addEventListener('click', () => copySecret(totp, 'Authenticator setup key'));
    [password, totp].forEach((input) => input.addEventListener('input', () => {
      if (credentialsSaved) credentialsSaved.checked = false;
    }));
    if (form) form.addEventListener('reset', () => {
      if (password) password.type = 'password';
      if (togglePassword) {
        togglePassword.textContent = 'Show';
        togglePassword.setAttribute('aria-pressed', 'false');
      }
    });

    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      const button = form.querySelector('button[type="submit"]');
      button.disabled = true;
      if (output) output.textContent = 'Creating account…';
      try {
        const values = Object.fromEntries(new FormData(form));
        values.sites = values.sites.split(',').map((site) => site.trim()).filter(Boolean);
        await request('/api/accounts', { method: 'POST', json: values });
        form.reset();
        if (output) output.textContent = 'Customer account created. The password and setup key were cleared; deliver them through separate private channels.';
        await load();
      } catch (error) {
        if (output) output.textContent = error.message;
      } finally {
        button.disabled = false;
      }
    });
  }
  load();
})();
