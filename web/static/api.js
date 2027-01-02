(() => {
  'use strict';

  // Shared request layer for every panel script. It owns CSRF headers, JSON
  // encoding, timeouts, cancellation, and error classification so feature
  // modules never call fetch() directly.

  const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);
  // Every request has a default timeout so a dropped connection cannot leave
  // the interface waiting forever. Long work is submitted as a durable job
  // and followed by job ID, so mutations only need time to be accepted.
  // Uploads can legitimately take much longer than ordinary mutations, but
  // still have a browser-side ceiling. Archive upload callers may override
  // both limits and receive XHR progress events.
  const DEFAULT_READ_TIMEOUT_MS = 30000;
  const DEFAULT_MUTATION_TIMEOUT_MS = 120000;
  const DEFAULT_UPLOAD_TIMEOUT_MS = 55 * 60 * 1000;
  const DEFAULT_UPLOAD_STALL_TIMEOUT_MS = 2 * 60 * 1000;
  // Service lifecycle, route changes and customer account resource setup run
  // inside the request. The server allows these 3 minutes (ServiceOperationPaths in
  // internal/http/timeouts.go, kept identical by
  // TestServiceOperationPathsMatchClient); wait slightly longer so the
  // server's answer, not a client abort, ends the request.
  const SERVICE_OPERATION_PATHS = [
    '/api/accounts',
    '/api/accounts/',
    '/api/apps/',
    '/api/caddy/htaccess',
    '/api/proxy/',
    '/api/python/',
    '/api/sites/deploy',
    '/api/sites/git-rollback',
  ];
  const SERVICE_OPERATION_TIMEOUT_MS = 4 * 60 * 1000;

  const isServiceOperation = (method, url) => {
    const path = String(url).split(/[?#]/)[0];
    // Deleting a route reloads the web server too (IsRouteDeletion).
    if (method === 'DELETE' && /^\/api\/sites\/[^/]+$/.test(path)) return true;
    return SERVICE_OPERATION_PATHS.some((prefix) => path === prefix || (prefix.endsWith('/') && path.startsWith(prefix)));
  };

  const isUpload = (body) =>
    (typeof FormData !== 'undefined' && body instanceof FormData) ||
    (typeof Blob !== 'undefined' && body instanceof Blob);

  const defaultTimeout = (method, body, url) => {
    if (isServiceOperation(method, url)) return SERVICE_OPERATION_TIMEOUT_MS;
    if (isUpload(body)) return DEFAULT_UPLOAD_TIMEOUT_MS;
    if (!MUTATING.has(method)) return DEFAULT_READ_TIMEOUT_MS;
    return DEFAULT_MUTATION_TIMEOUT_MS;
  };

  // A malformed cookie (for example a stray "%") must not throw out of the
  // request layer. Sending no token lets the server answer 403, which the
  // caller reports like any other rejected request.
  const csrf = () => {
    const match = document.cookie.match(/(?:^|; )stepanel_csrf=([^;]+)/);
    if (!match) return '';
    try {
      return decodeURIComponent(match[1]);
    } catch (_) {
      return '';
    }
  };

  const operationKeys = new Map();
  const operationSlot = async (url, value) => {
    const redact = (item) => {
      if (item instanceof FormData) {
        return [...item.entries()].map(([name, entry]) => [name, /password|secret|token|credential|private.?key|api.?key|_key$/i.test(name)
          ? '[sensitive]'
          : typeof File !== 'undefined' && entry instanceof File ? { name: entry.name, size: entry.size, modified: entry.lastModified } : entry]);
      }
      if (Array.isArray(item)) return item.map(redact);
      if (item && typeof item === 'object') {
        return Object.fromEntries(Object.keys(item).sort().map((key) => [key,
          /password|secret|token|credential|private.?key|api.?key|_key$/i.test(key) ? '[sensitive]' : redact(item[key]),
        ]));
      }
      return item;
    };
    // Keep the CSRF token in the digest input so retries are isolated to the
    // authenticated session without writing the token into sessionStorage's
    // visible key names.
    const input = `${csrf()}\n${url}\n${JSON.stringify(redact(value))}`;
    let digest = '';
    try {
      const bytes = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(input));
      digest = Array.from(new Uint8Array(bytes), (byte) => byte.toString(16).padStart(2, '0')).join('');
    } catch (_) {
      // The fallback stays local to this page and stores no request data.
      let hash = 2166136261;
      for (let i = 0; i < input.length; i += 1) hash = Math.imul(hash ^ input.charCodeAt(i), 16777619);
      digest = (hash >>> 0).toString(16);
    }
    return `stepanel:operation:${digest}`;
  };
  const operationKeyFor = async (url, value) => {
    const slot = await operationSlot(url, value);
    try {
      let key = sessionStorage.getItem(slot);
      if (!key) {
        key = crypto.randomUUID ? crypto.randomUUID().replaceAll('-', '') : `${Date.now()}${Math.random().toString(36).slice(2)}`;
        sessionStorage.setItem(slot, key);
      }
      operationKeys.set(slot, key);
      return { slot, key };
    } catch (_) {
      let key = operationKeys.get(slot);
      if (!key) {
        key = crypto.randomUUID ? crypto.randomUUID().replaceAll('-', '') : `${Date.now()}${Math.random().toString(36).slice(2)}`;
        operationKeys.set(slot, key);
      }
      return { slot, key };
    }
  };
  const clearOperationKey = async (url, value) => {
    const slot = await operationSlot(url, value);
    operationKeys.delete(slot);
    try { sessionStorage.removeItem(slot); } catch (_) { /* storage is optional */ }
  };
  const postOperation = async (url, value, options = {}) => {
    const { slot, key } = await operationKeyFor(url, value);
    const headers = { ...(options.headers || {}), 'Idempotency-Key': key };
    const payload = value instanceof FormData || value instanceof Blob ? { body: value } : { json: value };
    try {
      const data = await request(url, { ...options, ...payload, headers, method: 'POST' });
      return {
        data,
        clear: async () => {
          operationKeys.delete(slot);
          try { sessionStorage.removeItem(slot); } catch (_) { /* storage is optional */ }
        },
      };
    } catch (error) {
      // Client validation errors prove that no durable operation was accepted.
      // Keep conflicts and network/server errors retryable with the same key.
      if (error.status >= 400 && error.status < 500 && error.status !== 409) {
        operationKeys.delete(slot);
        try { sessionStorage.removeItem(slot); } catch (_) { /* storage is optional */ }
      }
      throw error;
    }
  };

  const kindForStatus = (status) => {
    if (status === 400 || status === 422) return 'validation';
    if (status === 401) return 'unauthorized';
    if (status === 403) return 'forbidden';
    if (status === 404) return 'not_found';
    if (status === 409) return 'conflict';
    if (status === 429) return 'rate_limited';
    if (status >= 500) return 'server';
    return 'http';
  };

  // ApiError carries enough context for callers to react to the failure class
  // (kind) and for operators to quote the server's request ID in reports.
  class ApiError extends Error {
    constructor(message, { kind, status = 0, requestId = '', data = null, retryAfter = null } = {}) {
      super(message);
      this.name = 'ApiError';
      this.kind = kind;
      this.status = status;
      this.requestId = requestId;
      this.data = data;
      this.retryAfter = retryAfter;
    }
  }

  const xhrUpload = (url, init, { signal, stallTimeout, onUploadProgress }) => new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    let settled = false;
    let stalled = false;
    let uploaded = false;
    let stallTimer = null;
    const cleanup = () => {
      if (stallTimer) clearTimeout(stallTimer);
      if (signal) signal.removeEventListener('abort', abortFromSignal);
    };
    const finish = (callback, value) => {
      if (settled) return;
      settled = true;
      cleanup();
      callback(value);
    };
    const progress = (event, complete = false) => {
      try {
        if (typeof onUploadProgress === 'function') {
          const total = event && event.lengthComputable ? event.total : 0;
          const loaded = event ? event.loaded : 0;
          onUploadProgress({ loaded, total, percent: total > 0 ? Math.floor(loaded * 100 / total) : null, complete });
        }
      } catch (_) {
        // A presentation callback must not interrupt the network transfer.
      }
    };
    const resetStallTimer = () => {
      if (uploaded || stallTimeout <= 0) return;
      if (stallTimer) clearTimeout(stallTimer);
      stallTimer = setTimeout(() => {
        stalled = true;
        xhr.abort();
      }, stallTimeout);
    };
    const abortFromSignal = () => xhr.abort();

    if (signal && signal.aborted) {
      finish(reject, new ApiError('The request was cancelled.', { kind: 'aborted' }));
      return;
    }
    try {
      xhr.open(init.method, url, true);
      xhr.withCredentials = init.credentials === 'include';
      for (const [name, value] of Object.entries(init.headers || {})) xhr.setRequestHeader(name, value);
      xhr.onload = () => finish(resolve, {
        status: xhr.status,
        ok: xhr.status >= 200 && xhr.status < 300,
        text: async () => xhr.responseText || '',
        headers: { get: (name) => xhr.getResponseHeader(name) },
      });
      xhr.onerror = () => finish(reject, new ApiError('Could not reach StePanel. Check the network connection and try again.', { kind: 'network' }));
      xhr.ontimeout = () => finish(reject, new ApiError('The upload timed out. Check the connection and retry.', { kind: 'timeout' }));
      xhr.onabort = () => finish(reject, new ApiError(
        stalled ? 'The upload stalled because no progress was received. Retry when the connection is stable.' : 'The request was cancelled.',
        { kind: stalled ? 'upload_stalled' : 'aborted' },
      ));
      if (xhr.upload) {
        xhr.upload.onprogress = (event) => {
          resetStallTimer();
          progress(event);
        };
        xhr.upload.onload = (event) => {
          uploaded = true;
          if (stallTimer) clearTimeout(stallTimer);
          stallTimer = null;
          progress(event, true);
        };
      }
      if (signal) signal.addEventListener('abort', abortFromSignal, { once: true });
      resetStallTimer();
      xhr.send(init.body);
    } catch (_) {
      finish(reject, new ApiError('Could not start the upload. Check the selected file and try again.', { kind: 'network' }));
    }
  });

  // request(url, options) accepts fetch options plus:
  //   json            value to send as a JSON body (sets Content-Type)
  //   csrf            send the CSRF header; defaults to true for mutations
  //   timeout         milliseconds before the request is aborted
  //   signal          AbortSignal for caller-initiated cancellation
  //   expectedStatus  status or list of statuses treated as success
  //                   (defaults to any 2xx)
  //   errorMessage    fallback message when the server gives none
  //   allowEmpty      accept an empty successful body for explicitly empty
  //                   endpoints (204/205 are empty by definition)
  // It resolves with the parsed JSON body (or null for an allowed empty body) and
  // rejects with an ApiError.
  const request = async (url, options = {}) => {
    const { json, csrf: withCSRF, timeout, stallTimeout, onUploadProgress, signal, expectedStatus, errorMessage, allowEmpty, ...init } = options;
    init.method = (init.method || 'GET').toUpperCase();
    init.headers = { ...(init.headers || {}) };
    if (json !== undefined) {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(json);
    }
    if ((withCSRF ?? MUTATING.has(init.method)) && !init.headers['X-CSRF-Token']) {
      init.headers['X-CSRF-Token'] = csrf();
    }

    const controller = new AbortController();
    let timedOut = false;
    const upload = isUpload(init.body);
    const limit = timeout ?? defaultTimeout(init.method, init.body, url);
    const timer = limit > 0 ? setTimeout(() => { timedOut = true; controller.abort(); }, limit) : null;
    const forwardAbort = () => controller.abort();
    if (signal) {
      if (signal.aborted) controller.abort();
      else signal.addEventListener('abort', forwardAbort, { once: true });
    }
    init.signal = controller.signal;

    let response;
    let text;
    try {
      if (upload && typeof XMLHttpRequest !== 'undefined' && init.credentials !== 'omit') {
        response = await xhrUpload(url, init, {
          signal: controller.signal,
          stallTimeout: stallTimeout ?? DEFAULT_UPLOAD_STALL_TIMEOUT_MS,
          onUploadProgress,
        });
      } else {
        response = await fetch(url, init);
      }
      text = await response.text();
    } catch (error) {
      if (timedOut) throw new ApiError('The request timed out. Check the panel connection and try again.', { kind: 'timeout' });
      if (controller.signal.aborted) throw new ApiError('The request was cancelled.', { kind: 'aborted' });
      if (error instanceof ApiError) throw error;
      throw new ApiError('Could not reach StePanel. Check the network connection and try again.', { kind: 'network' });
    } finally {
      if (timer) clearTimeout(timer);
      if (signal) signal.removeEventListener('abort', forwardAbort);
    }

    const contentType = response.headers.get('Content-Type') || '';
    const isJSONContentType = /^application\/(?:[a-z0-9.+-]*\+)?json(?:\s*;|\s*$)/i.test(contentType.trim());
    const isEmpty = text.trim() === '';
    let data = null;
    let parseError = '';
    if (!isEmpty) {
      try { data = JSON.parse(text); }
      catch (_) { parseError = 'The server returned malformed JSON.'; }
    }
    const expected = expectedStatus === undefined ? null : [].concat(expectedStatus);
    const ok = expected ? expected.includes(response.status) : response.ok;
    const parsedJSON = !isEmpty && !parseError;
    const emptyAllowed = (allowEmpty === true || response.status === 204 || response.status === 205) && isEmpty;
    if (ok) {
      const requestId = response.headers.get('X-Request-ID') || '';
      if (emptyAllowed) return null;
      if (isEmpty) {
        throw new ApiError('The server returned an empty response where JSON was expected.', { kind: 'protocol', status: response.status, requestId });
      }
      if (contentType && !isJSONContentType) {
        const message = /html/i.test(contentType)
          ? 'The server returned an HTML page instead of an API response. Check the reverse proxy or sign-in gateway.'
          : 'The server returned an unexpected content type instead of JSON.';
        throw new ApiError(message, { kind: 'protocol', status: response.status, requestId });
      }
      if (parseError) throw new ApiError(parseError, { kind: 'protocol', status: response.status, requestId });
      return data;
    }

    const requestId = response.headers.get('X-Request-ID') || (data && typeof data === 'object' ? data.request_id : '') || '';
    if (!isEmpty && (/html/i.test(contentType) || (isJSONContentType && parseError))) {
      const protocolMessage = /html/i.test(contentType)
        ? 'The server returned an HTML page instead of an API error. Check the reverse proxy or sign-in gateway.'
        : 'The server returned malformed JSON instead of an API error.';
      throw new ApiError(protocolMessage, { kind: 'protocol', status: response.status, requestId, data });
    }
    const kind = kindForStatus(response.status);
    // Prefer the server's error field; plain-text bodies are shown as-is, but
    // a JSON body without an error field is not useful to an operator.
    let message = (data && typeof data === 'object' && typeof data.error === 'string' ? data.error : '') || (!parsedJSON ? text.trim() : '') || errorMessage || `Request failed (${response.status})`;
    // Server errors are the ones operators escalate; give them the ID to quote.
    if (kind === 'server' && requestId) message += ` (request ID ${requestId})`;
    const retryAfterHeader = response.headers.get('Retry-After');
    const retryAfter = retryAfterHeader && /^\d+$/.test(retryAfterHeader.trim())
      ? Math.min(Number(retryAfterHeader), 60) : null;
    const error = new ApiError(message, { kind, status: response.status, requestId, data, retryAfter });
    if (kind === 'unauthorized') {
      // The session expired or was revoked; the shell decides how to re-auth.
      window.dispatchEvent(new CustomEvent('stepanel:unauthorized', { detail: { url } }));
    }
    throw error;
  };

  const withMethod = (method) => (url, json, options = {}) =>
    request(url, json === undefined ? { ...options, method } : { ...options, method, json });

  // Keep browser password forms aligned with Go's byte-based bcrypt policy.
  const passwordPolicyError = (value, minBytes, maxBytes = 72) => {
    const bytes = new TextEncoder().encode(String(value)).length;
    if (bytes < minBytes || bytes > maxBytes) return `Use ${minBytes}–${maxBytes} UTF-8 bytes. Most letters and numbers count as one byte; emoji and some accented characters count as more.`;
    if (/[\x00\r\n]/.test(value)) return 'Password cannot contain NUL or newline characters.';
    return '';
  };
  const bindPasswordPolicy = (input, minBytes, maxBytes = 72) => {
    if (!input) return;
    const validate = () => {
      if (input.disabled || input.closest?.('[hidden]')) {
        input.setCustomValidity('');
        return;
      }
      input.setCustomValidity(input.value ? passwordPolicyError(input.value, minBytes, maxBytes) : '');
    };
    input.addEventListener('input', validate);
    input.addEventListener('change', validate);
    validate();
    return validate;
  };
  // HTML pattern uses the Unicode-aware `v` regex flag. Escape the hyphen
  // inside the character class so browsers do not treat this pattern as
  // invalid and silently skip client-side validation.
  const DATABASE_PASSWORD_PATTERN = '[A-Za-z0-9!@#%^*_=+.,:\\-]{20,128}';

  window.StepanelAPI = Object.freeze({
    ApiError,
    csrf,
    request,
    postOperation,
    operationKeyFor,
    clearOperationKey,
    get: (url, options = {}) => request(url, { ...options, method: 'GET' }),
    post: withMethod('POST'),
    put: withMethod('PUT'),
    patch: withMethod('PATCH'),
    delete: (url, options = {}) => request(url, { ...options, method: 'DELETE' }),
    passwordPolicyError,
    bindPasswordPolicy,
    DATABASE_PASSWORD_PATTERN,
    DEFAULT_UPLOAD_TIMEOUT_MS,
    DEFAULT_UPLOAD_STALL_TIMEOUT_MS,
  });
})();
