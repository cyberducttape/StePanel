const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '../../web/static/inventory-store.js'), 'utf8');

function deferred() {
  let resolve;
  const promise = new Promise((done) => { resolve = done; });
  return { promise, resolve };
}

function loadStore() {
  const requests = [];
  const listeners = new Map();
  const api = {
    get(url) {
      const result = deferred();
      requests.push({ url, ...result });
      return result.promise;
    },
  };
  const window = {
    StepanelAPI: api,
    addEventListener: (name, listener) => listeners.set(name, listener),
  };
  vm.runInNewContext(source, { window, Date, Map, Promise, Error, Object });
  return { store: window.StepanelInventory, requests, listeners };
}

test('shared inventories deduplicate in-flight reads and serve a fresh cache', async () => {
  const { store, requests } = loadStore();
  const first = store.getSites();
  const joined = store.getSites();
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, '/api/sites/overview');
  const snapshot = { sites: [{ site: 'example' }] };
  requests[0].resolve(snapshot);
  assert.equal(await first, snapshot);
  assert.equal(await joined, snapshot);
  assert.equal(await store.getSites(), snapshot);
  assert.equal(requests.length, 1);
});

test('backup readiness priorities are shared, risk-ranked, and stable', () => {
  const { store } = loadStore();
  const sites = ['z-pending', 'b-expired', 'a-no-backup', 'c-failed', 'd-unverified', 'e-verified', 'f-unreported']
    .map((site) => ({ site }));
  const summaries = [
    { site: 'a-no-backup', backup_count: 0, verification_state: 'no_backups' },
    { site: 'z-pending', backup_count: 1, verification_state: 'verification_pending' },
    { site: 'b-expired', backup_count: 1, verification_state: 'verification_expired', last_verified_backup: {} },
    { site: 'c-failed', backup_count: 1, verification_state: 'verification_failed' },
    { site: 'd-unverified', backup_count: 1, verification_state: 'verification_pending' },
    { site: 'e-verified', backup_count: 1, verification_state: 'verified', last_verified_backup: { verified_at: '2026-12-01T00:00:00Z' } },
  ];
  assert.deepEqual(
    Array.from(store.rankBackupRisks(sites, summaries), ({ site }) => site.site),
    ['a-no-backup', 'c-failed', 'd-unverified', 'z-pending', 'b-expired'],
  );
});

test('unknown and malformed backup evidence stays incomplete', () => {
  const { store } = loadStore();
  const sites = ['verified', 'unknown-state', 'invalid-date', 'missing-summary', 'no-backup']
    .map((site) => ({ site }));
  const summaries = [
    { site: 'verified', backup_count: 1, verification_state: 'verified', last_verified_backup: { verified_at: '2026-12-01T00:00:00Z' } },
    { site: 'unknown-state', backup_count: 1, verification_state: 'not-a-state' },
    { site: 'invalid-date', backup_count: 1, verification_state: 'verified', last_verified_backup: { verified_at: 'not a date' } },
    { site: 'no-backup', backup_count: 0, verification_state: 'no_backups' },
  ];
  const readiness = store.classifyBackupReadiness(sites, summaries);
  assert.deepEqual(Array.from(readiness.verified, ({ site }) => site.site), ['verified']);
  assert.deepEqual(Array.from(readiness.actionable, ({ site }) => site.site), ['no-backup']);
  assert.deepEqual(Array.from(readiness.unknown, ({ site }) => site.site), ['invalid-date', 'missing-summary', 'unknown-state']);
});

test('completed site and backup jobs invalidate their related summaries', async () => {
  const { store, requests, listeners } = loadStore();
  const first = store.getBackupSummaries();
  requests[0].resolve({ summaries: [] });
  await first;
  listeners.get('stepanel:job-completed')({ detail: { kind: 'site.backup' } });
  const second = store.getBackupSummaries();
  assert.equal(requests.length, 2);
  assert.equal(requests[1].url, '/api/backups/summary');
  requests[1].resolve({ summaries: [{ site: 'example' }] });
  await second;
});

test('restores, termination and lifecycle jobs invalidate changed inventory', async () => {
  const { store, requests, listeners } = loadStore();
  const sites = store.getSites();
  const backups = store.getBackupSummaries();
  requests[0].resolve({ sites: [] });
  requests[1].resolve({ summaries: [] });
  await Promise.all([sites, backups]);

  const invalidatingKinds = ['cpmove.restore', 'wordpress.restore', 'backup.restore', 'archive.import', 'site.terminate', 'site.suspend', 'site.resume'];
  for (const [index, kind] of invalidatingKinds.entries()) {
    listeners.get('stepanel:job-completed')({ detail: { kind } });
    const nextSites = store.getSites();
    const nextBackups = store.getBackupSummaries();
    assert.equal(requests.length, 4 + index * 2);
    const pending = requests.slice(-2);
    pending[0].resolve({ sites: [{ site: kind }] });
    pending[1].resolve({ summaries: [{ site: kind }] });
    await Promise.all([nextSites, nextBackups]);
  }
});

test('backup rehearsals invalidate backup summaries without refreshing site inventory', async () => {
  const { store, requests, listeners } = loadStore();
  const sites = store.getSites();
  const backups = store.getBackupSummaries();
  requests[0].resolve({ sites: [] });
  requests[1].resolve({ summaries: [] });
  await Promise.all([sites, backups]);
  listeners.get('stepanel:job-completed')({ detail: { kind: 'backup.rehearsal' } });
  const next = store.getBackupSummaries();
  assert.equal(requests.length, 3);
  assert.equal(requests[2].url, '/api/backups/summary');
  requests[2].resolve({ summaries: [{ site: 'site-a' }] });
  await next;
});
