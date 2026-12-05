(() => {
  'use strict';

  // Minimal element builder for shared components. Event props (onClick,
  // onSubmit, ...) attach plain listeners.
  const el = (tag, props = {}, children = []) => {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
      if (key === 'className') node.className = value;
      else if (key.startsWith('on') && typeof value === 'function') node.addEventListener(key.slice(2).toLowerCase(), value);
      else if (value === true) node.setAttribute(key, '');
      else if (value !== undefined && value !== null && value !== false) node.setAttribute(key, value);
    }
    for (const child of [].concat(children)) {
      if (child === null || child === undefined) continue;
      node.append(child.nodeType ? child : document.createTextNode(String(child)));
    }
    return node;
  };

  const generatedPassword = (minBytes = 20) => {
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-';
    const bytes = new Uint8Array(Math.max(24, minBytes));
    window.crypto.getRandomValues(bytes);
    return Array.from(bytes, (byte) => alphabet[byte % alphabet.length]).join('');
  };

  // A confirmation dialog shows the action's context instead of a bare
  // "are you sure?" prompt. Destructive actions require typed confirmation;
  // reversible actions can use a single explicit confirm button. When `extraField` is given
  // (e.g. collecting a staging domain), the dialog resolves to
  // { confirmed, value } instead of a plain boolean. Multiple fields resolve
  // to { confirmed, values } and are used for explicit database restore
  // parameters without falling back to native prompt() dialogs.
  const confirmDangerous = ({ title, message, facts = [], confirmText, typedConfirmation = true, actionLabel = 'Confirm', extraField = null, extraFields = null, plan = null }) => new Promise((resolve) => {
    const idSuffix = Math.random().toString(36).slice(2, 8);
    const titleId = `confirm-title-${idSuffix}`;
    const messageId = `confirm-message-${idSuffix}`;
    // The title names the dialog and the message describes it, so a screen
    // reader announces both when it opens.
    const dialog = el('dialog', { className: 'confirm-dialog', 'aria-labelledby': titleId, 'aria-describedby': messageId });
    // Focus returns to whatever opened the dialog once it closes.
    const opener = document.activeElement;
    const inputId = `confirm-input-${idSuffix}`;
    const input = el('input', { id: inputId, type: 'text', autocomplete: 'off', required: true });
    const confirmButton = el('button', { type: 'submit', className: typedConfirmation ? 'confirm-dialog-danger' : 'confirm-dialog-action', disabled: true }, actionLabel);
    const definitions = extraFields || (extraField ? [{ name: 'value', ...extraField }] : []);
    const extraInputs = {};
    const updateConfirmState = () => {
      const missing = definitions.some((definition) => definition.required !== false && !(extraInputs[definition.name]?.value || '').trim());
      const invalid = definitions.some((definition) => extraInputs[definition.name] && !extraInputs[definition.name].checkValidity());
      confirmButton.disabled = (typedConfirmation && input.value !== confirmText) || missing || invalid;
    };
    if (typedConfirmation) input.addEventListener('input', updateConfirmState);
    updateConfirmState();
    const extraFieldNodes = definitions.map((definition) => {
      const extraId = `confirm-extra-${Math.random().toString(36).slice(2, 8)}`;
      const tag = definition.tag || (definition.options ? 'select' : 'input');
      const extraInput = el(tag, { id: extraId, type: definition.type || 'text', placeholder: definition.placeholder || '', required: definition.required !== false, pattern: definition.pattern, maxlength: definition.maxlength, title: definition.title });
      if (definition.minBytes) window.StepanelAPI?.bindPasswordPolicy(extraInput, definition.minBytes, definition.maxBytes || 72);
      if (definition.options) {
        extraInput.append(...definition.options.map((option) => el('option', { value: option.value }, option.label)));
      }
      extraInputs[definition.name] = extraInput;
      extraInput.addEventListener('input', updateConfirmState);
      extraInput.addEventListener('change', updateConfirmState);
      const fieldChildren = [el('label', { for: extraId }, definition.label), extraInput];
      if (definition.type === 'password') {
        const actions = el('div', { className: 'site-create-password-actions' });
        const generate = el('button', {
          type: 'button', className: 'quiet-action',
          disabled: !window.crypto || typeof window.crypto.getRandomValues !== 'function',
          title: 'Generate a random password in this browser.',
          onClick: () => {
            extraInput.value = generatedPassword(definition.minBytes || 20);
            extraInput.type = 'text';
            extraInput.dispatchEvent(new Event('input', { bubbles: true }));
          },
        }, 'Generate');
        const copy = el('button', {
          type: 'button', className: 'quiet-action', disabled: true,
          onClick: async () => {
            try {
              await navigator.clipboard.writeText(extraInput.value);
              copy.textContent = 'Copied';
            } catch (_) {
              copy.textContent = 'Select to copy';
              copy.title = 'Clipboard access is unavailable. Select the visible password and copy it manually.';
            }
          },
        }, 'Copy');
        extraInput.addEventListener('input', () => {
          copy.disabled = !extraInput.value;
          copy.textContent = 'Copy';
          copy.title = '';
        });
        actions.append(generate, copy);
        fieldChildren.push(actions);
      }
      return el('div', { className: 'field' }, [
        ...fieldChildren,
        definition.hint ? el('small', { className: 'hint' }, definition.hint) : null,
      ]);
    });
    const planNode = plan ? (() => {
      const section = el('details', { className: 'change-review-plan' }, [el('summary', {}, 'Exact before/after configuration, validation, and recovery plan')]);
      const addBlock = (titleText, value) => {
        section.append(el('h4', {}, titleText));
        section.append(el('pre', { className: 'change-review-code' }, value));
      };
      const stringify = (value) => {
        let encoded;
        try { encoded = JSON.stringify(value ?? {}, null, 2); } catch { encoded = '[configuration unavailable]'; }
        return encoded.length > 65536 ? `${encoded.slice(0, 65536)}\n… truncated for display` : encoded;
      };
      addBlock('Before', stringify(plan.before));
      addBlock('Proposed after', stringify(plan.proposed));
      section.append(el('h4', {}, 'Validation commands and checks'));
      section.append(el('ul', {}, (plan.validation_commands || []).map((item) => el('li', {}, [
        el('code', {}, item.command || 'Validation check'),
        el('span', {}, ` — ${item.when || 'check'}; ${item.expected || ''}${item.automated ? ' (automated by StePanel)' : ' (operator run)'}`),
      ]))));
      section.append(el('h4', {}, 'Expected interruption behavior'));
      section.append(el('ul', {}, (plan.expected_interruptions || []).map((item) => el('li', {}, [
        el('strong', {}, `${item.point || 'Interruption'}: `),
        el('span', {}, `${item.expected || ''} Recovery: ${item.recovery || 'inspect operation state before retrying.'}`),
      ]))));
      section.append(el('h4', {}, 'Proof expected after the change'));
      section.append(el('ul', {}, (plan.desired_state_proof || []).map((item) => el('li', {}, item))));
      section.append(el('h4', {}, 'Recovery plan'));
      section.append(el('ul', {}, (plan.recovery_plan || []).map((item) => el('li', {}, item))));
      return section;
    })() : null;
    const form = el('form', { method: 'dialog', onSubmit: () => { dialog.close('confirm'); } }, [
      el('div', { className: 'confirm-dialog-body' }, [
        el('h3', { id: titleId }, title),
        el('p', { id: messageId, className: 'confirm-dialog-message' }, message),
        facts.length ? el('div', { className: 'confirm-dialog-facts' }, facts.map(([label, value]) => el('div', {}, [label, el('strong', {}, value)]))) : null,
        planNode,
        ...extraFieldNodes,
        typedConfirmation ? el('div', { className: 'field' }, [el('label', { for: inputId }, `Type ${confirmText} to confirm`), input]) : null,
      ]),
      el('div', { className: 'confirm-dialog-actions' }, [
        el('button', { type: 'button', className: 'confirm-dialog-cancel', onClick: () => dialog.close('cancel') }, 'Cancel'),
        confirmButton,
      ]),
    ]);
    dialog.append(form);
    dialog.addEventListener('close', () => {
      const confirmed = dialog.returnValue === 'confirm';
      if (extraFields) {
        const values = {};
        definitions.forEach((definition) => { values[definition.name] = (extraInputs[definition.name]?.value || '').trim(); });
        resolve({ confirmed, values });
      } else if (extraField) {
        resolve({ confirmed, value: extraInputs.value ? extraInputs.value.value.trim() : '' });
      } else resolve(confirmed);
      dialog.remove();
      if (opener && typeof opener.focus === 'function' && opener.isConnected) opener.focus();
    });
    document.body.append(dialog);
    dialog.showModal();
    (typedConfirmation ? input : confirmButton).focus();
  });

  window.StepanelUI = Object.freeze({
    setStatus(element, message, state = '') {
      if (!element) return;
      element.textContent = message;
      if (state) element.dataset.state = state;
      else delete element.dataset.state;
    },
    confirmDangerous,
    // "1 site", "3 sites": counts in prose read better than "site(s)".
    plural: (count, noun, pluralNoun = `${noun}s`) => `${count} ${count === 1 ? noun : pluralNoun}`,
  });
})();
