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
