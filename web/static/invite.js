(() => {
  'use strict';
  const form = document.querySelector('#inviteForm');
  if (!form) return;
  const password = form.querySelector('#invitePassword');
  const confirmation = form.querySelector('#invitePasswordConfirm');
  const status = document.querySelector('#inviteStatus');
  const token = window.location.hash.slice(1);
  window.StepanelAPI.bindPasswordPolicy(password, 20, 72);
  if (!token) {
    status.textContent = 'This invitation link is missing its token. Ask your hosting provider to send a new link.';
    form.querySelector('button[type="submit"]').disabled = true;
    return;
  }
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (password.value !== confirmation.value) { confirmation.setCustomValidity('Passwords do not match.'); confirmation.reportValidity(); return; }
    confirmation.setCustomValidity('');
    const button = form.querySelector('button[type="submit"]');
    button.disabled = true;
    status.textContent = 'Activating your account…';
    try {
      const result = await window.StepanelAPI.post('/api/account-invitations/activate', { token, password: password.value });
      history.replaceState(null, '', '/invite');
      form.hidden = true;
      status.textContent = `Your account (${result.username}) is ready. Sign in with this username and your new password, then follow the steps to set up your authenticator.`;
      const link = document.createElement('a');
      link.href = '/login';
      link.textContent = 'Sign in to StePanel';
      status.after(link);
    } catch (error) {
      status.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
  confirmation.addEventListener('input', () => confirmation.setCustomValidity(''));
})();
