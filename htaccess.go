package stepanel

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/htaccess"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

const maxHTAccessBytes = htaccess.MaxBytes

type htaccessRequest struct {
	Site         string `json:"site"`
	Domain       string `json:"domain"`
	Content      string `json:"content"`
	Action       string `json:"action"`
	AllowPartial bool   `json:"allow_partial"`
	PreviewToken string `json:"preview_token,omitempty"`
}

type htaccessConversion struct {
	CaddyDirectives  string         `json:"caddy_directives"`
	Warnings         []string       `json:"warnings"`
	Supported        int            `json:"supported_directives"`
	Applied          bool           `json:"applied"`
	PreviewToken     string         `json:"preview_token,omitempty"`
	ExpiresAt        string         `json:"expires_at,omitempty"`
	Effects          []string       `json:"effects,omitempty"`
	RecoveryPlan     []string       `json:"recovery_plan,omitempty"`
	RecoverySnapshot string         `json:"recovery_snapshot,omitempty"`
	ChangePlan       *ChangePreview `json:"change_plan,omitempty"`
	Verification     []string       `json:"verification,omitempty"`
}

func translateHTAccess(content string) (htaccessConversion, error) {
	translated, err := htaccess.Translate(content)
	return htaccessConversion{CaddyDirectives: translated.CaddyDirectives, Warnings: translated.Warnings, Supported: translated.Supported}, err
}

func (a *App) htaccessMigration(w http.ResponseWriter, r *http.Request) {
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid request", http.StatusForbidden)
		return
	}
	var input htaccessRequest
	if err := decodeJSON(w, r, maxHTAccessBytes+8192, &input); err != nil {
		http.Error(w, "invalid JSON or .htaccess content is too large", http.StatusBadRequest)
		return
	}
	input.Site = safeUser(input.Site)
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	if input.Action == "" {
		input.Action = "preview"
	}
	if input.Action != "preview" && input.Action != "apply" {
		http.Error(w, "action must be preview or apply", http.StatusUnprocessableEntity)
		return
	}
	conversion, err := translateHTAccess(input.Content)
	if err != nil {
		writePublicError(w, r, http.StatusUnprocessableEntity, publicError("invalid_htaccess", "the .htaccess content could not be converted", err))
		return
	}
	if a.Config.WebServer != "caddy" {
		http.Error(w, ".htaccess migration can only be applied when Caddy is selected", http.StatusConflict)
		return
	}
	if input.Site == "" || !domainname.Valid(input.Domain) {
		http.Error(w, "a valid site and domain are required", http.StatusUnprocessableEntity)
		return
	}
	if input.Action == "apply" && len(conversion.Warnings) > 0 && !input.AllowPartial {
		writeJSON(w, http.StatusUnprocessableEntity, conversion)
		return
	}
	publicRoot, err := siteDocRoot(a.Config, input.Site)
	if err != nil {
		http.Error(w, "invalid site root", http.StatusUnprocessableEntity)
		return
	}
	if info, err := os.Stat(publicRoot); err != nil || !info.IsDir() {
		http.Error(w, "site document root does not exist", http.StatusUnprocessableEntity)
		return
	}
	if !a.Config.Production && a.Config.VHostCtl == "" {
		http.Error(w, "Caddy site helper is unavailable", http.StatusServiceUnavailable)
		return
	}
	operationCtx, releaseUnlock, lockErr := a.acquireSiteMutationLocksContext(r.Context(), input.Site, "vhost:"+siteVHostConfigName(a.Config.WebServer, input.Site, input.Domain))
	if lockErr != nil {
		http.Error(w, "site configuration is busy", http.StatusConflict)
		return
	}
	defer releaseUnlock()
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "configuration migration cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	vhostName := siteVHostConfigName(a.Config.WebServer, input.Site, input.Domain)
	currentVhost, err := a.snapshotVhost(vhostName)
	if err != nil {
		http.Error(w, "could not safely inspect current web-server configuration", http.StatusServiceUnavailable)
		return
	}
	if currentVhost.Exists {
		if _, managed := a.routeStateFor(vhostName); !managed {
			http.Error(w, "a vhost file already exists without managed route state; refusing to overwrite it", http.StatusConflict)
			return
		}
	}
	before := struct {
		Vhost   vhostSnapshot `json:"vhost"`
		Content string        `json:"source_sha256"`
	}{Vhost: currentVhost, Content: fmt.Sprintf("%x", sha256.Sum256([]byte(input.Content)))}
	proposed := struct {
		Site         string `json:"site"`
		Domain       string `json:"domain"`
		VHostPath    string `json:"vhost_path"`
		Directives   string `json:"directives"`
		AllowPartial bool   `json:"allow_partial"`
	}{input.Site, input.Domain, filepath.Join(a.Config.VHostRoot, vhostName), conversion.CaddyDirectives, input.AllowPartial}
	if input.Action == "preview" {
		recoveryPlan := []string{"If Caddy rejects the new configuration, StePanel leaves the active configuration unchanged; inspect the Caddy error and retry."}
		if currentVhost.Exists {
			recoveryPlan = append(recoveryPlan, "A mode-0600 copy of the prior vhost will be saved under STEPANEL_RECOVERY_ROOT/webserver-config before mutation; restore that file, validate Caddy, and reload it to roll back.")
		} else {
			recoveryPlan = append(recoveryPlan, "No prior vhost exists; restore the base site configuration with the managed route reconciler to roll back.")
		}
		preview, err := a.makeChangePreview("webserver.htaccess.import:"+vhostName, before, proposed,
			[]string{"Translate and apply the supported Apache directives to the Caddy site configuration.", "Validate and reload Caddy; unsupported lines are skipped only when partial application is explicitly allowed."},
			recoveryPlan)
		if err != nil {
			http.Error(w, "could not create web-server change preview", http.StatusInternalServerError)
			return
		}
		conversion.PreviewToken, conversion.ExpiresAt = preview.PreviewToken, preview.ExpiresAt
		conversion.Effects, conversion.RecoveryPlan = preview.Effects, preview.RecoveryPlan
		conversion.ChangePlan = &preview
		writeJSON(w, http.StatusOK, conversion)
		return
	}
	if !a.verifyChangePreview(input.PreviewToken, "webserver.htaccess.import:"+vhostName, before, proposed) {
		http.Error(w, "web-server configuration or source changed after preview; preview again before applying", http.StatusConflict)
		return
	}
	intent, err := BeginSecurityAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "site.htaccess-migrated", input.Site, fmt.Sprintf("domain=%s supported=%d warnings=%d", input.Domain, conversion.Supported, len(conversion.Warnings)))
	if err != nil {
		refuseWithoutSecurityAudit(w)
		return
	}
	recoverySnapshot, err := a.preserveVhostForRecovery(vhostName, currentVhost)
	if err != nil {
		intent.Failed("prior vhost recovery snapshot could not be created")
		http.Error(w, "could not preserve the prior vhost for recovery; configuration was not changed", http.StatusServiceUnavailable)
		return
	}
	conversion.RecoverySnapshot = recoverySnapshot
	ctx, cancel := context.WithTimeout(operationCtx, time.Minute)
	defer cancel()
	var applyErr error
	if a.Config.Production {
		applyErr = runTypedVhostOperationInput(ctx, a.Config, rootbroker.VhostRequest{
			Action:     "import-htaccess",
			Site:       input.Site,
			Domain:     input.Domain,
			WebServer:  a.Config.WebServer,
			Directives: conversion.CaddyDirectives,
		})
	} else {
		_, applyErr, _ = runAllowlistedHelperOutput(ctx, a.Config, []byte(conversion.CaddyDirectives), a.Config.VHostCtl, "import-htaccess", input.Site, input.Domain)
	}
	if applyErr != nil {
		intent.Failed("Caddy rejected the translated configuration")
		http.Error(w, "Caddy rejected the translated configuration", http.StatusServiceUnavailable)
		return
	}
	intent.Completed("configuration applied config=" + vhostName + " recovery_snapshot=" + recoverySnapshot)
	if err := operationCtx.Err(); err != nil {
		http.Error(w, "configuration migration cancelled because the mutation lock was lost", http.StatusConflict)
		return
	}
	conversion.Applied = true
	conversion.Verification = []string{"Managed Caddy helper returned success after config validation and reload", "Prior configuration recovery snapshot identified above when a vhost existed"}
	writeJSON(w, http.StatusAccepted, conversion)
}
