package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/rootbroker"
)

// errAppPortTaken is returned when an application may not use a port.
var errAppPortTaken = errors.New("application port is not available")

// errAppPortOwnershipUnknown is returned while a manifest cannot be read:
// the port it named is unknown, so no port is assigned until it is repaired.
var errAppPortOwnershipUnknown = errors.New("application port ownership is unknown")

// appPortListening reports whether something accepts connections on the
// loopback port. Tests replace it so they do not depend on the host.
var appPortListening = realAppPortListening

// requireAppPortRouting refuses native production app changes unless the
// root-owned routing service and its complete current nftables ruleset are
// active. Containers are evaluation-only and already report that limitation
// through production readiness.
func requireAppPortRouting(ctx context.Context, cfg Config) error {
	if !cfg.Production || detectContainerRuntime() != "" {
		return nil
	}
	return runTypedAppOperation(ctx, cfg, rootbroker.AppRequest{Action: "ports-check"})
}

func realAppPortListening(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 300*time.Millisecond)
		if err == nil {
			_ = conn.Close() // best-effort: probe connection carries no data
			return true
		}
	}
	return false
}

// Application kinds that own ports. A Node application's manifest and its
// rollback manifest belong to one application, so they may share a port.
const (
	appPortKindNode   = "node"
	appPortKindPython = "python"
)

// appPortOwner is one port claim found in the application state directory.
type appPortOwner struct {
	site, kind string
	rollback   bool
	port       int
}

// appPortOwners reads every Node manifest (<site>.json), Node rollback
// manifest (<site>.json.bak) and Python manifest (python/<site>.json, or the
// legacy <site>-python.json not yet migrated). A file's site field must match
// the site its name implies, which also tells a legacy Python manifest from
// the Node manifest of a site whose name ends -python.
func appPortOwners(cfg Config) ([]appPortOwner, error) {
	owners, err := appRootPortOwners(cfg)
	if err != nil {
		return nil, err
	}
	pythonOwners, err := pythonPortOwners(cfg)
	if err != nil {
		return nil, err
	}
	return append(owners, pythonOwners...), nil
}

func pythonPortOwners(cfg Config) ([]appPortOwner, error) {
	dir := filepath.Join(cfg.AppRoot, pythonManifestDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect Python application manifests: %w", err)
	}
	var owners []appPortOwner
	for _, entry := range entries {
		name := entry.Name()
		site, ok := strings.CutSuffix(name, ".json")
		if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() || !ok || safeUser(site) != site || site == "" {
			continue
		}
		path, err := safePath(dir, name)
		if err != nil {
			continue
		}
		data, err := readStateFile(path, maxAppStateFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read Python application manifest %s: %w", name, err)
		}
		var manifest struct {
			Site          string `json:"site"`
			Port          int    `json:"port"`
			PreviousPorts []int  `json:"previous_ports"`
			PreviousPort  int    `json:"previous_port"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil || manifest.Site != site || manifest.Port < 1 || manifest.Port > 65535 || manifest.PreviousPort < 0 || manifest.PreviousPort > 65535 {
			return nil, fmt.Errorf("%w: Python application manifest %s is unreadable, names another site or has no valid port", errAppPortOwnershipUnknown, name)
		}
		owners = append(owners, appPortOwner{site: site, kind: appPortKindPython, port: manifest.Port})
		reservations := append(manifest.PreviousPorts, manifest.PreviousPort)
		for _, port := range reservations {
			if port == 0 {
				continue
			}
			if port < 1024 || port > 65535 {
				return nil, fmt.Errorf("%w: Python application manifest %s has invalid previous port ownership", errAppPortOwnershipUnknown, name)
			}
			if port != manifest.Port {
				owners = append(owners, appPortOwner{site: site, kind: appPortKindPython, port: port})
			}
		}
	}
	return owners, nil
}

func appRootPortOwners(cfg Config) ([]appPortOwner, error) {
	entries, err := os.ReadDir(cfg.AppRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect application manifests: %w", err)
	}
	var owners []appPortOwner
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() || !(strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".json.bak")) {
			continue
		}
		path, err := safePath(cfg.AppRoot, name)
		if err != nil {
			continue
		}
		data, err := readStateFile(path, maxAppStateFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read application manifest %s: %w", name, err)
		}
		var manifest struct {
			Site string `json:"site"`
			Port int    `json:"port"`
		}
		if err := json.Unmarshal(data, &manifest); err != nil {
			// A corrupt manifest may have named a port that another
			// application must not take, so ownership is unknown: refuse
			// to decide until it is repaired or removed.
			return nil, fmt.Errorf("%w: application manifest %s is unreadable: %v", errAppPortOwnershipUnknown, name, err)
		}
		owner := appPortOwner{site: manifest.Site, kind: appPortKindNode, port: manifest.Port}
		// A manifest whose name is a site but whose content names another
		// site, no site, or no valid port is damaged, not unrelated: the port
		// it should name is unknown, so no port is assigned until it is
		// repaired. A legacy Python manifest (<site>-python.json naming
		// <site>) is the one file whose name and site differ by design.
		stem := strings.TrimSuffix(strings.TrimSuffix(name, ".bak"), ".json")
		switch {
		case strings.HasSuffix(name, ".json.bak"):
			owner.rollback = true
		case strings.HasSuffix(name, "-python.json") && manifest.Site == strings.TrimSuffix(name, "-python.json"):
			owner.kind = appPortKindPython
			stem = manifest.Site
		}
		if safeUser(stem) != stem || stem == "" {
			continue
		}
		if manifest.Site != stem || manifest.Port < 1 || manifest.Port > 65535 {
			return nil, fmt.Errorf("%w: application manifest %s names site %q and port %d", errAppPortOwnershipUnknown, name, manifest.Site, manifest.Port)
		}
		owners = append(owners, owner)
	}
	return owners, nil
}

// appPortConflict refuses a port that any other application names: another
// site's Node, Node rollback or Python manifest, or the same site's
// application of the other kind. One site can then never take over (or later
// roll back onto) another application's backend. Unless this application
// already runs there, it also refuses a port something else is listening on,
// such as the panel, a database or another service, because a proxy to the
// port would expose that listener.
func appPortConflict(cfg Config, site, kind string, port int) error {
	if safeUser(site) == "" || port < 1 || port > 65535 || (kind != appPortKindNode && kind != appPortKindPython) {
		return errors.New("invalid application site, kind or port")
	}
	owners, err := appPortOwners(cfg)
	if err != nil {
		return err
	}
	ownsPort := false
	for _, owner := range owners {
		if owner.site == site && owner.kind == kind {
			if !owner.rollback && owner.port == port {
				ownsPort = true
			}
			continue
		}
		if owner.port == port {
			return fmt.Errorf("%w: port %d is assigned to another application", errAppPortTaken, port)
		}
	}
	if !ownsPort && appPortListening(port) {
		return fmt.Errorf("%w: port %d is already in use", errAppPortTaken, port)
	}
	return nil
}

// customerNodeBackendAllowed limits a customer's Node deployment proxy to the
// application it deploys: loopback on the application's own port. Only an
// administrator may point a site's domain at another local or private
// backend.
func customerNodeBackendAllowed(backend string, port int) error {
	normalized, err := localBackend(backend)
	if err != nil {
		return err
	}
	host, backendPort, err := net.SplitHostPort(normalized)
	if err != nil {
		return errors.New("backend must include a host and port")
	}
	if backendPort != strconv.Itoa(port) {
		return fmt.Errorf("backend must use the application port %d", port)
	}
	if host != "localhost" {
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return errors.New("backend must be the application on localhost")
		}
	}
	return nil
}
