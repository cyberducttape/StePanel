package stepanel

// WordPress provisioning for new sites: the provisioning capability check,
// the managed database, and the first route and certificate.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

type wordpressProvisioningCapability struct {
	Available bool     `json:"available"`
	Reasons   []string `json:"reasons"`
}

func (a *App) siteCapabilities(w http.ResponseWriter, r *http.Request) {
	if !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"wordpress_provisioning": a.wordpressProvisioningCapability(),
	})
}

// wordpressProvisioningCapability reports exactly the host gates enforced by
// siteCreate, so onboarding and API clients do not recommend an impossible flow.
func (a *App) wordpressProvisioningCapability() wordpressProvisioningCapability {
	capability := wordpressProvisioningCapability{Available: true, Reasons: []string{}}
	addReason := func(ok bool, reason string) {
		if !ok {
			capability.Available = false
			capability.Reasons = append(capability.Reasons, reason)
		}
	}
	addReason(a.Config.DBEngine != "postgresql", "WordPress requires MySQL or MariaDB; the selected database engine is PostgreSQL.")
	addReason(a.Config.WebServer == "caddy" || a.Config.WebServer == "apache", "WordPress provisioning requires Caddy or Apache; OpenLiteSpeed is not supported.")
	addReason(a.Config.WebRoot != "", "The site web root is not configured. Configure the host web root before provisioning WordPress.")
	addReason(commandAvailable(a.Config.DBCtl), "The managed database helper is unavailable. Install or repair stepanel-dbctl.")
	addReason(commandAvailable(a.Config.WPCLI), "WP-CLI is unavailable. Install or configure the managed WP-CLI executable.")
	addReason(a.Config.BackupRoot != "", "The backup root is not configured. Configure verified backup storage before provisioning WordPress.")
	addReason(a.Schedules != nil, "The backup scheduler is unavailable. Repair the backup schedule store before provisioning WordPress.")
	capacityLedgerReady := !a.Config.Production
	if a.Config.Production {
		a.capacityInitMu.Lock()
		capacityLedgerReady = a.capacity != nil && a.capacity.db != nil
		a.capacityInitMu.Unlock()
	}
	addReason(capacityLedgerReady, "The durable backup capacity ledger is unavailable. Repair control-plane storage before provisioning WordPress.")
	if a.Config.WebServer == "apache" {
		addReason(commandAvailable(a.Config.Certbot), "Apache WordPress provisioning requires the managed Certbot helper.")
	}
	addReason(a.Routes != nil, "Durable route state is unavailable. Repair the control-plane database before provisioning WordPress.")
	return capability
}

var wordpressAdminUserPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,60}$`)

func wordpressDatabaseName(site string) string {
	digest := sha256.Sum256([]byte(site))
	stem := strings.NewReplacer("-", "_").Replace(strings.Trim(safeUser(site), "_-"))
	return "spwp_" + stem + "_" + hex.EncodeToString(digest[:8])
}

func wordpressDatabaseUser(site string) string {
	digest := sha256.Sum256([]byte(site))
	stem := strings.NewReplacer("-", "_").Replace(strings.Trim(safeUser(site), "_-"))
	if len(stem) > 12 {
		stem = stem[:12]
	}
	return "wp_" + stem + "_" + hex.EncodeToString(digest[:8])
}

func randomWordPressDBPassword() (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!@#%^*_=+.,:-"
	var entropy [40]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	password := make([]byte, len(entropy))
	for i, value := range entropy {
		password[i] = alphabet[int(value)%len(alphabet)]
	}
	return string(password), nil
}

func (a *App) provisionWordPressOnNewSite(ctx context.Context, req durableSiteCreationRequest, _ SiteCapability, txn *SiteTransaction) error {
	if req.WordPress == nil || txn == nil {
		return errors.New("WordPress provisioning intent is missing")
	}
	if a.Config.DBEngine == "postgresql" {
		return errors.New("new WordPress provisioning currently requires MySQL or MariaDB")
	}
	database, username := wordpressDatabaseName(req.Site), wordpressDatabaseUser(req.Site)
	if err := txn.TrackDatabase(ManagedDatabase{Name: database, User: username, Kind: "panel"}); err != nil {
		return fmt.Errorf("record WordPress database recovery intent: %w", err)
	}
	password, err := randomWordPressDBPassword()
	if err != nil {
		return fmt.Errorf("generate WordPress database credential: %w", err)
	}
	if _, err := runDatabaseHelperContext(ctx, a.Config, time.Minute, password, "provision", database, username, req.Site, "utf8mb4"); err != nil {
		return fmt.Errorf("create isolated WordPress database and user: %w", err)
	}
	wp := func(action string, extra rootbroker.WordPressRequest) error {
		extra.Action, extra.Site = action, req.Site
		if _, err := runWordPress(ctx, a.Config, extra); err != nil {
			return fmt.Errorf("WordPress %s: %w", action, err)
		}
		return nil
	}
	if err := wp("core-download", rootbroker.WordPressRequest{}); err != nil {
		return err
	}
	dbHost := strings.TrimSpace(a.Config.DBHost)
	if dbHost == "" {
		dbHost = "localhost"
	}
	if err := wp("config-create", rootbroker.WordPressRequest{DBName: database, DBUser: username, DBHost: dbHost, DBPrefix: "wp_", Secret: password}); err != nil {
		return fmt.Errorf("write protected WordPress database configuration: %w", err)
	}
	for _, setting := range []struct{ name, value string }{
		{"DISALLOW_FILE_EDIT", "true"},
		{"FORCE_SSL_ADMIN", "true"},
		{"WP_AUTO_UPDATE_CORE", "true"},
		{"WP_DEBUG", "false"},
		{"WP_DEBUG_DISPLAY", "false"},
		{"WP_ENVIRONMENT_TYPE", "production"},
	} {
		if err := wp("config-set", rootbroker.WordPressRequest{Name: setting.name, Value: setting.value}); err != nil {
			return fmt.Errorf("apply WordPress security setting %s: %w", setting.name, err)
		}
	}
	if _, err := runWordPress(ctx, a.Config, rootbroker.WordPressRequest{Action: "core-install", Site: req.Site, URL: "https://" + req.WordPress.Domain, Title: req.WordPress.Title, AdminUser: req.WordPress.AdminUser, AdminEmail: req.WordPress.AdminEmail, Secret: req.WordPress.AdminPassword}); err != nil {
		return fmt.Errorf("install WordPress: %w", err)
	}
	return nil
}

func (a *App) publishWordPressRoute(ctx context.Context, req durableSiteCreationRequest, txn *SiteTransaction) (string, error) {
	name := siteVHostConfigName(a.Config.WebServer, req.Site, req.WordPress.Domain)
	if err := txn.TrackRoute(name, req.WordPress.Domain); err != nil {
		return "", fmt.Errorf("record WordPress route recovery intent: %w", err)
	}
	if err := runVhostMutation(ctx, a.Config, "apply", req.Site, req.WordPress.Domain); err != nil {
		return "", fmt.Errorf("publish WordPress HTTPS route: %w", err)
	}
	if err := txn.MarkRouteApplied(name); err != nil {
		return "", fmt.Errorf("record WordPress route activation: %w", err)
	}
	if a.Routes != nil {
		if _, err := a.Routes.transition(name, req.Site, req.WordPress.Domain, "applied", ""); err != nil {
			return "", fmt.Errorf("persist WordPress route state: %w", err)
		}
	}
	if a.Config.WebServer == "caddy" {
		return "Caddy automatic HTTPS is configured; issuance requires public DNS and reachable ACME ports 80/443.", nil
	}
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", a.Config.WebRoot)
	if err != nil {
		return "", fmt.Errorf("configure certificate broker: %w", err)
	}
	response, err := client.IssueCertificate(ctx, req.WordPress.Domain, req.WordPress.AdminEmail)
	if err != nil {
		return "", fmt.Errorf("request Apache TLS certificate: %w", err)
	}
	if !response.OK {
		return "", fmt.Errorf("Apache TLS certificate issuance failed: %s", response.Error)
	}
	return "Apache certificate issued and HTTP redirects to HTTPS.", nil
}

type wordpressProvisionRequest struct {
	Domain        string `json:"domain"`
	Title         string `json:"title"`
	AdminUser     string `json:"admin_user"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}
