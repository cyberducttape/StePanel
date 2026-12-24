// "Connect Claude": shows how to add this panel to Claude as an MCP
// connector and lists connected AI agents with a Disconnect button. The
// section stays hidden unless the hosting provider enabled agent connections.
(() => {
  const api = window.StepanelAPI;
  const section = document.querySelector('#agentConnect');
  if (!api || !section) return;
  const setup = section.querySelector('#agentConnectSetup');
  const list = section.querySelector('#agentConnectList');
  const status = section.querySelector('#agentConnectStatus');

  const copyRow = (label, value) => {
    const row = document.createElement('div'); row.className = 'agent-connect-copy';
    const caption = document.createElement('span'); caption.className = 'metric-label'; caption.textContent = label;
    const code = document.createElement('code'); code.className = 'secret-display'; code.textContent = value;
    const copy = document.createElement('button'); copy.type = 'button'; copy.className = 'quiet-action'; copy.textContent = 'Copy';
    copy.addEventListener('click', async () => {
      try { await navigator.clipboard.writeText(value); copy.textContent = 'Copied'; }
      catch { copy.textContent = 'Select and copy'; }
      setTimeout(() => { copy.textContent = 'Copy'; }, 2000);
    });
    row.append(caption, code, copy);
    return row;
  };
  const steps = (title, items) => {
    const wrap = document.createElement('div'); wrap.className = 'agent-connect-steps';
    const heading = document.createElement('p'); heading.className = 'import-note'; heading.textContent = title;
    const ol = document.createElement('ol');
    items.forEach((text) => { const li = document.createElement('li'); li.textContent = text; ol.append(li); });
    wrap.append(heading, ol);
    return wrap;
  };

  const renderSetup = (data) => {
    setup.replaceChildren(
      copyRow('Connector URL', data.mcp_url),
      steps('Claude on the web, desktop or mobile', [
        'Open Settings, then Connectors, and choose Add custom connector.',
        'Paste the connector URL above and choose Add, then Connect.',
        'Sign in to this panel when asked and choose what Claude may do.',
      ]),
      steps('Claude Code', [
        'Run the command below in a terminal.',
        'Start Claude Code, type /mcp, choose stepanel and sign in to this panel in the browser that opens.',
      ]),
      copyRow('Command', data.claude_code_command),
      copyRow('If automatic registration is blocked', `${data.claude_code_command} --client-id ${data.claude_code_client} --callback-port 8765`),
    );
  };

  const renderAgents = (agents) => {
    list.replaceChildren();
    if (!agents.length) { list.textContent = 'No AI agents are connected.'; return; }
    agents.forEach((agent) => {
      const row = document.createElement('div'); row.className = 'token-row';
      const access = (agent.scopes || []).includes('stepanel:manage') ? 'read and manage' : 'read only';
      const used = agent.last_used_at ? ` · last active ${new Date(agent.last_used_at * 1000).toLocaleString()}` : '';
      const detail = document.createElement('span');
      detail.textContent = `${agent.client_name} · ${access} · connected ${new Date(agent.created_at * 1000).toLocaleDateString()}${used}`;
      const disconnect = document.createElement('button'); disconnect.type = 'button'; disconnect.className = 'quiet-action danger'; disconnect.textContent = 'Disconnect';
      disconnect.addEventListener('click', async () => {
        disconnect.disabled = true;
        try {
          await api.request(`/api/account/agents/${encodeURIComponent(agent.id)}`, { method: 'DELETE', errorMessage: 'Could not disconnect the agent' });
          if (status) status.textContent = `${agent.client_name} was disconnected.`;
          await load();
        } catch (error) { if (status) status.textContent = error.message; }
        finally { disconnect.disabled = false; }
      });
      row.append(detail, disconnect); list.append(row);
    });
  };

  const load = async () => {
    try {
      const data = await api.get('/api/account/agents', { errorMessage: 'Connected agents are unavailable' });
      if (!data.enabled) { section.hidden = true; return; }
      section.hidden = false;
      if (!setup.childElementCount) renderSetup(data);
      renderAgents(data.agents || []);
    } catch (error) {
      if (!section.hidden && list) list.textContent = error.message;
    }
  };
  section.addEventListener('toggle', () => { if (section.open) load(); });
  load();
})();
