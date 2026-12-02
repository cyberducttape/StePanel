(() => {
  'use strict';

  const button = document.getElementById('clearCaddyCache');
  const status = document.getElementById('caddyCacheStatus');
  if (!button || !status || !window.StepanelAPI) return;

  button.addEventListener('click', async () => {
    button.disabled = true;
    status.textContent = 'Clearing the Caddy response cache…';
    status.classList.remove('error');
    try {
      await window.StepanelAPI.post('/api/caddy/cache/clear', {});
      status.textContent = 'Caddy cache cleared.';
    } catch (error) {
      status.textContent = error.message || 'Caddy cache could not be cleared.';
      status.classList.add('error');
    } finally {
      button.disabled = false;
    }
  });
})();
