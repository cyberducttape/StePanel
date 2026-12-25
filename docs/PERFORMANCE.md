# StePanel Performance Tuning Guide

## Evidence labels

This guide separates three different claims:

- **Target** — an operational planning goal, not a guarantee.
- **Measured** — a repeatable repository or lab measurement under the stated
  conditions.
- **Validated production ceiling** — a limit accepted by the production gates
  after host, HTTP, filesystem, restore, and recovery evidence. No such ceiling
  is currently certified for StePanel v0.7.0.

The control-plane measurements in [`lab-results/2026-09-29-control-plane-load-baseline.md`](lab-results/2026-09-29-control-plane-load-baseline.md)
are measured SQLite/control-plane microbenchmarks only. They are not HTTP
latency, full restore throughput, or 100-site production evidence.

The control-plane capacity target (500 sites: session validation p99 ≤ 25 ms
with 50 Job Center viewers and two active workers) and its measured results
are in [`lab-results/2026-10-02-control-plane-load-baseline.md`](lab-results/2026-10-02-control-plane-load-baseline.md). Those
results are also synthetic single-process measurements.

High-backlog durable job-claim measurements and their limitations are recorded
in [`CAPACITY.md`](CAPACITY.md). They are synthetic SQLite benchmarks and do
not establish a production capacity ceiling.

HTTP latency is **measured** for synthetic mixed workloads in
[`lab-results/2026-10-02-http-load-baseline.md`](lab-results/2026-10-02-http-load-baseline.md): a real
`stepanel` process with 200- and 500-site fixtures, concurrent readers, and
file-backup jobs. The 500-site profile measured 14.6 ms and 69.0 ms overall
p95 in two runs on a developer laptop after an overview-path optimization;
the pre-fix run measured 392.1 ms. CI enforces p95 ≤ 500 ms on its 200-site
profile. These short synthetic runs are not production hardware, application
traffic, or a certified capacity envelope.

### Targets (not measured or production-validated)

| Metric | Target | Notes |
|--------|----------|-------|
| API Latency P50 | < 100ms | Planning target; no production HTTP measurement yet |
| API Latency P95 | < 500ms | Planning target; enforced in CI for the synthetic mixed workload only |
| API Latency P99 | < 2s | Planning target; heavy operations vary substantially |
| Restore/backup throughput | 50–100 MB/s | Disk/network-dependent planning target only |
| Error rate | < 0.1% | Planning target, not an acceptance threshold |
| Memory usage | < 2 GB | Host- and workload-dependent planning target |

### Validated production ceilings

None currently certified. Do not convert the targets above into an SLO or
promise to customers until the open gates in
[`V1_PRODUCTION_GATES.md`](V1_PRODUCTION_GATES.md) include production HTTP,
restore-throughput, interruption, disk-exhaustion, power-loss, and recovery
evidence.

---

## Configuration Tuning

### Concurrency Settings

```bash
# Default: 2 concurrent jobs (conservative)
# Suitable for: Single host, limited disk I/O

export STEPANEL_MAX_CONCURRENT_JOBS=2

# For larger servers (8+ cores, SSD):
export STEPANEL_MAX_CONCURRENT_JOBS=4

# For high-throughput (16+ cores, fast disks):
export STEPANEL_MAX_CONCURRENT_JOBS=8

# WARNING: Each job uses disk + CPU + memory
# Monitor resource usage when increasing
```

### Upload Limits

```bash
# Default: 20 GB per upload
export STEPANEL_MAX_UPLOAD_BYTES=$((20 * 1024 * 1024 * 1024))
export STEPANEL_CPMOVE_MAX_UPLOAD_BYTES=$((40 * 1024 * 1024 * 1024))

# Ordinary uploads above 20 GiB and cPanel archives above 40 GiB are rejected
# by config validation. Capacity admission may still reject smaller archives.
```

### Archive Entry Limits

cPanel restore applies a hard maximum of 50,000 tar headers, 64 MiB of
normalized-path bookkeeping, and 128 path components. The configured generic
archive entry limit may lower this cPanel limit but cannot raise it. Capacity
admission includes a 4 KiB per unique path object estimate for empty-file and
directory metadata overhead. Operators should still isolate import staging on
a quota-controlled filesystem; the estimate is admission control, not an inode
quota.

```bash
# Default: 1 million entries max
export STEPANEL_MAX_ARCHIVE_ENTRIES=1000000

# Values above 1,000,000 are rejected by config validation. This is a hard
# safety ceiling, not a suggested tuning point.
```

### Retention Settings

```bash
# Default: 168 hours (7 days) for staging retention
export STEPANEL_STAGE_RETENTION_HOURS=168

# For high-volume operations:
export STEPANEL_STAGE_RETENTION_HOURS=72  # 3 days

# For development/testing:
export STEPANEL_STAGE_RETENTION_HOURS=24  # 1 day
```

---

### PHP-FPM master file descriptors

One PHP-FPM master serves every site's pool. It holds a listening socket per
pool and two log pipes per live worker, so its open-file limit bounds how
many workers can run at once. The installer starts PHP-FPM with
`LimitNOFILE=65536`. Under the systemd default of 1,024, a 500-site host
stalled every 17–18 s: new workers failed to start with "Too many open
files", and requests to idle sites hung until the client timed out. With the
raised limit, the same 500-site profile completed 81,362 page requests with
none failing ([report](./lab-results/2026-11-21-capacity-large-06f6e94-fpm-descriptor-fix.md)).

### PHP-FPM idle workers (known limitation)

Each site's pool uses `pm = ondemand` with
`pm.process_idle_timeout = 60s`: an idle site still releases its PHP process,
while bursty traffic is less likely to arrive during php-fpm's worker-exit
race. When php-fpm stops an idle worker, it counts that worker as available
until the worker exits and may not spawn a replacement. A request arriving in
that window can wait until the client times out. An off-host reproduction with
500 sites at about 16 requests per second observed this in about 0.02% of
requests with a 10-second idle timeout (1 in 5,186). This behavior is in
php-fpm itself (PHP 8.3 and current master have the same logic), not in
StePanel.

StePanel uses a 60-second timeout to reduce worker teardown frequency without
keeping one process permanently resident for every site. This trades more
resident workers for fewer idle exits; the 500-site capacity profile must
verify the resulting memory use and zero-timeout target. The timeout is set by
`stepanel-sitectl` and is not configurable per site; manual edits to managed
pool files are overwritten. During an upgrade, the installer atomically
migrates trusted StePanel pool files with the old timeout before PHP-FPM
package scripts can restart the service. It validates the full generated
configuration and keeps rollback snapshots for those pool changes.

## Disk Optimization

### Filesystem Selection

**Best:** SSD with journaling
```bash
# ext4 with noatime (reduces metadata writes)
/dev/sda1 /var/lib/ste-panel ext4 defaults,noatime 0 2
```

**Good:** HDD with journaling  
```bash
# ext4 or xfs
/dev/sdb1 /var/lib/ste-panel ext4 defaults,noatime 0 2
```

**Avoid:** NFS, SMB, or other network filesystems (metadata overhead)

### Disk Layout

**Recommended:** Separate mount points

```bash
/var/lib/ste-panel/          # Control plane data
/var/lib/ste-panel/imports   # Upload staging (temp, high I/O)
/var/lib/ste-panel/backups   # Backup archives (large, sequential)
/var/www/sites               # Site data (frequent access)
```

**Setup:**
```bash
# Check usage
du -sh /var/lib/ste-panel/*
du -sh /var/www/sites/*

# Monitor growth
df -h /var/lib/ste-panel
df -h /var/www

# Set up alerts
df | awk '{if(NR>1 && $5+0 > 80) print "WARNING: " $6 " at " $5}'
```

### Minimum Free Space

```bash
# Default: 5 GB minimum free safety reserve
export STEPANEL_MIN_FREE_BYTES=$((5 * 1024 * 1024 * 1024))

# For high-volume: 10 GB minimum
export STEPANEL_MIN_FREE_BYTES=$((10 * 1024 * 1024 * 1024))

# StePanel refuses operations when below threshold
# Prevents "disk full" corruption
```

### Cleanup Strategies

**Manual cleanup:**
```bash
# Remove old import staging (safe)
find /var/lib/ste-panel/imports -mtime +7 -exec rm -rf {} \;

# Remove old recovery transactions (safe)
find /var/www/sites/.stepanel-recovery -mtime +7 -exec rm -rf {} \;

# Archive old backups to external storage
rsync -av --remove-source-files /var/lib/ste-panel/backups/ s3://archive-bucket/
```

**Automated cleanup:**
```bash
# Add to crontab
0 2 * * * find /var/lib/ste-panel/imports -mtime +7 -exec rm -rf {} \;
0 3 * * 0 find /var/www/sites/.stepanel-recovery -mtime +30 -exec rm -rf {} \;
```

---

## Database Performance

### Connection Settings

**MySQL/MariaDB:**
```ini
# /etc/mysql/conf.d/stepanel.cnf
[mysqld]
max_connections = 100
max_user_connections = 50
connection_time_zone = UTC
```

**PostgreSQL:**
```ini
# /etc/postgresql/14/main/postgresql.conf
max_connections = 100
shared_buffers = 256MB
effective_cache_size = 1GB
```

### Query Performance

```bash
# Check slow queries
mysql -e "SELECT * FROM mysql.slow_log;" 

# Enable query log temporarily
/usr/local/sbin/stepanel-dbctl enable-query-log

# Check diagnostics
curl http://localhost:8090/api/database/diagnostics | jq '.values'
```

### Backup Performance

```bash
# Database dump optimization
# Use single-transaction for consistency (no locks)
export DUMP_OPTIONS="--single-transaction --quick --lock-tables=false"

# For large databases, increase timeout:
export LONG_QUERY_TIME=60

# Monitor dump progress
tail -f /var/log/mysql/slow.log
```

---

## Application Performance

### Memory Management

```bash
# Check memory usage
ps aux | grep stepanel | grep -v grep | awk '{print $6}'

# Monitor over time
watch -n 5 'ps aux | grep stepanel | grep -v grep | awk "{print \$6}"'

# If memory grows unbounded, may indicate:
# - Memory leak in Go code
# - Unbounded cache growth
# - Session table growth
```

### Goroutine Monitoring

```bash
# Check goroutine count
curl http://localhost:8090/metrics | grep runtime_goroutines

# Healthy baseline: 50-100 goroutines
# Growing baseline: May indicate goroutine leak
# Per-request: ~5-10 goroutines per active request
```

### HTTP Performance

```bash
# Request latency histogram
curl http://localhost:8090/metrics | grep stepanel_http_request_duration

# Error rate
curl http://localhost:8090/metrics | grep stepanel_http_errors_total

# Monitor dashboard
curl http://localhost:8090/api/health | jq '.request_rate'
```

---

## Backup Strategy

### Scheduling

Use StePanel's built-in backup schedules rather than cron: they run as
durable jobs, respect the host-wide resource budget, keep the newest
`keep_last` backups, upload the offsite copy, and trigger automatic restore
rehearsals. Set one per site from the site's Backups tab or with the
administrator API (interval 5–10080 minutes, `keep_last` 1–365):

```bash
curl -X PUT https://panel.example.com/api/backup-schedules \
  -H "Authorization: Bearer $STEPANEL_TOKEN" -H "Content-Type: application/json" \
  -d '{"site":"example","interval_minutes":1440,"keep_last":14,"include_databases":true,"enabled":true}'
```

Backups run when each schedule comes due, and at most
`STEPANEL_MAX_CONCURRENT_JOBS` heavy jobs run at once, so many daily
schedules queue rather than overload the host.

**Configuration:**
```bash
export STEPANEL_STAGE_RETENTION_HOURS=168  # 7-day staging retention
export STEPANEL_GIT_RELEASE_RETENTION=3    # Keep 3 Git releases
export STEPANEL_GIT_RELEASE_MAX_AGE_HOURS=168  # For 7 days
```

### Verification

```bash
# Verify a backup offline (backups live under /var/backups/stepanel/sites/<site>)
/opt/stepanel/stepanel verify-backup /var/backups/stepanel/sites/<site>/<backup-name>

# Restore into an isolated staging site without touching production
curl -X POST https://panel.example.com/api/backups/restore-to-staging \
  -H "Authorization: Bearer $STEPANEL_TOKEN" -H "Content-Type: application/json" \
  -d '{"site":"example","backup":"<backup-name>","domain":"staging.example.com"}'
```

Each site's Recovery status (Backups tab, or `GET /api/sites/recovery/{site}`)
shows when a backup was last proven restorable by a rehearsal.

---

## Monitoring & Profiling

### Real-Time Monitoring

```bash
# CPU usage
top -p $(pgrep -f stepanel | tr '\n' ',')

# Memory usage
smem -p stepanel

# Disk I/O
iostat -x 1

# Network I/O
iftop -i eth0
```

### Profiling

```bash
# Enable pprof (development only)
# Add to main.go after starting HTTP server:
# import _ "net/http/pprof"

# CPU profile (30 seconds)
curl http://localhost:6060/debug/pprof/profile?seconds=30 > cpu.prof
go tool pprof -http=:8081 cpu.prof

# Heap profile
curl http://localhost:6060/debug/pprof/heap > heap.prof
go tool pprof -http=:8081 heap.prof

# Goroutine profile
curl http://localhost:6060/debug/pprof/goroutine > goroutine.prof
go tool pprof goroutine.prof
```

### Long-Running Diagnostics

```bash
# Monitor over 1 hour
while true; do
  echo "$(date) - $(curl -s http://localhost:8090/metrics | grep stepanel_http_requests_total | awk '{print $2}')"
  sleep 60
done

# Track memory growth
ps aux | grep stepanel | grep -v grep | awk '{print $6, $4, $3}' >> /tmp/memory.log

# Analyze trends
awk '{print $1, $2}' /tmp/memory.log | tail -60
```

---

## Optimization Checklist

- [ ] Enable SSD for /var/lib/ste-panel
- [ ] Mount with `noatime` flag
- [ ] Set STEPANEL_MAX_CONCURRENT_JOBS to match CPU cores / 2
- [ ] Monitor disk space (set alerts at 80%)
- [ ] Schedule backups outside peak hours
- [ ] Test restore workflows monthly
- [ ] Monitor error rates (target < 0.1%)
- [ ] Review slow query log weekly
- [ ] Archive old backups monthly
- [ ] Update statistics for database query planner
- [ ] Monitor memory for unbounded growth
- [ ] Track goroutine count for leaks
- [ ] Measure API latency baseline

---

## Troubleshooting Performance

### Slow Restores

```bash
# Check disk I/O
iostat -x 1 | grep -E 'Device|sda'

# If r/s or w/s very high:
# - Database too slow: check connections
# - Disk too slow: check SSD health
# - Network (if NFS): add local cache

# Check job status
curl http://localhost:8090/api/jobs | jq '.jobs[] | select(.status=="running")'

# Increase concurrent jobs if under-utilizing disk
```

### High Memory Usage

```bash
# Check what's consuming memory
pmap -x $(pgrep -f stepanel) | tail -20

# If Go runtime large: Run garbage collection
# (No direct GC trigger in Go, but can restart service)

# If sessions growing: Check session cleanup
curl http://localhost:8090/api/health | jq '.sessions'

# If caches growing: Review application code
```

### Slow API Responses

```bash
# Check if database slow
/usr/local/sbin/stepanel-dbctl diagnostics

# Check if disk I/O bottleneck
iostat -x 1

# Check if goroutine exhaustion
curl http://localhost:8090/metrics | grep runtime_goroutines

# Restart if suspect memory bloat
sudo systemctl restart stepanel
```

---

## SLA targets (planning only; not production evidence)

```
Availability:      99.9% (planning target)
Restore Latency:   < 30 minutes (planning target)
Backup Latency:    < 30 minutes (planning target)
API Latency:       < 500ms (planning target)
Error Rate:        < 0.1% (planning target)
```

---

**Last Updated:** September 2026  
**Version:** v0.7.0
