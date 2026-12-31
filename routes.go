package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
)

type RouteDesired struct {
	Name        string `json:"name"`
	Site        string `json:"site"`
	Domain      string `json:"domain"`
	State       string `json:"state"`
	NetworkMode string `json:"network_mode,omitempty"`
	// OriginTransport says how a proxy, CDN or NAT gateway reaches this
	// server: "http", "https" (without verifying the certificate),
	// "https_verified", or "" when the customer has not said. It decides
	// whether the origin certificate matters to readiness.
	OriginTransport         string    `json:"origin_transport,omitempty"`
	VisitorAccessVerifiedAt time.Time `json:"visitor_access_verified_at,omitempty"`
	// VisitorAccessEvidence fingerprints the diagnostic result the visitor
	// confirmation vouched for (route state, network mode, DNS answers and
	// certificate identity). The confirmation counts only while the current
	// observation has the same fingerprint.
	VisitorAccessEvidence string    `json:"visitor_access_evidence,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	UpdatedAt             time.Time `json:"updated_at"`
}

type RouteStore struct {
	mu     sync.RWMutex
	path   string
	values map[string]RouteDesired
	// rows, when bound (bindRoutes), makes the desired_routes table the
	// store's persistence.
	rows *keyedRowState[RouteDesired]
}

func OpenRouteStore(path string) (*RouteStore, error) {
	s := &RouteStore{path: path, values: map[string]RouteDesired{}}
	b, err := readStateFile(path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if errors.Is(err, errStateFileTooLarge) {
		return nil, errors.New("route state exceeds 4 MiB")
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.values); err != nil {
		return nil, err
	}
	for name, route := range s.values {
		if name != route.Name || safeUser(route.Site) == "" || !domainname.Valid(route.Domain) || !siteVHostNamePattern.MatchString(route.Name) {
			return nil, errors.New("invalid durable route state")
		}
		if route.State != "pending" && route.State != "applied" && route.State != "delete-pending" {
			return nil, errors.New("invalid durable route state status")
		}
		if route.NetworkMode != "" && !validDomainNetworkMode(route.NetworkMode) {
			return nil, errors.New("invalid durable route network mode")
		}
	}
	return s, nil
}

func (s *RouteStore) persistLocked() error {
	return s.persistLockedContext(context.Background())
}

// persistLockedContext persists within ctx: the database write is
// abandoned (rolled back) once ctx ends.
func (s *RouteStore) persistLockedContext(ctx context.Context) error {
	if s.rows.bound() {
		return routeRows.persistContext(ctx, s.rows, s.values)
	}
	b, err := json.MarshalIndent(s.values, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(b, '\n'), 0600)
}

func (s *RouteStore) save(route RouteDesired) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return persistMapKeyChange(s.values, route.Name, &route, s.persistLocked)
}

// invalidateVisitorConfirmations clears every browser confirmation as one
// durable store transaction. It is used after an unclean panel exit, when a
// contradictory observation may have failed both the database and spool.
func (s *RouteStore) invalidateVisitorConfirmations() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := make(map[string]RouteDesired, len(s.values))
	count := 0
	for name, route := range s.values {
		before[name] = route
		if route.VisitorAccessVerifiedAt.IsZero() && route.VisitorAccessEvidence == "" {
			continue
		}
		count++
		route.VisitorAccessVerifiedAt = time.Time{}
		route.VisitorAccessEvidence = ""
		s.values[name] = route
	}
	if count == 0 {
		return 0, nil
	}
	if err := s.persistLocked(); err != nil {
		s.values = before
		return 0, err
	}
	return count, nil
}

func (s *RouteStore) remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, existed := s.values[name]; !existed {
		return nil
	}
	return persistMapKeyChange(s.values, name, (*RouteDesired)(nil), s.persistLocked)
}

func (s *RouteStore) removeSite(access SiteCapability) error {
	site := access.Site()
	s.mu.Lock()
	defer s.mu.Unlock()
	return persistMapFilter(s.values, func(_ string, route RouteDesired) bool {
		return route.Site == site
	}, s.persistLocked)
}

func (s *RouteStore) list() []RouteDesired {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]RouteDesired, 0, len(s.values))
	for _, route := range s.values {
		result = append(result, route)
	}
	return result
}

func (s *RouteStore) get(name string) (RouteDesired, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	route, ok := s.values[name]
	return route, ok
}

// routeFileMissing distinguishes a route file confirmed absent from an
// inspection failure. Reconciliation may republish only after ENOENT; an
// inaccessible or malformed path must remain an actionable error.
func routeFileMissing(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return false, nil
	}
	if errors.Is(err, syscall.ENOENT) {
		return true, nil
	}
	return false, err
}

// routeState builds the record for a route that does not exist yet. A
// lifecycle transition of an existing route goes through
// RouteStore.transition, which keeps the customer's network settings.
func routeState(name, site, domain, state string) RouteDesired {
	return RouteDesired{Name: name, Site: site, Domain: strings.ToLower(domain), State: state, NetworkMode: domainNetworkDirect, UpdatedAt: time.Now().UTC()}
}

// transition records a lifecycle state for a route (publication, failure,
// re-application). When the route already exists for the same site and
// domain, the customer's network mode is kept. A visitor-access
// confirmation is operational evidence, not a setting: it survives only an
// applied-to-applied transition. Any pending, failed or deleting state
// clears it, so a route whose publication failed is never presented as
// reachable and is confirmed again after it is republished. A route that
// changes site or domain starts fresh.
func (s *RouteStore) transition(name, site, domain, state, lastError string) (RouteDesired, error) {
	routes, err := s.transitionMany(context.Background(), []routeTransition{{name: name, site: site, domain: domain, state: state, lastError: lastError}})
	if err != nil {
		return RouteDesired{}, err
	}
	return routes[0], nil
}

type routeTransition struct {
	name      string
	site      string
	domain    string
	state     string
	lastError string
}

// transitionMany records a compatible group of route lifecycle transitions as
// one durable state update. In production, desired_routes is written in one
// SQLite transaction; in file-backed mode, the complete map is atomically
// replaced. This keeps a batch activation from exposing a mixture of pending
// and applied rows if persistence fails part-way through the group.
func (s *RouteStore) transitionMany(ctx context.Context, transitions []routeTransition) ([]RouteDesired, error) {
	if len(transitions) == 0 {
		return nil, nil
	}
	if len(transitions) == 1 {
		if err := lockContext(ctx, &s.mu); err != nil {
			return nil, err
		}
		defer s.mu.Unlock()
		transition := transitions[0]
		route := routeState(transition.name, transition.site, transition.domain, transition.state)
		route.LastError = transition.lastError
		if existing, ok := s.values[route.Name]; ok && existing.Site == route.Site && strings.EqualFold(existing.Domain, route.Domain) {
			if existing.NetworkMode != "" {
				route.NetworkMode = existing.NetworkMode
			}
			route.OriginTransport = existing.OriginTransport
			if existing.State == "applied" && transition.state == "applied" && transition.lastError == "" {
				route.VisitorAccessVerifiedAt = existing.VisitorAccessVerifiedAt
				route.VisitorAccessEvidence = existing.VisitorAccessEvidence
			}
		}
		if err := persistMapKeyChange(s.values, route.Name, &route, func() error { return s.persistLockedContext(ctx) }); err != nil {
			return nil, err
		}
		return []RouteDesired{route}, nil
	}
	if err := lockContext(ctx, &s.mu); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()

	next := make(map[string]RouteDesired, len(s.values)+len(transitions))
	for name, route := range s.values {
		next[name] = route
	}
	result := make([]RouteDesired, 0, len(transitions))
	seen := make(map[string]struct{}, len(transitions))
	for _, transition := range transitions {
		if _, duplicate := seen[transition.name]; duplicate {
			return nil, fmt.Errorf("duplicate route transition %q", transition.name)
		}
		seen[transition.name] = struct{}{}
		route := routeState(transition.name, transition.site, transition.domain, transition.state)
		route.LastError = transition.lastError
		if existing, ok := next[route.Name]; ok && existing.Site == route.Site && strings.EqualFold(existing.Domain, route.Domain) {
			if existing.NetworkMode != "" {
				route.NetworkMode = existing.NetworkMode
			}
			route.OriginTransport = existing.OriginTransport
			if existing.State == "applied" && transition.state == "applied" && transition.lastError == "" {
				route.VisitorAccessVerifiedAt = existing.VisitorAccessVerifiedAt
				route.VisitorAccessEvidence = existing.VisitorAccessEvidence
			}
		}
		next[route.Name] = route
		result = append(result, route)
	}

	if s.rows.bound() {
		if err := routeRows.persistContext(ctx, s.rows, next); err != nil {
			// A revision conflict refreshes the map passed to persistContext
			// from the durable table. Publish that refreshed map just as the
			// ordinary per-key mutation path does; it contains peer changes,
			// not the tentative batch.
			if errors.Is(err, errControlPlaneStateRefreshed) {
				s.values = next
			}
			return nil, err
		}
		s.values = next
		return result, nil
	}
	previous := s.values
	s.values = next
	if err := s.persistLockedContext(ctx); err != nil {
		s.values = previous
		return nil, err
	}
	return result, nil
}

// updateSettings changes the customer-owned settings of an existing route in
// place under the store lock, so a concurrent lifecycle transition's state is
// never overwritten with a stale copy.
func (s *RouteStore) updateSettings(name, site, domain string, mutate func(*RouteDesired) error) (RouteDesired, error) {
	return s.updateSettingsContext(context.Background(), name, site, domain, mutate)
}

// updateSettingsContext is updateSettings within ctx: waiting for the store
// lock and the database write both end when ctx does.
func (s *RouteStore) updateSettingsContext(ctx context.Context, name, site, domain string, mutate func(*RouteDesired) error) (RouteDesired, error) {
	if err := lockContext(ctx, &s.mu); err != nil {
		return RouteDesired{}, err
	}
	defer s.mu.Unlock()
	existing, ok := s.values[name]
	if !ok || existing.Site != site || !strings.EqualFold(existing.Domain, domain) {
		return RouteDesired{}, errRouteNotConnected
	}
	route := existing
	if err := mutate(&route); err != nil {
		return RouteDesired{}, err
	}
	route.UpdatedAt = time.Now().UTC()
	if err := persistMapKeyChange(s.values, route.Name, &route, func() error { return s.persistLockedContext(ctx) }); err != nil {
		return RouteDesired{}, err
	}
	return route, nil
}

// lockContext write-locks mu, or returns ctx's error if ctx ends first.
// sync.RWMutex has no cancellable Lock, so it polls TryLock; it is meant
// for writes that must stay bounded while the lock may be held long (a
// control-plane storage stall).
func lockContext(ctx context.Context, mu *sync.RWMutex) error {
	for !mu.TryLock() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the route store: %w", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := ctx.Err(); err != nil {
		mu.Unlock()
		return err
	}
	return nil
}

var errRouteNotConnected = errors.New("domain is no longer connected to this website")

func (a *App) reconcileRoutes(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	if a.Routes == nil {
		return nil, failed
	}
	recordFailure := func(route RouteDesired, cause error) string {
		if saveErr := a.TransitionRouteState(route); saveErr != nil {
			return fmt.Sprintf("%v; pending state persistence failed: %v", cause, saveErr)
		}
		return cause.Error()
	}
	for _, route := range a.Routes.list() {
		path, pathErr := safePath(a.Config.VHostRoot, route.Name)
		if pathErr != nil {
			failed[route.Name] = pathErr.Error()
			continue
		}
		if route.State == "applied" {
			missing, err := routeFileMissing(path)
			if err != nil {
				cause := fmt.Errorf("inspect applied route %s: %w", route.Name, err)
				failed[route.Name] = cause.Error()
				continue
			}
			if !missing {
				continue
			}
			route.State = "pending"
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLocksContext(ctx, route.Site, "vhost:"+route.Name)
		if lockErr != nil {
			// The snapshot predates the failed lock acquisition. Another site
			// mutation may have committed a newer lifecycle state while this
			// reconciler waited, so failure to acquire the mutation lock must
			// never write this snapshot back over that newer state.
			failed[route.Name] = lockErr.Error()
			continue
		}
		current, exists := a.Routes.get(route.Name)
		if !exists || current.Site != route.Site {
			release()
			continue
		}
		route = current
		if route.State == "applied" {
			missing, err := routeFileMissing(path)
			if err != nil {
				cause := fmt.Errorf("inspect applied route %s: %w", route.Name, err)
				route.LastError = cause.Error()
				failed[route.Name] = recordFailure(route, cause)
				release()
				continue
			}
			if !missing {
				release()
				continue
			}
			route.State = "pending"
		}
		var err error
		if route.State == "delete-pending" {
			err = runVhostMutation(operationCtx, a.Config, "delete", route.Name)
		} else {
			err = runVhostMutation(operationCtx, a.Config, "apply", route.Site, route.Domain)
		}
		if err != nil {
			route.LastError = err.Error()
			failed[route.Name] = recordFailure(route, err)
			release()
			continue
		}
		if ctxErr := operationCtx.Err(); ctxErr != nil {
			route.LastError = ctxErr.Error()
			failed[route.Name] = recordFailure(route, ctxErr)
			release()
			continue
		}
		if route.State == "delete-pending" {
			err = a.Routes.remove(route.Name)
		} else {
			route.State, route.LastError = "applied", ""
			_, err = a.Routes.transition(route.Name, route.Site, route.Domain, route.State, route.LastError)
			if err == nil {
				if ctxErr := operationCtx.Err(); ctxErr != nil {
					route.State, route.LastError = "pending", ctxErr.Error()
					failed[route.Name] = ctxErr.Error()
					if saveErr := a.TransitionRouteState(route); saveErr != nil {
						failed[route.Name] = saveErr.Error()
					}
					release()
					continue
				}
			}
		}
		release()
		if err != nil {
			failed[route.Name] = err.Error()
			continue
		}
		reconciled = append(reconciled, route.Name)
	}
	return reconciled, failed
}
