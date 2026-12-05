(() => {
  'use strict';

  const button = document.querySelector('#operatorAlertTestButton');
  if (!button) return;
  const status = document.querySelector('#operatorAlertTestStatus');
  button.addEventListener('click', async () => {
    button.disabled = true;
    status.textContent = 'Sending a test message to configured destinations…';
    try {
      const result = await window.StepanelAPI.request('/api/admin/notifications/test', { method: 'POST' });
      const details = Object.entries(result.channels || {}).map(([name, channel]) => {
        const label = name === 'email' ? 'Email' : 'Webhook';
        const detail = name === 'email'
          ? 'accepted by the SMTP server; confirm it reaches the inbox'
          : 'accepted by the webhook endpoint';
        return `${label}: ${channel.status === 'passed' ? detail : channel.detail || 'failed'}`;
      });
      status.textContent = details.join(' · ') || 'No destinations were tested.';
      status.dataset.state = result.all_delivered ? 'ready' : 'unknown';
      window.dispatchEvent(new Event('stepanel:operator-alert-test-updated'));
    } catch (error) {
      status.textContent = error.message;
      status.dataset.state = 'unknown';
    } finally {
      button.disabled = false;
    }
  });
})();
