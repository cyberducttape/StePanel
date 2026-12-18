package stepanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/accounts"
	"github.com/cyberducttape/StePanel/internal/audit"
	authpolicy "github.com/cyberducttape/StePanel/internal/auth"
	"github.com/cyberducttape/StePanel/internal/backup"
	"github.com/cyberducttape/StePanel/internal/domainname"
	httputil "github.com/cyberducttape/StePanel/internal/http"
	"github.com/cyberducttape/StePanel/internal/metadata"
	"github.com/cyberducttape/StePanel/internal/operations"
	passwordvalidation "github.com/cyberducttape/StePanel/internal/password"
	"github.com/cyberducttape/StePanel/internal/recovery"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
	"github.com/cyberducttape/StePanel/internal/safehttp"
	"github.com/cyberducttape/StePanel/internal/sitefiles"
	"github.com/cyberducttape/StePanel/internal/siteidentity"
	siteauthority "github.com/cyberducttape/StePanel/internal/sites"
	"github.com/cyberducttape/StePanel/internal/sqliteutil"
	"github.com/cyberducttape/StePanel/internal/state"
	"github.com/cyberducttape/StePanel/internal/upload"
)

type App struct {
	Config Config
	View   *template.Template
	// PanelView renders the customer panel (web/panel.html).
	PanelView                  *template.Template
	AssetVersion               string
	Auth                       Auth
	Jobs                       *Jobs
	Metrics                    *Metrics
	siteRuntimeMetrics         *siteRuntimeMetricsStore
	Schedules                  *backupSchedules
	Accounts                   *AccountStore
	recovery                   recoveryState
	visitorPending             visitorWithdrawalLedger // unsaved withdrawals (domain_visitor_reconciler.go)
	startup                    startupState
	Environments               *EnvironmentStore
	Redis                      *RedisAllocationStore
	DNSDesired                 *DNSDesiredStore
	Routes                     *RouteStore
	Domains                    *DomainClaimStore
	Access                     *SiteAccessStore
	Workers                    *WorkerStore
	Composer                   *ComposerStore
	PHP                        *PHPProfileStore
	Tasks                      *TaskStore
	APITokens                  *apiTokenStore
	Deployments                *DeploymentStore
	Resources                  *ResourceStore
	Webhooks                   *WebhookConfigStore
	Notifications              *operatorNotificationStore
	operatorNotificationTestMu sync.Mutex
	operatorNotificationTestAt time.Time
	Suspensions                *siteSuspensionStore
	AuditOutbox                *auditOutboxStore
	BackupIndex                *metadata.BackupIndex
	// releaseDigests records retired releases' content digests.
	releaseDigests               *releaseDigestStore
	Recovery                     *recovery.Store
	ResourceBudget               *ResourceBudget
	MetadataCache                *MetadataCache
	databaseDiagnosticsMu        sync.Mutex
	databaseDiagnosticsCache     DatabaseDiagnostics
	databaseDiagnosticsFlight    *databaseDiagnosticsFlight
	databaseDiagnosticsAttemptAt time.Time
	databaseInventoryMu          sync.Mutex
	databaseInventoryCache       []DatabaseResource
	databaseInventoryAt          time.Time
	databaseInventoryAttemptAt   time.Time
	databaseInventoryRefreshErr  string
	databaseInventoryFlight      *databaseInventoryFlight
	databaseInventoryEpoch       uint64
	wordpressDBProbeMu           sync.Mutex
	wordpressDBProbeCache        map[string]siteWordPressDBProbe
	wordpressDBProbeFlights      map[string]*wordpressDBProbeFlight
	wordpressDBProbeGlobalGen    uint64
	wordpressDBProbeSiteGen      map[string]uint64
	fpmStatusMu                  sync.Mutex
	fpmStatusCache               map[string]fpmStatusCacheEntry
	gitActivationMu              sync.Mutex
	capacityInitMu               sync.Mutex
	fileUploadMu                 sync.Mutex
	fileUploads                  *sitefiles.UploadManager
	fileUploadReservations       map[string]*siteFileUploadReservation
	webhookReplayCache           *WebhookReplayCache
	siteOperations               operations.Locks
	dbLocks                      *operations.DBLocks
	siteManager                  siteauthority.Manager
	// stagingPromotionHost overrides promotion backups and clones in tests.
	stagingPromotionHost stagingPromotionHost
	// capacity holds free space promised to in-progress archive uploads.
	capacity *capacityLedger
	// upgradeDrain pauses new claims and mutations while an upgrade waits
	// for running jobs (upgrade_drain.go).
	upgradeDrain *upgradeDrainGate
	// streams bounds open server-sent event streams.
	streams streamLimiter
}

// capacityLedger returns the process-wide ledger shared by all handlers. The
// lazy zero-value path keeps focused App tests convenient; production injects
// the initialized SQLite-backed ledger so owner PID/start identity is kept.
func (a *App) capacityLedger() *capacityLedger {
	a.capacityInitMu.Lock()
	defer a.capacityInitMu.Unlock()
	if a.capacity == nil {
		a.capacity = &capacityLedger{}
	}
	return a.capacity
}

// startupState separates process liveness from control-plane readiness. The
// HTTP server can therefore expose /livez and an honest 503 /readyz while
// recovery and reconciliation are still running.
type startupState struct {
	mu         sync.RWMutex
	inProgress bool
	err        error
	// hostErr holds host reconciliation failures. Unlike err it is
	// replaced by the background retries, so readiness recovers once the
	// host converges.
	hostErr error
}

const uploadMultipartOverhead int64 = 32 << 20

// cpmoveImportRequestBytes bounds /api/cpmove/import, which references an
// inspected upload by ID and never carries the archive itself.
const cpmoveImportRequestBytes int64 = 1 << 20

func maxUploadRequestBytes(maxArchive int64) int64 {
	if maxArchive <= 0 {
		return maxArchive
	}
	return maxArchive + uploadMultipartOverhead
}

// recoveryState holds the latest required-state persistence failure. It is
// written by persistence paths on request goroutines and read by /readyz, so
// access is synchronized.
type recoveryState struct {
	mu  sync.RWMutex
	err error
}

func (s *recoveryState) set(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

func (s *recoveryState) get() error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.err
}

func (s *startupState) begin() {
	s.mu.Lock()
	s.inProgress = true
	s.err = nil
	s.hostErr = nil
	s.mu.Unlock()
}

func (s *startupState) finish(err error) {
	s.mu.Lock()
	s.inProgress = false
	s.err = err
	s.mu.Unlock()
}

func (s *startupState) setHostState(err error) {
	s.mu.Lock()
	s.hostErr = err
	s.mu.Unlock()
}

func (s *startupState) status() (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.inProgress, errors.Join(s.err, s.hostErr)
}

// Main runs the stepanel executable: it dispatches the command-line
// subcommands and otherwise starts the panel. cmd/stepanel is the binary
// entry point; the application itself lives in this importable package.
func Main() {
	workerMode := len(os.Args) == 2 && os.Args[1] == "worker"
	if len(os.Args) == 3 && os.Args[1] == "initialize-control-plane-db" {
		if err := initializeControlPlaneDatabase(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "control-plane database initialized:", filepath.Clean(os.Args[2]))
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		_, _ = fmt.Fprintf(os.Stdout, "StePanel %s\ncommit: %s\nbuilt: %s\n", Version, Commit, BuildDate)
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "validate-domain" {
		if err := domainname.Validate(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "task-webhook" {
		if err := runTaskWebhook(context.Background(), safehttp.Policy{}, os.Args[2:], os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && (os.Args[1] == "setup" || os.Args[1] == "init") {
		runSetupCommand(os.Args[2:])
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "convert-htaccess" {
		content, err := io.ReadAll(io.LimitReader(os.Stdin, maxHTAccessBytes+1))
		if err != nil || len(content) > maxHTAccessBytes {
			log.Fatal(".htaccess input exceeds the 256 KiB limit")
		}
		conversion, err := translateHTAccess(string(content))
		if err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprint(os.Stdout, conversion.CaddyDirectives)
		for _, warning := range conversion.Warnings {
			_, _ = fmt.Fprintln(os.Stderr, "warning:", warning)
		}
		if len(conversion.Warnings) > 0 {
			os.Exit(2)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "verify-backup" {
		cfg := LoadConfig()
		manifest, err := VerifySiteBackupStrict(os.Args[2], cfg.BackupSigningKey, cfg.backupDecryptionKeys()...)
		if err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprintf(os.Stdout, "%s  %s\n", manifest.ArchiveSHA256, filepath.Join(os.Args[2], manifest.Archive))
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "offsite-recovery-proof" {
		result, err := RunOffsiteRecoveryProof(LoadConfig())
		if err != nil {
			// Recovery-proof errors can wrap database-helper output. That output
			// may contain the temporary database credential used by the proof, so
			// do not send the raw error to process logs.
			_, _ = fmt.Fprintln(os.Stderr, "offsite recovery proof failed; details suppressed to protect restored credentials")
			os.Exit(1)
		}
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprintln(os.Stdout, string(data))
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "backup-layout" && os.Args[2] == "flatten" {
		if err := runBackupLayoutFlatten(os.Args[3]); err != nil {
			log.Fatalf("flatten backup layout: %v", err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "upgrade-preflight" {
		if err := runUpgradePreflight(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "webhook-secrets" && os.Args[2] == "disable-unreadable" {
		if err := runDisableUnreadableWebhookSecrets(LoadConfig()); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "upgrade-drain" {
		if err := runUpgradeDrainCommand(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "verify-audit" {
		if err := audit.Verify(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprintf(os.Stdout, "audit chain verified: %s\n", os.Args[2])
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "dr-check" {
		if err := runDRCheck(LoadConfig()); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "resolve-recovery" {
		if len(os.Args) != 4 || os.Args[3] != "--confirm-host-reconciled" {
			log.Fatal("usage: stepanel resolve-recovery TRANSACTION_ID --confirm-host-reconciled (stop panel and worker first)")
		}
		cfg := LoadConfig()
		panelLock, err := acquireProcessLock(cfg.JobState + ".lock")
		if err != nil {
			log.Fatal("stop StePanel before resolving a recovery intervention: ", err)
		}
		defer panelLock.Close()
		workerLock, err := acquireProcessLock(cfg.JobState + ".lock.worker")
		if err != nil {
			log.Fatal("stop stepanel-worker before resolving a recovery intervention: ", err)
		}
		defer workerLock.Close()
		transaction, err := loadRecoveryIntervention(cfg.RecoveryRoot, os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		detail := fmt.Sprintf("operator confirmed host reconciliation for site %s with --confirm-host-reconciled", transaction.Site)
		if err := SecurityAuditRequired(cfg.AuditLog, "local-operator", "recovery.intervention-resolution-attempted", transaction.ID, detail); err != nil {
			log.Fatal("record recovery intervention resolution attempt: ", err)
		}
		if err := resolveRecoveryIntervention(cfg.RecoveryRoot, os.Args[2]); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "recovery intervention cleared:", os.Args[2])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "backup-control-plane" {
		if err := backupControlPlane(LoadConfig().ControlPlaneDB, os.Args[2]); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, os.Args[2])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "restore-control-plane" && os.Args[2] == "--dry-run" {
		log.Fatal("restore-control-plane requires SOURCE --dry-run")
	}
	if len(os.Args) == 4 && os.Args[1] == "restore-control-plane" && os.Args[3] == "--dry-run" {
		if err := verifyControlPlaneBackup(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "control-plane backup verified:", os.Args[2])
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "restore-control-plane" && os.Args[3] == "--replace" {
		cfg := LoadConfig()
		panelLock, err := acquireProcessLock(cfg.JobState + ".lock")
		if err != nil {
			log.Fatal("stop StePanel before live control-plane restore: ", err)
		}
		defer panelLock.Close()
		workerLock, err := acquireProcessLock(cfg.JobState + ".lock.worker")
		if err != nil {
			log.Fatal("stop stepanel-worker before live control-plane restore: ", err)
		}
		defer workerLock.Close()
		if err := restoreControlPlane(os.Args[2], cfg.ControlPlaneDB); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "control-plane restored:", cfg.ControlPlaneDB)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "hash-password" {
		password, err := io.ReadAll(io.LimitReader(os.Stdin, 1025))
		if err != nil {
			log.Fatal("could not read password input: ", err)
		}
		if len(password) > 1024 {
			log.Fatal("password input exceeds the 1024-byte read limit")
		}
		if err := passwordvalidation.Validate(string(password), passwordvalidation.MinPasswordBytes); err != nil {
			log.Fatal(err)
		}
		hash, err := hashPassword(string(password))
		if err != nil {
			log.Fatal(err)
		}
		_, _ = fmt.Fprintln(os.Stdout, hash)
		return
	}
	cfg := LoadConfig()
	// Reject an unauthenticated production configuration before performing any
	// further startup work or assembling HTTP routes.
	auth, err := NewAuthForConfig(cfg)
	if err != nil {
		log.Fatal(err)
	}
	if cfg.Production && os.Getenv("STEPANEL_ACCOUNT_STATE") == "" {
		cfg.AccountState = filepath.Join(filepath.Dir(cfg.SessionState), "accounts.json")
	}
	if cfg.Production && strings.TrimSpace(cfg.AccountKey) == "" {
		log.Fatal("production requires STEPANEL_ACCOUNT_KEY to encrypt customer TOTP secrets")
	}
	if err := ValidateConfig(cfg); err != nil {
		log.Fatalf("invalid configuration: %v", err)
	}
	if bypasses := activeSafetyBypasses(); cfg.Production && len(bypasses) > 0 {
		detail := "unsafe lab mode: " + strings.Join(bypasses, ", ")
		log.Printf("CRITICAL: production safety invariants are bypassed (%s); this host is not production-safe", strings.Join(bypasses, ", "))
		TelemetryAudit(cfg.AuditLog, "system", "control_plane.safety_bypass_active", Version, detail)
	}
	if strings.TrimSpace(cfg.AccountState) == "" || strings.ContainsAny(cfg.AccountState, "\x00\r\n") || cfg.Production && !filepath.IsAbs(cfg.AccountState) {
		log.Fatal("STEPANEL_ACCOUNT_STATE must be a non-empty filesystem path and absolute in production")
	}
	if strings.TrimSpace(cfg.ControlPlaneDB) == "" || strings.ContainsAny(cfg.ControlPlaneDB, "\x00\r\n") || cfg.Production && !filepath.IsAbs(cfg.ControlPlaneDB) {
		log.Fatal("STEPANEL_CONTROL_PLANE_DB must be a non-empty filesystem path and absolute in production")
	}
	auth.AuditLog = cfg.AuditLog
	audit.SetDefault(audit.New(cfg.AuditLog))
	// Wire the trusted-proxy CIDRs into auth. The prior code assigned a
	// bare bool (auth.TrustProxy = cfg.TLSAlreadyTerminated), which meant
	// any client that could reach the panel could spoof X-Forwarded-For
	// and impersonate any IP in rate limits and audit records. Now we
	// parse an explicit CIDR list from STEPANEL_TRUSTED_PROXY_CIDRS and
	// only consult forwarded headers when the direct peer is inside one
	// of them. If TLS is terminated but no CIDRs are configured, we
	// default to loopback so a local reverse proxy on the same host
	// continues to work and admins running a remote proxy get a clear
	// signal that they must configure it explicitly.
	trustedProxies, tpErr := authpolicy.ParseTrustedProxyCIDRs(cfg.TrustedProxyCIDRs)
	if tpErr != nil {
		log.Fatalf("invalid STEPANEL_TRUSTED_PROXY_CIDRS: %v", tpErr)
	}
	if len(trustedProxies) == 0 && cfg.TLSAlreadyTerminated {
		defaults, err := authpolicy.ParseTrustedProxyCIDRs("127.0.0.1/32,::1/128")
		if err != nil {
			log.Fatalf("parse default trusted-proxy CIDRs: %v", err)
		}
		trustedProxies = defaults
		log.Printf("STEPANEL_TLS_TERMINATED=1 with no STEPANEL_TRUSTED_PROXY_CIDRS; defaulting to loopback. Configure explicitly if your reverse proxy is not co-located.")
	}
	auth.TrustedProxies = trustedProxies
	for _, directory := range []struct {
		path string
		mode os.FileMode
	}{{cfg.ImportRoot, 0700}, {cfg.BackupRoot, 0700}, {filepath.Dir(cfg.JobState), 0750}, {filepath.Dir(cfg.SessionState), 0750}, {filepath.Dir(cfg.AccountState), 0750}, {filepath.Dir(cfg.ControlPlaneDB), 0750}, {cfg.RecoveryRoot, 0700}} {
		if err := os.MkdirAll(directory.path, directory.mode); err != nil {
			log.Fatalf("initialize managed directory %s: %v", directory.path, err)
		}
	}
	// Backups published before per-site backup directories move into them
	// before anything lists, prunes or restores a backup.
	if migration, err := migrateBackupLayout(cfg.BackupRoot); err != nil {
		log.Fatalf("move backups into per-site directories: %v (%d moved before the error; restart to continue)", err, migration.Moved)
	} else {
		if migration.Moved > 0 {
			log.Printf("moved %d backup(s) into per-site backup directories", migration.Moved)
		}
		if migration.Unattributed > 0 {
			log.Printf("WARNING: %d entr(ies) in %s could not be attributed to a site and were left in place (first: %s); they are not listed, restored or pruned until an operator moves or removes them", migration.Unattributed, cfg.BackupRoot, strings.Join(migration.Names, ", "))
		}
	}
	processLockPath := cfg.JobState + ".lock"
	if workerMode {
		processLockPath += ".worker"
	}
	processLock, err := acquireProcessLock(processLockPath)
	if err != nil {
		log.Fatalf("acquire process lock: %v", err)
	}
	defer processLock.Close()
	controlPlaneDB, err := openControlPlaneDB(cfg.ControlPlaneDB)
	if err != nil {
		log.Fatalf("open control-plane database: %v", err)
	}
	defer controlPlaneDB.Close()
	// Site managers resolve placed sites to hosting-account homes (ADR-0007).
	registerSitePlacementDB(controlPlaneDB)
	if err := siteidentity.MigrateExisting(controlPlaneDB, cfg.WebRoot); err != nil {
		log.Fatalf("migrate site Unix identities: %v", err)
	}
	auditOutbox, err := newAuditOutboxStore(controlPlaneDB)
	if err != nil {
		log.Fatalf("initialize audit outbox: %v", err)
	}
	defaultAuditOutbox = auditOutbox
	// After an audit-key rotation the chain state is still signed with the
	// previous key; record the rotation so the next append re-signs it.
	if rotating, err := audit.ChainSignedWithPreviousKey(cfg.AuditLog); err == nil && rotating {
		TelemetryAudit(cfg.AuditLog, "system", "security.audit_key.rotated", "audit-log", "the audit chain continues under the current STEPANEL_AUDIT_KEY; keep the previous key in STEPANEL_AUDIT_PREVIOUS_KEYS while pre-rotation history is retained")
	}
	notifications, err := newOperatorNotificationStore(controlPlaneDB, cfg)
	if err != nil {
		log.Fatalf("initialize operator notification outbox: %v", err)
	}
	suspensions, err := newSiteSuspensionStore(controlPlaneDB)
	if err != nil {
		log.Fatalf("initialize site suspension store: %v", err)
	}
	siteManager, err := newSiteManagerForConfig(cfg)
	if err != nil {
		log.Fatalf("initialize site lifecycle manager: %v", err)
	}
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "localhost"
	}
	lockOwner, err := lockOwnerID(hostname)
	if err != nil {
		log.Fatalf("initialize durable operation locks: %v", err)
	}
	dbLocks, err := operations.NewDBLocks(controlPlaneDB, lockOwner, controlPlaneLeaseTime)
	if err != nil {
		log.Fatalf("initialize durable operation locks: %v", err)
	}
	// Leases of a process that crashed or lost power would otherwise block
	// their sites until they expire.
	if _, err := reclaimDeadOwnerLocks(controlPlaneDB, hostname, time.Now(), linuxProcessStartIdentity); err != nil {
		log.Fatalf("release operation locks of exited processes: %v", err)
	}
	if err := auth.ConfigureSessionStoreDB(controlPlaneDB, cfg.SessionState); err != nil {
		log.Fatalf("open persistent session state: %v", err)
	}
	if err := auth.ConfigureTOTPReplayDB(controlPlaneDB); err != nil {
		log.Fatalf("open persistent TOTP replay state: %v", err)
	}
	if err := auth.ConfigureLegacyTokenDeprecation(controlPlaneDB); err != nil {
		log.Fatalf("configure legacy token deprecation tracking: %v", err)
	}
	webhookConfigStore := NewWebhookConfigStore(controlPlaneDB)
	if err := webhookConfigStore.InitializeSchema(); err != nil {
		log.Fatalf("initialize webhook configuration schema: %v", err)
	}
	// Webhook signing secrets are sealed with the environment-secret key,
	// which production requires; existing plaintext secrets are sealed and
	// every sealed secret must open, or startup stops (see
	// docs/ENCRYPTION_KEYS.md for recovery).
	if err := webhookConfigStore.PrepareSecrets(cfg.EnvironmentKey, cfg.EnvironmentPreviousKeys...); err != nil {
		log.Fatalf("prepare webhook signing secrets: %v", err)
	}
	auditKeyRotation(cfg, "webhook-secrets", uint64(webhookConfigStore.rotationResealed))
	if groups, err := webhookConfigStore.SitesSharingSecrets(); err != nil {
		log.Fatalf("check webhook secret uniqueness: %v", err)
	} else {
		for _, sites := range groups {
			log.Printf("[WARNING] sites %s share one webhook signing secret; their deliveries are refused until each is configured with a unique secret", strings.Join(sites, ", "))
		}
	}
	if sites, err := webhookConfigStore.SitesWithUnrevalidatedRepositories(); err != nil {
		log.Fatalf("check webhook repository allowlists: %v", err)
	} else if len(sites) > 0 {
		log.Printf("[WARNING] webhook allowlists for %s were saved lowercased by an earlier release and now match only exactly on hosts with case-sensitive repository paths; save each webhook again with the repository's exact URL", strings.Join(sites, ", "))
	}
	backupIndex, err := metadata.NewBackupIndex(controlPlaneDB)
	if err != nil {
		log.Fatalf("initialize backup index: %v", err)
	}
	releaseDigests, err := newReleaseDigestStore(controlPlaneDB)
	if err != nil {
		log.Fatal(err)
	}
	recoveryStore, err := recovery.NewStore(controlPlaneDB)
	if err != nil {
		log.Fatalf("initialize recovery rehearsal store: %v", err)
	}
	auth.apiTokens = &apiTokenStore{db: controlPlaneDB}
	if strings.TrimSpace(cfg.AccountKey) != "" {
		if err := auth.apiTokens.configureIdempotencyKey(cfg.AccountKey, cfg.AccountPreviousKeys...); err != nil {
			log.Fatalf("configure API token idempotency: %v", err)
		}
		if _, err := pruneExpiredIdempotency(controlPlaneDB, time.Now()); err != nil {
			log.Fatalf("%v", err)
		}
		if resealed, err := auth.apiTokens.resealRotatedIdempotencyResults(); err != nil {
			log.Fatalf("re-seal API token idempotency results under the current STEPANEL_ACCOUNT_KEY: %v", err)
		} else if resealed > 0 {
			log.Printf("key rotation: re-sealed %d API token idempotency result(s) sealed under a previous STEPANEL_ACCOUNT_KEY", resealed)
			auditKeyRotation(cfg, "api-token-idempotency", uint64(resealed))
		}
	}
	if err := auth.enforceLegacyTokenCutoff(); err != nil {
		log.Fatalf("enforce legacy API token cutoff: %v", err)
	}
	accounts, err := OpenAccountStoreDB(controlPlaneDB, cfg.AccountState, append([]string{cfg.AccountKey}, cfg.AccountPreviousKeys...)...)
	if err != nil {
		log.Fatalf("open persistent shared-hosting account state: %v", err)
	}
	if accounts.box != nil {
		auditKeyRotation(cfg, "account-totp", accounts.box.OpenedWithPrevious())
	}
	if err := accounts.SetAdministratorUsername(auth.Username); err != nil {
		log.Fatalf("validate administrator/customer identity boundary: %v", err)
	}
	auth.Accounts = accounts
	environments, err := OpenEnvironmentStore(cfg.EnvironmentState, cfg.EnvironmentKey, cfg.EnvironmentPreviousKeys...)
	if err != nil {
		log.Fatalf("open site environment state: %v", err)
	}
	redisAllocations, err := OpenRedisAllocationStore(cfg.RedisState)
	if err != nil {
		log.Fatalf("open Redis allocation state: %v", err)
	}
	access, err := OpenSiteAccessStore(siteAccessStatePath(cfg))
	if err != nil {
		log.Fatalf("open site SSH access state: %v", err)
	}
	workers, err := OpenWorkerStore(filepath.Join(filepath.Dir(cfg.JobState), "workers.json"))
	if err != nil {
		log.Fatalf("open worker state: %v", err)
	}
	composer, err := OpenComposerStore(filepath.Join(filepath.Dir(cfg.JobState), "composer-operations.json"))
	if err != nil {
		log.Fatalf("open Composer state: %v", err)
	}
	phpProfiles, err := OpenPHPProfileStore(filepath.Join(filepath.Dir(cfg.JobState), "php-profiles.json"))
	if err != nil {
		log.Fatalf("open PHP profile state: %v", err)
	}
	tasks, err := OpenTaskStore(filepath.Join(filepath.Dir(cfg.JobState), "scheduled-tasks.json"))
	if err != nil {
		log.Fatalf("open scheduled task state: %v", err)
	}
	deployments, err := OpenDeploymentStoreDB(controlPlaneDB, filepath.Join(filepath.Dir(cfg.JobState), "deployments.json"))
	if err != nil {
		log.Fatalf("open deployment state: %v", err)
	}
	resources, err := OpenResourceStore(filepath.Join(filepath.Dir(cfg.JobState), "resource-profiles.json"))
	if err != nil {
		log.Fatalf("open resource profile state: %v", err)
	}
	dnsDesired, err := OpenDNSDesiredStore(filepath.Join(filepath.Dir(cfg.JobState), "dns-desired.json"))
	if err != nil {
		log.Fatalf("open DNS desired state: %v", err)
	}
	routes, err := OpenRouteStore(filepath.Join(filepath.Dir(cfg.JobState), "routes.json"))
	if err != nil {
		log.Fatalf("open route desired state: %v", err)
	}
	domains, err := OpenDomainClaimStore(filepath.Join(filepath.Dir(cfg.JobState), "domain-claims.json"))
	if err != nil {
		log.Fatalf("open domain claim state: %v", err)
	}
	// The store is its own codec: durable payloads hold encrypted secrets and
	// must be decrypted by the store, never unmarshalled into live state.
	environmentLegacy, err := legacyCiphertextAllowed(controlPlaneDB, encryptionStoreEnvironment)
	if err != nil {
		log.Fatalf("read environment encryption format: %v", err)
	}
	environments.setLegacyCiphertextAllowed(environmentLegacy)
	if err := bindEnvironment(environments, controlPlaneDB); err != nil {
		log.Fatalf("load environment variables: %v", err)
	}
	if err := environments.completeEncryptionMigration(controlPlaneDB); err != nil {
		log.Fatalf("migrate environment secrets to context-bound encryption: %v", err)
	}
	if resealed, err := environments.completeKeyRotation(); err != nil {
		log.Fatalf("%v", err)
	} else if resealed > 0 {
		log.Printf("key rotation: re-sealed environment secrets after %d opened with a previous STEPANEL_ENVIRONMENT_KEY", resealed)
		auditKeyRotation(cfg, "environment", resealed)
	}
	if err := bindRedisAllocations(redisAllocations, controlPlaneDB); err != nil {
		log.Fatalf("load Redis allocations: %v", err)
	}
	if err := bindSiteAccess(access, controlPlaneDB); err != nil {
		log.Fatalf("load site access: %v", err)
	}
	if err := bindWorkers(workers, controlPlaneDB); err != nil {
		log.Fatalf("load site workers: %v", err)
	}
	if err := bindComposerOperations(composer, controlPlaneDB); err != nil {
		log.Fatalf("load Composer operations: %v", err)
	}
	if err := bindPHPProfiles(phpProfiles, controlPlaneDB); err != nil {
		log.Fatalf("load PHP profiles: %v", err)
	}
	if err := bindScheduledTasks(tasks, controlPlaneDB); err != nil {
		log.Fatalf("load scheduled tasks: %v", err)
	}
	if err := tasks.normalizeSafeguards(); err != nil {
		log.Fatalf("normalize scheduled task safeguards: %v", err)
	}
	if err := bindResourceProfiles(resources, controlPlaneDB); err != nil {
		log.Fatalf("load resource profiles: %v", err)
	}
	if err := bindDNSDesired(dnsDesired, controlPlaneDB); err != nil {
		log.Fatalf("load DNS desired records: %v", err)
	}
	if err := bindRoutes(routes, controlPlaneDB); err != nil {
		log.Fatalf("load desired routes: %v", err)
	}
	if err := bindDomainClaims(domains, controlPlaneDB); err != nil {
		log.Fatalf("load domain claims: %v", err)
	}
	// Recovery and reconciliation are started after the HTTP control plane is
	// listening. Readiness remains false until this work has completed.
	view, panelView, err := loadViews()
	if err != nil {
		log.Fatalf("load embedded views: %v", err)
	}
	staticAssets, err := fs.Sub(webAssets, "web/static")
	if err != nil {
		log.Fatalf("load embedded static assets: %v", err)
	}
	assetVersion, err := embeddedAssetVersion()
	if err != nil {
		log.Fatalf("fingerprint embedded static assets: %v", err)
	}
	jobs, err := openDurableJobsDBWithKeys(controlPlaneDB, cfg.JobState, cfg.AccountKey, cfg.AccountPreviousKeys, cfg.MaxConcurrentJobs)
	if err != nil {
		log.Fatalf("open durable control-plane job state: %v", err)
	}
	if len(cfg.AccountPreviousKeys) > 0 {
		// Startup loads only active and recent jobs, but older jobs sealed
		// under a previous key must stay readable after it is retired, so
		// every row is re-sealed: in the background, in bounded batches,
		// while payloads open under either key.
		go func() {
			lastLogged := 0
			resealed, err := jobs.ResealRotatedPayloads(context.Background(), func(scanned, resealed int) {
				if scanned-lastLogged >= 10*jobPayloadResealBatch {
					lastLogged = scanned
					log.Printf("key rotation: job payload re-seal scanned %d row(s), re-sealed %d so far", scanned, resealed)
				}
			})
			if err != nil {
				log.Printf("[ERROR] key rotation: job payload re-seal stopped after re-sealing %d row(s); keep the previous STEPANEL_ACCOUNT_KEY and restart to resume: %v", resealed, err)
				return
			}
			log.Printf("key rotation complete: %d job payload(s) re-sealed; every job payload now opens with the current STEPANEL_ACCOUNT_KEY", resealed)
			auditKeyRotation(cfg, "job-payloads", uint64(resealed))
		}()
	}
	jobs.RequireCompatibleWorker(cfg.WorkerMode == "external")
	jobs.SetMaxPending(cfg.MaxPendingJobs)
	if cfg.WorkerMode == "external" && !workerMode {
		if err := jobs.publishWorkerContract(); err != nil {
			log.Fatalf("publish durable worker compatibility contract: %v", err)
		}
	}
	if _, err := jobs.RequeueExpired(); err != nil {
		log.Fatalf("requeue expired durable jobs: %v", err)
	}
	schedules, err := openBackupSchedules(filepath.Join(filepath.Dir(cfg.JobState), "backup-schedules.json"))
	if err != nil {
		log.Fatalf("open backup schedules: %v", err)
	}
	if err := bindBackupSchedules(schedules, controlPlaneDB); err != nil {
		log.Fatalf("load backup schedules: %v", err)
	}
	capacity, err := newCapacityLedger(controlPlaneDB)
	if err != nil {
		log.Fatalf("initialize capacity ledger: %v", err)
	}
	app := &App{Config: cfg, View: view, PanelView: panelView, AssetVersion: assetVersion, Auth: auth, Jobs: jobs, Metrics: NewMetrics(), siteRuntimeMetrics: &siteRuntimeMetricsStore{}, Schedules: schedules, Accounts: accounts, Environments: environments, Redis: redisAllocations, DNSDesired: dnsDesired, Routes: routes, Domains: domains, Access: access, Workers: workers, Composer: composer, PHP: phpProfiles, Tasks: tasks, APITokens: auth.apiTokens, Deployments: deployments, Resources: resources, Webhooks: webhookConfigStore, Notifications: notifications, Suspensions: suspensions, AuditOutbox: auditOutbox, BackupIndex: backupIndex, Recovery: recoveryStore, releaseDigests: releaseDigests, webhookReplayCache: NewDurableWebhookReplayCache(controlPlaneDB, 5*time.Minute), dbLocks: dbLocks, siteManager: siteManager, capacity: capacity}
	app.startup.begin()
	// Workers in this and the external worker process claim jobs only once
	// the panel's startup recovery has succeeded.
	barrier := startupBarrier{db: controlPlaneDB}
	app.upgradeDrain = &upgradeDrainGate{db: controlPlaneDB}
	jobs.SetClaimGate(func() (bool, string) {
		if open, reason := barrier.status(); !open {
			return false, reason
		}
		// An upgrade drain stops new claims; running jobs finish.
		if draining, reason := app.upgradeDrain.status(); draining {
			return false, "upgrade drain: " + reason
		}
		return true, ""
	})
	var startupEpoch int64
	if !workerMode {
		if startupEpoch, err = barrier.begin(fmt.Sprintf("panel-%d", os.Getpid())); err != nil {
			log.Fatalf("start control-plane recovery: %v", err)
		}
	}
	// Categorized state errors feed stepanel_state_errors_total and the logs.
	jobs.SetStateErrorObserver(app.observeStateError)
	var startupAuditErr error
	var visitorLifecycleErr error
	var visitorProcessState *visitorConfirmationProcessState
	visitorPreviousProcessClean := false
	if !workerMode {
		visitorProcessState, visitorLifecycleErr = newVisitorConfirmationProcessState(cfg.RecoveryRoot)
		if visitorLifecycleErr == nil {
			visitorPreviousProcessClean, visitorLifecycleErr = visitorProcessState.begin()
		}
		if visitorLifecycleErr == nil && !visitorPreviousProcessClean {
			var invalidated int
			invalidated, visitorLifecycleErr = app.Routes.invalidateVisitorConfirmations()
			if visitorLifecycleErr == nil && invalidated > 0 {
				log.Printf("invalidated %d visitor confirmation(s) after an unclean or ambiguous panel shutdown", invalidated)
			}
		}
	}
	runStartup := func(ctx context.Context) {
		var failures []error
		if pruned, err := domains.pruneExpired(time.Now().UTC(), domainClaimPruneBatch); err != nil {
			app.observeStateError(state.NewCleanupError("domain_claim_retention", err, "expired domain reservation cleanup during startup"))
		} else if pruned > 0 {
			log.Printf("pruned %d expired domain reservation(s) during startup", pruned)
			TelemetryAudit(cfg.AuditLog, "system", "domain.claim.expired_pruned", "domain-claims", fmt.Sprintf("count=%d", pruned))
		}
		if startupAuditErr != nil {
			failures = append(failures, fmt.Errorf("initialize audit chain: %w", startupAuditErr))
		}
		if visitorLifecycleErr != nil {
			failures = append(failures, fmt.Errorf("recover visitor confirmations after panel shutdown: %w", visitorLifecycleErr))
		}
		if err := auditOutbox.flush(context.Background(), cfg.AuditLog); err != nil {
			failures = append(failures, fmt.Errorf("flush audit outbox during startup: %w", err))
		}
		if cfg.DBCtl != "" && os.Getenv("STEPANEL_SKIP_STARTUP_DB_RECONCILE") != "1" {
			if err := reconcileDatabaseOperations(cfg, app.acquireSiteMutationLockContext); err != nil {
				failures = append(failures, err)
			}
		}
		recoveryFailures := recoverUncleanShutdownWithRoutes(cfg, siteManager, app.acquireSiteMutationLockContext, app.Routes, app.Resources)
		for _, quarantined := range quarantinedJournals(errors.Join(recoveryFailures...)) {
			app.observeStateError(state.NewCorruptionError("recovery_journal", quarantined.cause, "quarantined "+filepath.Base(quarantined.dir)))
		}
		failures = append(failures, recoveryFailures...)
		if _, err := recoverAppActivationJournals(cfg, app.acquireSiteMutationLockContext, recoveredSiteLockWait); err != nil {
			failures = append(failures, fmt.Errorf("recover application activations: %w", err))
		}
		failures = append(failures, recoverWordPressMaintenance(cfg, app.acquireSiteMutationLockContext, recoveredSiteLockWait)...)
		if replayed, err := app.replaySpooledDeployments(); err != nil {
			failures = append(failures, fmt.Errorf("replay spooled deployment history: %w", err))
		} else if replayed > 0 {
			log.Printf("replayed %d spooled deployment history record(s)", replayed)
		}
		if pending, err := app.loadPendingVisitorWithdrawals(); err != nil {
			failures = append(failures, fmt.Errorf("load pending visitor-confirmation withdrawals: %w", err))
		} else if pending > 0 {
			log.Printf("holding %d contradicted visitor confirmation(s) as withdrawn until their withdrawal is saved", pending)
		}
		if orphaned, err := app.reconcileOrphanedDNSDesired(); err != nil {
			failures = append(failures, fmt.Errorf("reconcile DNS desired state: %w", err))
		} else if orphaned > 0 {
			log.Printf("marked %d pending DNS change(s) without a durable job as failed", orphaned)
		}
		if err := CleanupImportStages(cfg.ImportRoot, time.Duration(cfg.StageRetentionHours)*time.Hour, app.Jobs); err != nil {
			app.observeStateError(state.NewCleanupError("import_stage_cleanup", err, "import stage cleanup during startup"))
		}
		if err := CleanupBackupStages(cfg.BackupRoot, orphanedStagingMinAge); err != nil {
			app.observeStateError(state.NewCleanupError("backup_stage_cleanup", err, "backup stage cleanup during startup"))
		}
		// Retention finishes only its own site's interrupted deletions; this
		// finishes those of sites that never run retention again.
		if err := removePruneTombstones(cfg.BackupRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
			app.observeStateError(state.NewCleanupError("backup_prune_cleanup", err, "backup retention cleanup during startup"))
		}
		if err := CleanupSiteTransactions(cfg.RecoveryRoot, time.Duration(cfg.StageRetentionHours)*time.Hour, cfg.WebRoot, cfg.MailRoot, cfg.HomeRoot); err != nil {
			app.observeStateError(state.NewCleanupError("site_recovery_cleanup", err, "site recovery cleanup during startup"))
		}
		// Host state that was not applied keeps the panel unready: the
		// failures are published separately and retried in the background.
		var hostFailed []hostReconciler
		var hostErrs []error
		if os.Getenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE") != "1" {
			hostFailed, hostErrs = runHostReconcilers(app.hostReconcilers(), helperServiceLifecycleTimeout)
		}
		if err := pruneAllGitReleases(cfg); err != nil {
			app.observeStateError(state.NewCleanupError("git_release_retention", err, "Git release retention during startup"))
		}
		if err := barrier.finish(startupEpoch, errors.Join(failures...)); err != nil {
			failures = append(failures, err)
		}
		startupError := errors.Join(append(failures, hostErrs...)...)
		app.startup.setHostState(errors.Join(hostErrs...))
		app.startup.finish(errors.Join(failures...))
		// Retention finishes only its own site's interrupted deletions; this
		// finishes those of sites that never run retention again.
		if err := removePruneTombstones(cfg.BackupRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
			app.observeStateError(state.NewCleanupError("backup_prune_cleanup", err, "backup retention cleanup during startup"))
		}
		if len(hostFailed) > 0 {
			go app.retryHostReconcilers(ctx, hostFailed, helperServiceLifecycleTimeout)
		}
		if startupError != nil {
			log.Printf("startup recovery completed with degraded readiness: %v", startupError)
		} else {
			log.Printf("startup recovery and reconciliation completed")
		}
	}
	startupAuditErr = SecurityAuditRequired(cfg.AuditLog, "system", "service.started", "stepanel", "control plane initialized")
	if startupAuditErr != nil {
		log.Printf("initialize audit chain: %v", startupAuditErr)
	}
	runCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	app.ResourceBudget = NewResourceBudget(cfg.MaxConcurrentJobs)
	if workerMode {
		app.startup.finish(startupAuditErr)
		log.Printf("StePanel durable worker started with pid %d", os.Getpid())
		err := app.Jobs.RunWorkerPool(runCtx, fmt.Sprintf("worker-%d", os.Getpid()), durableWorkerJobKinds, 500*time.Millisecond, cfg.MaxConcurrentJobs, app.handleDurableJob)
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Fatalf("durable worker stopped: %v", err)
		}
		return
	}
	if app.localPreview() {
		log.Println("local preview: sign-in is off and host integrations (web server, databases, WordPress) are not connected")
	} else if !app.Auth.Enabled {
		log.Println("warning: authentication is disabled; set STEPANEL_ADMIN_PASSWORD and STEPANEL_SESSION_SECRET")
	}
	if cfg.WorkerMode != "external" {
		go func() {
			err := app.Jobs.RunWorkerPool(runCtx, fmt.Sprintf("panel-%d", os.Getpid()), durableWorkerJobKinds, 500*time.Millisecond, cfg.MaxConcurrentJobs, app.handleDurableJob)
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("durable worker stopped: %v", err)
			}
		}()
	}
	go app.runOperatorNotificationLoop(runCtx)
	go app.runOffsiteStagingSweepLoop(runCtx)
	go app.runSiteRuntimeMetricsLoop(runCtx)
	visitorReconcilerDone := make(chan struct{})
	go func() {
		defer close(visitorReconcilerDone)
		app.runVisitorConfirmationReconciler(runCtx)
	}()
	go func() {
		scheduleTicker := time.NewTicker(time.Minute)
		cleanupTicker := time.NewTicker(15 * time.Minute)
		defer scheduleTicker.Stop()
		defer cleanupTicker.Stop()
		if err := app.Jobs.VerifyIntegrity(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("control-plane integrity verification failed: %v", err)
		}
		for {
			select {
			case <-runCtx.Done():
				return
			case <-scheduleTicker.C:
				app.runDueBackups()
				if err := app.scheduleAuditCheckpoint(time.Now().UTC()); err != nil {
					log.Printf("schedule audit checkpoint publication: %v", err)
				}
			case <-cleanupTicker.C:
				if manager, _, err := app.siteFileUploadManager(); err != nil {
					app.observeStateError(state.NewCleanupError("site_file_upload_cleanup", err, "resumable site file upload cleanup"))
				} else {
					for _, id := range manager.PruneExpired(time.Now().UTC()) {
						app.releaseUploadReservation(id)
					}
				}
				if pruned, err := app.Domains.pruneExpired(time.Now().UTC(), domainClaimPruneBatch); err != nil {
					app.observeStateError(state.NewCleanupError("domain_claim_retention", err, "expired domain reservation cleanup"))
				} else if pruned > 0 {
					log.Printf("pruned %d expired domain reservation(s)", pruned)
					TelemetryAudit(app.Config.AuditLog, "system", "domain.claim.expired_pruned", "domain-claims", fmt.Sprintf("count=%d", pruned))
				}
				if err := app.Jobs.VerifyIntegrity(runCtx); err != nil {
					log.Printf("control-plane integrity verification failed: %v", err)
				}
				auditOutbox.closePending(context.Background(), app.Config.AuditLog)
				// Also covers a worker killed mid-backup while the panel kept
				// running; a backup still holding the site lease is skipped.
				if failures := recoverWordPressMaintenance(app.Config, app.acquireSiteMutationLockContext, 5*time.Second); len(failures) > 0 {
					app.observeStateError(state.NewCleanupError("wordpress_maintenance_recovery", errors.Join(failures...), "WordPress maintenance recovery"))
				}
				app.Jobs.Cleanup(24 * time.Hour)
				if expired, err := app.Jobs.ExpireDeadLetters(time.Duration(app.Config.DeadLetterRetentionDays)*24*time.Hour, 500); err != nil {
					app.observeStateError(state.NewCleanupError("dead_letter_expiry", err, "dead-letter retention"))
				} else {
					for _, item := range expired {
						TelemetryAudit(app.Config.AuditLog, "system", "job.dead_letter.expired", item.ID, fmt.Sprintf("kind=%s owner=%s dead-lettered=%s retention_days=%d", item.Kind, item.Owner, item.FinishedAt.Format(time.RFC3339), app.Config.DeadLetterRetentionDays))
					}
				}
				if err := CleanupImportStages(app.Config.ImportRoot, time.Duration(app.Config.StageRetentionHours)*time.Hour, app.Jobs); err != nil {
					app.observeStateError(state.NewCleanupError("import_stage_cleanup", err, "import stage cleanup"))
				}
				if err := CleanupBackupStages(app.Config.BackupRoot, orphanedStagingMinAge); err != nil {
					app.observeStateError(state.NewCleanupError("backup_stage_cleanup", err, "backup stage cleanup"))
				}
				if _, err := siteManager.CleanupOrphanedStaging(runCtx, orphanedStagingMinAge); err != nil {
					app.observeStateError(state.NewCleanupError("orphaned_staging_cleanup", err, "orphaned staging cleanup"))
				}
				if err := CleanupSiteTransactions(app.Config.RecoveryRoot, time.Duration(app.Config.StageRetentionHours)*time.Hour, app.Config.WebRoot, app.Config.MailRoot, app.Config.HomeRoot); err != nil {
					app.observeStateError(state.NewCleanupError("site_recovery_cleanup", err, "site recovery cleanup"))
				}
				app.gitActivationMu.Lock()
				if err := pruneAllGitReleases(app.Config); err != nil {
					app.observeStateError(state.NewCleanupError("git_release_retention", err, "Git release retention"))
				}
				app.gitActivationMu.Unlock()
			}
		}
	}()
	mux := app.registerRoutes(staticAssets)
	timeoutCfg := httputil.DefaultTimeouts()
	// cPanel archives have their own (larger) ceiling; size the upload
	// deadline for the largest archive this host accepts.
	timeoutCfg.UploadRead = httputil.UploadReadFor(max(cfg.MaxUpload, cpmoveUploadLimit(cfg)))
	// Wrap with security headers middleware (must be outermost)
	// Apply route-aware request deadlines before security/logging middleware so
	// every handler sees the bounded context. The server-level deadlines below
	// use the longest supported request classes; the middleware keeps ordinary
	// endpoints short without making large archive uploads impossible.
	timedHandler := timeoutCfg.Middleware()(app.startupMutationGate(mux))
	secureHandler := securityHeadersMiddleware(cfg)(logging(normalizeAPIErrors(timedHandler), app.Metrics, cfg.Production))

	// Configure differentiated timeouts to prevent malicious clients from holding
	// connections. Normal API requests use short timeouts; uploads/downloads use
	// longer timeouts. This prevents resource exhaustion from slow uploads.
	server := &http.Server{
		Addr:           cfg.Listen,
		Handler:        secureHandler,
		MaxHeaderBytes: 1 << 20, // 1 MiB
	}

	timeoutCfg.ApplyToServer(server)

	// Keep the header and idle deadlines short to resist slowloris clients;
	// request body/response deadlines are extended to cover the supported
	// upload/download classes and tightened per route by timedHandler.
	server.ReadHeaderTimeout = 5 * time.Second
	server.ReadTimeout = timeoutCfg.UploadRead
	server.WriteTimeout = timeoutCfg.DownloadWrite
	server.IdleTimeout = 30 * time.Second
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		log.Printf("StePanel listening on %s", cfg.Listen)
		if cfg.TLSCertFile != "" {
			err := server.ServeTLS(listener, cfg.TLSCertFile, cfg.TLSKeyFile)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal(err)
			}
		} else {
			err := server.Serve(listener)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatal(err)
			}
		}
	}()
	// The listener is bound above, so readiness probes can connect before
	// startup recovery finishes.
	go runStartup(runCtx)
	<-runCtx.Done()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cleanShutdown := true
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("graceful shutdown: %v", err)
		cleanShutdown = false
	}
	select {
	case <-visitorReconcilerDone:
	case <-time.After(10 * time.Second):
		log.Printf("visitor confirmation reconciler did not stop before shutdown deadline")
		cleanShutdown = false
	}
	jobCtx, jobCancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer jobCancel()
	if err := app.Jobs.Wait(jobCtx); err != nil {
		log.Printf("timed out waiting for active jobs: %v", err)
		cleanShutdown = false
	}
	auditCtx, auditCancel := context.WithTimeout(context.Background(), 10*time.Second)
	auditOutbox.closePending(auditCtx, app.Config.AuditLog)
	auditCancel()
	if visitorProcessState != nil {
		startupOpen, _ := app.startup.mutationsOpen()
		if cleanShutdown && startupOpen && !app.hasUndurableVisitorWithdrawal() {
			if err := visitorProcessState.finishClean(); err != nil {
				log.Printf("could not record clean visitor-confirmation shutdown: %v", err)
			}
		} else if app.hasUndurableVisitorWithdrawal() {
			log.Printf("leaving visitor-confirmation process state unclean because a withdrawal is not durable")
		}
	}
}

// initializeControlPlaneDatabase lets the installer create the shared SQLite
// database under the unprivileged service identity before the root broker
// starts. The broker must never become the owner of a fresh database that the
// panel and worker also need to write.
func initializeControlPlaneDatabase(path string) error {
	if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\x00\r\n") || !filepath.IsAbs(path) {
		return errors.New("control-plane database initialization requires an absolute path")
	}
	db, err := openControlPlaneDB(filepath.Clean(path))
	if err != nil {
		return fmt.Errorf("initialize control-plane database: %w", err)
	}
	// The root broker starts before the panel and must never observe a
	// successfully opened but incomplete fencing schema. Create the lock table
	// while the unprivileged panel account owns the database, before the
	// installer activates the broker service.
	if _, err := operations.NewDBLocks(db, "installer-schema-check", controlPlaneLeaseTime); err != nil {
		_ = db.Close()
		return fmt.Errorf("initialize control-plane fencing schema: %w", err)
	}
	if err := db.Close(); err != nil {
		return fmt.Errorf("close initialized control-plane database: %w", err)
	}
	return nil
}

func (a *App) dashboard(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	csrf := a.Auth.CSRFToken(r)
	isAdministrator := a.Auth.IsAdministrator(r)
	if !isAdministrator && a.PanelView != nil {
		// Customers have their own panel (web/panel.html).
		http.Redirect(w, r, "/panel", http.StatusSeeOther)
		return
	}
	canCreateSite := isAdministrator
	servers := ServiceSummaries(a.Config)
	jobs, jobsErr := a.Jobs.ListSummariesWithError(8)
	jobsUnavailable := jobsErr != nil
	if jobsErr != nil {
		log.Printf("dashboard job history unavailable: %v", jobsErr)
		jobs = nil
	}
	var account HostingAccount
	accountSiteCount := 0
	if !isAdministrator {
		jobsUnavailable = true
		servers = nil
		jobs = nil
		if a.Accounts != nil {
			username := a.Auth.UsernameForRequest(r)
			account, _ = a.Accounts.Get(username)
			canCreateSite = accountRole(account) == "owner" && !account.Suspended
			if sites, err := a.Accounts.GetSitesWithError(username); err == nil {
				jobs, err = a.Jobs.ListForOwnersSummaries(8, sites)
				jobsUnavailable = err != nil
				if err != nil {
					log.Printf("dashboard job history unavailable: %v", err)
					jobs = nil
				}
				accountSiteCount = len(sites)
			} else {
				log.Printf("dashboard site assignments unavailable: %v", err)
				jobs = nil
			}
		}
	}
	healthy, alerts := 0, 0
	for _, server := range servers {
		switch server.Status {
		case "active", "enabled", "installed":
			healthy++
		default:
			alerts++
		}
	}
	security := []SecurityCheck{}
	if isAdministrator {
		security = a.SecurityChecks()
	}
	if err := a.View.Execute(w, map[string]any{"Title": "StePanel", "Config": a.Config, "AssetVersion": a.AssetVersion, "CSRF": csrf, "AuthEnabled": a.Auth.Enabled, "Username": a.Auth.UsernameForRequest(r), "Now": time.Now(), "Servers": servers, "Healthy": healthy, "Alerts": alerts, "Security": security, "Jobs": jobs, "JobsUnavailable": jobsUnavailable, "Capabilities": a.Capabilities(), "Database": a.DatabaseAdmin(), "IsAdministrator": isAdministrator, "CanCreateSite": canCreateSite, "Account": account, "AccountSiteCount": accountSiteCount, "CaddyCacheStatus": a.caddyCacheStatus(), "LocalPreview": a.localPreview()}); err != nil {
		log.Printf("dashboard render failed: %v", err)
	}
}

func filterAccountJobs(jobs []Job, accounts *AccountStore, username string) []Job {
	if accounts == nil {
		return nil
	}
	filtered := make([]Job, 0, len(jobs))
	for _, job := range jobs {
		if accounts.OwnsSite(username, job.User) {
			filtered = append(filtered, job)
		}
	}
	return filtered
}
func (a *App) health(w http.ResponseWriter, r *http.Request) {
	response := map[string]any{"ok": true, "version": Version, "commit": Commit, "time": time.Now().UTC()}
	if !a.Auth.Enabled || a.Auth.IsAdministrator(r) {
		response["services"] = ServiceStatus()
	}
	writeJSON(w, http.StatusOK, response)
}
func (a *App) metrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	a.Metrics.Write(w)
	writeReleaseDigestMetrics(w)
	writeJobMetrics(w, a.Jobs)
	writeOperatorNotificationMetrics(w, a.Notifications, a.Config)
	writeAuditOutboxMetrics(w, a.AuditOutbox)
	writeAuditWriterMetrics(w, audit.CurrentHealth())
	if a.Jobs == nil {
		writeCapacityReservationMetrics(w, nil)
		writeControlPlaneStorageMetrics(w, nil, a.Config.ControlPlaneDB, sqliteutil.DefaultDatabaseMaxBytes)
	} else {
		writeCapacityReservationMetrics(w, a.Jobs.db)
		writeControlPlaneStorageMetrics(w, a.Jobs.db, a.Config.ControlPlaneDB, sqliteutil.DefaultDatabaseMaxBytes)
	}
	writeDatabaseMetrics(w, a.cachedDatabaseDiagnostics(15*time.Second))
	writeHostFilesystemMetrics(w, a.Config)
	if a.Config.Production {
		writeConfigDriftMetrics(w, configDriftStatusPath)
	}
	a.writeSiteRuntimeMetrics(w)
	writeReadinessMetrics(w, readinessChecks(a.Config, a.Jobs))
	schedules := []BackupSchedule{}
	if a.Schedules != nil {
		schedules = a.Schedules.list()
		writeBackupScheduleMetrics(w, schedules)
	}
	writeRecoveryProofMetrics(w, a.Recovery, schedules, a.Config.RehearsalIntervalHours)
	certificateDomains := []string(nil)
	if a.Domains != nil {
		certificateDomains = a.Domains.domainsSnapshot()
	}
	var certificateJobs []Job
	var certificateJobsErr error
	if a.Jobs == nil || a.Domains == nil {
		certificateJobsErr = errors.New("certificate renewal inventory is unavailable")
	} else {
		certificateJobs, certificateJobsErr = a.Jobs.LatestForOwnersSummaries("certificate.issue", certificateDomains)
	}
	writeCertificateRenewalMetrics(w, certificateJobs, certificateJobsErr == nil)
	writeGitReleaseMetrics(w, a.Config)
}
func (a *App) services(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"services": ServiceSummaries(a.Config), "time": time.Now().UTC()})
}
func (a *App) securityAudit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"checks": a.SecurityChecks(), "time": time.Now().UTC()})
}

// localPreview reports the loopback evaluation started by
// scripts/evaluate-local.sh: no sign-in and the explicit development
// principal, which startup accepts only for STEPANEL_ENV=development. The
// dashboard uses it to explain that missing host integrations are expected.
func (a *App) localPreview() bool {
	return !a.Auth.Enabled && a.Auth.DevelopmentAdmin
}

func (a *App) Capabilities() map[string]bool {
	nodeVersions, _ := os.ReadDir(filepath.Join(a.Config.NVMDir, "versions", "node"))
	hasNode := false
	for _, entry := range nodeVersions {
		if entry.IsDir() && nodeVersionPattern.MatchString(entry.Name()) {
			hasNode = true
			break
		}
	}
	return map[string]bool{
		"wordpress_provisioning": a.wordpressProvisioningCapability().Available,
		"certificates":           a.Config.WebServer == "apache" && commandAvailable(a.Config.Certbot),
		"mysql_restores":         mysqlCompatible(a.Config),
		"database_lifecycle":     a.DatabaseAdmin().LifecycleReady,
		"database_pitr":          false,
		"database_failover":      false,
		"node_apps":              hasNode && commandAvailable(a.Config.AppCtl) && commandAvailable(a.Config.ProxyCtl),
		"wpress":                 allReady(WPressPreflight(a.Config)),
		"htaccess_import":        a.Config.WebServer == "caddy" && commandAvailable(a.Config.VHostCtl),
	}
}

func (a *App) inspect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	archiveLimit := cpmoveUploadLimit(a.Config)
	if r.ContentLength > maxUploadRequestBytes(archiveLimit) {
		http.Error(w, "upload exceeds the configured size limit", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadRequestBytes(archiveLimit))
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var request struct {
			UploadID string `json:"upload_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request); err != nil {
			http.Error(w, "invalid staged upload request", http.StatusBadRequest)
			return
		}
		upload, err := readCPMoveUpload(a.Config.ImportRoot, request.UploadID)
		if err != nil || upload.Owner != a.Auth.UsernameForRequest(r) {
			http.Error(w, "staged upload is unavailable", http.StatusNotFound)
			return
		}
		if upload.InspectionState == "failed" {
			http.Error(w, upload.InspectionError, http.StatusUnprocessableEntity)
			return
		}
		if upload.InspectionState == "pending" && upload.InspectionJobID != "" {
			if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, upload.InspectionJobID); jobErr != nil {
				http.Error(w, "archive inspection status is unavailable", http.StatusServiceUnavailable)
				return
			} else if active {
				writeCPMoveInspectionAccepted(w, upload.ID, upload.InspectionJobID)
				return
			}
		}
		if upload.InspectionState == "ready" && upload.Inspection != nil && upload.FileModTimeUnixNano != 0 {
			if stat, statErr := os.Stat(upload.Path); statErr == nil && stat.Mode().IsRegular() && stat.Size() == upload.Size && stat.ModTime().UnixNano() == upload.FileModTimeUnixNano {
				info := *upload.Inspection
				info.UploadID = upload.ID
				info.pathObjects = upload.PathObjects
				if required, _, e := cpmoveRequiredFreeBytes(a.Config, upload.Size, info.ExpandedBytes, info.pathObjects); e == nil {
					info.RequiredFreeBytes = int64(required)
				}
				response := info.response(upload.ID, a.Config)
				response.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
				writeJSON(w, http.StatusOK, response)
				return
			}
		}
		lock, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, upload.ID, true)
		if lockErr != nil {
			if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
				if latest, readErr := readCPMoveUpload(a.Config.ImportRoot, upload.ID); readErr == nil && latest.Owner == a.Auth.UsernameForRequest(r) && latest.InspectionState == "pending" && latest.InspectionJobID != "" {
					if _, active, jobErr := activeCPMoveInspectionJob(a.Jobs, latest.InspectionJobID); jobErr == nil && active {
						writeCPMoveInspectionAccepted(w, latest.ID, latest.InspectionJobID)
						return
					}
				}
				w.Header().Set("Retry-After", "1")
				http.Error(w, "archive inspection is being scheduled; retry shortly", http.StatusConflict)
				return
			}
			http.Error(w, "staged archive inspection is unavailable", http.StatusServiceUnavailable)
			return
		}
		upload, err = readCPMoveUpload(a.Config.ImportRoot, upload.ID)
		if err != nil || upload.Owner != a.Auth.UsernameForRequest(r) {
			lock.Close()
			http.Error(w, "staged upload is unavailable", http.StatusNotFound)
			return
		}
		if upload.InspectionState == "failed" {
			lock.Close()
			http.Error(w, upload.InspectionError, http.StatusUnprocessableEntity)
			return
		}
		job, queueErr := a.ensureCPMoveInspectionJobLocked(&upload)
		closeErr := lock.Close()
		if queueErr != nil || closeErr != nil {
			http.Error(w, "could not queue archive verification", http.StatusServiceUnavailable)
			return
		}
		writeCPMoveInspectionAccepted(w, upload.ID, job.ID)
		return
	}
	uploadID, err := randomSecret()
	if err != nil {
		http.Error(w, "could not create upload ID", 500)
		return
	}
	// Stream the archive straight into the immutable upload object: no
	// multipart spool file, one disk write.
	archivePath := cpmoveUploadPath(a.Config.ImportRoot, uploadID)
	staged, reservation, ok := a.stageArchiveUpload(w, r, "cPanel upload", upload.Options{
		MaxFileBytes: archiveLimit,
		Create: func(string) (*os.File, error) {
			return os.OpenFile(archivePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		},
	})
	if !ok {
		return
	}
	// The archive is fully on disk; the post-inspection check below charges
	// the inspected expanded size instead of the upload-time estimate.
	reservation.release()
	written := staged.Size
	stored, err := os.Open(archivePath)
	if err != nil {
		_ = os.Remove(archivePath)
		http.Error(w, "could not inspect staged upload", 500)
		return
	}
	info, err := InspectCPMove(stored, &multipart.FileHeader{Filename: staged.Filename, Size: written})
	storedCloseErr := stored.Close()
	if err != nil {
		_ = os.Remove(archivePath)
		http.Error(w, "backup archive could not be inspected", http.StatusUnprocessableEntity)
		return
	}
	if storedCloseErr != nil {
		_ = os.Remove(archivePath)
		http.Error(w, "could not finalize staged upload", http.StatusInternalServerError)
		return
	}
	// Whether databases will be restored is chosen at import; check them then.
	if err := a.checkCPMoveCapacity(info.ExpandedBytes, info.DatabaseBytes, false, info.pathObjects); err != nil {
		_ = os.Remove(archivePath)
		http.Error(w, "insufficient free space for archive inspection", http.StatusInsufficientStorage)
		return
	}
	if required, _, err := cpmoveRequiredFreeBytes(a.Config, written, info.ExpandedBytes, info.pathObjects); err == nil {
		info.RequiredFreeBytes = int64(required)
	}
	info.UploadID = uploadID
	owner := a.Auth.UsernameForRequest(r)
	fileInfo, statErr := os.Stat(archivePath)
	if statErr != nil || !fileInfo.Mode().IsRegular() || fileInfo.Size() != written {
		_ = os.Remove(archivePath)
		http.Error(w, "could not verify staged upload", http.StatusInternalServerError)
		return
	}
	metadata := cpmoveUpload{ID: uploadID, Path: archivePath, Filename: staged.Filename, Size: written, Owner: owner, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(24 * time.Hour)}
	applyCPMoveInspection(&metadata, info, staged.SHA256, fileInfo.ModTime(), "")
	metadataBytes, marshalErr := json.Marshal(metadata)
	metadataErr := marshalErr
	if metadataErr == nil && owner != "" {
		metadataErr = writeAtomic(cpmoveUploadMetadataPath(a.Config.ImportRoot, uploadID), metadataBytes, 0600)
	}
	if metadataErr != nil {
		_ = os.Remove(archivePath)
		_ = os.Remove(cpmoveUploadMetadataPath(a.Config.ImportRoot, uploadID))
		http.Error(w, "could not persist upload", 500)
		return
	}
	preview := info.response(uploadID, a.Config)
	preview.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
	writeJSON(w, 200, preview)
}

type durableCPMoveRequest struct {
	UploadID    string `json:"upload_id"`
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	User        string `json:"user"`
	Actor       string `json:"actor"`
	TenantID    string `json:"tenant_id,omitempty"`
	TenantBound bool   `json:"tenant_bound,omitempty"`
	RestoreDBs  bool   `json:"restore_databases"`
	// PlanDigest binds the job to the destination plan the operator approved
	// (cpmovePlanDigest).
	PlanDigest string `json:"plan_digest"`
}

type durableBackupRequest struct {
	Site             string    `json:"site"`
	IncludeDatabases bool      `json:"include_databases"`
	Scheduled        bool      `json:"scheduled"`
	KeepLast         int       `json:"keep_last,omitempty"`
	Actor            string    `json:"actor"`
	StartedAt        time.Time `json:"started_at,omitempty"`
	BackupPath       string    `json:"backup_path,omitempty"`
	BackupSHA256     string    `json:"backup_sha256,omitempty"`
	BackupBytes      int64     `json:"backup_bytes,omitempty"`
	TenantID         string    `json:"tenant_id,omitempty"`
	TenantBound      bool      `json:"tenant_bound,omitempty"`
}

type durableCertificateRequest struct {
	Domain string                     `json:"domain"`
	Email  string                     `json:"email"`
	Actor  string                     `json:"actor"`
	Before certificateLineageSnapshot `json:"before"`
}

type durableWPressRequest struct {
	TempPath     string `json:"temp_path"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Site         string `json:"site"`
	DBSuffix     string `json:"db_suffix"`
	DBUserSuffix string `json:"db_user_suffix"`
	Password     string `json:"password"`
	SiteURL      string `json:"site_url"`
	TargetPrefix string `json:"target_prefix"`
	Force        bool   `json:"force"`
	Actor        string `json:"actor"`
	TenantID     string `json:"tenant_id,omitempty"`
	TenantBound  bool   `json:"tenant_bound,omitempty"`
}

func (a *App) handleCPMoveJob(ctx context.Context, item Job) ([]byte, error) {
	if item.Kind != "cpmove.restore" || item.State != "running" {
		return nil, errors.New("cpmove restore handler requires an active durable restore job")
	}
	var request durableCPMoveRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode cpmove job payload: %w", err)
	}
	upload, uploadErr := readCPMoveUploadForAcceptedRestore(a.Config.ImportRoot, request.UploadID)
	if safeUser(request.User) == "" || request.Filename == "" || request.Size < 0 || uploadErr != nil || upload.Owner != request.Actor || request.Filename != upload.Filename || request.Size != upload.Size {
		return nil, errors.New("invalid durable cpmove job payload")
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.User, request.Actor, request.TenantID, request.TenantBound, false); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err := verifyCPMoveUpload(upload); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, errors.New("cpmove restore cancelled before execution")
		}
		return nil, err
	}
	removeUpload := false
	defer func() {
		if removeUpload {
			_ = os.Remove(upload.Path)
			_ = os.Remove(cpmoveUploadMetadataPath(a.Config.ImportRoot, request.UploadID))
		}
	}()
	if err := a.checkCPMoveCapacity(upload.ExpandedBytes, upload.DatabaseBytes, request.RestoreDBs, upload.PathObjects); err != nil {
		return nil, err
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.User)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire cpmove site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.User, request.Actor, request.TenantID, request.TenantBound, false)
	if err != nil {
		return nil, err
	}
	// Revalidate the approved plan under the site lock, immediately before
	// the first mutation.
	if err := a.revalidateApprovedCPMovePlan(upload, request); err != nil {
		return nil, err
	}
	if err := a.reconcileInterruptedSiteWithLease(operationCtx, request.User, a.siteManager); err != nil {
		return nil, fmt.Errorf("reconcile interrupted cpmove restore: %w", err)
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, request.Actor, "cpmove.restore", request.User, request.Filename)
	if err != nil {
		return nil, err
	}
	reportStarted := time.Now().UTC()
	a.Metrics.RestoreStarted()
	result, restoreErr := restoreCPMoveArchiveContextWithApp(operationCtx, a.Config, upload.Path, &multipart.FileHeader{Filename: request.Filename, Size: request.Size}, access, request.RestoreDBs, a, a.capacityLedger())
	result.SourceArchive = request.Filename
	result.ArchiveSHA256 = upload.SHA256
	result.ArchiveBytes = upload.Size
	result.ExpandedBytes = upload.ExpandedBytes
	result.StartedAt = reportStarted
	result.FinishedAt = time.Now().UTC()
	result.ReportCreatedAt = result.FinishedAt
	result.DatabaseRestoreRequested = request.RestoreDBs
	a.Metrics.RestoreFinished(restoreErr)
	if restoreErr != nil {
		intent.Failed(restoreErr.Error())
		if reportFile, openErr := os.Open(upload.Path); openErr == nil {
			info, inspectErr := inspectCPMove(reportFile, &multipart.FileHeader{Filename: request.Filename, Size: request.Size}, a.Config.MaxEntries)
			_ = reportFile.Close()
			if inspectErr == nil {
				if !hasMigrationCheckpoint(result, "archive_validation") {
					setMigrationCheckpoint(&result, "archive_validation", "completed", "", "The uploaded archive was re-inspected after the import failed; destination import was not proven complete.")
				}
				if !hasMigrationCheckpoint(result, "rollback_boundary") {
					setMigrationCheckpoint(&result, "rollback_boundary", "not_reached", "", "No durable site transaction checkpoint was returned by the failed import. Inspect host recovery journals before retrying.")
				}
				result.Compatibility = cpmoveCompatibilityChecks(a.Config, info)
				result.DatabaseVersions = assessCPMoveDatabaseVersions(a.Config, info)
				result.DomainMappings = realizedCPMoveDomainMappings(info, result)
				result.MailboxValidation = append([]MigrationMailboxValidation(nil), info.MailboxValidation...)
				result.DNSCutoverChecklist = cpmoveDNSCutoverChecklist(info)
				result.DNSComparisons = cpmoveDNSComparisons(info)
				result.TLSCertificates = append([]MigrationTLSCertificate(nil), info.TLSCertificates...)
				result.Evidence = buildCPMoveMigrationEvidence(info, result, request.RestoreDBs, cpmoveDomainPlan{}, nil)
				for i := range result.Evidence {
					result.Evidence[i].Status = "failed"
					result.Evidence[i].Disposition = MigrationFailed
					if result.Evidence[i].Category == "dns" || result.Evidence[i].Category == "cron_jobs" {
						result.Evidence[i].Disposition = MigrationUnsupported
					}
				}
				result.Rehearsal = &MigrationRehearsal{Status: "skipped", Details: "Application rehearsal did not run because the import did not complete."}
				result.PostMigrationChecks = cpmovePostMigrationChecks(info, result)
				result.ReportCreatedAt = time.Now().UTC()
				result.Components, result.OmittedComponentCount = buildMigrationComponents(info, result, request.RestoreDBs, restoreErr)
			}
		}
		partial, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			return nil, restoreErr
		}
		return partial, restoreErr
	}
	completionDetail := result.StagedAt
	if result.Rehearsal != nil {
		completionDetail += "; application rehearsal=" + result.Rehearsal.Status
	}
	intent.Completed(completionDetail)
	removeUpload = true

	// Invalidate metadata caches after successful site restore
	if a.MetadataCache != nil {
		a.MetadataCache.InvalidateSite(request.User)
	}

	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode cpmove result: %w", err)
	}
	return output, nil
}

func (a *App) handleBackupJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableBackupRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode backup job payload: %w", err)
	}
	if safeUser(request.Site) == "" || request.Actor == "" || (request.Scheduled && request.KeepLast < 1) {
		return nil, errors.New("invalid durable backup job payload")
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, request.Scheduled); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		return nil, err
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.Site)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire backup site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, request.Scheduled)
	if err != nil {
		return nil, err
	}
	var result BackupResult
	if request.BackupPath != "" {
		root, rootErr := filepath.Abs(a.Config.BackupRoot)
		persisted, pathErr := filepath.Abs(request.BackupPath)
		if rootErr != nil || pathErr != nil || persisted == root || !strings.HasPrefix(persisted, root+string(filepath.Separator)) {
			return nil, errors.New("persisted backup path is outside the backup root")
		}
		// A job recorded before per-site backup directories names the
		// backup's old place directly in the root; the name finds it now.
		candidate, resolveErr := backup.Path(root, filepath.Base(persisted))
		if resolveErr != nil {
			return nil, fmt.Errorf("persisted backup is not reusable: %w", resolveErr)
		}
		manifest, verifyErr := VerifySiteBackupStrict(candidate, a.Config.BackupSigningKey, a.Config.backupDecryptionKeys()...)
		if verifyErr != nil || manifest.Site != request.Site || manifest.ArchiveSHA256 != request.BackupSHA256 || (request.BackupBytes > 0 && manifest.Bytes != request.BackupBytes) {
			if verifyErr == nil {
				verifyErr = errors.New("persisted backup metadata does not match the job")
			}
			return nil, fmt.Errorf("persisted backup is not reusable: %w", verifyErr)
		}
		result = BackupResult{Site: request.Site, Path: candidate, ArchiveSHA256: manifest.ArchiveSHA256, Bytes: manifest.Bytes, Databases: manifest.Databases, CreatedAt: manifest.CreatedAt, VerifiedAt: manifest.VerifiedAt, Consistency: manifest.Consistency, ManifestSigned: manifest.SignatureAlgorithm != "", Encrypted: manifest.Encryption != ""}
	} else {
		result, err = createSiteBackupContext(operationCtx, a.Config, access, request.IncludeDatabases, a.capacityLedger())
		if err != nil {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.failed", request.Site, err.Error())
			if request.Scheduled {
				started := request.StartedAt
				if started.IsZero() {
					started = time.Now()
				}
				a.Schedules.recordResult(request.Site, started, err)
			}
			return nil, err
		}
		request.BackupPath, request.BackupSHA256, request.BackupBytes = result.Path, result.ArchiveSHA256, result.Bytes
		if a.Jobs != nil && item.LeaseOwner != "" {
			payload, marshalErr := json.Marshal(request)
			if marshalErr != nil {
				return nil, fmt.Errorf("encode reusable backup state: %w", marshalErr)
			}
			if updateErr := a.Jobs.UpdateClaimPayload(item.ID, item.LeaseToken, payload); updateErr != nil {
				return nil, fmt.Errorf("persist reusable backup state: %w", updateErr)
			}
		}
	}
	if err = a.uploadOffsiteBackup(operationCtx, result); err != nil {
		TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.offsite_failed", request.Site, err.Error())
		if request.Scheduled {
			started := request.StartedAt
			if started.IsZero() {
				started = time.Now()
			}
			a.Schedules.recordResult(request.Site, started, err)
		}
		return nil, err
	}
	TelemetryAudit(a.Config.AuditLog, request.Actor, "site.backup.completed", request.Site, result.ArchiveSHA256)
	if request.Scheduled {
		started := request.StartedAt
		if started.IsZero() {
			started = time.Now()
		}
		a.Schedules.recordResult(request.Site, started, nil)
		report, err := pruneSiteBackups(a.Config.BackupRoot, access, request.KeepLast, filepath.Base(result.Path))
		if err != nil {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.retention.failed", request.Site, err.Error())
		} else if report.UnattributedCount > 0 {
			TelemetryAudit(a.Config.AuditLog, request.Actor, "backup.retention.unattributed", request.Site, fmt.Sprintf("%d entries kept; first: %s", report.UnattributedCount, strings.Join(report.Unattributed, ",")))
		}
		a.Schedules.recordRetention(request.Site, report, err)
		a.maybeEnqueueScheduledRehearsal(ctx, request.Site, filepath.Base(result.Path))
	}
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode backup result: %w", err)
	}
	return output, nil
}

func (a *App) handleCertificateJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableCertificateRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode certificate job payload: %w", err)
	}
	if !domainname.Valid(request.Domain) || request.Email == "" || request.Actor == "" {
		return nil, errors.New("invalid durable certificate job payload")
	}
	lineage, err := certificateLineageState(request.Domain)
	if err != nil || !lineage.sameContent(request.Before) {
		return nil, errors.New("certificate lineage changed after preview and before execution")
	}
	// The root broker admits a certificate issue only under this domain's
	// own fencing lease (rootbroker fencing scope).
	lockedCtx, releaseCertificate, err := a.acquireSiteMutationLockContext(ctx, certificateLockKey(request.Domain))
	if err != nil {
		return nil, fmt.Errorf("acquire certificate lock: %w", err)
	}
	defer releaseCertificate()
	certificateCtx, cancel := context.WithTimeout(lockedCtx, 15*time.Minute)
	defer cancel()
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return nil, fmt.Errorf("configure certificate broker: %w", err)
	}
	response, err := client.IssueCertificate(certificateCtx, request.Domain, request.Email)
	if err != nil {
		return nil, fmt.Errorf("certificate broker failed: %w", err)
	}
	if !response.OK {
		return nil, fmt.Errorf("certificate helper failed: %s", response.Error)
	}
	lineage, err = certificateLineageState(request.Domain)
	if err != nil || !lineage.Exists || !lineage.HostMatch || !time.Now().Before(lineage.NotAfter) {
		return nil, errors.New("certificate helper completed, but the active lineage did not verify for the requested hostname")
	}
	TelemetryAudit(a.Config.AuditLog, request.Actor, "certificate.issued", request.Domain, "Let's Encrypt certificate requested")
	output, err := json.Marshal(CertificateResult{
		Domain: request.Domain, Status: "verified", VerifiedAt: time.Now().UTC(), LineageSHA256: lineage.SHA256,
		Checks: []string{"Active Certbot lineage exists", "Leaf certificate hostname matches request", "Leaf certificate is not expired"},
	})
	if err != nil {
		return nil, err
	}
	return output, nil
}

func (a *App) handleWPressJob(ctx context.Context, item Job) ([]byte, error) {
	var request durableWPressRequest
	if err := json.Unmarshal(item.Payload, &request); err != nil {
		return nil, fmt.Errorf("decode WordPress job payload: %w", err)
	}
	if err := validateWPressInput(request.Site, request.DBSuffix, request.DBUserSuffix, request.Password, request.TargetPrefix, request.SiteURL); err != nil || request.Actor == "" || request.Size < 0 || len(request.SHA256) != 64 || ensureInside(a.Config.ImportRoot, request.TempPath) != nil {
		if err == nil {
			err = errors.New("invalid WordPress job payload")
		}
		return nil, err
	}
	if _, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.Jobs.CheckNotCancelled(item.ID); err != nil {
		return nil, err
	}
	if err := verifyWPressUpload(request.TempPath, request.Size, request.SHA256); err != nil {
		return nil, err
	}
	removeStaged := false
	defer func() {
		if removeStaged {
			_ = os.Remove(request.TempPath)
		}
	}()
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLockContext(ctx, request.Site)
	if lockErr != nil {
		return nil, fmt.Errorf("acquire WordPress site lock: %w", lockErr)
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		return nil, err
	}
	access, err := a.authorizeBoundDurableSiteJob(request.Site, request.Actor, request.TenantID, request.TenantBound, false)
	if err != nil {
		return nil, err
	}
	if err := a.reconcileInterruptedSiteWithLease(operationCtx, request.Site, a.siteManager); err != nil {
		return nil, fmt.Errorf("reconcile interrupted WordPress restore: %w", err)
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, request.Actor, "wordpress.restore", request.Site, "staged WPress archive")
	if err != nil {
		return nil, err
	}
	a.Metrics.RestoreStarted()
	result, restoreErr := RestoreWPressContext(operationCtx, a.Config, request.TempPath, access, request.DBSuffix, request.DBUserSuffix, request.Password, request.SiteURL, request.TargetPrefix, request.Force, a.capacityLedger())
	a.Metrics.RestoreFinished(restoreErr)
	if restoreErr != nil {
		intent.Failed(restoreErr.Error())
		return nil, restoreErr
	}
	detail := fmt.Sprintf("%s; metadata=%t; htaccess=%t", result.StagedAt, result.MetadataApplied, result.HTAccessRestored)
	intent.Completed(detail)
	removeStaged = true
	output, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode WordPress result: %w", err)
	}
	return output, nil
}

func (a *App) handleDurableJob(ctx context.Context, item Job) ([]byte, error) {
	if a.ResourceBudget != nil {
		workload := durableWorkloadClass(item.Kind)
		if workload != "" {
			if !a.ResourceBudget.AcquireSlotContext(ctx, workload) {
				return nil, ctx.Err()
			}
			defer a.ResourceBudget.ReleaseSlot(workload)
		}
	}
	switch item.Kind {
	case "cpmove.restore":
		return a.handleCPMoveJob(ctx, item)
	case "cpmove.inspect":
		return a.handleCPMoveInspectionJob(ctx, item)
	case "site.backup":
		return a.handleBackupJob(ctx, item)
	case "certificate.issue":
		return a.handleCertificateJob(ctx, item)
	case "wordpress.restore":
		return a.handleWPressJob(ctx, item)
	case "backup.restore":
		return a.handleBackupRestoreJob(ctx, item)
	case "backup.rehearsal":
		return a.handleBackupRehearsalJob(ctx, item)
	case "cloud.action":
		return a.handleCloudJob(ctx, item)
	case "node.deployment":
		return a.handleNodeDeploymentJob(ctx, item)
	case "site.terminate":
		return a.handleSiteTermination(ctx, item)
	case siteSuspendJobKind:
		return a.handleSiteSuspendJob(ctx, item)
	case siteResumeJobKind:
		return a.handleSiteResumeJob(ctx, item)
	case "migration.analysis":
		return a.handleMigrationAnalysisJob(&item)
	case "archive.inspect":
		return a.handleArchiveInspectionJob(ctx, &item)
	case "archive.import":
		return a.handleArchiveImportJob(ctx, &item)
	case "site.create":
		return a.handleSiteCreation(ctx, item)
	case siteOperationKind:
		return a.handleSiteOperationJob(ctx, item)
	case auditCheckpointJobKind:
		return a.handleAuditCheckpointJob(ctx, item)
	default:
		return nil, fmt.Errorf("no durable worker handler for job kind %q", item.Kind)
	}
}

func durableWorkloadClass(kind string) string {
	switch kind {
	case "cpmove.restore", "wordpress.restore", "backup.restore", "backup.rehearsal":
		return "restore"
	case "site.backup":
		return "backup"
	case "cpmove.inspect", "archive.inspect", "archive.import", "migration.analysis", "site.create":
		return "extract"
	case "cloud.action", "certificate.issue", "node.deployment", siteOperationKind, auditCheckpointJobKind:
		return "build"
	case "site.terminate":
		return "db_restore"
	default:
		return ""
	}
}

func (a *App) importBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	// The archive was already staged by inspection; this request carries only
	// form fields, so a small body cap keeps multipart parsing in memory and
	// prevents a file part from being spooled to disk.
	if r.ContentLength > cpmoveImportRequestBytes {
		http.Error(w, "import request is too large; upload the archive through inspection", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, cpmoveImportRequestBytes)
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", 403)
		return
	}
	err := r.ParseMultipartForm(cpmoveImportRequestBytes)
	defer cleanupMultipartForm(r)
	if err != nil {
		http.Error(w, "invalid upload form", http.StatusBadRequest)
		return
	}
	if r.FormValue("confirm") != "IMPORT" {
		http.Error(w, "type IMPORT to authorize restore", 400)
		return
	}
	databaseRestore := r.FormValue("restore_databases") == "on"
	if databaseRestore && !mysqlCompatible(a.Config) {
		http.Error(w, "cPanel SQL restores require MySQL or MariaDB; PostgreSQL dump conversion is not supported", http.StatusUnprocessableEntity)
		return
	}
	uploadID := strings.TrimSpace(r.FormValue("upload_id"))
	actor := a.Auth.UsernameForRequest(r)
	if !cpmoveUploadIDPattern.MatchString(uploadID) {
		http.Error(w, "invalid upload ID", http.StatusBadRequest)
		return
	}
	if upload, err := readCPMoveUpload(a.Config.ImportRoot, uploadID); err != nil || upload.Owner != actor {
		http.Error(w, "upload is missing, expired, or belongs to another operator", http.StatusNotFound)
		return
	}
	uploadLock, lockErr := acquireCPMoveUploadLock(a.Config.ImportRoot, uploadID, true)
	if lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) || errors.Is(lockErr, syscall.EAGAIN) {
			http.Error(w, "staged archive is being inspected or changed; retry shortly", http.StatusConflict)
			return
		}
		http.Error(w, "staged archive is unavailable", http.StatusServiceUnavailable)
		return
	}
	defer uploadLock.Close()
	upload, err := readCPMoveUpload(a.Config.ImportRoot, uploadID)
	if err != nil || upload.Owner != actor {
		http.Error(w, "upload is missing, expired, or belongs to another operator", http.StatusNotFound)
		return
	}
	if err := a.checkCPMoveCapacity(upload.ExpandedBytes, upload.DatabaseBytes, databaseRestore, upload.PathObjects); err != nil {
		http.Error(w, "insufficient free space for archive restore", http.StatusInsufficientStorage)
		return
	}
	user := safeUser(r.FormValue("username"))
	if user == "" {
		http.Error(w, "a valid account username is required", 400)
		return
	}
	previewToken := strings.TrimSpace(r.FormValue("destination_preview_token"))
	plan, planErr := a.makeCPMoveDestinationPlan(upload, user, databaseRestore)
	if planErr != nil {
		http.Error(w, "destination plan is unavailable", http.StatusServiceUnavailable)
		return
	}
	if plan.Status == "blocked" {
		http.Error(w, "destination plan has blockers; rebuild and review it", http.StatusConflict)
		return
	}
	before := cpmovePlanPreviewState(upload, plan)
	proposed := map[string]any{"user": user, "restore_databases": databaseRestore}
	if !a.verifyChangePreview(previewToken, "cpmove.import:"+upload.ID, before, proposed) {
		http.Error(w, "migration plan is missing, expired, or stale; build the destination plan again", http.StatusConflict)
		return
	}
	operationKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if operationKey != "" && !validJobOperationKey(operationKey) {
		http.Error(w, "invalid Idempotency-Key", http.StatusUnprocessableEntity)
		return
	}
	tenantID, tenantBound, err := a.durableTenantBinding(user)
	if err != nil {
		http.Error(w, "site ownership state is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	payload, err := json.Marshal(durableCPMoveRequest{UploadID: uploadID, Filename: upload.Filename, Size: upload.Size, User: user, Actor: actor, TenantID: tenantID, TenantBound: tenantBound, RestoreDBs: databaseRestore, PlanDigest: cpmovePlanDigest(plan)})
	if err != nil {
		http.Error(w, "could not encode restore job", http.StatusInternalServerError)
		return
	}
	queued, _, err := a.Jobs.EnqueueIdempotent("cpmove.restore", user, operationKey, payload, 3)
	if err != nil {
		writeJobEnqueueError(w, err, "could not persist restore job")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": queued.ID, "status_url": filepath.Join("/api/jobs", queued.ID)})
}
func (a *App) jobStatus(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/retry") {
		if r.Method != http.MethodPost || !a.Auth.IsAdministrator(r) || !a.Auth.CSRF(r) {
			http.Error(w, "administrator dead-letter retry required", http.StatusForbidden)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/jobs/"), "/retry")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return
		}
		if err := a.Jobs.RequeueDeadLetter(id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "job.dead_letter.requeued", id, "operator-approved retry")
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "requeued", "job_id": id})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/jobs/")
	if id == "" || strings.Contains(id, "/") {
		http.NotFound(w, r)
		return
	}
	job, ok, getErr := a.Jobs.GetWithError(id)
	if getErr != nil {
		http.Error(w, "job status is temporarily unavailable: control-plane database read failed", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, job.User, "job is not assigned to this account", http.StatusForbidden); !ok {
		return
	}
	if r.Method == http.MethodPost {
		if !a.Auth.IsAdministrator(r) && !a.Auth.HasRequiredCustomerScope(r, "site:deploy") {
			http.Error(w, "insufficient permission to cancel this job", http.StatusForbidden)
			return
		}
		if !a.Auth.CSRF(r) {
			http.Error(w, "invalid request", http.StatusForbidden)
			return
		}
		if err := a.Jobs.RequestCancel(id); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "cancellation-requested"})
		return
	}
	writeJSON(w, http.StatusOK, job)
}
func (a *App) jobList(w http.ResponseWriter, r *http.Request) {
	var jobs []Job
	if a.Auth.IsAdministrator(r) {
		var err error
		jobs, err = a.Jobs.ListSummariesWithError(100)
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	} else {
		if a.Accounts == nil {
			http.Error(w, "tenant ownership state is unavailable", http.StatusServiceUnavailable)
			return
		}
		sites, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		jobs, err = a.Jobs.ListForOwnersSummaries(100, sites)
		if err != nil {
			http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "time": time.Now().UTC()})
}

// jobEventsHeartbeat keeps intermediaries from idling out the job stream.
var jobEventsHeartbeat = 25 * time.Second

func (a *App) jobEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "event streaming is unavailable", http.StatusNotImplemented)
		return
	}
	release, admitted := a.streams.acquire(a.Auth.UsernameForRequest(r), maxEventStreamsPerPrincipal, maxEventStreamsTotal)
	if !admitted {
		a.Metrics.StreamRejected()
		w.Header().Set("Retry-After", "30")
		http.Error(w, "too many open event streams; close other dashboard tabs", http.StatusTooManyRequests)
		return
	}
	defer release()
	a.Metrics.StreamOpened()
	defer a.Metrics.StreamClosed()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	visible := func(job Job) bool {
		if a.Auth.IsAdministrator(r) {
			return true
		}
		return a.Accounts != nil && a.Accounts.OwnsSite(a.Auth.UsernameForRequest(r), job.User)
	}
	// The timeout middleware leaves this stream without a context deadline.
	// Each write gets its own deadline instead, which both detects a dead
	// peer and lifts the server-wide WriteTimeout that would otherwise kill a
	// healthy stream. Every heartbeat re-checks the credential, and the
	// stream rotates after a jittered lifetime so clients reconnect without
	// arriving in lockstep after a restart.
	timeouts := httputil.DefaultTimeouts()
	lifetime := timeouts.StreamLifetime - rand.N(timeouts.StreamLifetime/6)
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(lifetime + timeouts.StreamWrite)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		http.Error(w, "event streaming is unavailable", http.StatusInternalServerError)
		return
	}
	write := func(payload string) bool {
		if err := controller.SetWriteDeadline(time.Now().Add(timeouts.StreamWrite)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if _, err := io.WriteString(w, payload); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	send := func(event string, value any) bool {
		data, err := json.Marshal(value)
		if err != nil {
			return false
		}
		return write(fmt.Sprintf("event: %s\ndata: %s\n\n", event, data))
	}

	listVisibleJobs := func() ([]Job, error) {
		if a.Auth.IsAdministrator(r) {
			return a.Jobs.ListSummariesWithError(100)
		}
		if a.Accounts == nil {
			return nil, errors.New("tenant ownership state is unavailable")
		}
		sites, err := a.Accounts.GetSitesWithError(a.Auth.UsernameForRequest(r))
		if err != nil {
			return nil, err
		}
		return a.Jobs.ListForOwnersSummaries(100, sites)
	}
	jobs, err := listVisibleJobs()
	if err != nil {
		http.Error(w, "job history is temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	updates, unsubscribe := a.Jobs.Subscribe()
	defer unsubscribe()
	if !send("snapshot", map[string]any{"jobs": jobs, "time": time.Now().UTC()}) {
		return
	}
	heartbeat := time.NewTicker(jobEventsHeartbeat)
	defer heartbeat.Stop()
	rotate := time.NewTimer(lifetime)
	defer rotate.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-rotate.C:
			return
		case event, open := <-updates:
			if !open {
				return
			}
			if visible(event.Job) && !send("job", event.Job) {
				return
			}
		case <-heartbeat.C:
			if !a.Auth.StillAuthenticated(r) {
				return
			}
			// Job mutations may be performed by the separately installed worker
			// process, whose in-memory subscribers are unrelated to this panel.
			// Reconcile an authorization-scoped durable snapshot on every heartbeat.
			updated, err := listVisibleJobs()
			if err != nil {
				if !send("degraded", map[string]string{"error": "job history is temporarily unavailable"}) {
					return
				}
			} else if !send("snapshot", map[string]any{"jobs": updated, "time": time.Now().UTC()}) {
				return
			}
			if !write(": keep-alive\n\n") {
				return
			}
		}
	}
}

func logging(next http.Handler, metrics *Metrics, production bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		requestID, err := randomSecret()
		if err != nil {
			requestID = fmt.Sprintf("fallback-%d", started.UnixNano())
		} else if len(requestID) > 20 {
			requestID = requestID[:20]
		}
		r = r.WithContext(context.WithValue(r.Context(), requestIDContextKey{}, requestID))
		wrapped := &statusWriter{ResponseWriter: w}
		w.Header().Set("X-Request-ID", requestID)
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		next.ServeHTTP(wrapped, r)
		if wrapped.status == 0 {
			wrapped.status = http.StatusOK
		}
		// An accepted event stream lives for up to 30 minutes; it is tracked
		// by the stream gauges instead of the request latency histogram.
		if metrics != nil && !(httputil.IsStreamPath(r.URL.Path) && wrapped.status == http.StatusOK) {
			metrics.ObserveHTTP(wrapped.status, time.Since(started))
		}
		logJSON(r, wrapped.status, time.Since(started))
	})
}

func allowMethods(next http.Handler, methods ...string) http.Handler {
	allowed := make(map[string]struct{}, len(methods))
	for _, method := range methods {
		allowed[method] = struct{}{}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := allowed[r.Method]; !ok {
			w.Header().Set("Allow", strings.Join(methods, ", "))
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitConcurrentResource enforces per-workload-class concurrency limits from the global
// resource budget. This prevents any single workload type from starving others by
// overwhelming the host I/O or connection pools. Returns 429 if budget is exhausted.
func (a *App) limitConcurrentResource(next http.Handler, workloadClass string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.ResourceBudget.AcquireSlot(workloadClass) {
			http.Error(w, "server is busy; retry shortly", http.StatusTooManyRequests)
			return
		}
		defer a.ResourceBudget.ReleaseSlot(workloadClass)
		next.ServeHTTP(w, r)
	})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, destination any) error {
	// Validate limit to prevent potential DoS. All callers use hardcoded constants.
	const maxLimit = 1 << 20 // 1 MiB max
	if limit <= 0 || limit > maxLimit {
		return fmt.Errorf("invalid decode limit: %d", limit)
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return err
	}
	return nil
}

func cleanupMultipartForm(r *http.Request) {
	if r.MultipartForm != nil {
		_ = r.MultipartForm.RemoveAll()
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func logJSON(r *http.Request, status int, duration time.Duration) {
	if status == 0 {
		status = http.StatusOK
	}
	requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
	log.Printf(`{"level":"info","request_id":%q,"method":%q,"path":%q,"status":%d,"duration_ms":%.3f}`, requestID, r.Method, r.URL.Path, status, float64(duration.Microseconds())/1000)
}

// controlPlaneLeaseTime is the duration of durable resource leases. Owners
// renew every third of it; the root broker's watchdog needs enough margin for
// its poll interval, bounded database-error grace, and SQLite busy timeout.
// See TestLeaseTimeLeavesWatchdogHeadroom.
const controlPlaneLeaseTime = 2 * time.Minute

type requestIDContextKey struct{}

// maxAPIErrorBody bounds how much of a plain-text error body is captured
// for the JSON error envelope.
const maxAPIErrorBody = 64 << 10

// apiErrorWriter passes successful API responses straight through (so
// downloads stream and server-sent events flush) and captures only
// plain-text error bodies so they can be rewritten as a JSON envelope.
type apiErrorWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
	capture     bool
	status      int
	body        bytes.Buffer
}

func (e *apiErrorWriter) Header() http.Header { return e.w.Header() }

func (e *apiErrorWriter) WriteHeader(status int) {
	if e.wroteHeader {
		return
	}
	e.wroteHeader = true
	e.status = status
	contentType := strings.ToLower(e.w.Header().Get("Content-Type"))
	if status >= 400 && !strings.HasPrefix(contentType, "application/json") && !strings.HasPrefix(contentType, "application/problem+json") {
		e.capture = true
		return
	}
	// Headers are snapshotted when WriteHeader is forwarded, so the safe
	// default must be chosen here: an untyped API body is never sniffed
	// as HTML/JS by a browser.
	if contentType == "" && bodyAllowedForStatus(status) {
		e.w.Header().Set("Content-Type", "application/octet-stream")
	}
	e.w.WriteHeader(status)
}

// bodyAllowedForStatus reports whether status may carry a response body.
func bodyAllowedForStatus(status int) bool {
	switch {
	case status >= 100 && status <= 199:
		return false
	case status == http.StatusNoContent, status == http.StatusNotModified:
		return false
	}
	return true
}

func (e *apiErrorWriter) Write(body []byte) (int, error) {
	if !e.wroteHeader {
		e.WriteHeader(http.StatusOK)
	}
	if !e.capture {
		// Copy through the underlying writer without making this middleware a
		// response-body sink. The API middleware only forwards responses whose
		// handler selected their content type; error bodies are captured above.
		// lgtm [go/reflected-xss] -- multipart upload handlers bypass this
		// writer; JSON handlers use encoding/json's HTML escaping and untyped
		// bodies are forced to application/octet-stream in WriteHeader.
		return e.w.Write(body)
	}
	if remaining := maxAPIErrorBody - e.body.Len(); remaining > 0 {
		if len(body) > remaining {
			e.body.Write(body[:remaining])
		} else {
			e.body.Write(body)
		}
	}
	return len(body), nil
}

func (e *apiErrorWriter) Flush() {
	if e.capture {
		return
	}
	if flusher, ok := e.w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (e *apiErrorWriter) Unwrap() http.ResponseWriter { return e.w }

// apiError is the JSON error envelope for every /api/ error response.
type apiError struct {
	Error      string `json:"error"`
	Code       int    `json:"code"`
	ErrorCode  string `json:"error_code,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	Resource   string `json:"resource,omitempty"`
	Retryable  bool   `json:"retryable"`
	NextAction string `json:"next_action"`
}

// apiErrorMetadata supplies stable, machine-readable guidance while retaining
// the legacy string error and numeric HTTP code fields for existing clients.
func apiErrorMetadata(status int, resource string) (code, nextAction string, retryable bool) {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request", "Correct the request and try again.", false
	case http.StatusUnauthorized:
		return "unauthorized", "Authenticate again and retry.", false
	case http.StatusForbidden:
		return "forbidden", "Use an authorized account or token.", false
	case http.StatusNotFound:
		return "not_found", "Verify the resource identifier and try again.", false
	case http.StatusConflict:
		return "conflict", "Wait for the current operation to finish or cancel it, then retry.", true
	case http.StatusUnprocessableEntity:
		return "validation_failed", "Correct the request fields and try again.", false
	case http.StatusTooManyRequests:
		return "rate_limited", "Wait briefly and retry.", true
	case http.StatusInsufficientStorage:
		return "insufficient_storage", "Free disk space or reduce the operation size, then retry.", false
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "upstream_unavailable", "Restore service readiness and retry.", true
	case http.StatusNotImplemented:
		return "unsupported", "Enable the required capability or use a supported operation.", false
	default:
		if status >= 500 {
			return "internal_error", "Use the request ID when checking server logs before retrying.", true
		}
		return fmt.Sprintf("http_%d", status), "Review the response and try again if appropriate.", false
	}
}

// normalizeAPIErrors gives API clients one predictable JSON error envelope
// carrying the request ID. Server errors (5xx) never echo handler text that
// may include internal paths or helper output; that detail is logged
// against the request ID instead.
func normalizeAPIErrors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		// Multipart upload handlers stream request-controlled bytes through
		// their own admission writer. Do not route those responses through the
		// generic passthrough writer, which would make static analysis treat the
		// request body as potentially reflected into an HTTP response.
		if r.URL.Path == "/api/cpmove/inspect" || r.URL.Path == "/api/wpress/restore" {
			next.ServeHTTP(w, r)
			return
		}
		captured := &apiErrorWriter{w: w}
		next.ServeHTTP(captured, r)
		if !captured.capture {
			return
		}
		requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
		message := strings.TrimSpace(captured.body.String())
		if captured.status >= 500 {
			log.Printf(`{"level":"error","request_id":%q,"path":%q,"status":%d,"error":%q}`, requestID, r.URL.Path, captured.status, message)
			message = safeServerErrorMessage(captured.status)
		}
		errorCode, nextAction, retryable := apiErrorMetadata(captured.status, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(captured.status)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(apiError{Error: message, Code: captured.status, ErrorCode: errorCode, RequestID: requestID, Resource: r.URL.Path, Retryable: retryable, NextAction: nextAction})
	})
}

// writeAPIError writes the JSON error envelope directly. Use it for a server
// error whose message is deliberately client-safe and actionable; the
// envelope is not rewritten because it is not plain text.
func writeAPIError(w http.ResponseWriter, r *http.Request, status int, message string) {
	requestID, _ := r.Context().Value(requestIDContextKey{}).(string)
	errorCode, nextAction, retryable := apiErrorMetadata(status, r.URL.Path)
	writeJSON(w, status, apiError{Error: message, Code: status, ErrorCode: errorCode, RequestID: requestID, Resource: r.URL.Path, Retryable: retryable, NextAction: nextAction})
}

// safeServerErrorMessage returns client-safe text for a server error status.
func safeServerErrorMessage(status int) string {
	switch status {
	case http.StatusServiceUnavailable:
		return "the service is temporarily unavailable; retry later or check readiness"
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return "an upstream service or host helper failed; see the server log for this request ID"
	case http.StatusInsufficientStorage:
		return "insufficient storage to complete the request"
	case http.StatusNotImplemented:
		return "this operation is not available on this installation"
	default:
		return "internal error; see the server log for this request ID"
	}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}
func safeUser(value string) string { return accounts.SafeName(value) }

// Backward compatibility wrappers for audit package
type AuditEvent = audit.Event

// Test compatibility - auditKeyPath is used by tests to mock the key file location
// When set, it calls through to the audit package's test helper
var auditKeyPath string = "/etc/stepanel-audit.key"

func validateAuditEvent(event AuditEvent) error {
	if event.Sequence == 0 || strings.TrimSpace(event.Actor) == "" || strings.TrimSpace(event.Action) == "" {
		return errors.New("audit log contains an event with invalid identity or sequence")
	}
	if _, err := time.Parse(time.RFC3339Nano, event.Time); err != nil {
		return errors.New("audit log contains an invalid event timestamp")
	}
	return nil
}

func VerifyAuditLog(path string) error {
	// Create a temporary logger for the specific path to verify it
	logger := audit.New(path)
	return logger.Verify(path)
}

func AuditPersistenceError() error {
	return audit.PersistenceError()
}
