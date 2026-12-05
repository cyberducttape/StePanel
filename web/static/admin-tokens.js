(() => {
  'use strict';

  const tools = document.querySelector('#adminTokenTools');
  if (!tools) return;

  const { get, request } = window.StepanelAPI;
  const form = document.querySelector('#adminTokenForm');
  const status = document.querySelector('#adminTokenStatus');
  const list = document.querySelector('#adminTokenList');
  const secretBox = document.querySelector('#adminTokenSecret');
  let loaded = false;

  const render = (tokens) => {
    list.replaceChildren();
    if (!tokens.length) {
      list.textContent = 'No administrator API tokens have been created.';
      return;
    }
    tokens.forEach((token) => {
      const row = document.createElement('div');
      row.className = 'token-row';
      const detail = document.createElement('span');
      const expiry = token.expires_at
        ? ` · expires ${new Date(token.expires_at * 1000).toLocaleString()}`
        : ' · no expiry';
      detail.textContent = `${token.name} · ${token.prefix}… · ${(token.scopes || []).join(', ')}${expiry}${token.revoked_at ? ' · revoked' : ''}`;
      row.append(detail);
      if (!token.revoked_at) {
        const revoke = document.createElement('button');
        revoke.type = 'button';
        revoke.className = 'quiet-action danger';
        revoke.textContent = 'Revoke';
        revoke.addEventListener('click', async () => {
          const confirmed = await window.StepanelUI.confirmDangerous({
            title: 'Revoke this API token?',
            message: 'Any command using this token will stop working immediately.',
            facts: [['Token', token.name], ['Permissions', (token.scopes || []).join(', ')]],
            confirmText: token.name,
            actionLabel: 'Revoke token',
          });
          if (!confirmed) return;
          revoke.disabled = true;
          try {
            await request(`/api/admin/tokens/${encodeURIComponent(token.id)}`, { method: 'DELETE' });
            await load();
            status.textContent = `Revoked ${token.name}.`;
          } catch (error) {
            status.textContent = error.message;
            revoke.disabled = false;
          }
        });
        row.append(revoke);
      }
      list.append(row);
    });
  };

  const load = async () => {
    try {
      const data = await get('/api/admin/tokens', { cache: 'no-store' });
      render(data.tokens || []);
      loaded = true;
    } catch (error) {
      list.textContent = error.message;
    }
  };

  tools.addEventListener('toggle', () => {
    if (tools.open && !loaded) load();
  });
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    const button = form.querySelector('button[type="submit"]');
    const values = new FormData(form);
    const days = Number(values.get('expires_days'));
    button.disabled = true;
    status.textContent = 'Creating a read-only token…';
    secretBox.replaceChildren();
    secretBox.hidden = true;
    try {
      const data = await request('/api/admin/tokens', {
        method: 'POST',
        json: {
          name: String(values.get('name') || '').trim(),
          expires_at: Math.floor(Date.now() / 1000) + days * 86400,
          scopes: ['admin:read'],
        },
      });
      const label = document.createElement('p');
      label.textContent = 'Copy this token now. It will not be shown again:';
      const input = document.createElement('input');
      input.type = 'text';
      input.readOnly = true;
      input.autocomplete = 'off';
      input.value = data.token;
      input.setAttribute('aria-label', 'One-time administrator API token');
      input.addEventListener('focus', () => input.select());
      const copy = document.createElement('button');
      copy.type = 'button';
      copy.className = 'quiet-action';
      copy.textContent = 'Copy token';
      copy.addEventListener('click', async () => {
        try {
          await navigator.clipboard.writeText(data.token);
          status.textContent = 'Token copied. Store it in a password manager or secure environment variable.';
        } catch (_) {
          input.focus();
          input.select();
          status.textContent = 'Select and copy the token, then store it securely.';
        }
      });
      secretBox.append(label, input, copy);
      secretBox.hidden = false;
      status.textContent = 'Created an admin:read token. Store it securely; it cannot be retrieved later.';
      form.reset();
      loaded = false;
      await load();
    } catch (error) {
      status.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
})();
