package stepanel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// siteJobApp is siteRequestApp with a helper that records that it ran.
func siteJobApp(t *testing.T) (*App, func() bool) {
	t.Helper()
	app := siteRequestApp(t)
	root := t.TempDir()
	marker, helper := filepath.Join(root, "ran"), filepath.Join(root, "helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	app.Config.AppCtl, app.Config.SiteCtl, app.Config.WPCLI, app.Config.AppRoot = helper, helper, helper, root
	app.Config.GitAllowedHosts, app.Config.RunnerAllowedRegistries = "github.com", "ghcr.io"
	docRoot := filepath.Join(app.Config.WebRoot, "sites", "shop", "public")
	for _, name := range []string{"composer.json", "package.json", "wp-config.php"} {
		if err := os.WriteFile(filepath.Join(docRoot, name), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return app, func() bool { _, err := os.Stat(marker); return err == nil }
}

func siteJobCases() map[string]func(*App, siteOperationPrincipal) error {
	run := func(execute func(*App, context.Context, siteOperationCommand, siteOperationPrincipal) ([]byte, error), operation, path, body string) func(*App, siteOperationPrincipal) error {
		return func(app *App, principal siteOperationPrincipal) error {
			_, err := execute(app, context.Background(), siteOperationCommand{Operation: operation, Path: path, Site: "shop", Body: []byte(body)}, principal)
			return err
		}
	}
	image := "ghcr.io/example/build@sha256:" + strings.Repeat("a", 64)
	return map[string]func(*App, siteOperationPrincipal) error{
		"composer": run(executeComposerInstallCommand, "composer.install", "/api/composer/shop/install", `{}`),
		"node":     run(executeNodeToolingCommand, "node.tooling", "", `{"site":"shop","package_manager":"npm","action":"install"}`),
		"python":   run(executePythonDeploymentCommand, "python.deploy", "", `{"site":"shop","version":"3.13","entrypoint":"app:app","port":8000,"workers":1}`),
		"runner":   run(executeRunnerBuildCommand, "runner.build", "", `{"site":"shop","image":"`+image+`","commands":["true"]}`),
		"git":      run(executeGitDeployCommand, "git.deploy", "", `{"site":"shop","repository":"https://github.com/example/shop.git","ref":"main"}`),
		"release":  run(executeReleasePipelineCommand, "release.pipeline", "", `{"site":"shop","repository":"https://github.com/example/shop.git","ref":"main","image":"`+image+`","commands":["true"]}`),
	}
}

// A queued job that waited while its site was unassigned or deleted must not
// touch the site, which may already be somebody else's.
func TestSiteJobStopsWhenAccessEndsWhileWaiting(t *testing.T) {
	changes := map[string]func(*testing.T, *App){
		"unassigned": func(t *testing.T, app *App) {
			if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
				t.Fatal(err)
			}
		},
		"reassigned": func(t *testing.T, app *App) {
			if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
				t.Fatal(err)
			}
			seedInterruptionAccount(t, app.Accounts, "mallory", "starter", []string{"shop"})
		},
		"deleted": func(t *testing.T, app *App) {
			if err := os.RemoveAll(filepath.Join(app.Config.WebRoot, "sites", "shop")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, job := range siteJobCases() {
		for change, apply := range changes {
			t.Run(name+"/"+change, func(t *testing.T) {
				app, ran := siteJobApp(t)
				release := holdLocalSiteLock(t, app, "shop")
				done := make(chan error, 1)
				go func() {
					// Past the lock a job may need parts this app lacks.
					defer func() {
						if failure := recover(); failure != nil {
							done <- fmt.Errorf("job went on without access: %v", failure)
						}
					}()
					done <- job(app, siteOperationPrincipal{Actor: "alice", TenantID: "alice", TenantBound: true})
				}()
				select {
				case err := <-done:
					t.Fatalf("job did not wait for the site lock: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
				apply(t, app)
				release()
				select {
				case err := <-done:
					if err == nil || !strings.Contains(err.Error(), errSiteUnavailable.Error()) {
						t.Errorf("error = %v, want %v", err, errSiteUnavailable)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("job did not finish")
				}
				if ran() {
					t.Fatal("the job changed a site its requester lost")
				}
				if held := app.siteOperations.Len(); held != 0 {
					t.Fatalf("%d locks are still held after a refusal", held)
				}
			})
		}
	}
}

// The same capability still works while nothing changed, for the customer and
// for the administrator.
func TestAuthorizedSiteLockKeepsValidAccess(t *testing.T) {
	app, _ := siteJobApp(t)
	for _, actor := range []string{"alice", "admin"} {
		access, err := app.authorizeDurableSiteJob("shop", actor, false)
		if err != nil {
			t.Fatal(err)
		}
		_, release, err := app.acquireAuthorizedSiteLock(t.Context(), actor, access)
		if err != nil {
			t.Fatalf("%s: %v", actor, err)
		}
		release()
	}
	// An administrator's job was meant for the tenant it was queued for.
	access, err := app.authorizeDurableSiteJob("shop", "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.acquireAuthorizedSiteLock(t.Context(), "admin", access); !errors.Is(err, errSiteUnavailable) {
		t.Fatalf("error = %v, want errSiteUnavailable", err)
	}
}

// Disabling a webhook, rotating its secret or narrowing its allowlists also
// stops a delivery that already waits for the site.
func TestWebhookDeploymentStopsWhenWebhookChangesWhileWaiting(t *testing.T) {
	set := func(app *App, secret, ref string) error {
		return app.Webhooks.SetWebhookConfig("shop", secret, []string{"https://github.com/example/shop"}, []string{ref})
	}
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for name, change := range map[string]func(*App) error{
		"unchanged": func(*App) error { return nil },
		"disabled":  func(app *App) error { return app.Webhooks.DisableWebhookConfig("shop") },
		"rotated":   func(app *App) error { return set(app, second, "main") },
		"narrowed":  func(app *App) error { return set(app, first, "release") },
	} {
		t.Run(name, func(t *testing.T) {
			app, _ := siteJobApp(t)
			db, err := openControlPlaneDB(filepath.Join(t.TempDir(), "control-plane.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			app.Webhooks = NewWebhookConfigStore(db)
			if err := app.Webhooks.InitializeSchema(); err != nil {
				t.Fatal(err)
			}
			if err := set(app, first, "main"); err != nil {
				t.Fatal(err)
			}
			stored, err := app.Webhooks.GetWebhookConfig("shop")
			if err != nil {
				t.Fatal(err)
			}
			stored.Site = "shop"
			webhook := newAuthenticatedWebhook(stored)
			requester := durableSiteRequester{a: app, principal: siteOperationPrincipal{Actor: "webhook", TenantID: "alice", TenantBound: true, Webhook: &webhook}}
			if err := change(app); err != nil {
				t.Fatal(err)
			}
			_, release, err := app.acquireRequesterSiteLock(t.Context(), requester, "shop")
			if name == "unchanged" {
				if err != nil {
					t.Fatal(err)
				}
				release()
				return
			}
			if !errors.Is(err, errSiteUnavailable) {
				t.Fatalf("error = %v, want errSiteUnavailable", err)
			}
		})
	}
}

func TestWordPressActionStopsWhenAccessEndsWhileWaiting(t *testing.T) {
	app, ran := siteJobApp(t)
	c := siteRequestCase{http.MethodPost, "/api/wordpress/shop", `{"action":"update_core"}`,
		func(a *App) http.HandlerFunc { return a.wordpressAction }, nil}
	release := holdLocalSiteLock(t, app, "shop")
	status := make(chan int, 1)
	go func() { status <- c.send(app, "alice").Code }()
	time.Sleep(100 * time.Millisecond)
	if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
		t.Fatal(err)
	}
	release()
	if got := <-status; got != http.StatusNotFound || ran() {
		t.Fatalf("status %d, WP-CLI ran = %v; want 404 and no run", got, ran())
	}
}

// withdrawnRequester had access when an operation started and no longer has it
// for lost by the time the operation holds its locks.
type withdrawnRequester struct {
	siteRequester
	lost string
}

func (w withdrawnRequester) canAccess(site string) bool {
	return site != w.lost && w.siteRequester.canAccess(site)
}

func wantSiteOperationFailure(t *testing.T, err error, status int, message string) {
	t.Helper()
	var failure *siteOperationError
	if !errors.As(err, &failure) || failure.status != status || !strings.Contains(failure.message, message) {
		t.Fatalf("error = %v, want HTTP %d %q", err, status, message)
	}
}

func TestStagingCreationStopsWhenEitherSiteIsLost(t *testing.T) {
	for _, lost := range []string{"example", "example-staging"} {
		t.Run(lost, func(t *testing.T) {
			f := newInterruptionFixture(t)
			f.writeSite(t, versionOne)
			app, vhostLog := stagingRestoreApp(t, f, false)
			requester := withdrawnRequester{durableSiteRequester{a: app, principal: siteOperationPrincipal{Actor: "admin"}}, lost}
			_, err := app.createStaging(t.Context(), requester, StagingRequest{Source: "example", Site: "example-staging", Domain: "staging.example.org"})
			wantSiteOperationFailure(t, err, http.StatusConflict, "site access or domain ownership changed")
			if _, err := os.Stat(vhostLog); err == nil {
				t.Fatal("a route was published for a site its requester lost")
			}
		})
	}
}

func TestRestoreToStagingStopsWhenTheTargetIsLost(t *testing.T) {
	f := newInterruptionFixture(t)
	f.writeSite(t, versionOne)
	backup := filepath.Join(f.cfg.BackupRoot, f.backup(t))
	app, vhostLog := stagingRestoreApp(t, f, false)
	requester := withdrawnRequester{durableSiteRequester{a: app, principal: siteOperationPrincipal{Actor: "admin"}}, "example-staging"}
	_, err := app.restoreBackupToStaging(t.Context(), requester, RestoreToStagingRequest{Site: "example-staging", Backup: filepath.Base(backup), Domain: "staging.example.org"}, backup)
	wantSiteOperationFailure(t, err, http.StatusUnprocessableEntity, "invalid restore destination")
	if _, err := os.Stat(vhostLog); err == nil {
		t.Fatal("a route was published for a site its requester lost")
	}
}

func TestStagingPromotionStopsWhenEitherSiteIsLost(t *testing.T) {
	for _, lost := range []string{"shop", "shop-stg"} {
		t.Run(lost, func(t *testing.T) {
			f := newPromotionFixture(t)
			requester := withdrawnRequester{durableSiteRequester{a: f.app, principal: siteOperationPrincipal{Actor: "admin"}}, lost}
			_, err := f.app.promoteStaging(t.Context(), requester, stagingPromotionRequest{Source: "shop-stg", Site: "shop"})
			wantSiteOperationFailure(t, err, http.StatusForbidden, "access is no longer active")
			if f.host.backups != 0 || f.production(t, "index.php") != "production" {
				t.Fatal("the production site was touched")
			}
		})
	}
}

// Requests that wait for the site while it goes to another customer must not
// change what is now that customer's.
func TestSiteRequestStopsWhenSiteIsReassignedWhileWaiting(t *testing.T) {
	const route = "site-shop-example_com.caddy"
	cases := map[string]struct {
		status  int
		request func(*App) siteRequestCase
		changed func(*testing.T, *App) bool
	}{
		"file change": {http.StatusNotFound, func(app *App) siteRequestCase {
			return siteRequestCase{http.MethodPost, "/", "", func(a *App) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					access, ok := a.requireSiteAccess(w, r, "shop", "denied", http.StatusForbidden)
					if !ok {
						return
					}
					a.siteFilesMutate(w, r, access, "site.files.mkdir", "planted", func(context.Context) error {
						return os.Mkdir(filepath.Join(a.Config.WebRoot, "sites", "shop", "public", "planted"), 0750)
					})
				}
			}, nil}
		}, func(t *testing.T, app *App) bool {
			_, err := os.Stat(filepath.Join(app.Config.WebRoot, "sites", "shop", "public", "planted"))
			return err == nil
		}},
		"domain settings": {http.StatusNotFound, func(app *App) siteRequestCase {
			return siteRequestCase{http.MethodPost, "/api/sites/domain-connection/shop", `{"domain":"example.com","network_mode":"proxy"}`,
				func(a *App) http.HandlerFunc { return a.domainConnectionStatus }, nil}
		}, func(t *testing.T, app *App) bool {
			stored, _ := app.Routes.get(route)
			return stored.NetworkMode == domainNetworkProxy
		}},
		"route deletion": {http.StatusForbidden, func(app *App) siteRequestCase {
			return siteRequestCase{http.MethodDelete, "/api/sites/" + route, `{"preview_token":"stale"}`,
				func(a *App) http.HandlerFunc { return a.siteManage }, nil}
		}, func(t *testing.T, app *App) bool {
			_, err := os.Stat(filepath.Join(app.Config.VHostRoot, route))
			return err != nil
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			app := siteRequestApp(t)
			app.Config.WebServer, app.Config.VHostRoot = "caddy", t.TempDir()
			if err := os.WriteFile(filepath.Join(app.Config.VHostRoot, route), []byte("example.com {\n}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			routes, err := OpenRouteStore(filepath.Join(t.TempDir(), "routes.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := routes.save(routeState(route, "shop", "example.com", "applied")); err != nil {
				t.Fatal(err)
			}
			app.Routes = routes
			release := holdLocalSiteLock(t, app, "shop")
			type answer struct {
				code int
				body string
			}
			done := make(chan answer, 1)
			go func() {
				response := c.request(app).send(app, "alice")
				done <- answer{response.Code, response.Body.String()}
			}()
			select {
			case got := <-done:
				t.Fatalf("request did not wait for the site lock: %+v", got)
			case <-time.After(100 * time.Millisecond):
			}
			if _, err := app.Accounts.Update("alice", "starter", []string{}); err != nil {
				t.Fatal(err)
			}
			seedInterruptionAccount(t, app.Accounts, "mallory", "starter", []string{"shop"})
			release()
			if got := <-done; got.code != c.status {
				t.Errorf("status %d, want %d: %s", got.code, c.status, got.body)
			}
			if c.changed(t, app) {
				t.Fatal("the request changed another customer's site")
			}
		})
	}
}
