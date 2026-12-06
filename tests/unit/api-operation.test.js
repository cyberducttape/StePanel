const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const { webcrypto } = require('node:crypto');
const { TextEncoder } = require('node:util');

const source = fs.readFileSync(path.join(__dirname, '../../web/static/api.js'), 'utf8');

function loadAPI(fetch) {
  const store = new Map();
  const context = {
    window: {},
    document: { cookie: 'stepanel_csrf=session-token' },
    crypto: webcrypto,
    TextEncoder,
    FormData,
    Blob,
    AbortController,
    URLSearchParams,
    setTimeout,
    clearTimeout,
    sessionStorage: {
      getItem: (key) => store.get(key) || null,
      setItem: (key, value) => store.set(key, value),
      removeItem: (key) => store.delete(key),
    },
    fetch,
  };
  vm.runInNewContext(source, context);
  return { api: context.window.StepanelAPI, store };
}

const response = () => ({
  status: 202,
  ok: true,
  headers: { get: () => '' },
  text: async () => '{"job_id":"job-1"}',
});

test('durable operation retries reuse a key without storing request secrets', async () => {
  const calls = [];
  const { api, store } = loadAPI(async (_url, init) => { calls.push(init); return response(); });
  const firstBody = { site: 'demo', admin_password: 'first-secret' };
  const first = await api.postOperation('/api/sites', firstBody);
  const second = await api.postOperation('/api/sites', { site: 'demo', admin_password: 'changed-secret' });
  assert.equal(first.data.job_id, 'job-1');
  assert.equal(calls[0].headers['Idempotency-Key'], calls[1].headers['Idempotency-Key']);
  assert.ok([...store.keys()].every((key) => !key.includes('first-secret') && !key.includes('changed-secret')));
  assert.ok([...store.keys()].every((key) => !key.includes('session-token')));
  assert.ok([...store.values()].every((value) => !value.includes('secret')));
  await first.clear();
  const third = await api.postOperation('/api/sites', firstBody);
  assert.notEqual(calls[2].headers['Idempotency-Key'], calls[0].headers['Idempotency-Key']);
  await third.clear();
});

test('uncertain transport failures retain an idempotency key for retry', async () => {
  const calls = [];
  let fail = true;
  const { api } = loadAPI(async (_url, init) => {
    calls.push(init);
    if (fail) { fail = false; throw new Error('connection lost'); }
    return response();
  });
  await assert.rejects(api.postOperation('/api/backups', { site: 'demo' }), /Could not reach StePanel/);
  const retried = await api.postOperation('/api/backups', { site: 'demo' });
  assert.equal(calls[0].headers['Idempotency-Key'], calls[1].headers['Idempotency-Key']);
  await retried.clear();
});
