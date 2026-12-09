(() => {
  'use strict';
  const api = () => window.StepanelAPI;
  const jobs = new Map();
  // Local receive order is used only to keep an in-flight snapshot from
  // replacing an SSE/status update received after that snapshot began.
  // Ordering between server responses uses each job's durable revision.
  const localRevisions = new Map();
  let updateRevision = 0;
  const waiters = new Map();
  const waitStarted = new Map();
  const waitPolls = new Map();
  let snapshotUnavailable = false;
  const maxWaitDuration = 6 * 60 * 60 * 1000;
  const maxWaitRequestFailures = 5;
  let stream;
  let reconnectTimer;
  const snapshotPollInterval = 30000;
  // Reconnect delay grows on consecutive failures (rotation, 401, 429,
  // restarts) and resets once a snapshot arrives; jitter keeps many open
  // dashboards from reconnecting in lockstep.
  let reconnectAttempts = 0;
  const reconnectDelay = () => {
    const base = Math.min(60000, 3000 * (2 ** Math.min(reconnectAttempts, 5)));
    reconnectAttempts += 1;
    return base / 2 + Math.random() * base / 2;
  };

  const isActive = (job) => ['queued', 'running'].includes(job.state);
  const terminal = (job) => ['completed', 'failed', 'cancelled', 'dead-letter'].includes(job.state);
  const label = (job) => ({
    'cpmove.restore': 'Restore',
    'site.backup': 'Backup',
    'certificate.issue': 'Certificate',
    'wordpress.restore': 'WordPress restore',
    'backup.restore': 'Backup restore',
    'node.deployment': 'Deployment',
    'migration.analysis': 'Migration analysis',
    'site.operation': 'Site operation',
  }[job.kind] || job.kind.replaceAll('.', ' '));
  const duration = (job) => {
    const start = new Date(job.started_at);
    const end = job.finished_at ? new Date(job.finished_at) : new Date();
    const seconds = Math.max(0, Math.floor((end - start) / 1000));
    if (seconds < 60) return `${seconds}s elapsed`;
    return `${Math.floor(seconds / 60)}m ${seconds % 60}s elapsed`;
  };
  const serverRevision = (job) => Number.isSafeInteger(job?.revision) && job.revision > 0 ? job.revision : 0;
  const isNewerJob = (incoming, previous) => {
    if (!previous) return true;
    const incomingRevision = serverRevision(incoming);
    const previousRevision = serverRevision(previous);
    if (incomingRevision && previousRevision && incomingRevision <= previousRevision) return false;
    if (previousRevision && !incomingRevision) return false;
    if (terminal(previous) && !terminal(incoming)) {
      return previous.state === 'dead-letter' && incoming.state === 'queued' && incomingRevision > previousRevision;
    }
    return true;
  };
  const clearWaitPoll = (id) => {
    const poll = waitPolls.get(id);
    if (poll?.timer) clearTimeout(poll.timer);
    waitPolls.delete(id);
  };
  const record = (job, { prior = null } = {}) => {
    const current = jobs.get(job.id);
    const previous = current || prior;
    if (current && !isNewerJob(job, current)) return false;
    if (prior && !isNewerJob(job, prior)) return false;
    const wasWaiting = waiters.has(job.id);
    jobs.set(job.id, job);
    localRevisions.set(job.id, ++updateRevision);
    if (job.state === 'completed' && previous?.state !== 'completed' && (previous || wasWaiting)) {
      window.dispatchEvent(new CustomEvent('stepanel:job-completed', { detail: { kind: job.kind, resource: job.user } }));
    }
    const listeners = waiters.get(job.id) || [];
    if (terminal(job)) listeners.forEach(({ resolve, signal, onAbort }) => {
      signal?.removeEventListener('abort', onAbort);
      resolve(job);
    });
    if (terminal(job)) {
      waiters.delete(job.id);
      waitStarted.delete(job.id);
      clearWaitPoll(job.id);
    }
    return true;
  };
  const notify = (job) => {
    if (record(job)) render();
  };
  // A snapshot is the server's authoritative view (recent jobs plus every
  // active job), so it replaces the local map instead of being merged into it;
  // jobs pruned on the server disappear here too. Only jobs someone is still
  // waiting on are kept until their own status request settles.
  const replaceAll = (list, preserveUpdatesAfter = null) => {
    snapshotUnavailable = false;
    const previous = new Map(jobs);
    const previousLocalRevisions = new Map(localRevisions);
    jobs.clear();
    const preservedRevisions = new Map();
    for (const [id, job] of previous) {
      const changedDuringRequest = preserveUpdatesAfter !== null && (localRevisions.get(id) || 0) > preserveUpdatesAfter;
      if (waiters.has(id) || changedDuringRequest) {
        jobs.set(id, job);
        preservedRevisions.set(id, localRevisions.get(id) || 0);
      }
    }
    localRevisions.clear();
    for (const [id, revision] of preservedRevisions) localRevisions.set(id, revision);
    list.forEach((job) => {
      const current = jobs.get(job.id);
      const changedDuringRequest = preserveUpdatesAfter !== null && current && (localRevisions.get(job.id) || 0) > preserveUpdatesAfter;
      if (!changedDuringRequest) {
        const prior = previous.get(job.id) || null;
        if (!record(job, { prior }) && !jobs.has(job.id) && prior) {
          jobs.set(job.id, prior);
          localRevisions.set(job.id, previousLocalRevisions.get(job.id) || 0);
        }
      }
    });
    render();
  };
  const load = async () => {
    const data = await api().request('/api/jobs');
    replaceAll(data.jobs || []);
  };
  const connect = () => {
    if (!window.EventSource) return;
    if (stream) stream.close();
    stream = new EventSource('/api/jobs/events');
    stream.addEventListener('snapshot', (event) => {
      reconnectAttempts = 0;
      const data = JSON.parse(event.data);
      replaceAll(data.jobs || []);
    });
    stream.addEventListener('job', (event) => notify(JSON.parse(event.data)));
    stream.onerror = () => {
      stream.close();
      clearTimeout(reconnectTimer);
      reconnectTimer = setTimeout(connect, reconnectDelay());
    };
  };
  const refreshSnapshot = () => {
    if (document.visibilityState === 'hidden') return;
    // SSE events are process-local, while the installed worker may update the
    // durable job row from another process. Periodically reconcile the feed
    // from the authoritative API; failed reads leave the last known view in
    // place and the next interval retries.
    const requestedAtRevision = updateRevision;
    api().request('/api/jobs')
      .then((data) => replaceAll(data.jobs || [], requestedAtRevision))
      .catch(() => {
        snapshotUnavailable = true;
        render();
      });
  };
  const cancel = async (id) => {
    await api().request(`/api/jobs/${encodeURIComponent(id)}`, { method: 'POST' });
    const job = jobs.get(id);
    if (job) notify({ ...job, cancel_requested: true });
  };
  // Operator actions never fail silently: the button reflects the request
  // while it is in flight and any failure is shown next to it.
  const requestCancel = (job, button, status) => {
    button.disabled = true;
    button.textContent = 'Requesting cancellation…';
    status.textContent = '';
    cancel(job.id).catch((error) => {
      button.disabled = false;
      button.textContent = 'Cancel';
      status.textContent = `Cancellation failed: ${error.message || 'request was not accepted'}`;
    });
  };
  const revealJob = (id) => {
    const drawer = document.querySelector('#jobCenter');
    const toggle = document.querySelector('#jobCenterToggle');
    if (!drawer) return;
    drawer.removeAttribute('hidden');
    toggle?.setAttribute('aria-expanded', 'true');
    const item = [...(document.querySelector('#jobCenterList')?.children || [])]
      .find((child) => child.dataset.jobId === id);
    if (!item) return;
    const details = item.querySelector('details');
    if (details) details.open = true;
    item.scrollIntoView?.({ block: 'nearest' });
    details?.querySelector('summary')?.focus();
  };
  const failWait = (id, error) => {
    const listeners = waiters.get(id) || [];
    listeners.forEach(({ reject, signal, onAbort }) => {
      signal?.removeEventListener('abort', onAbort);
      reject(error);
    });
    waiters.delete(id);
    waitStarted.delete(id);
    clearWaitPoll(id);
  };
  const scheduleWaitPoll = (id, delay) => {
    if (!waiters.has(id) || document.visibilityState === 'hidden') return;
    let poll = waitPolls.get(id);
    if (!poll) { poll = { failures: 0, inFlight: null, timer: null }; waitPolls.set(id, poll); }
    if (poll.inFlight || poll.timer) return;
    if (Date.now() - waitStarted.get(id) >= maxWaitDuration) {
      failWait(id, new Error(`Stopped waiting for job ${id} after six hours. It may still be running; check its status in Operations.`));
      return;
    }
    poll.timer = setTimeout(() => {
      poll.timer = null;
      readWaitStatus(id);
    }, delay);
  };
  const readWaitStatus = (id) => {
    if (!waiters.has(id) || document.visibilityState === 'hidden') return Promise.resolve();
    let poll = waitPolls.get(id);
    if (!poll) { poll = { failures: 0, inFlight: null, timer: null }; waitPolls.set(id, poll); }
    if (poll.inFlight) return poll.inFlight;
    let nextDelay = 10000;
    const request = api().request(`/api/jobs/${encodeURIComponent(id)}`)
      .then((job) => {
        poll.failures = 0;
        notify(job);
      })
      .catch((error) => {
        poll.failures += 1;
        if (poll.failures >= maxWaitRequestFailures) {
          failWait(id, new Error(`Unable to confirm job ${id} status after ${poll.failures} attempts. Check Operations before retrying when the API is available. (${error.message || 'request failed'})`));
          return;
        }
        nextDelay = Math.min(60000, 10000 * (2 ** (poll.failures - 1)));
      })
      .finally(() => {
        poll.inFlight = null;
        // A visibility change or completion may have removed this entry while
        // the request was in flight. Never recreate polling after that point.
        if (!waiters.has(id)) clearWaitPoll(id);
        else scheduleWaitPoll(id, nextDelay);
      });
    poll.inFlight = request;
    return request;
  };
  const wait = (id, { signal } = {}) => new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(Object.assign(new Error('Stopped waiting for this operation.'), { name: 'AbortError' }));
      return;
    }
    const current = jobs.get(id);
    if (current && terminal(current)) { resolve(current); return; }
    const waiter = { resolve, reject, signal, onAbort: null };
    waiter.onAbort = () => {
      const remaining = (waiters.get(id) || []).filter((entry) => entry !== waiter);
      if (remaining.length) waiters.set(id, remaining);
      else {
        waiters.delete(id);
        waitStarted.delete(id);
        clearWaitPoll(id);
      }
      reject(Object.assign(new Error('Stopped waiting for this operation. It can continue in Operations.'), { name: 'AbortError' }));
    };
    signal?.addEventListener('abort', waiter.onAbort, { once: true });
    waiters.set(id, [...(waiters.get(id) || []), waiter]);
    if (!waitStarted.has(id)) waitStarted.set(id, Date.now());
    readWaitStatus(id);
  });
  const resumeVisibleWaiters = () => {
    if (document.visibilityState === 'hidden') {
      for (const poll of waitPolls.values()) {
        if (poll.timer) clearTimeout(poll.timer);
        poll.timer = null;
      }
      return;
    }
    for (const id of waiters.keys()) scheduleWaitPoll(id, 0);
  };
  const render = () => {
    const list = document.querySelector('#jobCenterList');
    const hasJobDrawer = Boolean(list);
    const isAdministrator = document.body.dataset.isAdministrator === 'true';
    const role = document.body.dataset.accountRole || '';
    const canCancelJobs = isAdministrator || ['owner', 'manager', 'developer'].includes(role);
    const count = document.querySelector('#jobCenterCount');
    const all = [...jobs.values()];
    // Count over every known job, not just the rows that fit on screen.
    const active = all.filter(isActive).length;
    if (count) count.textContent = active;
    const visible = all.sort((a, b) => new Date(b.started_at) - new Date(a.started_at)).slice(0, 8);
    const feed = document.querySelector('#jobFeed');
    if (feed) {
      feed.replaceChildren();
      if (snapshotUnavailable) {
        const warning = document.createElement('p');
        warning.className = 'empty-state';
        warning.setAttribute('role', 'status');
        warning.textContent = visible.length
          ? 'Job history could not be refreshed. Showing the last available snapshot; some updates may be missing.'
          : 'Job history could not be loaded. Check the control plane and reload this page.';
        feed.append(warning);
      }
      visible.slice(0, hasJobDrawer ? 5 : 8).forEach((job) => {
        const row = document.createElement('div'); row.className = 'activity-item';
        const link = document.createElement(hasJobDrawer ? 'button' : 'div');
        link.className = hasJobDrawer ? 'activity-link' : 'activity-link activity-static';
        if (hasJobDrawer) {
          link.type = 'button';
          link.addEventListener('click', () => revealJob(job.id));
        }
        const dot = document.createElement('span'); dot.className = `activity-dot ${job.state === 'completed' ? 'green' : job.state === 'failed' ? 'amber' : 'blue'}`; dot.setAttribute('aria-hidden', 'true');
        const text = document.createElement('div'); const strong = document.createElement('strong'); strong.textContent = job.kind; const detail = document.createElement('p'); detail.textContent = `${job.user} · ${job.state}`; text.append(strong, detail);
        if (!isAdministrator) {
          const reference = document.createElement('small'); reference.className = 'job-reference'; reference.textContent = `Reference: ${job.id}`; text.append(reference);
          if (job.error) {
            const error = document.createElement('small'); error.className = 'job-center-error'; error.textContent = job.error; text.append(error);
          }
        }
        const time = document.createElement('time'); time.className = 'activity-time'; time.dateTime = job.started_at; time.textContent = new Date(job.started_at).toLocaleDateString('en-US', { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
        link.append(dot, text, time); row.append(link);
        if (isActive(job) && canCancelJobs) {
          const button = document.createElement('button'); button.type = 'button'; button.className = 'quiet-action danger activity-cancel';
          button.textContent = job.cancel_requested ? 'Cancellation requested' : 'Cancel';
          button.disabled = Boolean(job.cancel_requested);
          const status = document.createElement('small'); status.className = 'job-center-error'; status.setAttribute('role', 'status');
          button.addEventListener('click', () => requestCancel(job, button, status)); row.append(button, status);
        }
        feed.append(row);
      });
      if (!visible.length && !snapshotUnavailable) { const empty = document.createElement('p'); empty.className = 'empty-state'; empty.textContent = 'No jobs have been recorded yet.'; feed.append(empty); }
    }
    if (!list) return;
    list.replaceChildren();
    if (!visible.length) {
      const empty = document.createElement('p');
      empty.className = 'job-center-empty';
      empty.textContent = 'No operations yet.';
      list.append(empty);
      return;
    }
    visible.forEach((job) => {
      const item = document.createElement('article');
      item.className = 'job-center-item';
      item.dataset.jobId = job.id;
      const heading = document.createElement('div');
      heading.className = 'job-center-heading';
      const title = document.createElement('strong');
      title.textContent = `${label(job)}${job.user ? ` · ${job.user}` : ''}`;
      const state = document.createElement('span');
      state.className = `job-center-state ${job.state}`;
      state.textContent = job.state === 'completed' ? 'Complete ✓' : job.state;
      heading.append(title, state);
      item.append(heading);
      if (job.state === 'running' || job.state === 'queued') {
        const progress = document.createElement('progress');
        progress.max = 100; progress.value = job.progress || 0;
        progress.setAttribute('aria-label', `${label(job)} progress`);
        item.append(progress);
        const meta = document.createElement('small');
        meta.textContent = `${job.progress || 0}% · ${duration(job)}`;
        item.append(meta);
        const cancelButton = document.createElement('button');
        cancelButton.type = 'button'; cancelButton.className = 'quiet-action danger';
        cancelButton.textContent = job.cancel_requested ? 'Cancellation requested' : 'Cancel';
        cancelButton.disabled = Boolean(job.cancel_requested);
        const cancelStatus = document.createElement('small'); cancelStatus.className = 'job-center-error'; cancelStatus.setAttribute('role', 'status');
        cancelButton.addEventListener('click', () => requestCancel(job, cancelButton, cancelStatus));
        item.append(cancelButton, cancelStatus);
      } else if (job.error) {
        const error = document.createElement('small');
        error.className = 'job-center-error'; error.textContent = job.error;
        item.append(error);
      }
      const detailDisclosure = document.createElement('details');
      detailDisclosure.className = 'job-center-details';
      const detailSummary = document.createElement('summary');
      detailSummary.textContent = 'Operation details';
      const detailList = document.createElement('dl');
      const addDetail = (name, value) => {
        if (value === undefined || value === null || value === '') return;
        const term = document.createElement('dt'); term.textContent = name;
        const description = document.createElement('dd'); description.textContent = value;
        detailList.append(term, description);
      };
      addDetail('Job ID', job.id);
      addDetail('Started', new Date(job.started_at).toLocaleString());
      addDetail('Finished', job.finished_at ? new Date(job.finished_at).toLocaleString() : 'Still in progress');
      if (job.attempts) addDetail('Attempts', `${job.attempts}${job.max_attempts ? ` of ${job.max_attempts}` : ''}`);
      if (job.error) addDetail('Failure detail', job.error);
      detailDisclosure.append(detailSummary, detailList);
      item.append(detailDisclosure);
      list.append(item);
    });
  };

  const init = async () => {
    try { await load(); } catch (_) {
      snapshotUnavailable = true;
      render();
    }
    connect();
    setInterval(refreshSnapshot, snapshotPollInterval);
    document.addEventListener('visibilitychange', () => {
      refreshSnapshot();
      resumeVisibleWaiters();
    });
    const toggle = document.querySelector('#jobCenterToggle');
    const drawer = document.querySelector('#jobCenter');
    // The drawer is non-modal, so focus is not trapped; opening moves focus
    // into it, and Escape or Close returns focus to the control that opened it.
    const openDrawer = () => {
      if (!drawer) return;
      drawer.removeAttribute('hidden');
      toggle?.setAttribute('aria-expanded', 'true');
      document.querySelector('#jobCenterHeading')?.focus();
    };
    const closeDrawer = ({ restoreFocus = true } = {}) => {
      if (!drawer || drawer.hasAttribute('hidden')) return;
      drawer.setAttribute('hidden', '');
      toggle?.setAttribute('aria-expanded', 'false');
      if (restoreFocus) toggle?.focus();
    };
    toggle?.addEventListener('click', () => { if (drawer?.hasAttribute('hidden')) openDrawer(); else closeDrawer(); });
    document.querySelector('#jobFeedOpenOperations')?.addEventListener('click', openDrawer);
    document.querySelector('#jobCenterClose')?.addEventListener('click', () => closeDrawer());
    drawer?.addEventListener('keydown', (event) => {
      if (event.key === 'Escape') { event.stopPropagation(); closeDrawer(); }
    });
    render();
  };
  window.StepanelJobs = Object.freeze({ init, load, wait, get: (id) => jobs.get(id), render });
  init();
})();
