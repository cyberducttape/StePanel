package stepanel

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestInstallerPersistsAuthoritativeWebIdentity(t *testing.T) {
	installer, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := string(installer)
	for _, line := range []string{
		`write_env STEPANEL_WEB_GROUP "$WEB_GROUP"`,
		`write_env STEPANEL_PHP_SOCKET_ROOT "$PHP_SOCKET_ROOT"`,
		// The retired /var/www nosymfollow mount broke virtualenv and
		// node_modules symlinks; upgrades must remove it.
		`systemctl disable --now stepanel-nosymfollow.service`,
		`umount /var/www`,
	} {
		if !strings.Contains(source, line) {
			t.Fatalf("install.sh is missing authoritative identity contract %q", line)
		}
	}
	if strings.Contains(source, "systemctl enable --now stepanel-nosymfollow.service") {
		t.Fatal("install.sh still enables the /var/www nosymfollow mount")
	}
}

func TestInstallerHidesCustomerHomesFromCaddy(t *testing.T) {
	installer, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	source := string(installer)
	end := strings.Index(source, `} > /etc/systemd/system/caddy.service.d/stepanel-admin.conf`)
	if end < 0 {
		t.Fatal("managed Caddy service drop-in was not found")
	}
	start := strings.LastIndex(source[:end], "  {")
	if start < 0 {
		t.Fatal("managed Caddy service drop-in template was not found")
	}
	dropin := source[start:end]
	if !strings.Contains(dropin, `'ProtectHome=true'`) {
		t.Fatal("managed Caddy service must hide customer homes and serve sites through isolated views")
	}
	if !strings.Contains(source, `. "$ROOT_DIR/deploy/lib/install-caddy-home-isolation.sh"`) {
		t.Fatal("installer must load the Caddy home-isolation compatibility preflight")
	}
	preflight := strings.Index(source, `stepanel_caddy_home_isolation_preflight /etc/caddy/Caddyfile \`)
	loadedPolicy, daemonReload, restart := -1, -1, -1
	if preflight >= 0 {
		daemonReload = strings.LastIndex(source[:preflight], `systemctl daemon-reload`)
		remainder := source[preflight:]
		if relative := strings.Index(remainder, `systemctl show caddy.service -p ProtectHome --value`); relative >= 0 {
			loadedPolicy = preflight + relative
		}
		if relative := strings.Index(remainder, `systemctl restart caddy`); relative >= 0 {
			restart = preflight + relative
		}
	}
	serviceRunner := strings.Index(source, `python3 "$ROOT_DIR/deploy/lib/caddy-service-run.py" --`)
	validate := -1
	if serviceRunner >= 0 {
		if relative := strings.Index(source[serviceRunner:], `caddy validate --config /etc/caddy/Caddyfile`); relative >= 0 {
			validate = serviceRunner + relative
		}
	}
	preflightRunner := -1
	preflightEnd := -1
	if preflight >= 0 {
		if relative := strings.Index(source[preflight:], `|| exit 1`); relative >= 0 {
			preflightEnd = preflight + relative
		}
	}
	if preflightEnd > preflight {
		if relative := strings.Index(source[preflight:preflightEnd], `"$ROOT_DIR/deploy/lib/caddy-service-run.py"`); relative >= 0 {
			preflightRunner = preflight + relative
		}
	}
	if preflight < 0 || loadedPolicy < 0 || daemonReload < 0 || restart < 0 || serviceRunner < 0 || validate < 0 || preflightRunner < 0 || daemonReload > preflight || preflight > preflightRunner || preflightRunner > loadedPolicy || serviceRunner > validate || validate > loadedPolicy || loadedPolicy > restart {
		t.Fatal("installer must inspect and validate Caddy under its effective service environment, then verify ProtectHome before restart")
	}
}

func TestPythonVirtualenvLivesOutsideDocumentRoot(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/integrations/stepanel-appctl"))
	// $site_private is the legacy site root, or a placed site's private state
	// directory (ADR-0007); both sit beside the document root.
	if !strings.Contains(source, `; venv="$site_private/.venv"`) || regexp.MustCompile(`(^|[^_])venv="\$root/\.venv"`).MatchString(source) {
		t.Fatal("Python virtualenv must live beside the document root, where vhost symlink checks do not apply")
	}
}

func TestCaddyVHostDeniesSensitiveFilesAndRejectsSymlinks(t *testing.T) {
	sourceBytes, err := os.ReadFile("deploy/integrations/stepanel-caddy-vhostctl")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	for _, required := range []string{
		`/var/www/.stepanel-caddy-views`,
		`systemd-escape --path --suffix=mount`,
		`findmnt --task 1`,
		`/etc/systemd/system/%s`,
		`%s-nosymfollow.service`,
		`remove_legacy_fstab_target`,
		`RequiresMountsFor=%s %s`,
		`What=%s`,
		`Where=%s`,
		`Options=bind`,
		`ExecStart=/usr/bin/mount -o remount,bind,nosymfollow %s`,
		`[Install]\nWantedBy=multi-user.target\n`,
		`systemctl --no-reload add-requires caddy.service "$unit"`,
		`caddy.service.requires`,
		`prepare_managed_mount_policy`,
		`ensure_managed_mount_policy`,
		`verify_caddy_view_visible`,
		`NoNewPrivileges=yes`,
		`CapabilityBoundingSet=CAP_SYS_ADMIN`,
		`RestrictNamespaces=yes`,
		`observed mount options: ${options:-unavailable}`,
		`broker namespace mount:`,
		`PID 1 exact mount:`,
		`broker exact mount:`,
		`systemctl show "$(mount_unit "$view")" -p ActiveState`,
		`WantedBy=local-fs.target`,
		`systemctl --no-reload enable "$unit"`,
		`systemctl --no-reload enable "$flags_unit"`,
		`systemctl start "$unit"`,
		`systemctl reload "$flags_unit"`,
		`systemctl start "$flags_unit"`,
		`ExecReload=/usr/bin/mount -o remount,bind,nosymfollow %s`,
		`systemctl stop "$unit"`,
		`systemctl stop "$flags_unit"`,
		`systemctl --no-reload disable "$unit"`,
		`systemctl --no-reload disable "$flags_unit"`,
		`systemctl daemon-reload`,
		`systemctl reload "$service"`,
		`find -P "$public_root" -xdev -path "$public_root/node_modules" -prune -o -type l`,
		`^/(.*/)?(node_modules(/.*)?|`,
		`@stepanel_sensitive path_regexp`,
		`respond @stepanel_sensitive 404`,
		`file_server {`,
		`.env`,
		`.git`,
		`.htpasswd`,
		`\.ssh(/.*)?`,
		`\.aws(/.*)?`,
		`\.gnupg(/.*)?`,
		`(backup|backups|private)(/.*)?`,
		`respond @stepanel_sensitive_dirs 404`,
		`\.(sql|sqlite`,
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("Caddy helper is missing protection %q", required)
		}
	}
	// Caddy receives host mount changes, so each site's policy unit must not
	// require a listener restart when that unit is stopped or updated.
	if strings.Contains(source, `systemctl restart "$flags_unit"`) {
		t.Fatal("Caddy helper must not restart a per-site policy unit")
	}
	if strings.Contains(source, "write_fstab_target") || strings.Contains(source, "/etc/fstab is unavailable") {
		t.Fatal("Caddy view creation must not depend on writing /etc/fstab")
	}
	if strings.Contains(source, "(?:") {
		t.Fatal("Caddy path regexp uses unsupported non-capturing groups")
	}
	matcher := regexp.MustCompile(`(?m)^\s*@stepanel_sensitive path_regexp stepanel_sensitive (.+)$`).FindStringSubmatch(source)
	if len(matcher) != 2 {
		t.Fatal("Caddy sensitive-file matcher was not found")
	}
	policy, err := regexp.Compile(matcher[1])
	if err != nil {
		t.Fatalf("Caddy sensitive-file matcher is invalid: %v", err)
	}
	for _, path := range []string{
		"/.env", "/nested/.env.production", "/nested/.git/config", "/deep/path/.svn/entries",
		"/database/export.sql", "/database/export.dump", "/debug/debug.log", "/archives/backup.tar.gz",
		"/archives/export.sql.bz2", "/archives/site.7z", "/keys/server.pem", "/keys/server.key",
		"/.ssh/id_ed25519", "/.aws/credentials", "/.gnupg/private-keys-v1.d/key",
		"/backups/site.tar.gz", "/nested/.htpasswd", "/node_modules/pkg/secret.js",
	} {
		if !policy.MatchString(path) {
			t.Errorf("Caddy sensitive-file matcher does not reject %q", path)
		}
	}
	// backup, backups and private are ordinary words in application routes,
	// so they are denied only for paths that exist in the document root.
	for _, path := range []string{"/index.php", "/assets/app.css", "/api/public.json", "/nested/image.png", "/private/", "/blog/backups"} {
		if policy.MatchString(path) {
			t.Errorf("Caddy sensitive-file matcher unexpectedly rejects ordinary content %q", path)
		}
	}
	dirs := regexp.MustCompile(`(?m)^\s*@stepanel_sensitive_dirs \{\n\s*path_regexp stepanel_sensitive_dirs (.+)\n\s*file \{path\} \{path\}/\n\s*\}$`).FindStringSubmatch(source)
	if len(dirs) != 2 {
		t.Fatal("Caddy sensitive-directory matcher must require the path to exist")
	}
	dirPolicy, err := regexp.Compile(dirs[1])
	if err != nil {
		t.Fatalf("Caddy sensitive-directory matcher is invalid: %v", err)
	}
	for _, path := range []string{"/backups/notes.txt", "/private/config.php", "/nested/backup/", "/PRIVATE/x"} {
		if !dirPolicy.MatchString(path) {
			t.Errorf("Caddy sensitive-directory matcher does not cover %q", path)
		}
	}
	for _, path := range []string{"/privacy", "/backup-plan.html", "/index.php"} {
		if dirPolicy.MatchString(path) {
			t.Errorf("Caddy sensitive-directory matcher unexpectedly covers %q", path)
		}
	}
	installer := string(mustReadTestFile(t, "install.sh"))
	if !strings.Contains(installer, "/usr/local/lib/stepanel/apache-lifecycle.sh") ||
		!strings.Contains(installer, `"$ROOT_DIR/deploy/integrations/stepanel-apache-lifecycle.sh"`) {
		t.Fatal("installer must transactionally install the shared Apache lifecycle library")
	}
}

func TestCaddyInstallSmokeAppliesRoutesThroughRootBroker(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/lab/install-smoke.sh"))
	for _, required := range []string{
		`apply_smoke_vhost()`,
		`runuser -u stepanel -- python3`,
		`"type": "vhost"`,
		`"webserver": "caddy"`,
		`"fencing": [{"resource_key": resource_key`,
		`INSERT INTO resource_locks`,
		`connection.connect("/run/stepanel-root-broker.sock")`,
		`apply_smoke_vhost "$site" ci-smoke.localhost`,
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("Caddy installed-host smoke is missing broker-path assertion %q", required)
		}
	}
	if strings.Contains(source, `/usr/local/sbin/stepanel-vhostctl apply "$site" ci-smoke.localhost`) {
		t.Fatal("Caddy installed-host smoke bypasses the root broker mount namespace")
	}
}

func TestApacheVHostDeniesSensitiveFilesAndDirectories(t *testing.T) {
	sourceBytes, err := os.ReadFile("deploy/integrations/stepanel-vhostctl")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	files := regexp.MustCompile(`(?m)^\s*<FilesMatch "([^"]+)">`).FindStringSubmatch(source)
	directories := regexp.MustCompile(`(?m)^\s*<DirectoryMatch "([^"]+)">`).FindStringSubmatch(source)
	if len(files) != 2 || len(directories) != 2 {
		t.Fatalf("Apache vhost is missing sensitive-file/directory deny policy")
	}
	// The patterns are in an unquoted shell heredoc; Bash reduces each escaped
	// backslash pair to one before Apache receives the generated config.
	filePolicy, err := regexp.Compile(strings.ReplaceAll(files[1], `\\`, `\`))
	if err != nil {
		t.Fatalf("Apache sensitive-file policy is invalid: %v", err)
	}
	directoryPattern := strings.ReplaceAll(directories[1], "$public_root_pattern", "/var/www/sites/example/public")
	directoryPolicy, err := regexp.Compile(strings.ReplaceAll(directoryPattern, `\\`, `\`))
	if err != nil {
		t.Fatalf("Apache sensitive-directory policy is invalid: %v", err)
	}
	// A hosting-account document root (ADR-0007) is escaped by the helper.
	placedPattern := strings.ReplaceAll(directories[1], "$public_root_pattern", `/home/alice/shop\.example\.org`)
	placedPolicy, err := regexp.Compile(strings.ReplaceAll(placedPattern, `\\`, `\`))
	if err != nil {
		t.Fatalf("Apache sensitive-directory policy is invalid for a placed site: %v", err)
	}
	if !placedPolicy.MatchString("/home/alice/shop.example.org/.git/config") || placedPolicy.MatchString("/home/alice/shopXexample.org/.git/config") {
		t.Error("Apache sensitive-directory policy does not anchor to the escaped placed document root")
	}
	for _, name := range []string{
		".env", ".env.production", "export.sql", "export.dump", "debug.log", "debug.log.1", "export.sql.gz",
		"backup.tar.zst", "private.pem", "private.key", "credentials.p12",
	} {
		if !filePolicy.MatchString(name) {
			t.Errorf("Apache sensitive-file policy does not reject %q", name)
		}
	}
	for _, path := range []string{
		"/var/www/sites/example/public/.git/config",
		"/var/www/sites/example/public/nested/.ssh/id_ed25519",
		"/var/www/sites/example/public/backups/weekly/archive.zip",
		"/var/www/sites/example/public/node_modules/package/secret.js",
	} {
		if !directoryPolicy.MatchString(path) {
			t.Errorf("Apache sensitive-directory policy does not reject %q", path)
		}
	}
	for _, name := range []string{"index.php", "app.css", "api.json"} {
		if filePolicy.MatchString(name) {
			t.Errorf("Apache sensitive-file policy unexpectedly rejects %q", name)
		}
	}
	for _, path := range []string{
		"/var/www/sites/example/public/assets/app.js",
		"/var/www/sites/example/public/.well-known/acme-challenge/token",
	} {
		if directoryPolicy.MatchString(path) {
			t.Errorf("Apache sensitive-directory policy unexpectedly rejects %q", path)
		}
	}
}

func TestApacheReloadChecksAndRestoresServiceLiveness(t *testing.T) {
	lifecycle := string(mustReadTestFile(t, "deploy/integrations/stepanel-apache-lifecycle.sh"))
	for _, contract := range []string{
		"--property=MainPID", "--property=NRestarts", "--property=ActiveState",
		"systemctl kill --kill-whom=main --signal=SIGUSR1 \"$apache_service\"",
		"systemctl start \"$apache_service\"",
		"--max-time 2", "Apache did not return to an active state after reload",
	} {
		if !strings.Contains(lifecycle, contract) {
			t.Errorf("shared Apache lifecycle contract is missing %q", contract)
		}
	}
	if strings.Contains(lifecycle, "systemctl reload \"$apache_service\"") {
		t.Error("Apache graceful reload must signal the systemd-tracked main process instead of invoking ExecReload")
	}
	for _, path := range []string{
		"deploy/integrations/stepanel-vhostctl",
		"deploy/integrations/stepanel-proxyctl",
	} {
		helper := string(mustReadTestFile(t, path))
		if !strings.Contains(helper, ". \"$apache_lifecycle_file\"") || !strings.Contains(helper, "apache_lifecycle_probe") {
			t.Errorf("%s must use shared Apache lifecycle and live-route verification", path)
		}
		if !strings.Contains(helper, "X-StePanel-Route-Revision") {
			t.Errorf("%s must expose the local route revision used by the live probe", path)
		}
	}
}

func TestCaddyFastCGIUsesCanonicalSiteRoot(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	if !strings.Contains(source, `if [[ -f "$public_root/index.php" && ! -L "$public_root/index.php" ]]`) ||
		!strings.Contains(source, `@stepanel_php_root path /\n\trewrite @stepanel_php_root /index.php\n`) {
		t.Fatal("Caddy must route / to an existing, non-symlink PHP front controller while preserving query strings")
	}
	if !strings.Contains(source, `view_path() { printf '%s/%s\n' "$view_root" "$1"; }`) ||
		!strings.Contains(source, `document_root="$view_root_path/$site_directory"`) ||
		!strings.Contains(source, `"$domain" "$document_root"`) {
		t.Fatal("Caddy must serve the document-root child through the stable isolated nosymfollow parent view")
	}
	if !strings.Contains(source, `php_fastcgi unix/%s {\n\t\troot %s\n\t\tenv SCRIPT_FILENAME %s/{http.matchers.file.relative}\n\t\tenv DOCUMENT_ROOT %s\n\t}`) {
		t.Fatal("Caddy FastCGI must stat through the isolated view and send canonical script and document roots to PHP-FPM")
	}
	if !strings.Contains(source, `"$socket" "$document_root" "$public_root" "$public_root" "$document_root/.env"`) {
		t.Fatal("Caddy FastCGI must use the isolated view for file checks and the canonical site root for PHP-FPM, while static file hides stay on the served view child")
	}
}

func TestPHPFPMStatusIsPrivateAndEnabledForManagedPools(t *testing.T) {
	pool := string(mustReadTestFile(t, "deploy/integrations/stepanel-sitectl"))
	caddy := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	apache := string(mustReadTestFile(t, "deploy/integrations/stepanel-vhostctl"))
	if !strings.Contains(pool, "pm.status_path = /stepanel-fpm-status") {
		t.Fatal("managed PHP-FPM pools must configure their private status path")
	}
	if !strings.Contains(pool, "request_slowlog_timeout = 5s") || !strings.Contains(pool, "slowlog = /dev/null") {
		t.Fatal("managed PHP-FPM pools must count five-second slow requests without persisting tenant stack traces")
	}
	caddyDeny := strings.Index(caddy, "@stepanel_fpm_status path /stepanel-fpm-status")
	caddyFastCGI := strings.Index(caddy, "php_fastcgi unix/%s")
	if caddyDeny < 0 || caddyFastCGI < 0 || caddyDeny > caddyFastCGI || !strings.Contains(caddy, "respond @stepanel_fpm_status 404") {
		t.Fatal("Caddy must deny the private FPM status path before FastCGI handling")
	}
	if !strings.Contains(apache, "<LocationMatch \"^/stepanel-fpm-status(/|$)\">\n        Require all denied\n    </LocationMatch>") {
		t.Fatal("Apache must deny external requests to the private FPM status path")
	}
}

func TestApacheStagingAuthIsReadableOnlyByConfiguredWebGroup(t *testing.T) {
	apache := string(mustReadTestFile(t, "deploy/integrations/stepanel-vhostctl"))
	caddy := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	smoke := string(mustReadTestFile(t, "deploy/lab/web-server-migration-preflight-smoke.sh"))
	for _, required := range []string{
		`chmod 0640 "$auth_staged"`,
		`chown "root:$web_group" "$auth_staged"`,
	} {
		if !strings.Contains(apache, required) {
			t.Fatalf("Apache staging authentication must install a web-readable protected hash: missing %q", required)
		}
	}
	if !strings.Contains(caddy, `$auth_group == "$web_group" && $auth_mode == 640`) ||
		!strings.Contains(caddy, `$auth_group == root && $auth_mode == 600`) {
		t.Fatal("Apache-to-Caddy migration must accept only a root-owned hash readable by the configured web group")
	}
	if !strings.Contains(smoke, `== "root:$web_group:640"`) {
		t.Fatal("installed-host migration smoke must verify Apache Basic Auth file ownership and mode")
	}
	if !strings.Contains(smoke, `grep -Fq -- "$auth_user $auth_hash" "$caddy_route_path"`) ||
		!strings.Contains(smoke, `[bcrypt-redacted]`) {
		t.Fatal("installed-host migration smoke must verify the migrated Caddy route preserves its exact auth identity without logging the hash")
	}
	if !strings.Contains(smoke, `local service=$1 scheme=http`) ||
		!strings.Contains(smoke, `[[ $service != caddy.service ]] || scheme=https`) {
		t.Fatal("authenticated migration probes must use HTTPS directly for Caddy to avoid redirect credential loss")
	}
}

func TestCaddyLegacyViewCleanupNeverRemovesMountedSiteDocumentRoot(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	cleanupStart := strings.Index(source, "remove_legacy_view() {")
	if cleanupStart < 0 {
		t.Fatal("Caddy legacy-view cleanup function is missing")
	}
	cleanupEnd := strings.Index(source[cleanupStart:], "\n}\n")
	if cleanupEnd < 0 {
		t.Fatal("Caddy legacy-view cleanup function is unterminated")
	}
	cleanup := source[cleanupStart : cleanupStart+cleanupEnd]
	if !strings.Contains(cleanup, `remove_mount_unit "$old"`) ||
		!strings.Contains(cleanup, `mounted=$(host_mount_target "$view") || return 1`) ||
		!strings.Contains(cleanup, `if [[ $mounted != "$view" ]]; then`) ||
		!strings.Contains(cleanup, `remove_empty_view_directory "$old" || return 1`) {
		t.Fatal("Caddy legacy cleanup must only remove the detached mountpoint, never a source document root under the stable parent view")
	}
	if strings.Contains(cleanup, `remove_empty_view_directory "$view"`) {
		t.Fatal("Caddy legacy cleanup must never remove the stable parent that exposes the customer document root")
	}
	if !strings.Contains(source, `[[ ! -e $path && ! -L $path ]] && return 0`) ||
		!strings.Contains(source, `Caddy view path is not empty or could not be removed`) {
		t.Fatal("Caddy cleanup must accept absent paths but report unsafe or unremovable residual directories")
	}
}

func TestCaddyStoppedMigrationDefersNamespaceCheckUntilAfterStartup(t *testing.T) {
	helper := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	installer := string(mustReadTestFile(t, "install.sh"))
	for _, contract := range []string{
		"caddy_service_runtime_state() {",
		"--property=LoadState",
		"verify_migrated_view() {",
		"activate_migrated_routes() {",
		"[[ $allow_stopped == 1 ]]",
		"verify_managed_views() {",
		"if [[ $action == verify-views ]]; then",
	} {
		if !strings.Contains(helper, contract) {
			t.Errorf("Caddy migration lifecycle contract is missing %q", contract)
		}
	}
	migrate := strings.Index(installer, `migrate-legacy --defer-stopped`)
	if migrate < 0 {
		t.Fatal("installer must explicitly defer namespace verification for a confirmed stopped Caddy service")
	}
	restart := strings.Index(installer[migrate:], `systemctl restart caddy`)
	verify := strings.Index(installer[migrate:], `verify-views`)
	if restart < 0 || verify < 0 || verify < restart {
		t.Fatal("installer must defer inactive-service migration, restart Caddy, then verify all live views")
	}
	if !strings.Contains(helper, `remove_legacy_view "$site" || return 1`) ||
		!strings.Contains(helper, `stop_managed_mount "$view" || return 1`) ||
		!strings.Contains(helper, `start_managed_mount "$view" "$site_home" || return 1`) {
		t.Fatal("Caddy view reconciliation must propagate cleanup, stop, and start failures")
	}
}

func TestCaddyRouteIsRemovedBeforeItsViewMount(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	deleteStart := strings.Index(source, `if [[ $action == delete ]]; then`)
	if deleteStart < 0 {
		t.Fatal("Caddy route deletion branch is missing")
	}
	deleteEnd := strings.Index(source[deleteStart:], "\nsite=${2:-}")
	if deleteEnd < 0 {
		t.Fatal("Caddy route deletion branch is unterminated")
	}
	deletion := source[deleteStart : deleteStart+deleteEnd]
	removeRoute := strings.Index(deletion, `rm -f -- "$path"`)
	activate := strings.Index(deletion, `! validate_and_activate_caddy_after_route_delete`)
	removeView := strings.Index(deletion, `remove_view "$site"`)
	if removeRoute < 0 || activate < 0 || removeView < 0 || removeRoute > activate || activate > removeView {
		t.Fatal("Caddy must remove and activate the route before removing a per-site document-root view")
	}
	if !strings.Contains(deletion, `if ! remove_view "$site"; then`) {
		t.Fatal("Caddy must remove the per-site view only after route activation succeeds")
	}
	if !strings.Contains(source, `activate_caddy_after_route_delete() {
  systemctl reload "$service"
}`) {
		t.Fatal("routine route deletion must reload Caddy without restarting unrelated websites")
	}
	if strings.Contains(source, `systemctl restart "$service"`) ||
		strings.Contains(source, `/var/www/.stepanel-caddy-home`) {
		t.Fatal("route provisioning must preserve the running Caddy process and per-site filesystem isolation")
	}
	if !strings.Contains(source, `verify_caddy_view_visible "$view_root_path" "$site_home" || exit 1`) {
		t.Fatal("Caddy must verify the isolated mount through its live process namespace before route publication")
	}
	if !strings.Contains(source, `attach_caddy_view "$pid" "$start_time" "$source" "$view"`) ||
		!strings.Contains(source, `/usr/local/sbin/stepanel-root caddy-view-attach`) {
		t.Fatal("Caddy must attach a verified source with the root broker's mount namespace helper")
	}
	if !strings.Contains(source, `detach_caddy_view "$view" "$view" || return 1`) {
		t.Fatal("Caddy must detach only its verified live namespace view before removing the host mount")
	}
	if !strings.Contains(source, `nsenter --target "$pid" --mount -- mount -o remount,bind,nosymfollow "$view"`) ||
		!strings.Contains(source, `nsenter --target "$pid" --mount -- findmnt --mountpoint "$view" -no OPTIONS`) {
		t.Fatal("Caddy must apply and verify nosymfollow inside the live service mount namespace")
	}
	if strings.Contains(source, `printf '[Install]\nWantedBy=multi-user.target caddy.service\n'`) ||
		!strings.Contains(source, `systemctl --no-reload add-requires caddy.service "$unit"`) ||
		!strings.Contains(source, `unrequire_caddy_unit "$flags_unit"`) {
		t.Fatal("Caddy must require each view policy and remove that dependency before per-site cleanup")
	}
	if !strings.Contains(deletion[removeView:], `restore_caddy_route_after_failed_delete "$site" "$path" "$backup" "$view" "$site_home"`) {
		t.Fatal("failed Caddy view cleanup must restore the route and its protected view")
	}
	rollbackStart := strings.Index(source, "restore_caddy_route_after_failed_delete() {")
	if rollbackStart < 0 {
		t.Fatal("Caddy route delete rollback helper is missing")
	}
	rollbackEnd := strings.Index(source[rollbackStart:], "\n}\n")
	if rollbackEnd < 0 {
		t.Fatal("Caddy route delete rollback helper is unterminated")
	}
	rollback := source[rollbackStart : rollbackStart+rollbackEnd]
	if !strings.Contains(rollback, `mv -fT -- "$backup" "$path"`) ||
		!strings.Contains(rollback, `ensure_view "$site" "$site_home"`) ||
		!strings.Contains(rollback, `verify_caddy_view_visible "$view" "$site_home"`) {
		t.Fatal("Caddy route delete rollback must atomically restore, verify, and reactivate the protected route")
	}

	cleanupStart := strings.Index(source, "remove_mount_unit() {")
	if cleanupStart < 0 {
		t.Fatal("Caddy mount-unit cleanup function is missing")
	}
	cleanupEnd := strings.Index(source[cleanupStart:], "\n}\n")
	if cleanupEnd < 0 {
		t.Fatal("Caddy mount-unit cleanup function is missing or unterminated")
	}
	cleanup := source[cleanupStart : cleanupStart+cleanupEnd]
	disable := strings.Index(cleanup, `systemctl --no-reload disable "$flags_unit"`)
	stop := strings.Index(cleanup, `stop_managed_mount "$target"`)
	unrequire := strings.Index(cleanup, `unrequire_caddy_unit "$flags_unit"`)
	reloadBeforeDisable := -1
	reloadAfterDisable := -1
	if unrequire >= 0 {
		if relative := strings.Index(cleanup[unrequire:], "reload_mount_units"); relative >= 0 {
			reloadBeforeDisable = unrequire + relative
		}
	}
	if disable >= 0 {
		if relative := strings.Index(cleanup[disable:], "reload_mount_units"); relative >= 0 {
			reloadAfterDisable = disable + relative
		}
	}
	if disable < 0 || reloadBeforeDisable < 0 || reloadAfterDisable < 0 || stop < 0 || unrequire < 0 ||
		unrequire > reloadBeforeDisable || reloadBeforeDisable > disable || disable > reloadAfterDisable || reloadAfterDisable > stop {
		t.Fatal("Caddy must remove and reload the required policy edge before stopping its policy unit")
	}
}

func TestSiteHelperUsesAuthoritativeWebIdentityAndRejectsSymlinks(t *testing.T) {
	sourceBytes, err := os.ReadFile("deploy/integrations/stepanel-sitectl")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	for _, required := range []string{
		`STEPANEL_WEB_GROUP`,
		`STEPANEL_PHP_SOCKET_ROOT`,
		`find -P "$public_root" -xdev -path "$public_root/node_modules" -prune -o -type l`,
		`stepanel_site_location "$site"`,
	} {
		if !strings.Contains(source, required) {
			t.Fatalf("site helper is missing protection %q", required)
		}
	}
	if strings.Contains(source, "getent group www-data") || strings.Contains(source, "getent group apache") {
		t.Fatal("site helper independently guesses the web-server group")
	}
}

func mustReadTestFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// Routine route activation uses Caddy's graceful reload path, including when
// a per-site view mount was just added or removed. It must not restart the
// listener and interrupt unrelated sites.
func TestCaddyRouteActivationUsesGracefulReload(t *testing.T) {
	source := string(mustReadTestFile(t, "deploy/integrations/stepanel-caddy-vhostctl"))
	for _, function := range []string{
		"activate_caddy() {\n  systemctl reload \"$service\"\n}",
		"activate_caddy_after_route_delete() {\n  systemctl reload \"$service\"\n}",
	} {
		if !strings.Contains(source, function) {
			t.Errorf("Caddy route activation must use the graceful reload path:\n%s", function)
		}
	}
	if strings.Contains(source, `systemctl restart "$service"`) {
		t.Error("routine Caddy route activation must not restart the shared service")
	}
	for _, unguarded := range []string{"|| ! activate_caddy; then", "! activate_caddy_after_route_delete; then"} {
		if strings.Contains(source, unguarded) {
			t.Errorf("route changes must use the checked activation wrapper, found %q", unguarded)
		}
	}
}

// The root broker runs stepanel-sitectl with ProtectSystem=strict, where the
// distribution's PHP-FPM error log under /var/log is read-only. php-fpm opens
// that log even in test mode, so checking the shared pools against the main
// config failed every site creation; the check must use its own config.
func TestSharedPHPFPMPoolCheckWorksInTheBrokerSandbox(t *testing.T) {
	sitectl := string(mustReadTestFile(t, "deploy/integrations/stepanel-sitectl"))
	start := strings.Index(sitectl, "validate_shared_pools() {")
	if start < 0 {
		t.Fatal("stepanel-sitectl has no validate_shared_pools function")
	}
	end := strings.Index(sitectl[start:], "\n}\n")
	check := sitectl[start : start+end]
	for _, want := range []string{`-tt --fpm-config "$test_config"`, `error_log = syslog`, `log_level = warning`, `include = %s/*.conf`} {
		if !strings.Contains(check, want) {
			t.Errorf("shared pool check lacks %q", want)
		}
	}
	if strings.Contains(sitectl, `"$validator" -tt >`) {
		t.Error("stepanel-sitectl still checks a shared pool against the distribution's main config")
	}
	broker := string(mustReadTestFile(t, "deploy/stepanel-root-broker.service"))
	if !strings.Contains(broker, "ProtectSystem=strict") {
		t.Skip("the broker is no longer sandboxed; revisit this contract")
	}
	for _, line := range strings.Split(broker, "\n") {
		if strings.HasPrefix(line, "ReadWritePaths=") && strings.Contains(line, " /var/log ") {
			t.Error("the broker must not get all of /var/log just for the PHP-FPM check")
		}
	}
}
