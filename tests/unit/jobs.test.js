// Exercise the job feed's durable snapshot fallback and its ordering against
// process-local SSE events without requiring a browser or a running panel.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '../../web/static/jobs.js'), 'utf8');

class FakeElement {
  constructor() { this.children = []; this.attributes = {}; this.dataset = {}; }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = [...children]; }
  setAttribute(name, value) { this.attributes[name] = value; }
  addEventListener() {}
}

function deferred() {
  let resolve;
  const promise = new Promise((done) => { resolve = done; });
  return { promise, resolve };
}

async function flush() {
  await new Promise((resolve) => setImmediate(resolve));
}

function loadJobs(respond) {
  const intervals = [];
  const timeouts = [];
  const requests = [];
  let eventSource;
  const events = [];
  const documentListeners = new Map();
  class FakeEventSource {
    constructor(url) { this.url = url; this.listeners = new Map(); eventSource = this; }
    addEventListener(name, listener) { this.listeners.set(name, listener); }
    close() {}
  }
  const feed = new FakeElement();
  const document = {
    body: { dataset: { isAdministrator: 'true', accountRole: '' } },
    visibilityState: 'visible',
    querySelector: (selector) => selector === '#jobFeed' ? feed : null,
    createElement: () => new FakeElement(),
    addEventListener(name, listener) { documentListeners.set(name, listener); },
  };
  const window = { EventSource: FakeEventSource, dispatchEvent: (event) => events.push(event) };
  const context = {
    window,
    document,
    EventSource: FakeEventSource,
    CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    setInterval: (callback, delay) => { intervals.push({ callback, delay }); return intervals.length; },
    clearInterval() {},
    setTimeout: (callback, delay) => {
      const timer = { callback: null, delay, cleared: false, fired: false };
      timer.callback = () => { timer.fired = true; callback(); };
      timeouts.push(timer);
      return timer;
    },
    clearTimeout: (timer) => { if (timer) timer.cleared = true; },
    StepanelAPI: {
      request: (url) => {
        requests.push(url);
        return respond(url, requests.length);
      },
    },
  };
  window.StepanelAPI = context.StepanelAPI;
  vm.runInNewContext(source, context);
  return { jobs: window.StepanelJobs, intervals, timeouts, requests, events, feed, document, documentListeners, get eventSource() { return eventSource; } };
}

const job = (state, revision = 1) => ({ id: 'job-1', revision, kind: 'site.backup', user: 'site-a', state, started_at: '2026-10-12T00:00:00Z' });

test('durable snapshot polling surfaces a separate worker completion', async () => {
  const { jobs, intervals, requests } = loadJobs((_url, requestNumber) => Promise.resolve({ jobs: [job(requestNumber === 1 ? 'running' : 'completed', requestNumber)] }));
  await flush();
  assert.equal(jobs.get('job-1').state, 'running');
  assert.equal(intervals[0].delay, 30000);

  intervals[0].callback();
  await flush();
  assert.equal(jobs.get('job-1').state, 'completed');
  assert.deepEqual(requests, ['/api/jobs', '/api/jobs']);
});

test('an older snapshot cannot roll back a newer SSE event', async () => {
  const stale = deferred();
  const harness = loadJobs((_url, requestNumber) => requestNumber === 1
    ? Promise.resolve({ jobs: [job('running', 1)] })
    : stale.promise);
  await flush();
  const { jobs, intervals, eventSource } = harness;
  assert.ok(eventSource);

  intervals[0].callback();
  eventSource.listeners.get('job')({ data: JSON.stringify(job('completed', 2)) });
  stale.resolve({ jobs: [job('running', 1)] });
  await flush();
  assert.equal(jobs.get('job-1').state, 'completed');
});

test('a failed refresh labels the retained snapshot as potentially stale', async () => {
  const harness = loadJobs((_url, requestNumber) => {
    if (requestNumber === 2) return Promise.reject(new Error('database unavailable'));
    return Promise.resolve({ jobs: [job(requestNumber === 1 ? 'running' : 'completed', requestNumber)] });
  });
  await flush();
  harness.intervals[0].callback();
  await flush();

  assert.equal(harness.jobs.get('job-1').state, 'running');
  let warning = harness.feed.children.find((child) => child.attributes.role === 'status');
  assert.ok(warning);
  assert.match(warning.textContent, /last available snapshot/);

  harness.intervals[0].callback();
  await flush();
  assert.equal(harness.jobs.get('job-1').state, 'completed');
  warning = harness.feed.children.find((child) => child.attributes.role === 'status');
  assert.equal(warning, undefined);
});

test('a durable operation waiter recovers from a transient status API failure', async () => {
  let statusReads = 0;
  const harness = loadJobs((url) => {
    if (url === '/api/jobs') return Promise.resolve({ jobs: [] });
    statusReads += 1;
    if (statusReads === 1) return Promise.reject(new Error('temporary database error'));
    return Promise.resolve(job('completed'));
  });
  await flush();

  const result = harness.jobs.wait('job-1');
  await flush();
  const poll = harness.timeouts.find((timer) => timer.delay === 10000 && !timer.cleared);
  assert.ok(poll, 'waiter schedules its next read after the failed read completes');
  poll.callback();

  assert.equal((await result).state, 'completed');
  assert.equal(statusReads, 2);
});

test('a durable operation waiter identifies an accepted job when status stays unavailable', async () => {
  const harness = loadJobs((url) => url === '/api/jobs'
    ? Promise.resolve({ jobs: [] })
    : Promise.reject(new Error('database unavailable')));
  await flush();

  const result = harness.jobs.wait('job-accepted-42');
  const rejection = assert.rejects(result, /job job-accepted-42 status.*Check Operations/);
  await flush();
  let poll = harness.timeouts.find((timer) => !timer.cleared);
  assert.equal(poll.delay, 10000);
  for (let retry = 0; retry < 4; retry += 1) {
    poll.callback();
    await flush();
    poll = harness.timeouts.filter((timer) => !timer.cleared).at(-1);
  }
  await rejection;
});

test('aborting one durable job waiter stops its polling without cancelling the server job', async () => {
  const pending = deferred();
  const harness = loadJobs((url) => url === '/api/jobs' ? Promise.resolve({ jobs: [] }) : pending.promise);
  await flush();
  const controller = new AbortController();
  const waiting = harness.jobs.wait('job-accepted-43', { signal: controller.signal });
  await flush();
  controller.abort();
  await assert.rejects(waiting, { name: 'AbortError' });
  assert.equal(harness.timeouts.filter((timer) => !timer.cleared).length, 0);

  // The durable operation remains observable to the shared job feed; only
  // this browser-side waiter has gone away.
  pending.resolve(job('running', 2));
  await flush();
  assert.equal(harness.jobs.get('job-1').state, 'running');
  assert.equal(harness.timeouts.filter((timer) => !timer.cleared).length, 0);
});

test('an older individual status response cannot replace a newer SSE completion', async () => {
  const staleStatus = deferred();
  const harness = loadJobs((url) => url === '/api/jobs'
    ? Promise.resolve({ jobs: [job('running', 4)] })
    : staleStatus.promise);
  await flush();
  const waiting = harness.jobs.wait('job-1');
  await flush();
  harness.eventSource.listeners.get('job')({ data: JSON.stringify(job('completed', 6)) });
  assert.equal((await waiting).state, 'completed');
  staleStatus.resolve(job('running', 5));
  await flush();
  assert.equal(harness.jobs.get('job-1').state, 'completed');
});

test('terminal jobs do not regress except for a newer dead-letter retry transition', async () => {
  const harness = loadJobs(() => Promise.resolve({ jobs: [] }));
  await flush();
  const emit = (state, revision) => harness.eventSource.listeners.get('job')({ data: JSON.stringify(job(state, revision)) });
  emit('failed', 8);
  emit('running', 7);
  assert.equal(harness.jobs.get('job-1').state, 'failed');
  emit('dead-letter', 9);
  emit('queued', 10);
  assert.equal(harness.jobs.get('job-1').state, 'queued');
});

test('snapshot completion notifies once using the pre-reconciliation job state', async () => {
  const harness = loadJobs((_url, requestNumber) => Promise.resolve({ jobs: [job(requestNumber === 1 ? 'running' : 'completed', requestNumber)] }));
  await flush();
  harness.intervals[0].callback();
  await flush();
  assert.equal(harness.events.filter((event) => event.type === 'stepanel:job-completed').length, 1);
  harness.intervals[0].callback();
  await flush();
  assert.equal(harness.events.filter((event) => event.type === 'stepanel:job-completed').length, 1);
});

test('waiter polling never overlaps and pauses while the document is hidden', async () => {
  const pending = deferred();
  let statusReads = 0;
  const harness = loadJobs((url) => {
    if (url === '/api/jobs') return Promise.resolve({ jobs: [job('running', 1)] });
    statusReads += 1;
    return statusReads === 1 ? Promise.resolve(job('running', 2)) : pending.promise;
  });
  await flush();
  const waiting = harness.jobs.wait('job-1');
  await flush();
  const scheduled = harness.timeouts.find((timer) => timer.delay === 10000 && !timer.cleared);
  assert.ok(scheduled, 'the next poll is scheduled after the prior read finishes');
  harness.document.visibilityState = 'hidden';
  harness.documentListeners.get('visibilitychange')();
  assert.equal(scheduled.cleared, true, 'hidden pages cancel scheduled status reads');
  harness.document.visibilityState = 'visible';
  harness.documentListeners.get('visibilitychange')();
  const resumed = harness.timeouts.find((timer) => timer.delay === 0 && !timer.cleared);
  assert.ok(resumed, 'visible pages promptly resume status checks');
  resumed.callback();
  await flush();
  assert.equal(statusReads, 2);
  assert.equal(harness.timeouts.filter((timer) => !timer.cleared && !timer.fired).length, 0, 'no follow-up timer overlaps the pending request');
  pending.resolve(job('completed', 3));
  await waiting;
  assert.equal(statusReads, 2);
});
