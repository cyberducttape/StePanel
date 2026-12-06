package stepanel

import (
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

type DatabaseAdmin struct {
	Engine             string `json:"engine"`
	Version            string `json:"version"`
	Host               string `json:"host"`
	Service            string `json:"service"`
	Status             string `json:"status"`
	Client             string `json:"client"`
	AdminProduct       string `json:"admin_product"`
	AdminURL           string `json:"admin_url"`
	AdminDetail        string `json:"admin_detail"`
	AdminInstalled     bool   `json:"admin_installed"`
	AdminReady         bool   `json:"admin_ready"`
	ClientReady        bool   `json:"client_ready"`
	Local              bool   `json:"local"`
	ConfigurationReady bool   `json:"configuration_ready"`
	OperationalReady   bool   `json:"operational_ready"`
	ReadinessState     string `json:"readiness_state"`
	ReadinessDetail    string `json:"readiness_detail"`
	LifecycleReady     bool   `json:"lifecycle_ready"`
	LogicalBackup      bool   `json:"logical_backup"`
	PITRConfigured     bool   `json:"pitr_configured"`
}

func (a *App) database(w http.ResponseWriter, r *http.Request) {
	// This endpoint is an explicit readiness refresh. Dashboard rendering only
	// consumes the last-known diagnostic snapshot and never runs a database
	// health query on every page request.
	_, _ = a.cachedDatabaseDiagnosticsContext(r.Context(), 30*time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"database": a.DatabaseAdmin()})
}

func (a *App) DatabaseAdmin() DatabaseAdmin {
	cfg := a.Config
	engine := cfg.DBEngine
	if engine == "" {
		engine = "mysql"
	}
	product, url, paths := "phpMyAdmin", "/phpmyadmin", []string{"/usr/share/phpmyadmin", "/usr/share/phpMyAdmin"}
	service, client := "mysql", "mysql"
	if engine == "postgresql" {
		product, url, paths = "phpPgAdmin", "/phppgadmin", []string{"/usr/share/phppgadmin", "/usr/share/phpPgAdmin"}
		service, client = "postgresql", "psql"
	} else if engine == "mariadb" {
		service = "mariadb"
	}
	if engine != "postgresql" {
		if _, err := exec.LookPath("mariadb"); err == nil {
			client = "mariadb"
		}
	}
	if cfg.DBAdminURL != "" {
		url = cfg.DBAdminURL
	}
	serviceStatus := ServiceStatus()
	status := serviceStatus[service]
	if status == "" && engine == "mysql" {
		status = serviceStatus["mariadb"]
	}
	if status == "" {
		status = "missing"
	}
	adminInstalled := false
	for _, path := range paths {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			adminInstalled = true
			break
		}
	}
	adminReady := adminInstalled && ((cfg.WebServer == "apache" && apacheDBAdminConfigured()) || (cfg.WebServer == "caddy" && caddyDBAdminConfigured(url, paths)))
	adminDetail := "Install with STEPANEL_INSTALL_DB_ADMIN=1."
	if adminInstalled && !adminReady {
		adminDetail = "The package is installed, but no protected route was detected for the selected webserver. Ask your hosting provider to configure it."
	} else if adminReady {
		adminDetail = "Available through the panel administrator sign-in and database's own authentication."
	}
	_, clientErr := exec.LookPath(client)
	local := cfg.DBHost == "" || cfg.DBHost == "localhost" || cfg.DBHost == "127.0.0.1"
	admin := DatabaseAdmin{Engine: engine, Version: cfg.DBVersion, Host: databaseHost(cfg), Service: service, Status: status, Client: client, AdminProduct: product, AdminURL: url, AdminDetail: adminDetail, AdminInstalled: adminInstalled, AdminReady: adminReady, ClientReady: clientErr == nil, Local: local}
	diagnostics, known := a.databaseDiagnosticsSnapshot()
	setDatabaseReadiness(&admin, cfg, diagnostics, known)
	return admin
}

func caddyDBAdminConfigured(url string, roots []string) bool {
	if url == "" || !strings.HasPrefix(url, "/") || strings.Contains(url, "..") {
		return false
	}
	const configPath = "/etc/caddy/stepanel.d/panel.caddy"
	info, err := os.Lstat(configPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	b, err := os.ReadFile(configPath)
	if err != nil {
		return false
	}
	return caddyDBAdminConfigText(string(b), url, roots)
}

// caddyDBAdminConfigText reports whether a panel site block carries the
// protected database-admin route install.sh writes: the exact URL matcher,
// the address allowlist, the panel administrator check, and the package
// directory served under the URL. TestCaddyDBAdminDetectorMatchesInstaller
// keeps it in step with the generator.
func caddyDBAdminConfigText(config, url string, roots []string) bool {
	for _, want := range []string{
		"path " + url + " " + url + "/*",
		"remote_ip ",
		"forward_auth 127.0.0.1:8090",
		"uri /database-admin-authorize",
		"uri strip_prefix " + url,
		"php_fastcgi unix/",
	} {
		if !strings.Contains(config, want) {
			return false
		}
	}
	for _, root := range roots {
		if strings.Contains(config, "root * "+root+"\n") {
			return true
		}
	}
	return false
}

func (a *App) databaseDiagnosticsSnapshot() (DatabaseDiagnostics, bool) {
	a.databaseDiagnosticsMu.Lock()
	defer a.databaseDiagnosticsMu.Unlock()
	if a.databaseDiagnosticsCache.Collected.IsZero() {
		return DatabaseDiagnostics{}, false
	}
	return a.databaseDiagnosticsCache, true
}

func setDatabaseReadiness(admin *DatabaseAdmin, cfg Config, diagnostics DatabaseDiagnostics, diagnosticsKnown bool) {
	admin.ConfigurationReady = admin.Local && strings.TrimSpace(cfg.DBCtl) != ""
	admin.ReadinessState = "checking"
	admin.ReadinessDetail = "Checking the database helper, service, and managed credentials. Database changes stay disabled until the check succeeds."
	if !admin.Local {
		admin.ReadinessState = "remote_unsupported"
		admin.ReadinessDetail = "StePanel-managed database lifecycle actions require a local database service. Ask your hosting provider to configure supported remote database access."
		return
	}
	if strings.TrimSpace(cfg.DBCtl) == "" {
		admin.ConfigurationReady = false
		admin.ReadinessState = "not_configured"
		admin.ReadinessDetail = "The restricted database helper is not configured. Ask your hosting provider to complete database setup."
		return
	}
	info, err := os.Stat(cfg.DBCtl)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		admin.ReadinessState = "helper_unavailable"
		admin.ReadinessDetail = "The configured restricted database helper is missing or cannot be executed. Ask your hosting provider to repair the database helper installation."
		return
	}
	if !diagnosticsKnown {
		return
	}
	if diagnostics.Available && !diagnostics.Stale {
		admin.OperationalReady = true
		admin.ReadinessState = "ready"
		admin.ReadinessDetail = "The database service, restricted helper, and managed authentication check are operational."
		admin.LifecycleReady = true
		admin.LogicalBackup = true
		return
	}
	switch diagnostics.FailureCode {
	case "authentication":
		admin.ReadinessState = "authentication_failed"
		admin.ReadinessDetail = "The database rejected the helper's managed credentials. Ask your hosting provider to repair database authentication; database changes are disabled."
	case "helper_unavailable":
		admin.ReadinessState = "helper_unavailable"
		admin.ReadinessDetail = "The restricted database helper or database client is unavailable. Ask your hosting provider to repair the database installation."
	case "connection_refused", "socket_unavailable":
		admin.ReadinessState = "service_stopped"
		admin.ReadinessDetail = "The database service is not accepting connections. Ask your hosting provider to restart or repair the database service."
	default:
		if admin.Status != "active" {
			admin.ReadinessState = "service_stopped"
			admin.ReadinessDetail = "The database service is not running. Ask your hosting provider to restart or repair it."
		} else {
			admin.ReadinessState = "unavailable"
			admin.ReadinessDetail = diagnostics.Detail
			if admin.ReadinessDetail == "" {
				admin.ReadinessDetail = "The database health check did not complete. Database changes are disabled until your hosting provider can verify service and authentication."
			}
		}
	}
	if diagnostics.Stale {
		admin.ReadinessState = "degraded"
		admin.ReadinessDetail = "The last database health result is stale. Retry the check before making database changes."
	}
}

func apacheDBAdminConfigured() bool {
	return apacheDBAdminConfig() != ""
}

func apacheDBAdminConfig() string {
	for _, config := range []string{"/etc/apache2/stepanel-panel/db-admin.conf", "/etc/httpd/stepanel-panel/db-admin.conf"} {
		if info, err := os.Lstat(config); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return config
		}
	}
	return ""
}

func databaseHost(cfg Config) string {
	if cfg.DBHost == "" || cfg.DBHost == "localhost" || cfg.DBHost == "127.0.0.1" {
		return "local socket"
	}
	return cfg.DBHost
}

func mysqlCompatible(cfg Config) bool {
	return cfg.DBEngine == "" || cfg.DBEngine == "mysql" || cfg.DBEngine == "mariadb"
}
