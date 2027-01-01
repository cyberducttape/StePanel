# StePanel Security

**Last Updated:** 2027-01-01
**Status:** Security reference; release approval is governed by [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md)

This document summarizes implemented security controls and known limitations. It is
not a production-release approval. See [V1_PRODUCTION_GATES.md](./V1_PRODUCTION_GATES.md)
for the sole current release gate and [PRODUCTION_READINESS.md](./PRODUCTION_READINESS.md)
for deployment status.

## Architecture

StePanel runs as a privileged control panel for WordPress sites. Security is enforced at multiple layers:

1. **Authentication**: API tokens, TOTP, per-site isolation
2. **Authorization**: Admin-only endpoints, site-scoped operations
3. **Isolation**: Tenant-scoped authorization, per-operation cgroups for package commands, symlink rejection, filesystem bounds
4. **Hardening**: Container registry allowlist, webhook auth, no legacy protocols

## Completed Security Features

### Authentication & Tokens
- ✅ API token rate limiting (600 req/min per token, configurable)
- ✅ Legacy unscoped tokens refused and revoked at a host-wide hard cutoff (see LEGACY_TOKEN_MIGRATION.md)
- ✅ TOTP enforcement for admin login
- ✅ Session management with secure cookies
- ✅ Customer token scopes are re-checked against the member's current role and tenant suspension on every request, not only at issuance
- ✅ Queued work follows the token that queued it: a site operation queued by an API token records the token ID and runs only if that token is still active (not revoked, expired, or deleted, and still owned by the requester) when a worker starts it. Revoking a token cancels its queued operations; an operation already running completes, and its outcome is recorded normally
- ✅ Queued work from a browser session follows the account: the operation records the account's session revocation generation and a hash of the queuing session (never the session ID). Logging out ends one session and does not cancel work already queued. An account-wide revocation (password change or reset, suspension, MFA or role change, deletion, "log out other devices") cancels work queued before it, except work queued by the session that survived it, and the account must still exist and not be suspended when a worker starts the operation (`session.queued_work.revoked`). An operation already running completes; handlers re-check the requester's current role and site ownership

### Container Security
- ✅ Registry allowlist (docker.io, ghcr.io and quay.io by default; see [CONTAINER_REGISTRY_ALLOWLIST.md](./CONTAINER_REGISTRY_ALLOWLIST.md))
- ✅ Digest-pinned image requirement (tag+sha256 validation)
- ✅ Path injection prevention in image references

### Archive Import
- ✅ SSRF protection: HTTPS only, and only public internet addresses, checked on the address actually connected to (defeats DNS rebinding); redirects are revalidated
- ✅ Limits: 250,000 entries and 50 GB decompressed for generic archives (cPanel imports use `STEPANEL_MAX_ARCHIVE_ENTRIES`)
- ✅ Size-bounded downloads (prevents streaming attacks)
- ✅ Symlink rejection during extraction
- ✅ Path traversal validation (.. rejection, absolute path rejection)
- ✅ Decompression bomb protection (50GB limit)
- ✅ Context-aware cancellation (imports respect job cancellation)

### File Operations
- ✅ Symlink safety in backup/restore (O_NOFOLLOW)
- ✅ Opaque tenant authorization capability required by the site file-store interface
- ✅ Recursive directory traversal safety (filepath.WalkDir)
- ✅ Atomic file writes (temporary file + rename pattern)

### Outbound requests
- ✅ One policy (`internal/safehttp`) for archive downloads and scheduled-task completion webhooks: no loopback, private, link-local, cloud metadata, CGNAT, or translation-prefix destinations; environment proxies ignored
- ✅ Task webhooks are validated when saved and again when delivered
- ⚠️ Tenant code (PHP, tasks, workers) shares the host network; task units deny only cloud metadata ranges

### Security properties and scope

- ✅ Production privileged mutations use typed root-broker operations with
  operation-specific validation; the panel and worker do not receive general
  sudo access or a generic shell payload path.
- ✅ `internal/safehttp` validates public HTTPS destinations, rejects URL
  credentials/fragments and private or loopback ranges, revalidates redirects,
  and enforces the address policy again at connection time.
- ⚠️ These controls reduce StePanel attack surface but do not change the
  shared-kernel tenant boundary described in `SECURITY.md`. Unix users,
  ownership, PHP-FPM pools, and cgroups are suitable isolation for trusted or
  semi-trusted shared hosting, not for mutually hostile arbitrary-code tenants.
- ✅ Site file stores accept a control-plane `SiteAccess` capability instead
  of a raw site name. The HTTP route mints it only after ownership checks;
  the concrete authorization value remains private to the control-plane
  package.

### Webhooks
- ✅ Per-site webhook isolation
- ✅ Repository allowlist (webhook can only deploy from configured repos)
- ✅ Reference (branch/tag) filtering
- ✅ Audit logging for webhook failures

## Known Limitations

### Archive Import
- Database restoration is optional: automatic restoration requires managed-helper availability,
  valid archive credentials, and a successful transactional restore; otherwise the SQL dump
  remains an explicit operator follow-up
- Config file updates use atomic writes with proper parsing (preserves file permissions)
- Memory tracking for largest-files limited to 100 entries (to prevent memory bombs)
- No archive encryption support

### Process Management
- General helper cancellation signals the command's Unix process group with
  SIGTERM and escalates to SIGKILL after 250 ms; a descendant that creates a
  new session can escape that signal. Customer-
  controlled Node lifecycle/build commands, Composer operations, and Python
  package build backends run in transient systemd services with
  `KillMode=control-group`, a 15-minute runtime limit, a per-operation task
  cap, and the site's resource slice. Rootless container builds are also
  bounded by a transient systemd unit and container limits. These controls
  contain their process trees but do not make shared-kernel hosting suitable
  for mutually hostile tenants.
- Windows process handling is less robust; native production support is Linux.

### Recovery proof hooks
`STEPANEL_RECOVERY_PROOF_COMMAND` is a trusted, operator-managed extension, not
a plugin interface. It runs as the unprivileged `stepanel` service account
(never as root) with a minimal environment: `PATH`, `LANG`, and the site and
stage inputs, without the panel's secrets. Its output is discarded.

- **Enforced:** the resolved executable and every directory above it must be
  owned by root and not group- or world-writable (a root-owned sticky
  directory is accepted as an ancestor). A compromised panel therefore cannot
  replace the program that certifies its own recoveries. Install it, for
  example, as `/usr/local/libexec/stepanel/recovery-proof` with `root:root
  0755`.
- **Accepted risk:** while it runs, the hook has everything the `stepanel`
  account can read: the control-plane database, staged backups, and the panel
  state directory. Do not configure code you would not run as the panel
  itself. Third-party or customer-supplied proof programs need a separate
  restricted identity and sandbox, which StePanel does not provide; that is
  not supported.

## Threat Model

### Threats We Defend Against

1. **Compromised API Token**
   - Mitigated: Rate limiting per token, token expiration, audit logging
   - Remaining risk: Attacker with valid token can perform all operations the token allows

2. **Malicious Archive Upload**
   - Mitigated: SSRF protection, size limits, entry limits, symlink rejection
   - Remaining risk: Decompression bomb still consumes 50GB RAM during inspection

3. **Privilege Escalation**
   - Mitigated: All operations scoped to authenticated user, no setuid helpers
   - Remaining risk: Process compromise affects all sites on that host

4. **Supply Chain (Container Images)**
   - Mitigated: Registry allowlist, digest pinning required
   - Remaining risk: Compromised upstream images (docker.io/library/...) affect all users

5. **Admin Session Compromise**
   - Mitigated: HTTPS, TOTP, session expiration
   - Risk: Attacker with admin session has unrestricted host access

### Threats Out of Scope

- Physical host compromise
- Network interception (assumes HTTPS)
- Brute-force credential attacks (rate limiting insufficient for offline testing)
- Compromised database layer

## Audit & Compliance

### Audit Ledger
High-impact operations (access grants, credential changes, deletions,
deployments, restores) record a durable intent before mutating and are
refused if they cannot; revocations are never blocked and are recorded
afterwards. Informational events are best-effort telemetry. See
[AUDIT_CONTRACT.md](./AUDIT_CONTRACT.md) for the contract and the
classification of every operation.

### Code Review
- Archive importer: Adversarial test suite with 75+ security tests
- Container validation: Path injection and registry tests
- HTTP handlers: Request forgery prevention (SSRF, path injection)

### Testing
- Path traversal validation in all extract paths
- Symlink rejection in all file operations  
- Rate limiter bounded-memory and behavior tests
- Process tree cancellation under timeout and explicit kill

## Recommendations for Operators

1. **Network Isolation**
   - Run StePanel on isolated network segment
   - Restrict outbound to only essential endpoints (package mirrors, container registry)
   - Block admin access from untrusted networks

2. **Access Control**
   - Enable TOTP for all admin accounts
   - Rotate API tokens regularly (30+ day lifecycle)
   - Audit token usage via /api/admin/tokens endpoint
   - Disable HTTP (HTTPS only)

3. **Monitoring**
   - Watch the audit log (`STEPANEL_AUDIT_LOG`, `/var/lib/ste-panel/audit.jsonl` when installed) or `/api/audit/events`
   - Alert on webhook authorization failures (potential compromised webhook)
   - Track decompressed archive sizes (>10GB may indicate attack)
   - Monitor process CPU/memory (decompression bomb detection)

4. **Incident Response**
   - Revoke all tokens immediately if admin account compromised
   - Investigate webhook failures for repository compromise
   - Review extracted archives for suspicious paths before restoration

## Version History

- **v0.7** (Historical): import workflow functional for controlled single-host operation
- **v0.6**: Container registry allowlist, digest pinning
- **v0.5**: Archive import beta (no DB restoration yet)
- **v0.4**: Legacy token deprecation, TOTP enforcement

## See Also

- [PRODUCTION_READINESS.md](./PRODUCTION_READINESS.md) — Feature completeness matrix
- [ARCHITECTURE.md](./ARCHITECTURE.md) — System design and components
- [ROADMAP.md](./ROADMAP.md) — Planned features and timeline

---

This document is written by hand. If the code contradicts it, the code is right; please open an issue.
