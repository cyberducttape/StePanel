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
      const usage = account.usage
        ? ` · ${account.usage.sites_used}/${account.usage.site_limit} sites · ${account.usage.databases_used}/${account.usage.database_limit} databases`
        : account.usage_error ? ' · database usage unavailable' : '';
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
        const sites = document.createElement('input'); sites.name = 'sites'; sites.value = (account.sites || []).join(', '); sites.placeholder = 'Assigned sites'; sites.pattern = '[a-z0-9_\\-]*(,\\s*[a-z0-9_\\-]+)*';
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
      const accounts = data.accounts || [];
      render(accounts);
      if (status) status.textContent = window.StepanelUI.plural(accounts.length, 'customer account');
    }
    catch (error) { if (status) status.textContent = error.message; inventory.textContent = 'Account inventory unavailable.'; }
  };
  const form = document.querySelector('#accountCreateForm');
  if (form) {
    const output = document.querySelector('#accountCreateStatus');
    const invitation = form.querySelector('#accountInviteLink');

    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      const button = form.querySelector('button[type="submit"]');
      button.disabled = true;
      invitation.hidden = true;
      invitation.replaceChildren();
      if (output) output.textContent = 'Creating a single-use invitation…';
      try {
        const values = Object.fromEntries(new FormData(form));
        values.invite = true;
        const result = await request('/api/accounts', { method: 'POST', json: values });
        const url = new URL(result.invite_url, window.location.origin).href;
        form.reset();
        const label = document.createElement('strong');
        label.textContent = `Invitation for ${result.username} · expires ${new Date(result.expires_at).toLocaleString()}`;
        const link = document.createElement('a');
        link.href = url;
        link.textContent = url;
        link.className = 'invite-link';
        link.rel = 'noreferrer';
        const copy = document.createElement('button');
        copy.type = 'button';
        copy.className = 'quiet-action';
        copy.textContent = 'Copy invitation link';
        copy.addEventListener('click', async () => {
          try { await navigator.clipboard.writeText(url); copy.textContent = 'Copied'; }
          catch (_) { if (output) output.textContent = 'Clipboard unavailable. Select and copy the invitation link above.'; }
        });
        invitation.append(label, link, copy);
        invitation.hidden = false;
        if (output) output.textContent = 'Send this private link to the customer. The account is created when they activate it.';
      } catch (error) {
        if (output) output.textContent = error.message;
      } finally {
        button.disabled = false;
      }
    });
  }
  load();
})();
