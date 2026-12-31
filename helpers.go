package stepanel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	h "github.com/cyberducttape/StePanel/internal/helper"
	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// Operation-specific timeout classes (re-exported from internal/helper)
const (
	helperConfigMutationTimeout     = h.ConfigMutationTimeout
	helperServiceLifecycleTimeout   = h.ServiceLifecycleTimeout
	helperPackageBuildTimeout       = h.PackageBuildTimeout
	helperDatabaseOperationTimeout  = h.DatabaseOperationTimeout
	helperContainerOperationTimeout = h.ContainerOperationTimeout
	helperBackupRestoreTimeout      = h.BackupRestoreTimeout
)

func runBoundedCommand(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	return h.RunBoundedCommand(ctx, cmd)
}

func runBoundedCommandLimit(ctx context.Context, cmd *exec.Cmd, limit int) ([]byte, error) {
	return h.RunBoundedCommandLimit(ctx, cmd, limit)
}

// runCappedToFile streams cmd's stdout into file and returns at most
// stderrLimit bytes of its stderr.
func runCappedToFile(ctx context.Context, cmd *exec.Cmd, file *os.File, stderrLimit int) ([]byte, error) {
	return h.RunCappedToFile(ctx, cmd, file, stderrLimit)
}

// runCappedSeparate returns cmd's stdout and stderr separately, each capped.
func runCappedSeparate(ctx context.Context, cmd *exec.Cmd, stdoutLimit, stderrLimit int) ([]byte, []byte, error) {
	return h.RunCappedSeparate(ctx, cmd, stdoutLimit, stderrLimit)
}

func runBoundedCommandInput(ctx context.Context, cmd *exec.Cmd, input io.Reader) ([]byte, error) {
	return h.RunBoundedCommandInput(ctx, cmd, input)
}

func helperCommandContext(ctx context.Context, cfg Config, path string, args ...string) *exec.Cmd {
	return h.HelperCommandContext(ctx, cfg.Sudo, path, args...)
}

func safePath(root string, parts ...string) (string, error) {
	return h.SafePath(root, parts...)
}

// existingManagedSiteRoot resolves a site only after discovering its directory
// entry beneath the configured sites root. This keeps request-derived names out
// of filesystem lookups and also rejects symlinked site roots.
func existingManagedSiteRoot(webRoot, site string) (string, error) {
	if safeUser(site) == "" || strings.Contains(site, string(filepath.Separator)) {
		return "", errors.New("invalid site name")
	}
	sitesRoot, err := safePath(webRoot, "sites")
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(sitesRoot)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != site {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("managed site root is not a directory")
		}
		return filepath.Join(sitesRoot, entry.Name()), nil
	}
	return "", os.ErrNotExist
}

// existingManagedSiteRoots resolves every managed site root from a single
// scan of the sites directory, applying the same checks as
// existingManagedSiteRoot. The error for an entry that is not a usable site
// directory is reported per site, so one bad entry does not hide the rest.
func existingManagedSiteRoots(webRoot string) (map[string]string, map[string]error, error) {
	return existingManagedSiteRootsContext(context.Background(), webRoot)
}

func existingManagedSiteRootsContext(ctx context.Context, webRoot string) (map[string]string, map[string]error, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	sitesRoot, err := safePath(webRoot, "sites")
	if err != nil {
		return nil, nil, err
	}
	entries, err := os.ReadDir(sitesRoot)
	if err != nil {
		return nil, nil, err
	}
	roots := make(map[string]string, len(entries))
	problems := map[string]error{}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if safeUser(entry.Name()) == "" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			problems[entry.Name()] = err
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			problems[entry.Name()] = errors.New("managed site root is not a directory")
			continue
		}
		roots[entry.Name()] = filepath.Join(sitesRoot, entry.Name())
	}
	return roots, problems, nil
}

func existingManagedSitePublicRoot(webRoot, site string) (string, error) {
	siteRoot, err := existingManagedSiteRoot(webRoot, site)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(siteRoot)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != "public" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("managed site public root is not a directory")
		}
		return filepath.Join(siteRoot, entry.Name()), nil
	}
	return "", os.ErrNotExist
}

func managedSiteFileExists(cfg Config, site, directory, filename string) (bool, error) {
	if filename == "" || filepath.Base(filename) != filename {
		return false, errors.New("invalid managed site filename")
	}
	root, err := existingManagedDocRoot(cfg, site)
	if err != nil {
		return false, err
	}
	if directory != "" {
		root, err = safePath(root, directory)
		if err != nil {
			return false, err
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Name() != filename {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return false, err
		}
		return info.Mode()&os.ModeSymlink == 0 && !info.IsDir(), nil
	}
	return false, nil
}

// existingRegularEntry resolves a named file only through the trusted
// directory entry returned by ReadDir. It is used for managed configuration
// roots where the requested basename is still supplied by an HTTP path.
func existingRegularEntry(root, name string) (string, error) {
	if name == "" || filepath.Base(name) != name {
		return "", errors.New("invalid managed filename")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != name {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", errors.New("managed entry is not a regular file")
		}
		return filepath.Join(root, entry.Name()), nil
	}
	return "", os.ErrNotExist
}

func runHelperCommand(ctx context.Context, cfg Config, path string, args ...string) error {
	if cfg.Production {
		return errors.New("production helper has no typed root-broker operation")
	}
	return h.RunHelperCommand(ctx, cfg.Sudo, path, args...)
}

func runHelperCommandWithTimeout(ctx context.Context, cfg Config, timeout time.Duration, path string, args ...string) error {
	if cfg.Production {
		return errors.New("production helper has no typed root-broker operation")
	}
	return h.RunHelperCommandWithTimeout(ctx, cfg.Sudo, path, timeout, args...)
}

func runAllowlistedHelperOutput(ctx context.Context, cfg Config, input []byte, path string, args ...string) ([]byte, error, bool) {
	if cfg.Production {
		return nil, errors.New("production helper has no typed root-broker operation"), true
	}
	cmd := helperCommandContext(ctx, cfg, path, args...)
	if input == nil {
		output, err := runBoundedCommand(ctx, cmd)
		return output, err, true
	}
	output, err := runBoundedCommandInput(ctx, cmd, bytes.NewReader(input))
	return output, err, true
}

// runTypedSiteMutation sends site isolation/configuration changes through the
// concrete root-broker protocol. It is deliberately separate from the
// compatibility helper bridge so production call sites cannot silently turn a
// typed operation back into arbitrary helper argv.
func runTypedSiteMutation(ctx context.Context, cfg Config, request rootbroker.SiteRequest) error {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "site", Site: &request})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func runTypedAppOperation(ctx context.Context, cfg Config, request rootbroker.AppRequest) error {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "app", App: &request})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func runTypedVhostOperation(ctx context.Context, cfg Config, request rootbroker.VhostRequest) error {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "vhost", Vhost: &request})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func runTypedVhostOperationInput(ctx context.Context, cfg Config, request rootbroker.VhostRequest) error {
	return runTypedVhostOperation(ctx, cfg, request)
}

func runTypedProxyOperation(ctx context.Context, cfg Config, request rootbroker.ProxyRequest) error {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "proxy", Proxy: &request})
	if err != nil {
		return err
	}
	if !response.OK {
		return errors.New(response.Error)
	}
	return nil
}

func runTypedResourceOperation(ctx context.Context, cfg Config, request rootbroker.ResourceRequest) (string, error) {
	client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
	if err != nil {
		return "", err
	}
	response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "resource", Resource: &request})
	if err != nil {
		return "", err
	}
	if !response.OK {
		return "", errors.New(response.Error)
	}
	var details rootbroker.ResourceResponse
	if err := json.Unmarshal(response.Details, &details); err != nil {
		return "", err
	}
	return details.Output, nil
}

func runVhostMutation(ctx context.Context, cfg Config, action string, args ...string) error {
	if cfg.Production {
		request := rootbroker.VhostRequest{Action: action, WebServer: cfg.WebServer}
		switch action {
		case "apply":
			if len(args) != 2 {
				return errors.New("invalid vhost apply arguments")
			}
			request.Site, request.Domain = args[0], args[1]
		case "apply-auth":
			if len(args) != 4 {
				return errors.New("invalid vhost auth arguments")
			}
			request.Site, request.Domain, request.BasicAuthUser, request.BasicAuthHash = args[0], args[1], args[2], args[3]
		case "suspend", "resume":
			if len(args) != 2 {
				return errors.New("invalid vhost suspension arguments")
			}
			request.Site, request.Domain = args[0], args[1]
		case "import-htaccess":
			return errors.New("use runTypedVhostOperationInput for htaccess imports")
		case "delete":
			if len(args) != 1 {
				return errors.New("invalid vhost delete arguments")
			}
			return deleteSiteRoute(ctx, cfg, args[0], "", "")
		default:
			return errors.New("unsupported vhost action")
		}
		return runTypedVhostOperation(ctx, cfg, request)
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperConfigMutationTimeout, cfg.VHostCtl, append([]string{action}, args...)...)
}

func runVhostBatchMutation(ctx context.Context, cfg Config, site string, domains []string) error {
	if len(domains) < 2 || len(domains) > maxRouteBatchDomains {
		return errors.New("invalid route batch size")
	}
	if cfg.Production {
		return runTypedVhostOperation(ctx, cfg, rootbroker.VhostRequest{Action: "apply-batch", Site: site, Domains: append([]string(nil), domains...), WebServer: cfg.WebServer})
	}
	cmd := helperCommandContext(ctx, cfg, cfg.VHostCtl, "apply-batch", site)
	input := strings.Join(domains, "\n") + "\n"
	output, err := runBoundedCommandInput(ctx, cmd, strings.NewReader(input))
	if err != nil {
		return fmt.Errorf("vhost batch helper failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// runVhostBatchVerification checks whether a complete grouped activation is
// already live. It is intentionally read-only: a partial or unavailable
// result causes the caller to attempt the normal all-or-nothing batch helper.
func runVhostBatchVerification(ctx context.Context, cfg Config, site string, domains []string) error {
	if len(domains) < 2 || len(domains) > maxRouteBatchDomains {
		return errors.New("invalid route batch size")
	}
	if cfg.Production {
		return runTypedVhostOperation(ctx, cfg, rootbroker.VhostRequest{Action: "verify-batch", Site: site, Domains: append([]string(nil), domains...), WebServer: cfg.WebServer})
	}
	cmd := helperCommandContext(ctx, cfg, cfg.VHostCtl, "verify-batch", site)
	input := strings.Join(domains, "\n") + "\n"
	output, err := runBoundedCommandInput(ctx, cmd, strings.NewReader(input))
	if err != nil {
		return fmt.Errorf("vhost batch verification failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func runProxyMutation(ctx context.Context, cfg Config, action string, args ...string) error {
	if cfg.Production {
		request := rootbroker.ProxyRequest{Action: action, WebServer: cfg.WebServer}
		switch action {
		case "apply":
			if len(args) != 3 {
				return errors.New("invalid proxy apply arguments")
			}
			request.Site, request.Domain, request.Backend = args[0], args[1], args[2]
		case "delete":
			if len(args) != 1 {
				return errors.New("invalid proxy delete arguments")
			}
			return deleteProxyRoute(ctx, cfg, args[0], "", "")
		case "reload":
			if len(args) != 0 {
				return errors.New("invalid proxy reload arguments")
			}
		default:
			return errors.New("unsupported proxy action")
		}
		return runTypedProxyOperation(ctx, cfg, request)
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperConfigMutationTimeout, cfg.ProxyCtl, append([]string{action}, args...)...)
}

// deleteSiteRoute removes a managed site route file. A caller fenced only by
// the owning site's lease names that site and the route's domain: the broker
// admits the site's lease only for exactly the file the site's apply writes
// for that domain, and the helper refuses a file that serves another domain.
// A caller holding the route's own "vhost:<name>" lease may omit both.
func deleteSiteRoute(ctx context.Context, cfg Config, name, site, domain string) error {
	if (site == "") != (domain == "") {
		return errors.New("a route deletion names both its site and domain, or neither")
	}
	domain = strings.ToLower(domain)
	if cfg.Production {
		return runTypedVhostOperation(ctx, cfg, rootbroker.VhostRequest{Action: "delete", WebServer: cfg.WebServer, Name: name, Site: site, Domain: domain})
	}
	args := []string{"delete", name}
	if domain != "" {
		args = append(args, domain)
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperConfigMutationTimeout, cfg.VHostCtl, args...)
}

// deleteProxyRoute is deleteSiteRoute for managed reverse-proxy files, whose
// exact lease is "proxy:<name>".
func deleteProxyRoute(ctx context.Context, cfg Config, name, site, domain string) error {
	if (site == "") != (domain == "") {
		return errors.New("a proxy deletion names both its site and domain, or neither")
	}
	domain = strings.ToLower(domain)
	if cfg.Production {
		return runTypedProxyOperation(ctx, cfg, rootbroker.ProxyRequest{Action: "delete", WebServer: cfg.WebServer, Name: name, Site: site, Domain: domain})
	}
	args := []string{"delete", name}
	if domain != "" {
		args = append(args, domain)
	}
	return runHelperCommandWithTimeout(ctx, cfg, helperConfigMutationTimeout, cfg.ProxyCtl, args...)
}

func runRunnerBuild(ctx context.Context, cfg Config, request rootbroker.RunnerRequest) error {
	if cfg.Production {
		client, err := rootbroker.NewClient("/usr/local/sbin/stepanel-root", cfg.WebRoot)
		if err != nil {
			return err
		}
		response, err := client.Execute(ctx, &rootbroker.Request{RequestType: "runner", Runner: &request})
		if err != nil {
			return err
		}
		if !response.OK {
			return errors.New(response.Error)
		}
		return nil
	}
	if request.Action == "artifact-cleanup" {
		return removeSiteBuildArtifactFor(cfg, request.Site)
	}
	return runHelperCommand(ctx, cfg, cfg.RunnerCtl, "build", request.Site, request.Image, request.Root, request.Script,
		itoa(request.CPUPercent), itoa(request.MemoryMB), itoa(request.TasksMax), request.NetworkMode, strconv.FormatInt(request.MaxImageBytes, 10))
}

func openRegularNoFollow(path string, expected os.FileInfo) (*os.File, os.FileInfo, error) {
	return h.OpenRegularNoFollow(path, expected)
}

func openWriteNoFollow(path string, mode os.FileMode) (*os.File, error) {
	return h.OpenWriteNoFollow(path, mode)
}

func sameFileInfo(a, b os.FileInfo) bool {
	return h.SameFileInfo(a, b)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	return h.WriteAtomic(path, data, mode)
}

func ensureInside(root, target string) error {
	return h.EnsureInside(root, target)
}

func rejectSymlinkParents(path, root string) error {
	return h.RejectSymlinkParents(path, root)
}

func acquireProcessLock(path string) (*os.File, error) {
	return h.AcquireProcessLock(path)
}
