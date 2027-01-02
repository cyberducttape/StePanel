package rootbroker

import (
	"time"

	stepanelhelper "github.com/cyberducttape/StePanel/internal/helper"
)

const defaultRequestTimeout = stepanelhelper.ConfigMutationTimeout

// Broker deadlines by timeout class. The broker deadline is a safety net:
// the unprivileged caller still supplies its own, usually shorter, context.
// It must never be shorter than the longest timeout any caller gives the
// same action, because expiry SIGKILLs the helper before it can run its own
// rollback, leaving half-applied host state (for example a recursive chown
// cut off part-way through a large site).
const (
	timeoutListing    = 10 * time.Second
	timeoutConfig     = stepanelhelper.ConfigMutationTimeout    // 30s: config writes and reads
	timeoutLifecycle  = stepanelhelper.ServiceLifecycleTimeout  // 60s: service start/stop/restart
	timeoutRoute      = 6 * time.Minute                         // two bounded service reloads, validation, and route verification
	timeoutRouteBatch = 10 * time.Minute                        // 9m helper budget plus 1m for broker startup and IPC overhead
	timeoutAccount    = 2 * time.Minute                         // up to three 30s account-lock waits plus provisioning
	timeoutBuild      = stepanelhelper.PackageBuildTimeout      // 15m: dependency installs
	timeoutDatabase   = stepanelhelper.DatabaseOperationTimeout // 60m: database mutations
	timeoutContainer  = stepanelhelper.ContainerOperationTimeout
	// timeoutBulk covers operations proportional to site or database size:
	// dumps, restores, recursive ownership changes, and tree removal.
	timeoutBulk = stepanelhelper.BackupRestoreTimeout // 120m
)

// typedTimeouts classifies every typed request action. An action missing
// here falls back to timeoutConfig; TestEveryBrokerActionHasATimeoutClass
// keeps the table complete.
var typedTimeouts = map[string]map[string]time.Duration{
	"site": {
		// prepare and seal apply ownership and ACLs recursively over the
		// whole site tree; delete removes it.
		"create": timeoutBulk, "prepare": timeoutBulk, "snapshot": timeoutBulk, "snapshot-restore": timeoutBulk, "seal": timeoutBulk, "delete": timeoutBulk,
		"access": timeoutConfig, "ftp": timeoutConfig, "resources": timeoutConfig, "quota": timeoutConfig, "quota-clear": timeoutConfig, "php-suspend": timeoutConfig, "php-resume": timeoutConfig, "login-lock": timeoutConfig, "login-unlock": timeoutConfig, "runtime": timeoutConfig, "fpm-status": timeoutConfig, "certificate-status": timeoutConfig,
	},
	"app": {
		"ports-check": timeoutConfig,
		"apply":       timeoutLifecycle, "delete": timeoutLifecycle, "start": timeoutLifecycle, "stop": timeoutLifecycle,
		"restart": timeoutLifecycle, "rollback": timeoutLifecycle,
		"composer-install": timeoutBuild, "node-tool": timeoutBuild, "python-apply": timeoutBuild,
		"python-start": timeoutLifecycle, "python-stop": timeoutLifecycle, "python-restart": timeoutLifecycle,
		"suspend": timeoutLifecycle, "resume": timeoutLifecycle,
	},
	"worker": {
		"apply": timeoutLifecycle, "delete": timeoutLifecycle, "start": timeoutLifecycle, "stop": timeoutLifecycle,
		"restart": timeoutLifecycle,
	},
	"runner":      {"build": timeoutContainer, "artifact-cleanup": 3 * time.Minute},
	"task":        {"apply": timeoutLifecycle, "delete": timeoutLifecycle, "kill": timeoutLifecycle, "history": timeoutConfig, "pending-list": timeoutConfig, "reconcile-pending": timeoutLifecycle},
	"environment": {"apply": timeoutLifecycle},
	"resource":    {"apply-account": timeoutConfig, "apply-site": timeoutConfig, "status": timeoutConfig},
	// wp-cli boots WordPress for every call; updates download packages and
	// search-replace rewrites every table.
	"wordpress": {
		"status": timeoutLifecycle, "db-check": timeoutLifecycle, "maintenance-status": timeoutLifecycle, "maintenance-activate": timeoutLifecycle, "maintenance-deactivate": timeoutLifecycle,
		"option-get": timeoutLifecycle, "option-update": timeoutLifecycle, "config-get": timeoutLifecycle, "config-create": timeoutLifecycle, "config-set": timeoutLifecycle, "config-set-password": timeoutLifecycle, "core-install": timeoutLifecycle, "admin-password-reset": timeoutLifecycle,
		"recovery-probe-write": timeoutLifecycle, "recovery-probe-read": timeoutLifecycle,
		"rewrite-flush": timeoutLifecycle, "cache-flush": timeoutLifecycle,
		"core-download": timeoutBuild, "core-update": timeoutBuild, "plugin-update-all": timeoutBuild, "theme-update-all": timeoutBuild, "cron-run-due": timeoutBuild,
		"search-replace": timeoutDatabase,
	},
	"db": {
		"inventory": timeoutConfig, "reconcile": timeoutDatabase, "diagnostics": timeoutConfig,
		"sessions": timeoutConfig, "settings": timeoutConfig, "terminate": timeoutConfig,
		"dump": timeoutBulk, "restore": timeoutBulk, "restore-dump": timeoutBulk, "restore-wordpress": timeoutBulk,
		"provision": timeoutDatabase, "rotate": timeoutDatabase, "drop": timeoutDatabase, "drop-managed": timeoutDatabase, "cleanup-wordpress": timeoutDatabase,
		"suspend-logins": timeoutDatabase, "resume-logins": timeoutDatabase,
	},
	"account": {
		"ensure": timeoutAccount, "delete": timeoutAccount, "quota": timeoutConfig,
		"quota-clear": timeoutConfig, "place": timeoutConfig, "unplace": timeoutLifecycle,
	},
	"files": {
		"list": timeoutListing, "read": timeoutConfig, "download": 12 * time.Hour, "write": timeoutConfig, "write-large": timeoutBulk,
		"mkdir": timeoutConfig, "rename": timeoutConfig, "delete": timeoutLifecycle,
	},
	"git": {
		"generate": timeoutConfig, "public": timeoutConfig, "delete": timeoutLifecycle,
		"clone": timeoutContainer, "verify-key": timeoutConfig, "stage-limit": timeoutConfig, "stage-clear": timeoutConfig,
	},
	// Route and proxy changes validate and then reload or restart the web
	// server; the Caddy route helper restarts Caddy (and unmounts the site's
	// isolated view) when a mounted view changes, which can take longer than
	// a config write. A deadline that fires mid-restart SIGKILLs the helper
	// before its rollback runs.
	"vhost":       {"apply": timeoutRoute, "apply-batch": timeoutRouteBatch, "verify-batch": timeoutRoute, "apply-auth": timeoutRoute, "delete": timeoutRoute, "import-htaccess": timeoutRoute, "suspend": timeoutRoute, "resume": timeoutRoute},
	"proxy":       {"apply": timeoutRoute, "reload": timeoutRoute, "delete": timeoutRoute, "cache-clear": timeoutConfig, "cache-clear-site": timeoutConfig},
	"certificate": {"issue": 15 * time.Minute},
}

// finishesWithoutCaller reports whether a request is a host change that must
// run to its end, or to its own rollback, once it was sent: the caller's locks
// then stay held until the broker answers. Builds, clones, package updates,
// dumps and restores are long and are still stopped when their caller leaves.
func finishesWithoutCaller(req *Request) bool {
	if req == nil || !requestRequiresFencing(req) {
		return false
	}
	switch req.RequestType {
	case "site":
		// Sealing, preparing and removing scale with the site's size, but
		// stopping them part-way leaves mixed ownership or half a tree.
		return true
	case "db":
		switch req.DB.Action {
		case "provision", "rotate", "drop", "drop-managed", "suspend-logins", "resume-logins":
			return true
		}
		return false
	}
	return RequestTimeout(req) <= timeoutRouteBatch
}

// RequestTimeout returns the broker-side safety deadline for a request.
func RequestTimeout(req *Request) time.Duration {
	if req == nil {
		return defaultRequestTimeout
	}
	var table map[string]time.Duration
	var action string
	switch req.RequestType {
	case "site":
		if req.Site != nil {
			table, action = typedTimeouts["site"], req.Site.Action
		}
	case "app":
		if req.App != nil {
			table, action = typedTimeouts["app"], req.App.Action
		}
	case "worker":
		if req.Worker != nil {
			table, action = typedTimeouts["worker"], req.Worker.Action
		}
	case "runner":
		if req.Runner != nil {
			table, action = typedTimeouts["runner"], req.Runner.Action
		}
	case "task":
		if req.Task != nil {
			table, action = typedTimeouts["task"], req.Task.Action
		}
	case "environment":
		if req.Environment != nil {
			table, action = typedTimeouts["environment"], req.Environment.Action
		}
	case "resource":
		if req.Resource != nil {
			table, action = typedTimeouts["resource"], req.Resource.Action
		}
	case "wordpress":
		if req.WordPress != nil {
			table, action = typedTimeouts["wordpress"], req.WordPress.Action
		}
	case "db":
		if req.DB != nil {
			table, action = typedTimeouts["db"], req.DB.Action
		}
	case "git":
		if req.Git != nil {
			table, action = typedTimeouts["git"], req.Git.Action
		}
	case "files":
		if req.Files != nil {
			table, action = typedTimeouts["files"], req.Files.Action
		}
	case "account":
		if req.Account != nil {
			table, action = typedTimeouts["account"], req.Account.Action
		}
	case "vhost":
		if req.Vhost != nil {
			table, action = typedTimeouts["vhost"], req.Vhost.Action
		}
	case "proxy":
		if req.Proxy != nil {
			table, action = typedTimeouts["proxy"], req.Proxy.Action
		}
	case "certificate":
		if req.Certificate != nil {
			table, action = typedTimeouts["certificate"], req.Certificate.Action
		}
	}
	if timeout, ok := table[action]; ok {
		return timeout
	}
	return defaultRequestTimeout
}
