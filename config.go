package stepanel

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/cyberducttape/StePanel/internal/audit"
	"github.com/cyberducttape/StePanel/internal/domainname"
)

var dbVersionPattern = regexp.MustCompile(`^(default|[0-9][0-9A-Za-z.+:~-]*)$`)
var auditCheckpointKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
var nonPublicIPv4Prefixes = []string{
	"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
	"192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
	"240.0.0.0/4",
}

const defaultRunnerMaxImageBytes int64 = 5 << 30

type Config struct {
	WebServer                                                                                string
	Listen, TLSCertFile, TLSKeyFile, ImportRoot, BackupRoot, WebRoot, MailRoot, NVMDir       string
	ProxyRoot, VHostRoot, AppRoot, MalwareRoot, AppCtl, ProxyCtl                             string
	SiteCtl, VHostCtl, Certbot, DBCtl, RunnerCtl, GitCtl, TaskCtl                            string
	WPressExtract, WPCLI, AuditLog, JobState, SessionState, AccountState, RecoveryRoot, Sudo string
	RecoveryProofCommand                                                                     string
	// HomeRoot holds hosting-account homes (ADR-0007): an account's main site
	// is served from HomeRoot/<user>/public_html. Production pins it to /home.
	HomeRoot string
	// WordPressRecoveryProof selects when rehearsals run the built-in WordPress
	// proof: manual (default), always, or off.
	WordPressRecoveryProof                     string
	DBHost, DBUser, DBPassword, DBPasswordFile string
	DBDataDir                                  string
	DBEngine, DBVersion, DBAdminURL            string
	GitAllowedHosts, GitWebhookSecret          string
	RunnerAllowedRegistries, RunnerNetworkMode string
	RunnerMaxImageBytes                        int64
	// RunnerAllowedImages, when non-empty, further constrains which
	// images the build runner will accept beyond the registry allowlist.
	// Entries are comma-separated `registry/namespace/repo` patterns
	// with an optional trailing `/*` wildcard for a whole namespace.
	// Example: "ghcr.io/anthropic/builder, docker.io/library/*".
	RunnerAllowedImages              string
	EnvironmentState, EnvironmentKey string
	ControlPlaneDB                   string
	AccountKey                       string
	// AccountPreviousKeys and EnvironmentPreviousKeys are retired master
	// keys, newest first, that still open secrets sealed before a rotation.
	// Stores re-seal those secrets under the current key at startup.
	AccountPreviousKeys, EnvironmentPreviousKeys []string
	BackupSigningKey                             string
	BackupEncryptionKey                          string
	// BackupPreviousEncryptionKeys are retired keys that still decrypt
	// older backups; new backups always use BackupEncryptionKey.
	BackupPreviousEncryptionKeys []string
	RedisState                   string
	OffsiteTarget                string
	AuditCheckpointTarget        string
	AuditCheckpointKeyID         string
	AuditCheckpointKeyringDir    string
	CloudProvider                string
	RequireOffsiteBackup         bool
	// OffsiteObjectLock declares that STEPANEL_OFFSITE_TARGET is an S3 bucket
	// with Object Lock and a default retention. Uploads then skip the staging
	// copy and readiness proves object versions cannot be deleted.
	OffsiteObjectLock                                                             bool
	AlertWebhookURL, AlertWebhookSecret                                           string
	SupportURL, SupportEmail                                                      string
	PublicIPv4                                                                    string
	PublicIPv6                                                                    string
	AlertEmailTo, AlertEmailFrom, AlertSMTPHost, AlertSMTPUser, AlertSMTPPassword string
	AlertSMTPPort                                                                 int
	TLSAlreadyTerminated                                                          bool
	HSTSIncludeSubdomains                                                         bool
	HSTSPreload                                                                   bool
	// TrustedProxyCIDRs is a comma-separated list of CIDRs (for example
	// "127.0.0.1/32,::1/128,10.0.20.0/24") from which forwarded-identity
	// headers are trusted. Any other peer is treated as a direct client
	// whose X-Forwarded-For / X-Real-IP headers cannot be trusted. When
	// TLSAlreadyTerminated=1 and this is empty, the runtime defaults to
	// loopback (127.0.0.1/32 and ::1/128) — safe when the reverse proxy
	// is co-located, and forces explicit configuration when it is not.
	TrustedProxyCIDRs string
	// PanelHostname is the panel's public hostname (STEPANEL_PANEL_HOSTNAME,
	// written by the installer). AI agent connections use it as the OAuth
	// issuer and MCP resource.
	PanelHostname string
	// MCPEnabled lets customers connect AI agents such as Claude to the panel
	// through the Model Context Protocol (STEPANEL_MCP_ENABLED=1). Off by
	// default: the hosting provider opts in.
	MCPEnabled bool
	Production bool
	// InstallProfile distinguishes a production-ready backup configuration
	// from a deliberately incomplete staging-only host.
	InstallProfile                                                          string
	WorkerMode                                                              string
	MaxUpload                                                               int64
	CPMoveMaxUpload                                                         int64
	MaxEntries, MaxConcurrentJobs, StageRetentionHours, GitReleaseRetention int
	// MaxPendingJobs bounds queued plus running durable jobs at admission.
	MaxPendingJobs int
	// DeadLetterRetentionDays bounds how long a dead-letter job waits for
	// operator review before it is deleted (and the deletion audited).
	DeadLetterRetentionDays      int
	GitReleaseMaxAgeHours        int
	GitReleaseMaxBytes           int64
	GitReleaseMaxTreeBytes       int64
	FTPPassiveMin, FTPPassiveMax int
	MinFreeBytes                 uint64
	// RehearsalIntervalHours is the minimum spacing of automatic restore
	// rehearsals per site, triggered by successful scheduled backups. 0
	// disables automatic rehearsals.
	RehearsalIntervalHours int
	// downloadedBackup, when set, is a downloaded offsite backup directory
	// that backup lookups resolve to instead of BACKUP_ROOT (see
	// withDownloadedBackup).
	downloadedBackup string
}

const maxCPMoveUploadBytesSupported int64 = 40 << 30

func LoadConfig() Config {
	c := Config{WebServer: "caddy", Listen: "127.0.0.1:8080", ImportRoot: "data/imports", BackupRoot: "data/backups", WebRoot: "data/www", HomeRoot: "data/home", MailRoot: "data/mail", NVMDir: "data/nvm", ProxyRoot: "data/proxy", VHostRoot: "data/vhosts", AppRoot: "data/apps", MalwareRoot: "data/quarantine", AppCtl: "/usr/local/sbin/stepanel-appctl", ProxyCtl: "/usr/local/sbin/stepanel-proxyctl", VHostCtl: "/usr/local/sbin/stepanel-vhostctl", RunnerCtl: "/usr/local/sbin/stepanel-runnerctl", GitCtl: "/usr/local/sbin/stepanel-gitctl", TaskCtl: "/usr/local/sbin/stepanel-taskctl", Certbot: "/usr/local/sbin/stepanel-certbot", WPressExtract: "/usr/local/bin/wpress-extract", WPCLI: "/usr/local/bin/wp", AuditLog: "data/stepanel-audit.jsonl", JobState: "data/jobs.json", SessionState: "data/sessions.json", AccountState: "data/accounts.json", ControlPlaneDB: "data/stepanel-control.db", RecoveryRoot: "data/www/sites/.stepanel-recovery", GitAllowedHosts: "github.com,gitlab.com,bitbucket.org", RunnerAllowedRegistries: "docker.io,ghcr.io,quay.io", RunnerNetworkMode: "none", RunnerMaxImageBytes: defaultRunnerMaxImageBytes, MaxUpload: 20 << 30, CPMoveMaxUpload: maxCPMoveUploadBytesSupported, MaxEntries: 1000000, MaxConcurrentJobs: 2, MaxPendingJobs: defaultMaxPendingJobs, DeadLetterRetentionDays: 90, StageRetentionHours: 168, GitReleaseRetention: 3, GitReleaseMaxAgeHours: 168, GitReleaseMaxBytes: 5 << 30, GitReleaseMaxTreeBytes: 1 << 30, MinFreeBytes: 5 << 30, FTPPassiveMin: 40100, FTPPassiveMax: 40200, RehearsalIntervalHours: 24, AlertSMTPPort: 587}
	c.HSTSIncludeSubdomains, c.HSTSPreload = true, true
	c.RecoveryProofCommand = os.Getenv("STEPANEL_RECOVERY_PROOF_COMMAND")
	c.WordPressRecoveryProof = recoveryProofModeManual
	if v := strings.TrimSpace(os.Getenv("STEPANEL_WORDPRESS_RECOVERY_PROOF")); v != "" {
		c.WordPressRecoveryProof = strings.ToLower(v)
	}
	if v := os.Getenv("STEPANEL_WEBSERVER"); v != "" {
		c.WebServer = strings.ToLower(strings.TrimSpace(v))
	}
	if v := os.Getenv("STEPANEL_LISTEN"); v != "" {
		c.Listen = v
	}
	c.TLSCertFile = os.Getenv("STEPANEL_TLS_CERT_FILE")
	c.TLSKeyFile = os.Getenv("STEPANEL_TLS_KEY_FILE")
	if v := os.Getenv("STEPANEL_IMPORT_ROOT"); v != "" {
		c.ImportRoot = v
	}
	if v := os.Getenv("STEPANEL_BACKUP_ROOT"); v != "" {
		c.BackupRoot = v
	}
	if v := os.Getenv("STEPANEL_WEB_ROOT"); v != "" {
		c.WebRoot = v
	}
	if v := os.Getenv("STEPANEL_HOME_ROOT"); v != "" {
		c.HomeRoot = v
	}
	if v := os.Getenv("STEPANEL_MAIL_ROOT"); v != "" {
		c.MailRoot = v
	}
	if v := os.Getenv("STEPANEL_NVM_DIR"); v != "" {
		c.NVMDir = v
	}
	if v := os.Getenv("STEPANEL_PROXY_ROOT"); v != "" {
		c.ProxyRoot = v
	}
	if v := os.Getenv("STEPANEL_VHOST_ROOT"); v != "" {
		c.VHostRoot = v
	}
	if v := os.Getenv("STEPANEL_APP_ROOT"); v != "" {
		c.AppRoot = v
	}
	if v := os.Getenv("STEPANEL_GIT_ALLOWED_HOSTS"); v != "" {
		c.GitAllowedHosts = strings.ToLower(strings.TrimSpace(v))
	}
	// Retained for configuration-file compatibility only. Webhook requests
	// require a secret stored in the per-site control-plane configuration;
	// accepting this legacy shared secret would let one credential authorize
	// deployments for every site.
	c.GitWebhookSecret = os.Getenv("STEPANEL_GIT_WEBHOOK_SECRET")
	if v := os.Getenv("STEPANEL_RUNNER_ALLOWED_REGISTRIES"); v != "" {
		c.RunnerAllowedRegistries = strings.ToLower(strings.TrimSpace(v))
	}
	c.RunnerAllowedImages = strings.ToLower(strings.TrimSpace(os.Getenv("STEPANEL_RUNNER_ALLOWED_IMAGES")))
	if v := os.Getenv("STEPANEL_RUNNER_NETWORK_MODE"); v != "" {
		// Allow "none" (default) or "egress" (enable outbound networking)
		mode := strings.ToLower(strings.TrimSpace(v))
		if mode == "none" || mode == "egress" {
			c.RunnerNetworkMode = mode
		}
	}
	if v := os.Getenv("STEPANEL_RUNNER_MAX_IMAGE_BYTES"); v != "" {
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
			c.RunnerMaxImageBytes = n
		}
	}
	c.EnvironmentKey = os.Getenv("STEPANEL_ENVIRONMENT_KEY")
	c.AccountKey = os.Getenv("STEPANEL_ACCOUNT_KEY")
	c.AccountPreviousKeys = splitKeyList(os.Getenv("STEPANEL_ACCOUNT_PREVIOUS_KEYS"))
	c.EnvironmentPreviousKeys = splitKeyList(os.Getenv("STEPANEL_ENVIRONMENT_PREVIOUS_KEYS"))
	c.BackupSigningKey = os.Getenv("STEPANEL_BACKUP_SIGNING_KEY")
	c.BackupEncryptionKey = os.Getenv("STEPANEL_BACKUP_ENCRYPTION_KEY")
	c.BackupPreviousEncryptionKeys = splitKeyList(os.Getenv("STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS"))
	// Read STEPANEL_JOB_STATE early, before deriving dependent paths
	if v := os.Getenv("STEPANEL_JOB_STATE"); v != "" {
		c.JobState = v
	}
	// Now derive dependent state paths from the actual JobState
	c.EnvironmentState = filepath.Join(filepath.Dir(c.JobState), "site-environments.json")
	if v := os.Getenv("STEPANEL_ENVIRONMENT_STATE"); v != "" {
		c.EnvironmentState = v
	}
	c.RedisState = filepath.Join(filepath.Dir(c.JobState), "redis-allocations.json")
	if v := os.Getenv("STEPANEL_REDIS_STATE"); v != "" {
		c.RedisState = v
	}
	if v := os.Getenv("STEPANEL_APPCTL"); v != "" {
		c.AppCtl = v
	}
	if v := os.Getenv("STEPANEL_PROXYCTL"); v != "" {
		c.ProxyCtl = v
	}
	if v := os.Getenv("STEPANEL_SITECTL"); v != "" {
		c.SiteCtl = v
	}
	if v := os.Getenv("STEPANEL_RUNNERCTL"); v != "" {
		c.RunnerCtl = v
	}
	if v := os.Getenv("STEPANEL_GITCTL"); v != "" {
		c.GitCtl = v
	}
	if v := os.Getenv("STEPANEL_TASKCTL"); v != "" {
		c.TaskCtl = v
	}
	if v := os.Getenv("STEPANEL_GIT_RELEASE_RETENTION"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			c.GitReleaseRetention = parsed
		}
	}
	if v := os.Getenv("STEPANEL_GIT_RELEASE_MAX_AGE_HOURS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			c.GitReleaseMaxAgeHours = parsed
		}
	}
	if v := os.Getenv("STEPANEL_GIT_RELEASE_MAX_BYTES"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			c.GitReleaseMaxBytes = parsed
		}
	}
	if v := os.Getenv("STEPANEL_GIT_RELEASE_MAX_TREE_BYTES"); v != "" {
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
			c.GitReleaseMaxTreeBytes = parsed
		}
	}
	if v := os.Getenv("STEPANEL_VHOSTCTL"); v != "" {
		c.VHostCtl = v
	}
	if v := os.Getenv("STEPANEL_DBCTL"); v != "" {
		c.DBCtl = v
	}
	if v := os.Getenv("STEPANEL_CERTBOT"); v != "" {
		c.Certbot = v
	}
	if v := os.Getenv("STEPANEL_WPRESS_EXTRACT"); v != "" {
		c.WPressExtract = v
	}
	if v := os.Getenv("STEPANEL_WPCLI"); v != "" {
		c.WPCLI = v
	}
	if v := os.Getenv("STEPANEL_MALWARE_ROOT"); v != "" {
		c.MalwareRoot = v
	}
	if v := os.Getenv("STEPANEL_AUDIT_LOG"); v != "" {
		c.AuditLog = v
	}
	if v := os.Getenv("STEPANEL_SESSION_STATE"); v != "" {
		c.SessionState = v
	}
	if v := os.Getenv("STEPANEL_ACCOUNT_STATE"); v != "" {
		c.AccountState = v
	}
	if v := os.Getenv("STEPANEL_CONTROL_PLANE_DB"); v != "" {
		c.ControlPlaneDB = v
	}
	if v := os.Getenv("STEPANEL_RECOVERY_ROOT"); v != "" {
		c.RecoveryRoot = v
	}
	if v := os.Getenv("STEPANEL_SUDO"); v != "" {
		c.Sudo = v
	}
	c.DBEngine = strings.ToLower(strings.TrimSpace(os.Getenv("STEPANEL_DB_ENGINE")))
	if c.DBEngine == "" {
		c.DBEngine = "mysql"
	}
	c.DBVersion = strings.TrimSpace(os.Getenv("STEPANEL_DB_VERSION"))
	if c.DBVersion == "" {
		c.DBVersion = "default"
	}
	c.DBAdminURL = strings.TrimSpace(os.Getenv("STEPANEL_DB_ADMIN_URL"))
	if c.DBAdminURL == "" {
		if c.DBEngine == "postgresql" {
			c.DBAdminURL = "/phppgadmin"
		} else {
			c.DBAdminURL = "/phpmyadmin"
		}
	}
	c.DBHost = os.Getenv("STEPANEL_DB_HOST")
	c.DBDataDir = strings.TrimSpace(os.Getenv("STEPANEL_DB_DATA_DIR"))
	c.DBUser = os.Getenv("STEPANEL_DB_USER")
	c.DBPassword = os.Getenv("STEPANEL_DB_PASSWORD")
	c.DBPasswordFile = os.Getenv("STEPANEL_DB_PASSWORD_FILE")
	if c.DBPasswordFile != "" {
		password, err := os.ReadFile(c.DBPasswordFile)
		if err == nil && len(password) <= 4096 {
			c.DBPassword = strings.TrimSuffix(string(password), "\n")
		}
	}
	c.OffsiteTarget = strings.TrimSpace(os.Getenv("STEPANEL_OFFSITE_TARGET"))
	c.AuditCheckpointTarget = strings.TrimSpace(os.Getenv("STEPANEL_AUDIT_CHECKPOINT_TARGET"))
	c.AuditCheckpointKeyID = strings.TrimSpace(os.Getenv("STEPANEL_AUDIT_CHECKPOINT_KEY_ID"))
	c.AuditCheckpointKeyringDir = strings.TrimSpace(os.Getenv("STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR"))
	if c.AuditCheckpointKeyID == "" {
		c.AuditCheckpointKeyID = "primary"
	}
	c.CloudProvider = strings.ToLower(strings.TrimSpace(os.Getenv("STEPANEL_CLOUD_PROVIDER")))
	c.AlertWebhookURL = strings.TrimSpace(os.Getenv("STEPANEL_ALERT_WEBHOOK_URL"))
	c.AlertWebhookSecret = os.Getenv("STEPANEL_ALERT_WEBHOOK_SECRET")
	c.SupportURL = strings.TrimSpace(os.Getenv("STEPANEL_SUPPORT_URL"))
	c.SupportEmail = strings.TrimSpace(os.Getenv("STEPANEL_SUPPORT_EMAIL"))
	c.PublicIPv4 = strings.TrimSpace(os.Getenv("STEPANEL_PUBLIC_IPV4"))
	// The public IPv6 address visitors should reach, if any; domain checks
	// compare AAAA records with it.
	c.PublicIPv6 = strings.TrimSpace(os.Getenv("STEPANEL_PUBLIC_IPV6"))
	if ip := net.ParseIP(c.PublicIPv6); ip != nil && strings.Contains(c.PublicIPv6, ":") {
		c.PublicIPv6 = ip.String()
	}
	c.AlertEmailTo = strings.TrimSpace(os.Getenv("STEPANEL_ALERT_EMAIL_TO"))
	c.AlertEmailFrom = strings.TrimSpace(os.Getenv("STEPANEL_ALERT_EMAIL_FROM"))
	c.AlertSMTPHost = strings.TrimSpace(os.Getenv("STEPANEL_ALERT_SMTP_HOST"))
	c.AlertSMTPUser = os.Getenv("STEPANEL_ALERT_SMTP_USER")
	c.AlertSMTPPassword = os.Getenv("STEPANEL_ALERT_SMTP_PASSWORD")
	if raw := strings.TrimSpace(os.Getenv("STEPANEL_ALERT_SMTP_PORT")); raw != "" {
		if port, err := strconv.Atoi(raw); err == nil {
			c.AlertSMTPPort = port
		} else {
			c.AlertSMTPPort = -1
		}
	}
	if v := strings.TrimSpace(os.Getenv("STEPANEL_REQUIRE_OFFSITE_BACKUP")); v == "1" {
		c.RequireOffsiteBackup = true
	}
	c.OffsiteObjectLock = strings.TrimSpace(os.Getenv("STEPANEL_OFFSITE_OBJECT_LOCK")) == "1"
	if v := strings.TrimSpace(os.Getenv("STEPANEL_TLS_TERMINATED")); v == "1" {
		c.TLSAlreadyTerminated = true
	}
	if v := strings.TrimSpace(os.Getenv("STEPANEL_HSTS_INCLUDE_SUBDOMAINS")); v != "" {
		c.HSTSIncludeSubdomains = v == "1"
	}
	if v := strings.TrimSpace(os.Getenv("STEPANEL_HSTS_PRELOAD")); v != "" {
		c.HSTSPreload = v == "1"
	}
	c.TrustedProxyCIDRs = strings.TrimSpace(os.Getenv("STEPANEL_TRUSTED_PROXY_CIDRS"))
	c.PanelHostname = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(os.Getenv("STEPANEL_PANEL_HOSTNAME"))), ".")
	c.MCPEnabled = strings.TrimSpace(os.Getenv("STEPANEL_MCP_ENABLED")) == "1"
	c.Production = os.Getenv("STEPANEL_ENV") == "production"
	c.InstallProfile = strings.TrimSpace(os.Getenv("STEPANEL_INSTALL_PROFILE"))
	if c.InstallProfile == "" {
		c.InstallProfile = "production"
	}
	c.WorkerMode = strings.ToLower(strings.TrimSpace(os.Getenv("STEPANEL_WORKER_MODE")))
	if c.WorkerMode == "" {
		c.WorkerMode = "embedded"
	}
	if v, err := strconv.ParseInt(os.Getenv("STEPANEL_MAX_UPLOAD_BYTES"), 10, 64); err == nil && v > 0 && v <= 20<<30 {
		c.MaxUpload = v
	}
	if v, err := strconv.ParseInt(os.Getenv("STEPANEL_CPMOVE_MAX_UPLOAD_BYTES"), 10, 64); err == nil && v > 0 && v <= maxCPMoveUploadBytesSupported {
		c.CPMoveMaxUpload = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_MAX_ARCHIVE_ENTRIES")); err == nil && v > 0 && v <= 1000000 {
		c.MaxEntries = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_MAX_CONCURRENT_JOBS")); err == nil && v > 0 && v <= 32 {
		c.MaxConcurrentJobs = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_DEAD_LETTER_RETENTION_DAYS")); err == nil && v >= 1 && v <= 3650 {
		c.DeadLetterRetentionDays = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_MAX_PENDING_JOBS")); err == nil && v >= 100 && v <= maxPendingJobsLimit {
		c.MaxPendingJobs = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_STAGE_RETENTION_HOURS")); err == nil && v > 0 {
		c.StageRetentionHours = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_REHEARSAL_INTERVAL_HOURS")); err == nil && v >= 0 && v <= 8760 {
		c.RehearsalIntervalHours = v
	}
	if v, err := strconv.ParseUint(os.Getenv("STEPANEL_MIN_FREE_BYTES"), 10, 64); err == nil && v > 0 {
		c.MinFreeBytes = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_FTP_PASSIVE_MIN")); err == nil && v >= 1024 && v <= 65534 {
		c.FTPPassiveMin = v
	}
	if v, err := strconv.Atoi(os.Getenv("STEPANEL_FTP_PASSIVE_MAX")); err == nil && v > c.FTPPassiveMin && v <= 65535 {
		c.FTPPassiveMax = v
	}
	return c
}

func loopbackListenAddress(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

// secureCookieTransport reports whether the configured deployment contract
// guarantees that browser sessions travel over HTTPS. Production and
// explicitly TLS-terminated deployments rely on their validated ingress
// contract; direct TLS is enabled when certificate paths are configured.
func secureCookieTransport(c Config) bool {
	return c.Production || c.TLSAlreadyTerminated || c.TLSCertFile != "" || c.TLSKeyFile != ""
}

// ValidateConfig rejects unsafe or malformed settings instead of allowing a
// typo to silently select a default. LoadConfig remains deliberately simple so
// callers that construct Config values directly (including tests and tools) do
// not need an error-returning configuration API.
func ValidateConfig(c Config) error {
	if c.WebServer != "apache" && c.WebServer != "openlitespeed" && c.WebServer != "caddy" {
		return fmt.Errorf("STEPANEL_WEBSERVER must be apache, openlitespeed, or caddy")
	}
	var problems []error
	if err := validateOperatorAlertConfig(c); err != nil {
		problems = append(problems, err)
	}
	if c.PanelHostname != "" {
		if err := domainname.Validate(c.PanelHostname); err != nil {
			problems = append(problems, fmt.Errorf("STEPANEL_PANEL_HOSTNAME: %w", err))
		}
	}
	if c.MCPEnabled && c.PanelHostname == "" {
		problems = append(problems, errors.New("STEPANEL_MCP_ENABLED=1 requires STEPANEL_PANEL_HOSTNAME, the hostname AI agents connect to"))
	}
	if err := validateCustomerSupportContact(c.SupportURL, c.SupportEmail); err != nil {
		problems = append(problems, err)
	}
	if c.PublicIPv4 != "" {
		if !validPublicIPv4(c.PublicIPv4) {
			problems = append(problems, errors.New("STEPANEL_PUBLIC_IPV4 must be a public IPv4 address"))
		}
	}
	if c.PublicIPv6 != "" && !validPublicIPv6(c.PublicIPv6) {
		problems = append(problems, errors.New("STEPANEL_PUBLIC_IPV6 must be a public IPv6 address"))
	}
	if c.WorkerMode != "embedded" && c.WorkerMode != "external" {
		problems = append(problems, errors.New("STEPANEL_WORKER_MODE must be embedded or external"))
	}
	switch c.WordPressRecoveryProof {
	case "", recoveryProofModeManual, recoveryProofModeAlways, recoveryProofModeOff:
	default:
		problems = append(problems, errors.New("STEPANEL_WORDPRESS_RECOVERY_PROOF must be manual, always, or off"))
	}
	if c.DBEngine != "mysql" && c.DBEngine != "mariadb" && c.DBEngine != "postgresql" {
		problems = append(problems, errors.New("STEPANEL_DB_ENGINE must be mysql, mariadb, or postgresql"))
	}
	if !dbVersionPattern.MatchString(c.DBVersion) {
		problems = append(problems, errors.New("STEPANEL_DB_VERSION must be default or an alphanumeric AppStream/package version"))
	}
	if !validDBAdminURL(c.DBAdminURL) {
		problems = append(problems, errors.New("STEPANEL_DB_ADMIN_URL must be an absolute local URL path"))
	}
	if c.DBPasswordFile != "" {
		info, err := os.Stat(c.DBPasswordFile)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
			problems = append(problems, errors.New("STEPANEL_DB_PASSWORD_FILE must be a readable regular credential file no larger than 4 KiB"))
		} else if _, err := os.ReadFile(c.DBPasswordFile); err != nil {
			problems = append(problems, errors.New("STEPANEL_DB_PASSWORD_FILE must be readable by the StePanel service account"))
		}
	}
	if strings.ContainsAny(c.DBPassword, "\r\n") {
		problems = append(problems, errors.New("database credentials may not contain newlines"))
	}
	if c.DBUser != "" && c.DBPassword == "" {
		problems = append(problems, errors.New("a database password or credential file is required when STEPANEL_DB_USER is configured"))
	}
	if err := validateOffsiteTarget(c.OffsiteTarget); err != nil {
		problems = append(problems, err)
	}
	if _, err := offsiteTransferTimeout(); err != nil {
		problems = append(problems, err)
	}
	if c.CloudProvider != "" && c.CloudProvider != "linode" && c.CloudProvider != "aws" && c.CloudProvider != "openstack" {
		problems = append(problems, errors.New("STEPANEL_CLOUD_PROVIDER must be linode, aws, or openstack"))
	}
	if err := validateGitAllowedHosts(c.GitAllowedHosts); err != nil {
		problems = append(problems, err)
	}
	if raw := os.Getenv("STEPANEL_REQUIRE_OFFSITE_BACKUP"); raw != "" && raw != "0" && raw != "1" {
		problems = append(problems, errors.New("STEPANEL_REQUIRE_OFFSITE_BACKUP must be 0 or 1"))
	}
	if raw := os.Getenv("STEPANEL_UNSAFE_LAB"); raw != "" && raw != "0" && raw != "1" {
		problems = append(problems, errors.New("STEPANEL_UNSAFE_LAB must be 0 or 1"))
	}
	if bypasses := activeSafetyBypasses(); c.Production && len(bypasses) > 0 && os.Getenv("STEPANEL_UNSAFE_LAB") != "1" {
		problems = append(problems, fmt.Errorf("production refuses safety bypasses %s; remove them, or set STEPANEL_UNSAFE_LAB=1 (sudo ./install.sh --unsafe-lab) on a disposable lab host", strings.Join(bypasses, ", ")))
	}
	if raw := os.Getenv("STEPANEL_LAB_HTTP_COOKIES"); raw != "" && raw != "0" && raw != "1" {
		problems = append(problems, errors.New("STEPANEL_LAB_HTTP_COOKIES must be 0 or 1"))
	}
	if c.Production && os.Getenv("STEPANEL_LAB_HTTP_COOKIES") == "1" && os.Getenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE") != "1" {
		problems = append(problems, errors.New("STEPANEL_LAB_HTTP_COOKIES=1 is restricted to the isolated install smoke environment"))
	}
	cookiesSecure := secureCookieTransport(c)
	if os.Getenv("STEPANEL_LAB_HTTP_COOKIES") == "1" {
		cookiesSecure = false
	}
	if !cookiesSecure && !loopbackListenAddress(c.Listen) {
		problems = append(problems, errors.New("non-loopback listeners require HTTPS for secure session cookies; configure TLS or TLS termination"))
	}
	if raw := os.Getenv("STEPANEL_LAB_DIRECT_ROOT_BROKER"); raw != "" && raw != "0" && raw != "1" {
		problems = append(problems, errors.New("STEPANEL_LAB_DIRECT_ROOT_BROKER must be 0 or 1"))
	}
	if c.Production && os.Getenv("STEPANEL_LAB_DIRECT_ROOT_BROKER") == "1" && os.Getenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE") != "1" {
		problems = append(problems, errors.New("STEPANEL_LAB_DIRECT_ROOT_BROKER=1 is restricted to the isolated install smoke environment"))
	}
	for name := range map[string]struct{}{"STEPANEL_HSTS_INCLUDE_SUBDOMAINS": {}, "STEPANEL_HSTS_PRELOAD": {}} {
		if raw := os.Getenv(name); raw != "" && raw != "0" && raw != "1" {
			problems = append(problems, fmt.Errorf("%s must be 0 or 1", name))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("STEPANEL_OFFSITE_OBJECT_LOCK")); raw != "" && raw != "0" && raw != "1" {
		problems = append(problems, errors.New("STEPANEL_OFFSITE_OBJECT_LOCK must be 0 or 1"))
	}
	if c.OffsiteObjectLock && c.OffsiteTarget == "" {
		problems = append(problems, errors.New("STEPANEL_OFFSITE_OBJECT_LOCK=1 requires STEPANEL_OFFSITE_TARGET"))
	}
	if c.RequireOffsiteBackup && c.OffsiteTarget == "" {
		problems = append(problems, errors.New("STEPANEL_REQUIRE_OFFSITE_BACKUP=1 requires STEPANEL_OFFSITE_TARGET"))
	}
	if c.AuditCheckpointTarget != "" {
		if err := validateOffsiteTarget(c.AuditCheckpointTarget); err != nil {
			problems = append(problems, fmt.Errorf("STEPANEL_AUDIT_CHECKPOINT_TARGET: %w", err))
		}
		if !auditCheckpointKeyIDPattern.MatchString(c.AuditCheckpointKeyID) {
			problems = append(problems, errors.New("STEPANEL_AUDIT_CHECKPOINT_KEY_ID must be 1-64 alphanumeric, dot, underscore, or hyphen characters"))
		}
		if c.Production && os.Getenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY") == "" {
			problems = append(problems, errors.New("production audit checkpoint publication requires an independent STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY"))
		}
	}
	if c.AuditCheckpointKeyringDir != "" && (!filepath.IsAbs(c.AuditCheckpointKeyringDir) || strings.ContainsAny(c.AuditCheckpointKeyringDir, "\x00\r\n")) {
		problems = append(problems, errors.New("STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR must be an absolute path without control characters"))
	}
	if checkpointKey := os.Getenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY"); checkpointKey != "" {
		if len(checkpointKey) < 32 || strings.ContainsAny(checkpointKey, "\x00\r\n") {
			problems = append(problems, errors.New("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY must contain at least 32 bytes without NUL or newline"))
		}
		if checkpointKey == os.Getenv("STEPANEL_AUDIT_KEY") || checkpointKey == os.Getenv("STEPANEL_SESSION_SECRET") {
			problems = append(problems, errors.New("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY must be independent of audit and session keys"))
		}
	}
	if err := validateSSHServers(); err != nil {
		problems = append(problems, err)
	}
	switch environment := os.Getenv("STEPANEL_ENV"); environment {
	case "", "development", "lab", "test", "production":
	default:
		problems = append(problems, fmt.Errorf("STEPANEL_ENV %q is invalid; use development, lab, test, or production", environment))
	}
	switch c.InstallProfile {
	case "", "production":
	case "staging-only":
		if os.Getenv("STEPANEL_ENV") != "production" {
			problems = append(problems, errors.New("staging-only installs must retain STEPANEL_ENV=production security settings"))
		}
		if c.RequireOffsiteBackup || c.OffsiteTarget != "" {
			problems = append(problems, errors.New("staging-only profile cannot configure offsite backup readiness; select the production profile to enable it"))
		}
	default:
		problems = append(problems, errors.New("STEPANEL_INSTALL_PROFILE must be production or staging-only"))
	}
	if host, port, err := net.SplitHostPort(c.Listen); err != nil {
		problems = append(problems, fmt.Errorf("STEPANEL_LISTEN: %w", err))
	} else if value, err := strconv.Atoi(port); err != nil || value < 1 || value > 65535 {
		problems = append(problems, errors.New("STEPANEL_LISTEN must contain a port from 1 to 65535"))
	} else if strings.ContainsAny(host, "\r\n") {
		problems = append(problems, errors.New("STEPANEL_LISTEN contains invalid characters"))
	}

	validateIntegerEnvironment(&problems, "STEPANEL_MAX_UPLOAD_BYTES", 1, 20<<30)
	validateIntegerEnvironment(&problems, "STEPANEL_CPMOVE_MAX_UPLOAD_BYTES", 1, maxCPMoveUploadBytesSupported)
	validateIntegerEnvironment(&problems, "STEPANEL_MAX_ARCHIVE_ENTRIES", 1, 1_000_000)
	validateIntegerEnvironment(&problems, "STEPANEL_MAX_CONCURRENT_JOBS", 1, 32)
	validateIntegerEnvironment(&problems, "STEPANEL_MAX_PENDING_JOBS", 100, maxPendingJobsLimit)
	validateIntegerEnvironment(&problems, "STEPANEL_DEAD_LETTER_RETENTION_DAYS", 1, 3650)
	validateIntegerEnvironment(&problems, "STEPANEL_STAGE_RETENTION_HOURS", 1, 87_600)
	validateIntegerEnvironment(&problems, "STEPANEL_REHEARSAL_INTERVAL_HOURS", 0, 8760)
	validateIntegerEnvironment(&problems, "STEPANEL_GIT_RELEASE_RETENTION", 1, 100)
	validateIntegerEnvironment(&problems, "STEPANEL_GIT_RELEASE_MAX_AGE_HOURS", 1, 87_600)
	validateIntegerEnvironment(&problems, "STEPANEL_GIT_RELEASE_MAX_BYTES", 1, 1<<50)
	validateIntegerEnvironment(&problems, "STEPANEL_GIT_RELEASE_MAX_TREE_BYTES", 1, 1<<50)
	validateIntegerEnvironment(&problems, "STEPANEL_MIN_FREE_BYTES", 1, int64(^uint64(0)>>1))
	validateIntegerEnvironment(&problems, "STEPANEL_FTP_PASSIVE_MIN", 1024, 65534)
	validateIntegerEnvironment(&problems, "STEPANEL_FTP_PASSIVE_MAX", 1025, 65535)
	if c.MaxUpload < 1 || c.MaxUpload > 20<<30 || c.MaxEntries < 1 || c.MaxEntries > 1_000_000 || c.MaxConcurrentJobs < 1 || c.MaxConcurrentJobs > 32 || c.StageRetentionHours < 1 || c.StageRetentionHours > 87_600 || c.GitReleaseRetention < 1 || c.GitReleaseRetention > 100 || c.GitReleaseMaxAgeHours < 1 || c.GitReleaseMaxBytes < 1 || c.GitReleaseMaxTreeBytes < 1 || c.MinFreeBytes < 1 {
		problems = append(problems, errors.New("configured resource limits are outside their supported ranges"))
	}
	if c.CPMoveMaxUpload < 1 || c.CPMoveMaxUpload > maxCPMoveUploadBytesSupported {
		problems = append(problems, errors.New("STEPANEL_CPMOVE_MAX_UPLOAD_BYTES is outside its supported range"))
	}
	if c.FTPPassiveMax <= c.FTPPassiveMin {
		problems = append(problems, errors.New("STEPANEL_FTP_PASSIVE_MAX must be greater than STEPANEL_FTP_PASSIVE_MIN"))
	}

	paths := map[string]string{
		"STEPANEL_IMPORT_ROOT":   c.ImportRoot,
		"STEPANEL_BACKUP_ROOT":   c.BackupRoot,
		"STEPANEL_WEB_ROOT":      c.WebRoot,
		"STEPANEL_HOME_ROOT":     c.HomeRoot,
		"STEPANEL_MAIL_ROOT":     c.MailRoot,
		"STEPANEL_NVM_DIR":       c.NVMDir,
		"STEPANEL_PROXY_ROOT":    c.ProxyRoot,
		"STEPANEL_VHOST_ROOT":    c.VHostRoot,
		"STEPANEL_APP_ROOT":      c.AppRoot,
		"STEPANEL_MALWARE_ROOT":  c.MalwareRoot,
		"STEPANEL_AUDIT_LOG":     c.AuditLog,
		"STEPANEL_JOB_STATE":     c.JobState,
		"STEPANEL_SESSION_STATE": c.SessionState,
		"STEPANEL_RECOVERY_ROOT": c.RecoveryRoot,
	}
	for name, path := range paths {
		if strings.TrimSpace(path) == "" || strings.ContainsAny(path, "\x00\r\n") {
			problems = append(problems, fmt.Errorf("%s must be a non-empty filesystem path", name))
		} else if c.Production && !filepath.IsAbs(path) {
			problems = append(problems, fmt.Errorf("%s must be absolute in production", name))
		} else if c.Production && filepath.Clean(path) == string(os.PathSeparator) {
			problems = append(problems, fmt.Errorf("%s must not be the filesystem root", name))
		}
	}
	if c.DBDataDir != "" {
		if strings.ContainsAny(c.DBDataDir, "\x00\r\n") {
			problems = append(problems, errors.New("STEPANEL_DB_DATA_DIR contains invalid characters"))
		} else if c.Production && !filepath.IsAbs(c.DBDataDir) {
			problems = append(problems, errors.New("STEPANEL_DB_DATA_DIR must be absolute in production"))
		} else if c.Production && filepath.Clean(c.DBDataDir) == string(os.PathSeparator) {
			problems = append(problems, errors.New("STEPANEL_DB_DATA_DIR must not be the filesystem root"))
		}
	}
	if c.Production {
		for name, path := range map[string]string{
			"STEPANEL_IMPORT_ROOT":   c.ImportRoot,
			"STEPANEL_BACKUP_ROOT":   c.BackupRoot,
			"STEPANEL_WEB_ROOT":      c.WebRoot,
			"STEPANEL_MAIL_ROOT":     c.MailRoot,
			"STEPANEL_NVM_DIR":       c.NVMDir,
			"STEPANEL_PROXY_ROOT":    c.ProxyRoot,
			"STEPANEL_VHOST_ROOT":    c.VHostRoot,
			"STEPANEL_APP_ROOT":      c.AppRoot,
			"STEPANEL_MALWARE_ROOT":  c.MalwareRoot,
			"STEPANEL_RECOVERY_ROOT": c.RecoveryRoot,
		} {
			if err := validateProductionSandboxPath(name, path); err != nil {
				problems = append(problems, err)
			}
		}
	}
	statePaths := map[string]string{
		"STEPANEL_AUDIT_LOG":     c.AuditLog,
		"STEPANEL_JOB_STATE":     c.JobState,
		"STEPANEL_SESSION_STATE": c.SessionState,
	}
	seenStatePaths := make(map[string]string, len(statePaths))
	for name, path := range statePaths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		absolute = filepath.Clean(absolute)
		if previous, exists := seenStatePaths[absolute]; exists {
			problems = append(problems, fmt.Errorf("%s and %s must use different files", previous, name))
		} else {
			seenStatePaths[absolute] = name
		}
	}
	if c.Production {
		// The root helpers and the root broker are pinned to /var/www; any other
		// web root makes every privileged site and application operation fail.
		if filepath.Clean(c.WebRoot) != "/var/www" {
			problems = append(problems, errors.New("production requires STEPANEL_WEB_ROOT=/var/www to match the privileged helpers"))
		}
		// Account homes are pinned for the same reason (ADR-0007).
		if filepath.Clean(c.HomeRoot) != "/home" {
			problems = append(problems, errors.New("production requires STEPANEL_HOME_ROOT=/home to match the privileged helpers"))
		}
		if len(strings.TrimSpace(c.EnvironmentKey)) < 32 || strings.ContainsAny(c.EnvironmentKey, "\r\n") {
			problems = append(problems, errors.New("production requires STEPANEL_ENVIRONMENT_KEY of at least 32 characters without newlines"))
		} else if err := validateEncryptionKey(c.EnvironmentKey, "STEPANEL_ENVIRONMENT_KEY"); err != nil {
			problems = append(problems, err)
		}
		if len(strings.TrimSpace(c.BackupSigningKey)) < 32 || strings.ContainsAny(c.BackupSigningKey, "\r\n") {
			problems = append(problems, errors.New("production requires STEPANEL_BACKUP_SIGNING_KEY of at least 32 characters without newlines"))
		} else if err := validateEncryptionKey(c.BackupSigningKey, "STEPANEL_BACKUP_SIGNING_KEY"); err != nil {
			problems = append(problems, err)
		}
		if len(strings.TrimSpace(c.BackupEncryptionKey)) < 32 || strings.ContainsAny(c.BackupEncryptionKey, "\r\n") {
			problems = append(problems, errors.New("production requires STEPANEL_BACKUP_ENCRYPTION_KEY of at least 32 characters without newlines"))
		} else if err := validateEncryptionKey(c.BackupEncryptionKey, "STEPANEL_BACKUP_ENCRYPTION_KEY"); err != nil {
			problems = append(problems, err)
		}
		for i, key := range c.BackupPreviousEncryptionKeys {
			if len(key) < 32 {
				problems = append(problems, fmt.Errorf("STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS entry %d is shorter than 32 characters", i+1))
			} else if key == c.BackupEncryptionKey {
				problems = append(problems, fmt.Errorf("STEPANEL_BACKUP_ENCRYPTION_PREVIOUS_KEYS entry %d repeats the current STEPANEL_BACKUP_ENCRYPTION_KEY", i+1))
			}
		}
		if len(strings.TrimSpace(c.AccountKey)) > 0 {
			if len(strings.TrimSpace(c.AccountKey)) < 32 || strings.ContainsAny(c.AccountKey, "\r\n") {
				problems = append(problems, errors.New("production requires STEPANEL_ACCOUNT_KEY of at least 32 characters without newlines or left empty"))
			} else if err := validateEncryptionKey(c.AccountKey, "STEPANEL_ACCOUNT_KEY"); err != nil {
				problems = append(problems, err)
			}
		}
		problems = append(problems, previousKeyProblems("STEPANEL_ACCOUNT_PREVIOUS_KEYS", c.AccountPreviousKeys, "STEPANEL_ACCOUNT_KEY", c.AccountKey)...)
		problems = append(problems, previousKeyProblems("STEPANEL_ENVIRONMENT_PREVIOUS_KEYS", c.EnvironmentPreviousKeys, "STEPANEL_ENVIRONMENT_KEY", c.EnvironmentKey)...)
		if strings.TrimSpace(os.Getenv("STEPANEL_ADMIN_TOTP_SECRET")) == "" {
			problems = append(problems, errors.New("production requires STEPANEL_ADMIN_TOTP_SECRET for administrator MFA"))
		}
		if c.InstallProfile != "staging-only" && (!c.RequireOffsiteBackup || c.OffsiteTarget == "") {
			problems = append(problems, errors.New("production requires STEPANEL_REQUIRE_OFFSITE_BACKUP=1 and STEPANEL_OFFSITE_TARGET"))
		}
		if raw := os.Getenv("STEPANEL_TLS_TERMINATED"); raw != "" && raw != "0" && raw != "1" {
			problems = append(problems, errors.New("STEPANEL_TLS_TERMINATED must be 0 or 1"))
		}
		if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
			problems = append(problems, errors.New("production requires both STEPANEL_TLS_CERT_FILE and STEPANEL_TLS_KEY_FILE when TLS is enabled"))
		}
		if c.TLSCertFile != "" || c.TLSKeyFile != "" {
			for name, path := range map[string]string{"STEPANEL_TLS_CERT_FILE": c.TLSCertFile, "STEPANEL_TLS_KEY_FILE": c.TLSKeyFile} {
				if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
					problems = append(problems, fmt.Errorf("%s must be an absolute path in production", name))
				}
			}
		} else if !c.TLSAlreadyTerminated {
			if host, _, err := net.SplitHostPort(c.Listen); err == nil && host != "127.0.0.1" && host != "::1" && host != "localhost" {
				problems = append(problems, errors.New("production without application TLS must listen only on loopback"))
			}
		}
		for name, path := range map[string]string{"STEPANEL_APPCTL": c.AppCtl, "STEPANEL_PROXYCTL": c.ProxyCtl, "STEPANEL_SITECTL": c.SiteCtl, "STEPANEL_VHOSTCTL": c.VHostCtl, "STEPANEL_DBCTL": c.DBCtl, "STEPANEL_CERTBOT": c.Certbot, "STEPANEL_RUNNERCTL": c.RunnerCtl, "STEPANEL_GITCTL": c.GitCtl, "STEPANEL_TASKCTL": c.TaskCtl, "STEPANEL_SUDO": c.Sudo} {
			if path != "" && (!filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n")) {
				problems = append(problems, fmt.Errorf("%s must be an absolute executable path in production", name))
			} else if path != "" {
				if err := validateProductionExecutablePath(path); err != nil {
					problems = append(problems, fmt.Errorf("%s: %w", name, err))
				}
			}
		}
		for name, path := range map[string]string{"STEPANEL_WPRESS_EXTRACT": c.WPressExtract, "STEPANEL_WPCLI": c.WPCLI} {
			if path == "" || !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
				problems = append(problems, fmt.Errorf("%s must be an absolute executable path in production", name))
			} else if err := validateProductionExecutablePath(path); err != nil {
				problems = append(problems, fmt.Errorf("%s: %w", name, err))
			}
		}
		// stepanel-appctl runs this fixed wp-cli as each site's user; the
		// panel cannot choose the executable that root launches.
		if c.WPCLI != "" && filepath.Clean(c.WPCLI) != productionWPCLI {
			problems = append(problems, fmt.Errorf("STEPANEL_WPCLI must be %s in production; the root helper runs that path as the site user", productionWPCLI))
		}
	}
	if c.Production {
		key := strings.TrimSpace(os.Getenv("STEPANEL_AUDIT_KEY"))
		if key == "" {
			if data, err := os.ReadFile(audit.AuditKeyPath); err == nil {
				key = strings.TrimSpace(string(data))
			}
		}
		if len(key) < 32 {
			problems = append(problems, errors.New("production requires a dedicated STEPANEL_AUDIT_KEY of at least 32 characters"))
		}
		if strings.ContainsAny(os.Getenv("STEPANEL_AUDIT_KEY"), "\r\n") {
			problems = append(problems, errors.New("STEPANEL_AUDIT_KEY must not contain newlines"))
		}
		if key != "" && key == os.Getenv("STEPANEL_SESSION_SECRET") {
			problems = append(problems, errors.New("STEPANEL_AUDIT_KEY must differ from STEPANEL_SESSION_SECRET"))
		}
		problems = append(problems, previousKeyProblems("STEPANEL_AUDIT_PREVIOUS_KEYS", splitKeyList(os.Getenv("STEPANEL_AUDIT_PREVIOUS_KEYS")), "STEPANEL_AUDIT_KEY", key)...)
		// Filesystem quotas are advertised to customers, so they must be enforced.
		// If /var/www doesn't support quota enforcement, customers can't use their paid quota allocation.
		// (Can be skipped with STEPANEL_SKIP_QUOTA_CHECK=1 for testing lab environments)
		if os.Getenv("STEPANEL_SKIP_QUOTA_CHECK") != "1" {
			if err := validateWebRootFilesystemQuotas(c.WebRoot); err != nil {
				problems = append(problems, err)
			}
			// Hosting-account sites live in /home (ADR-0007); account quotas
			// are applied there with setquota -u by stepanel-userctl.
			if err := validateHomeRootFilesystemQuotas(c.HomeRoot); err != nil {
				problems = append(problems, err)
			}
		}
	}
	return errors.Join(problems...)
}

func validateCustomerSupportContact(supportURL, supportEmail string) error {
	if supportURL != "" {
		parsed, err := url.Parse(supportURL)
		if err != nil || len(supportURL) > 2048 || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || strings.ContainsAny(supportURL, "\x00\r\n") {
			return errors.New("STEPANEL_SUPPORT_URL must be an HTTPS URL no longer than 2048 bytes and without embedded credentials")
		}
	}
	if supportEmail != "" {
		parsed, err := mail.ParseAddress(supportEmail)
		if err != nil || len(supportEmail) > 254 || parsed.Address != supportEmail || strings.ContainsAny(supportEmail, "\x00\r\n") {
			return errors.New("STEPANEL_SUPPORT_EMAIL must be a single email address no longer than 254 bytes")
		}
	}
	return nil
}

func validPublicIPv4(value string) bool {
	ip := net.ParseIP(value)
	if ip == nil || strings.Contains(value, ":") || ip.To4() == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, raw := range nonPublicIPv4Prefixes {
		_, prefix, err := net.ParseCIDR(raw)
		if err == nil && prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// nonPublicIPv6Prefixes are global-unicast ranges that never carry public
// website traffic: documentation, discard-only, NAT64, Teredo, 6to4 and ORCHID.
var nonPublicIPv6Prefixes = []string{"2001:db8::/32", "100::/64", "64:ff9b::/96", "64:ff9b:1::/48", "2001::/32", "2002::/16", "2001:10::/28", "2001:20::/28"}

func validPublicIPv6(value string) bool {
	ip := net.ParseIP(value)
	if ip == nil || !strings.Contains(value, ":") || ip.To4() != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, raw := range nonPublicIPv6Prefixes {
		_, prefix, err := net.ParseCIDR(raw)
		if err == nil && prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// productionWPCLI is the wp-cli executable stepanel-appctl runs.
const productionWPCLI = "/usr/local/bin/wp"

// validateProductionSandboxPath keeps production configuration inside the
// paths writable by the shipped systemd units. The application service uses
// /var/lib/ste-panel, /var/www/sites, and /var/backups/stepanel; the root
// broker additionally owns /etc and the managed OpenLiteSpeed tree. A path
// outside these roots would pass ordinary path validation but fail only when
// the first operation reaches ProtectSystem=strict.
func validateProductionSandboxPath(name, path string) error {
	clean := filepath.Clean(path)
	allowed := []string{"/var/lib/ste-panel"}
	switch name {
	case "STEPANEL_BACKUP_ROOT":
		// Both are writable by the panel, worker, and broker units; the
		// container image and Kubernetes manifests use /var/lib/ste-panel.
		allowed = []string{"/var/backups/stepanel", "/var/lib/ste-panel"}
	case "STEPANEL_WEB_ROOT":
		allowed = []string{"/var/www"}
	case "STEPANEL_RECOVERY_ROOT":
		allowed = []string{"/var/www/sites"}
	case "STEPANEL_NVM_DIR":
		allowed = []string{"/opt/stepanel", "/var/lib/ste-panel"}
	case "STEPANEL_PROXY_ROOT", "STEPANEL_VHOST_ROOT":
		allowed = []string{"/etc", "/usr/local/lsws", "/var/lib/ste-panel"}
	}
	for _, root := range allowed {
		if clean == root || strings.HasPrefix(clean, root+string(os.PathSeparator)) {
			return nil
		}
	}
	return fmt.Errorf("%s=%s is outside the production systemd writable roots; use a path below %s", name, path, strings.Join(allowed, " or "))
}

// validateEncryptionKey checks if an encryption key looks like it was machine-generated
// rather than human-typed. This protects against weak keys derived from passwords.
// Machine-generated keys should have high entropy and random byte distribution.
func validateEncryptionKey(key string, name string) error {
	trimmed := strings.TrimSpace(key)

	// Check if key looks like it could be a human-typed password
	// by analyzing character distribution
	hasLower := false
	hasUpper := false
	hasDigit := false
	hasSpecial := false

	for _, r := range trimmed {
		if r >= 'a' && r <= 'z' {
			hasLower = true
		} else if r >= 'A' && r <= 'Z' {
			hasUpper = true
		} else if r >= '0' && r <= '9' {
			hasDigit = true
		} else if r < 128 {
			hasSpecial = true
		}
	}

	// Red flags for human-typed passwords:
	// 1. Only lowercase or only uppercase (very predictable)
	// 2. Only letters + numbers (no special characters - typical password pattern)
	if hasLower && !hasUpper && !hasDigit && !hasSpecial {
		return fmt.Errorf("%s appears to be pure lowercase text, not a machine-generated encryption key. "+
			"Generate with: openssl rand -hex 32", name)
	}

	if hasUpper && !hasLower && !hasDigit && !hasSpecial {
		return fmt.Errorf("%s appears to be pure uppercase text, not a machine-generated encryption key. "+
			"Generate with: openssl rand -hex 32", name)
	}

	// If it's ONLY letters (no digits, no special chars, no variety), it's likely a dictionary phrase
	if (hasLower || hasUpper) && !hasDigit && !hasSpecial {
		// This might be a passphrase, which has some entropy if it's long enough
		// Only flag if it looks like a common word
		lowerKey := strings.ToLower(trimmed)
		singleWords := []string{
			"password", "secret", "admin", "user", "test", "demo", "temp",
		}
		for _, word := range singleWords {
			if lowerKey == word || lowerKey == word+"123" || lowerKey == word+"456" {
				return fmt.Errorf("%s appears to be a common password; "+
					"must be machine-generated randomness. "+
					"Generate with: openssl rand -hex 32", name)
			}
		}
	}

	return nil
}

// validateWebRootFilesystemQuotas checks if the filesystem hosting the customer
// sites tree (STEPANEL_WEB_ROOT) is mounted with user quotas enabled. If quotas
// are advertised to customers, they must be enforceable, otherwise customers
// cannot use the disk quota allocation they are paying for.
func validateWebRootFilesystemQuotas(webRoot string) error {
	return validateUserQuotaFilesystem("STEPANEL_WEB_ROOT", "the sites tree", webRoot)
}

// validateHomeRootFilesystemQuotas applies the same rule to the filesystem
// holding hosting-account homes.
func validateHomeRootFilesystemQuotas(homeRoot string) error {
	return validateUserQuotaFilesystem("STEPANEL_HOME_ROOT", "hosting-account homes", homeRoot)
}

func validateUserQuotaFilesystem(setting, purpose, root string) error {
	if root == "" {
		return fmt.Errorf("%s is not configured; cannot validate filesystem quota support", setting)
	}
	webRootAbs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("cannot resolve %s to an absolute path: %w", setting, err)
	}
	mounts, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return fmt.Errorf("cannot read /proc/mounts to inspect the sites-tree filesystem: %w", err)
	}
	// Walk /proc/mounts and find the longest mountpoint prefix that
	// contains webRootAbs — that is the filesystem hosting the sites tree.
	// Then check its option list for usrquota / grpquota / prjquota.
	best := ""
	bestOptions := ""
	for _, line := range strings.Split(string(mounts), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		mountpoint := fields[1]
		if !(mountpoint == webRootAbs || strings.HasPrefix(webRootAbs, mountpoint+"/") || mountpoint == "/") {
			continue
		}
		if len(mountpoint) >= len(best) {
			best = mountpoint
			bestOptions = fields[3]
		}
	}
	if best == "" {
		return fmt.Errorf("could not identify a mountpoint hosting %s; cannot validate quota support", purpose)
	}
	// Customer limits are applied with setquota -u by stepanel-sitectl, so
	// group-only and project-only quota options are not sufficient. Accept the
	// filesystem-specific user-quota spellings supported by that helper.
	if !hasUserQuotaMountOption(bestOptions) {
		return fmt.Errorf("mount %s hosting %s does not have user quota options enabled (usrquota, uquota, or usrjquota); "+
			"plans cannot advertise per-customer disk quotas without filesystem enforcement. "+
			"Configure user quotas on the mount and enable with mount -o remount,usrquota %s or update fstab", best, purpose, best)
	}
	return nil
}

// hasUserQuotaMountOption reports the quota options that the site helper can
// actually enforce with setquota -u. Keep this stricter than a generic quota
// capability check: grpquota and prjquota alone do not provide per-user
// enforcement for customer sites.
func hasUserQuotaMountOption(options string) bool {
	for _, option := range strings.Split(options, ",") {
		if option == "usrquota" || option == "uquota" || option == "usrjquota" || strings.HasPrefix(option, "usrjquota=") {
			return true
		}
	}
	return false
}

// validateProductionExecutablePath protects the root-helper trust boundary.
// Optional integrations may be absent, so a missing path is allowed here and
// reported by the capability/doctor checks. If a configured path exists,
// however, it must be a root-owned executable regular file and must not be
// replaceable by the service account or another unprivileged user.
func validateProductionExecutablePath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot inspect executable: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		// Distribution-installed tools are sometimes symlinks (for example a
		// version-selected PHP or WP-CLI binary). Permit that only when every
		// link in the chain is root-owned and not writable by non-root users.
		for depth := 0; info.Mode()&os.ModeSymlink != 0; depth++ {
			if depth >= 8 {
				return errors.New("contains too many symlink levels")
			}
			if err := validateRootOwner(info); err != nil {
				return fmt.Errorf("symlink %w", err)
			}
			target, err := filepath.EvalSymlinks(path)
			if err != nil {
				return fmt.Errorf("cannot resolve symlink: %w", err)
			}
			path = target
			info, err = os.Lstat(path)
			if err != nil {
				return fmt.Errorf("cannot inspect symlink target: %w", err)
			}
		}
	}
	if !info.Mode().IsRegular() {
		return errors.New("must be a regular file")
	}
	if info.Mode().Perm()&0111 == 0 {
		return errors.New("must be executable")
	}
	return validateRootOwnedMode(info)
}

func validateRootOwnedMode(info os.FileInfo) error {
	if info.Mode().Perm()&022 != 0 {
		return errors.New("must not be group- or world-writable")
	}
	return validateRootOwner(info)
}

func validateRootOwner(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 {
		return errors.New("must be root-owned")
	}
	return nil
}

func validDBAdminURL(value string) bool {
	if value == "" || !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\x00\r\n\\?#") {
		return false
	}
	for _, segment := range strings.Split(strings.TrimPrefix(value, "/"), "/") {
		if segment == "" || segment == "." || segment == ".." {
			return false
		}
		for _, character := range segment {
			if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || (character >= '0' && character <= '9') || strings.ContainsRune("._~-", character)) {
				return false
			}
		}
	}
	return true
}

func validateIntegerEnvironment(problems *[]error, name string, minimum, maximum int64) {
	raw := os.Getenv(name)
	if raw == "" {
		return
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < minimum || value > maximum {
		*problems = append(*problems, fmt.Errorf("%s must be an integer from %d to %d", name, minimum, maximum))
	}
}

// safetyBypassVariables disable production invariants (quota enforcement,
// startup reconciliation, Secure cookies, the root broker boundary). They are
// valid only on disposable lab hosts that also set STEPANEL_UNSAFE_LAB=1.
var safetyBypassVariables = []string{
	"STEPANEL_SKIP_QUOTA_CHECK",
	"STEPANEL_SKIP_STARTUP_DB_RECONCILE",
	"STEPANEL_SKIP_STARTUP_HOST_RECONCILE",
	"STEPANEL_LAB_HTTP_COOKIES",
	"STEPANEL_LAB_DIRECT_ROOT_BROKER",
}

// activeSafetyBypasses lists the safety bypass variables set to 1.
func activeSafetyBypasses() []string {
	var active []string
	for _, name := range safetyBypassVariables {
		if os.Getenv(name) == "1" {
			active = append(active, name)
		}
	}
	return active
}

// backupDecryptionKeys returns every configured backup encryption key,
// current first, for decrypting backups written under any of them.
func (c Config) backupDecryptionKeys() []string {
	keys := make([]string, 0, 1+len(c.BackupPreviousEncryptionKeys))
	if c.BackupEncryptionKey != "" {
		keys = append(keys, c.BackupEncryptionKey)
	}
	return append(keys, c.BackupPreviousEncryptionKeys...)
}

// splitKeyList parses a comma-separated key list, ignoring blank entries.
// previousKeyProblems validates retired master keys kept for a rotation.
func previousKeyProblems(name string, previous []string, currentName, current string) []error {
	var problems []error
	if len(previous) > 0 && strings.TrimSpace(current) == "" {
		problems = append(problems, fmt.Errorf("%s requires %s: previous keys only open secrets while the current key re-seals them", name, currentName))
	}
	seen := map[string]bool{}
	for i, key := range previous {
		switch {
		case len(key) < 32:
			problems = append(problems, fmt.Errorf("%s entry %d is shorter than 32 characters", name, i+1))
		case key == current:
			problems = append(problems, fmt.Errorf("%s entry %d repeats the current %s", name, i+1, currentName))
		case seen[key]:
			problems = append(problems, fmt.Errorf("%s entry %d repeats an earlier entry", name, i+1))
		}
		seen[key] = true
	}
	return problems
}

func splitKeyList(value string) []string {
	var keys []string
	for _, key := range strings.Split(value, ",") {
		if key = strings.TrimSpace(key); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// backupVerificationKeys returns the backup signing key followed by every
// decryption key, the argument order the backup listing helpers expect.
func (c Config) backupVerificationKeys() []string {
	return append([]string{c.BackupSigningKey}, c.backupDecryptionKeys()...)
}
