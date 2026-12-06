package stepanel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateConfigRejectsCollidingStateFiles(t *testing.T) {
	cfg := LoadConfig()
	cfg.SessionState = cfg.JobState
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "must use different files") {
		t.Fatalf("expected state collision error, got %v", err)
	}
}

func TestCustomerSupportContactConfiguration(t *testing.T) {
	t.Setenv("STEPANEL_SUPPORT_URL", "https://hosting.example.net/help")
	t.Setenv("STEPANEL_SUPPORT_EMAIL", "support@hosting.example.net")
	cfg := LoadConfig()
	if cfg.SupportURL != "https://hosting.example.net/help" || cfg.SupportEmail != "support@hosting.example.net" {
		t.Fatalf("support contact was not loaded: url=%q email=%q", cfg.SupportURL, cfg.SupportEmail)
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("valid support contact rejected: %v", err)
	}

	for _, tc := range []struct {
		name, url, email, want string
	}{
		{name: "insecure URL", url: "http://hosting.example.net/help", want: "STEPANEL_SUPPORT_URL"},
		{name: "URL credentials", url: "https://operator:secret@hosting.example.net/help", want: "STEPANEL_SUPPORT_URL"},
		{name: "invalid email", email: "not an email address", want: "STEPANEL_SUPPORT_EMAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := LoadConfig()
			cfg.SupportURL, cfg.SupportEmail = tc.url, tc.email
			if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("invalid support contact accepted or unclear: %v", err)
			}
		})
	}
}

func TestPublicIPv4ConfigurationRejectsNonPublicAddresses(t *testing.T) {
	t.Setenv("STEPANEL_PUBLIC_IPV4", "8.8.8.8")
	cfg := LoadConfig()
	if cfg.PublicIPv4 != "8.8.8.8" {
		t.Fatalf("public IPv4 was not loaded: %q", cfg.PublicIPv4)
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("valid public IPv4 rejected: %v", err)
	}
	for _, value := range []string{"192.0.2.10", "203.0.113.10", "100.64.0.5", "10.0.0.1", "240.0.0.1", "255.255.255.255", "2001:db8::1", "::ffff:8.8.8.8", "not-an-ip"} {
		t.Run(value, func(t *testing.T) {
			cfg := LoadConfig()
			cfg.PublicIPv4 = value
			if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_PUBLIC_IPV4") {
				t.Fatalf("non-public address %q accepted or unclear: %v", value, err)
			}
		})
	}
}

func TestValidateConfigChecksOffsiteTransferDeadline(t *testing.T) {
	t.Setenv("STEPANEL_OFFSITE_TRANSFER_TIMEOUT", "bad-duration")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "STEPANEL_OFFSITE_TRANSFER_TIMEOUT") {
		t.Fatalf("expected invalid offsite transfer deadline error, got %v", err)
	}
	t.Setenv("STEPANEL_OFFSITE_TRANSFER_TIMEOUT", "12h")
	if err := ValidateConfig(LoadConfig()); err != nil {
		t.Fatalf("valid offsite transfer deadline rejected: %v", err)
	}
}

func TestValidateConfigChecksAuditCheckpointDestinationAndKeyID(t *testing.T) {
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_TARGET", "s3:audit-evidence/checkpoints")
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEY_ID", "release-2026-10")
	keyringDir := filepath.Join(t.TempDir(), "keys")
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR", keyringDir)
	cfg := LoadConfig()
	if cfg.AuditCheckpointKeyringDir != keyringDir {
		t.Fatalf("checkpoint keyring directory not loaded: %q", cfg.AuditCheckpointKeyringDir)
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("valid checkpoint configuration rejected: %v", err)
	}
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEY_ID", "bad key id")
	cfg = LoadConfig()
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_AUDIT_CHECKPOINT_KEY_ID") {
		t.Fatalf("invalid checkpoint key ID accepted: %v", err)
	}
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_TARGET", "-bad-target")
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEY_ID", "primary")
	cfg = LoadConfig()
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_AUDIT_CHECKPOINT_TARGET") {
		t.Fatalf("invalid checkpoint destination accepted: %v", err)
	}
}

func TestValidateConfigChecksCheckpointKeyIndependenceAndKeyringPath(t *testing.T) {
	auditKey := strings.Repeat("a", 64)
	t.Setenv("STEPANEL_AUDIT_KEY", auditKey)
	t.Setenv("STEPANEL_SESSION_SECRET", strings.Repeat("s", 64))
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", strings.Repeat("c", 64))
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR", filepath.Join(t.TempDir(), "keys"))
	if err := ValidateConfig(LoadConfig()); err != nil {
		t.Fatalf("independent checkpoint key rejected: %v", err)
	}
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", auditKey)
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "independent of audit and session keys") {
		t.Fatalf("checkpoint key reused audit key without rejection: %v", err)
	}
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", strings.Repeat("c", 64))
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR", "relative/keys")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "STEPANEL_AUDIT_CHECKPOINT_KEYRING_DIR") {
		t.Fatalf("relative checkpoint keyring path accepted: %v", err)
	}
}

func TestValidateConfigProductionRequiresDedicatedAuditCheckpointKey(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_AUDIT_KEY", strings.Repeat("a", 64))
	t.Setenv("STEPANEL_SESSION_SECRET", strings.Repeat("s", 64))
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_TARGET", "s3:audit-evidence/checkpoints")
	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", "")

	cfg := LoadConfig()
	cfg.Production = true
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "requires an independent STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY") {
		t.Fatalf("production checkpoint fallback was not rejected: %v", err)
	}

	t.Setenv("STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY", strings.Repeat("c", 64))
	if err := ValidateConfig(cfg); err != nil && strings.Contains(err.Error(), "requires an independent STEPANEL_AUDIT_CHECKPOINT_SIGNING_KEY") {
		t.Fatalf("dedicated production checkpoint key was rejected: %v", err)
	}
}

func TestValidateConfigRejectsNonRegularCredentialFile(t *testing.T) {
	cfg := LoadConfig()
	cfg.DBPasswordFile = t.TempDir()
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "readable regular credential file") {
		t.Fatalf("expected credential file error, got %v", err)
	}
}

func TestLoadConfigReadsCredentialFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db-password")
	if err := os.WriteFile(path, []byte("secret-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STEPANEL_DB_PASSWORD_FILE", path)
	if got := LoadConfig().DBPassword; got != "secret-value" {
		t.Fatalf("DBPassword = %q", got)
	}
}

func TestValidateConfigRejectsMalformedSafetyLimit(t *testing.T) {
	t.Setenv("STEPANEL_MAX_CONCURRENT_JOBS", "many")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "STEPANEL_MAX_CONCURRENT_JOBS") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestCPMoveUploadLimitIsIndependentAndCappedAt40GiB(t *testing.T) {
	t.Setenv("STEPANEL_MAX_UPLOAD_BYTES", "21474836480")
	t.Setenv("STEPANEL_CPMOVE_MAX_UPLOAD_BYTES", "42949672960")
	cfg := LoadConfig()
	if cfg.MaxUpload != 20<<30 || cfg.CPMoveMaxUpload != 40<<30 {
		t.Fatalf("upload limits = ordinary %d cpmove %d", cfg.MaxUpload, cfg.CPMoveMaxUpload)
	}
	t.Setenv("STEPANEL_CPMOVE_MAX_UPLOAD_BYTES", "42949672961")
	cfg = LoadConfig()
	if cfg.CPMoveMaxUpload != 40<<30 {
		t.Fatalf("invalid cPanel limit should retain safe default, got %d", cfg.CPMoveMaxUpload)
	}
}

func TestValidateConfigRequiresAbsoluteDatabaseDataDirInProduction(t *testing.T) {
	cfg := LoadConfig()
	cfg.Production = true
	cfg.DBDataDir = "var/lib/mysql"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_DB_DATA_DIR must be absolute") {
		t.Fatalf("relative database data directory error = %v", err)
	}
}

func TestValidateConfigAcceptsOpenLiteSpeed(t *testing.T) {
	cfg := LoadConfig()
	cfg.WebServer = "openlitespeed"
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("OpenLiteSpeed config rejected: %v", err)
	}
}

func TestValidateConfigAcceptsCaddy(t *testing.T) {
	cfg := LoadConfig()
	cfg.WebServer = "caddy"
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("Caddy config rejected: %v", err)
	}
}

func TestLoadConfigDefaultsToCaddy(t *testing.T) {
	t.Setenv("STEPANEL_WEBSERVER", "")
	if got := LoadConfig().WebServer; got != "caddy" {
		t.Fatalf("WebServer = %q, want caddy", got)
	}
}

func TestLoadConfigDefaultsToLoopbackListener(t *testing.T) {
	t.Setenv("STEPANEL_LISTEN", "")
	if got := LoadConfig().Listen; got != "127.0.0.1:8080" {
		t.Fatalf("default listener = %q, want loopback", got)
	}
}

func TestLoopbackListenAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8080", "[::1]:8080", "localhost:8080"} {
		if !loopbackListenAddress(address) {
			t.Errorf("%q was not recognized as loopback", address)
		}
	}
	for _, address := range []string{":8080", "0.0.0.0:8080", "[::]:8080", "10.0.0.5:8080"} {
		if loopbackListenAddress(address) {
			t.Errorf("%q was incorrectly recognized as loopback", address)
		}
	}
}

func TestSecureCookieTransport(t *testing.T) {
	for name, cfg := range map[string]Config{
		"production":         {Production: true},
		"tls terminated":     {TLSAlreadyTerminated: true},
		"direct certificate": {TLSCertFile: "/etc/stepanel/tls.crt"},
		"direct key":         {TLSKeyFile: "/etc/stepanel/tls.key"},
		"plain development":  {},
	} {
		want := name != "plain development"
		if got := secureCookieTransport(cfg); got != want {
			t.Errorf("secureCookieTransport(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestValidateConfigRequiresSecureCookiesOffLoopback(t *testing.T) {
	t.Setenv("STEPANEL_LISTEN", "0.0.0.0:8080")
	t.Setenv("STEPANEL_TLS_TERMINATED", "0")
	t.Setenv("STEPANEL_TLS_CERT_FILE", "")
	t.Setenv("STEPANEL_TLS_KEY_FILE", "")
	t.Setenv("STEPANEL_LAB_HTTP_COOKIES", "0")
	cfg := LoadConfig()
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "non-loopback listeners require HTTPS") {
		t.Fatalf("expected insecure non-loopback listener rejection, got %v", err)
	}

	t.Setenv("STEPANEL_TLS_TERMINATED", "1")
	cfg = LoadConfig()
	if err := ValidateConfig(cfg); err != nil && strings.Contains(err.Error(), "non-loopback listeners require HTTPS") {
		t.Fatalf("TLS-terminated listener rejected for cookie policy: %v", err)
	}
}

func TestHSTSOptionsAreValidatedAndConfigurable(t *testing.T) {
	t.Setenv("STEPANEL_HSTS_INCLUDE_SUBDOMAINS", "0")
	t.Setenv("STEPANEL_HSTS_PRELOAD", "1")
	cfg := LoadConfig()
	if cfg.HSTSIncludeSubdomains || !cfg.HSTSPreload {
		t.Fatalf("HSTS options = (%v, %v), want (false, true)", cfg.HSTSIncludeSubdomains, cfg.HSTSPreload)
	}
	t.Setenv("STEPANEL_HSTS_PRELOAD", "maybe")
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_HSTS_PRELOAD") {
		t.Fatalf("invalid HSTS option was accepted: %v", err)
	}
}

func TestValidateConfigRejectsUnknownWebServer(t *testing.T) {
	cfg := LoadConfig()
	cfg.WebServer = "nginx"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_WEBSERVER") {
		t.Fatalf("expected webserver validation error, got %v", err)
	}
}

func TestValidateConfigRequiresDedicatedProductionAuditKey(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "s3:stepanel-test")
	t.Setenv("STEPANEL_SESSION_SECRET", "12345678901234567890123456789012")
	t.Setenv("STEPANEL_AUDIT_KEY", "12345678901234567890123456789012")
	cfg := LoadConfig()
	cfg.ImportRoot = "/var/lib/ste-panel/imports"
	cfg.BackupRoot = "/var/backups/stepanel"
	cfg.WebRoot = "/var/www"
	cfg.HomeRoot = "/home"
	cfg.AuditLog = "/var/lib/ste-panel/audit.jsonl"
	cfg.JobState = "/var/lib/ste-panel/jobs.json"
	cfg.RecoveryRoot = "/var/www/sites/.stepanel-recovery"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("validation error = %v", err)
	}
}

func TestValidateConfigRequiresLoopbackOrTLSInProduction(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "s3:stepanel-test")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_ENVIRONMENT_KEY", "environment-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_SIGNING_KEY", "backup-signing-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_ENCRYPTION_KEY", "backup-encryption-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	cfg := LoadConfig()
	cfg.Listen = ":8080"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected production listener validation error, got %v", err)
	}
}

func TestValidateConfigAcceptsProductionTLSPaths(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_SKIP_QUOTA_CHECK", "1")
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "s3:stepanel-test")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_ENVIRONMENT_KEY", "environment-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_SIGNING_KEY", "backup-signing-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_ENCRYPTION_KEY", "backup-encryption-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	cfg := LoadConfig()
	cfg.TLSCertFile = "/etc/stepanel/cert.pem"
	cfg.TLSKeyFile = "/etc/stepanel/key.pem"
	cfg.ImportRoot = "/var/lib/ste-panel/imports"
	cfg.BackupRoot = "/var/backups/stepanel"
	cfg.WebRoot = "/var/www"
	cfg.HomeRoot = "/home"
	cfg.MailRoot = "/var/lib/ste-panel/mail"
	cfg.NVMDir = "/var/lib/ste-panel/nvm"
	cfg.ProxyRoot = "/var/lib/ste-panel/proxy"
	cfg.VHostRoot = "/var/lib/ste-panel/vhosts"
	cfg.AppRoot = "/var/lib/ste-panel/apps"
	cfg.MalwareRoot = "/var/lib/ste-panel/quarantine"
	cfg.AuditLog = "/var/lib/ste-panel/audit.jsonl"
	cfg.JobState = "/var/lib/ste-panel/jobs.json"
	cfg.SessionState = "/var/lib/ste-panel/sessions.json"
	cfg.RecoveryRoot = "/var/www/sites/.stepanel-recovery"
	cfg.WPressExtract = "/usr/local/bin/wpress-extract"
	cfg.WPCLI = "/usr/local/bin/wp"
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("TLS production config rejected: %v", err)
	}
}

func TestValidateConfigAcceptsTrustedTLSTermination(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_SKIP_QUOTA_CHECK", "1")
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "s3:stepanel-test")
	t.Setenv("STEPANEL_TLS_TERMINATED", "1")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_ENVIRONMENT_KEY", "environment-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_SIGNING_KEY", "backup-signing-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_ENCRYPTION_KEY", "backup-encryption-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	cfg := LoadConfig()
	cfg.Listen = ":8080"
	cfg.ImportRoot = "/var/lib/ste-panel/imports"
	cfg.BackupRoot = "/var/backups/stepanel"
	cfg.WebRoot = "/var/www"
	cfg.HomeRoot = "/home"
	cfg.MailRoot = "/var/lib/ste-panel/mail"
	cfg.NVMDir = "/var/lib/ste-panel/nvm"
	cfg.ProxyRoot = "/var/lib/ste-panel/proxy"
	cfg.VHostRoot = "/var/lib/ste-panel/vhosts"
	cfg.AppRoot = "/var/lib/ste-panel/apps"
	cfg.MalwareRoot = "/var/lib/ste-panel/quarantine"
	cfg.AuditLog = "/var/lib/ste-panel/audit.jsonl"
	cfg.JobState = "/var/lib/ste-panel/jobs.json"
	cfg.SessionState = "/var/lib/ste-panel/sessions.json"
	cfg.RecoveryRoot = "/var/www/sites/.stepanel-recovery"
	cfg.WPressExtract = "/usr/local/bin/wpress-extract"
	cfg.WPCLI = "/usr/local/bin/wp"
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("trusted proxy TLS config rejected: %v", err)
	}
}

func TestValidateConfigRejectsPathsOutsideSystemdWritableRoots(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_SKIP_QUOTA_CHECK", "1")
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	cfg := LoadConfig()
	cfg.Production = true
	cfg.BackupRoot = "/srv/stepanel-backups"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_BACKUP_ROOT") || !strings.Contains(err.Error(), "systemd writable roots") {
		t.Fatalf("outside backup root error = %v", err)
	}
	cfg.BackupRoot = "/var/backups/stepanel"
	cfg.ImportRoot = "/srv/stepanel-imports"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_IMPORT_ROOT") || !strings.Contains(err.Error(), "systemd writable roots") {
		t.Fatalf("outside import root error = %v", err)
	}
}

func TestValidateConfigRejectsInvalidTLSTerminationFlag(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_TLS_TERMINATED", "yes")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "STEPANEL_TLS_TERMINATED") {
		t.Fatalf("expected TLS termination validation error, got %v", err)
	}
}

func TestValidateConfigRestrictsLabHTTPCookies(t *testing.T) {
	t.Setenv("STEPANEL_LAB_HTTP_COOKIES", "1")
	t.Setenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE", "0")
	cfg := LoadConfig()
	cfg.Production = true
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_LAB_HTTP_COOKIES=1") {
		t.Fatalf("expected lab HTTP cookie restriction, got %v", err)
	}
}

func TestValidateConfigRestrictsLabDirectRootBroker(t *testing.T) {
	t.Setenv("STEPANEL_LAB_DIRECT_ROOT_BROKER", "1")
	t.Setenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE", "0")
	cfg := LoadConfig()
	cfg.Production = true
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_LAB_DIRECT_ROOT_BROKER=1") {
		t.Fatalf("expected direct root broker restriction, got %v", err)
	}
}

func TestValidateConfigRequiresOffsiteBackupTarget(t *testing.T) {
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "STEPANEL_OFFSITE_TARGET") {
		t.Fatalf("expected offsite target validation error, got %v", err)
	}
}

func TestValidateConfigProductionRequiresMFAAndOffsitePolicy(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	if err := ValidateConfig(LoadConfig()); err == nil || !strings.Contains(err.Error(), "administrator MFA") || !strings.Contains(err.Error(), "STEPANEL_REQUIRE_OFFSITE_BACKUP") {
		t.Fatalf("expected production MFA and offsite policy errors, got %v", err)
	}
}

func TestValidateConfigStagingOnlyDefersOffsiteRequirementButKeepsProductionMode(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_INSTALL_PROFILE", "staging-only")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "0")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "")
	cfg := LoadConfig()
	if !cfg.Production || cfg.InstallProfile != "staging-only" {
		t.Fatalf("staging profile weakened production runtime mode: production=%v profile=%q", cfg.Production, cfg.InstallProfile)
	}
	err := ValidateConfig(cfg)
	if err != nil && strings.Contains(err.Error(), "STEPANEL_REQUIRE_OFFSITE_BACKUP=1") {
		t.Fatalf("staging profile still requires offsite storage: %v", err)
	}
}

func TestValidateConfigAcceptsPostgreSQLAndAdminPath(t *testing.T) {
	t.Setenv("STEPANEL_DB_ENGINE", "postgresql")
	t.Setenv("STEPANEL_DB_VERSION", "16")
	t.Setenv("STEPANEL_DB_ADMIN_URL", "/database/postgres")
	cfg := LoadConfig()
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("PostgreSQL config rejected: %v", err)
	}
	if cfg.DBAdminURL != "/database/postgres" {
		t.Fatalf("DBAdminURL = %q", cfg.DBAdminURL)
	}
}

func TestValidateConfigRejectsUnsafeDatabaseAdminPath(t *testing.T) {
	for _, unsafe := range []string{"https://admin.example.test", "//admin.example.test", "/db/../admin", "/db?next=//evil.test", "/db\\admin", "/db//admin"} {
		cfg := LoadConfig()
		cfg.DBAdminURL = unsafe
		if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_DB_ADMIN_URL") {
			t.Fatalf("expected database admin URL validation error for %q, got %v", unsafe, err)
		}
	}
}

func TestValidateProductionExecutablePathAllowsMissingOptionalIntegration(t *testing.T) {
	if err := validateProductionExecutablePath(filepath.Join(t.TempDir(), "not-installed")); err != nil {
		t.Fatalf("missing optional integration rejected: %v", err)
	}
}

func TestValidateProductionExecutablePathRejectsSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "directory-target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := validateProductionExecutablePath(link); err == nil {
		t.Fatal("unsafe symlink target was accepted")
	}
}

func TestValidateProductionExecutablePathRejectsWritableHelper(t *testing.T) {
	path := filepath.Join(t.TempDir(), "helper")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0775); err != nil {
		t.Fatal(err)
	}
	if err := validateProductionExecutablePath(path); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("expected writable helper rejection, got %v", err)
	}
}

func TestHasUserQuotaMountOptionMatchesHelperSupport(t *testing.T) {
	for _, options := range []string{"rw,usrquota", "rw,uquota", "rw,usrjquota", "rw,usrjquota=aquota.user"} {
		if !hasUserQuotaMountOption(options) {
			t.Errorf("hasUserQuotaMountOption(%q) = false, want true", options)
		}
	}
	for _, options := range []string{"rw,grpquota", "rw,prjquota", "rw,user_xattr", "rw,notusrquota"} {
		if hasUserQuotaMountOption(options) {
			t.Errorf("hasUserQuotaMountOption(%q) = true, want false", options)
		}
	}
}

func TestValidateConfigProductionRequiresFilesystemQuotaSupport(t *testing.T) {
	// This test documents the requirement: production deployments must have
	// filesystem quota support on the mount hosting STEPANEL_WEB_ROOT.
	// If quotas are advertised to customers, they must be enforceable.
	// The validation is skipped with STEPANEL_SKIP_QUOTA_CHECK=1 for test environments.
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_ADMIN_TOTP_SECRET", "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	t.Setenv("STEPANEL_REQUIRE_OFFSITE_BACKUP", "1")
	t.Setenv("STEPANEL_OFFSITE_TARGET", "s3:stepanel-test")
	t.Setenv("STEPANEL_AUDIT_KEY", "audit-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_ENVIRONMENT_KEY", "environment-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_SIGNING_KEY", "backup-signing-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_BACKUP_ENCRYPTION_KEY", "backup-encryption-key-that-is-long-enough-123456")
	t.Setenv("STEPANEL_SESSION_SECRET", "session-key-that-is-long-enough-123456")
	cfg := LoadConfig()
	cfg.TLSCertFile = "/etc/stepanel/cert.pem"
	cfg.TLSKeyFile = "/etc/stepanel/key.pem"
	cfg.ImportRoot = "/var/lib/ste-panel/imports"
	cfg.BackupRoot = "/var/backups/stepanel"
	cfg.WebRoot = "/var/www"
	cfg.HomeRoot = "/home"
	cfg.MailRoot = "/var/lib/ste-panel/mail"
	cfg.NVMDir = "/var/lib/ste-panel/nvm"
	cfg.ProxyRoot = "/var/lib/ste-panel/proxy"
	cfg.VHostRoot = "/var/lib/ste-panel/vhosts"
	cfg.AppRoot = "/var/lib/ste-panel/apps"
	cfg.MalwareRoot = "/var/lib/ste-panel/quarantine"
	cfg.AuditLog = "/var/lib/ste-panel/audit.jsonl"
	cfg.JobState = "/var/lib/ste-panel/jobs.json"
	cfg.SessionState = "/var/lib/ste-panel/sessions.json"
	cfg.RecoveryRoot = "/var/www/sites/.stepanel-recovery"
	cfg.WPressExtract = "/usr/local/bin/wpress-extract"
	cfg.WPCLI = "/usr/local/bin/wp"

	// In a real production environment with quotas enabled, this validation passes.
	// In test/lab environments, use STEPANEL_SKIP_QUOTA_CHECK=1 to skip the check.
	// When the check runs and quotas are not available, it produces a clear error:
	// "mount / hosting the sites tree does not have quota options enabled..."

	// Verify that when skip is not set, the validation rejects configs without quota support.
	// (This would fail in our test environment since /var/www uses the root mount without quotas)
	err := ValidateConfig(cfg)
	if err == nil {
		t.Fatalf("expected filesystem quota validation error for production without quota support")
	}
	if !strings.Contains(err.Error(), "quota") {
		t.Fatalf("expected quota-related error, got: %v", err)
	}

	// Verify that the skip flag allows production configs to bypass the check
	t.Setenv("STEPANEL_SKIP_QUOTA_CHECK", "1")
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("production config with STEPANEL_SKIP_QUOTA_CHECK=1 rejected: %v", err)
	}
}

func TestValidateConfigProductionRequiresHelperWebRoot(t *testing.T) {
	t.Setenv("STEPANEL_ENV", "production")
	t.Setenv("STEPANEL_SKIP_QUOTA_CHECK", "1")
	t.Setenv("STEPANEL_UNSAFE_LAB", "1")
	cfg := LoadConfig()
	cfg.WebRoot = "/srv/www"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_WEB_ROOT=/var/www") {
		t.Fatalf("production config with non-helper web root error = %v", err)
	}
	cfg.WebRoot = "/var/www/"
	if err := ValidateConfig(cfg); err != nil && strings.Contains(err.Error(), "STEPANEL_WEB_ROOT=/var/www") {
		t.Fatalf("production config rejected the helper web root: %v", err)
	}
}

func TestValidateConfigProductionRefusesSafetyBypassWithoutUnsafeLab(t *testing.T) {
	for _, name := range safetyBypassVariables {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "1")
			t.Setenv("STEPANEL_UNSAFE_LAB", "")
			cfg := LoadConfig()
			cfg.Production = true
			if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "production refuses safety bypasses "+name) {
				t.Fatalf("ValidateConfig with %s=1 and no STEPANEL_UNSAFE_LAB = %v; want refusal", name, err)
			}
			t.Setenv("STEPANEL_UNSAFE_LAB", "1")
			if err := ValidateConfig(cfg); err != nil && strings.Contains(err.Error(), "production refuses safety bypasses") {
				t.Fatalf("explicit STEPANEL_UNSAFE_LAB=1 still refused: %v", err)
			}
		})
	}
}

func TestSafetyBypassReadinessIsCritical(t *testing.T) {
	for _, name := range safetyBypassVariables {
		t.Setenv(name, "")
	}
	if check := checkSafetyBypassReadiness(); check.Status != "pass" {
		t.Fatalf("readiness without bypasses = %#v; want pass", check)
	}
	t.Setenv("STEPANEL_SKIP_STARTUP_HOST_RECONCILE", "1")
	check := checkSafetyBypassReadiness()
	if check.Status != "fail" || check.Severity != "critical" || !strings.Contains(check.Message, "STEPANEL_SKIP_STARTUP_HOST_RECONCILE") {
		t.Fatalf("readiness with bypass = %#v; want critical failure naming it", check)
	}
}

func TestValidateConfigProductionRequiresFixedWPCLI(t *testing.T) {
	cfg := LoadConfig()
	cfg.Production = true
	cfg.WPCLI = "/opt/wp-cli/wp"
	if err := ValidateConfig(cfg); err == nil || !strings.Contains(err.Error(), "STEPANEL_WPCLI must be /usr/local/bin/wp") {
		t.Fatalf("ValidateConfig error = %v, want fixed wp-cli path requirement", err)
	}
	cfg.WPCLI = "/usr/local/bin/wp"
	if err := ValidateConfig(cfg); err != nil && strings.Contains(err.Error(), "STEPANEL_WPCLI must be") {
		t.Fatalf("ValidateConfig rejected the fixed wp-cli path: %v", err)
	}
}

// The container image and Kubernetes manifests keep backups under
// /var/lib/ste-panel, which every production unit can write.
func TestValidateProductionSandboxPathAllowsContainerBackupRoot(t *testing.T) {
	for _, path := range []string{"/var/backups/stepanel", "/var/lib/ste-panel/backups"} {
		if err := validateProductionSandboxPath("STEPANEL_BACKUP_ROOT", path); err != nil {
			t.Errorf("backup root %s rejected: %v", path, err)
		}
	}
	if err := validateProductionSandboxPath("STEPANEL_BACKUP_ROOT", "/srv/backups"); err == nil {
		t.Error("backup root outside the writable roots was accepted")
	}
}
