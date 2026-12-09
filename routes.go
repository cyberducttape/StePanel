package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
)

type RouteDesired struct {
	Name                    string    `json:"name"`
	Site                    string    `json:"site"`
	Domain                  string    `json:"domain"`
	State                   string    `json:"state"`
	NetworkMode             string    `json:"network_mode,omitempty"`
	VisitorAccessVerifiedAt time.Time `json:"visitor_access_verified_at,omitempty"`
	LastError               string    `json:"last_error,omitempty"`
	UpdatedAt               time.Time `json:"updated_at"`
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
	if s.rows.bound() {
		return routeRows.persist(s.rows, s.values)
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

func routeState(name, site, domain, state string) RouteDesired {
	return RouteDesired{Name: name, Site: site, Domain: strings.ToLower(domain), State: state, NetworkMode: domainNetworkDirect, UpdatedAt: time.Now().UTC()}
}

func (a *App) reconcileRoutes(ctx context.Context) (reconciled []string, failed map[string]string) {
	failed = map[string]string{}
	if a.Routes == nil {
		return nil, failed
	}
	recordFailure := func(route RouteDesired, cause error) string {
		if saveErr := a.SaveRouteState(route); saveErr != nil {
			return fmt.Sprintf("%v; pending state persistence failed: %v", cause, saveErr)
		}
		return cause.Error()
	}
	for _, route := range a.Routes.list() {
		path, pathErr := safePath(a.Config.VHostRoot, route.Name)
		if pathErr != nil {
			route.LastError = pathErr.Error()
			failed[route.Name] = recordFailure(route, pathErr)
			continue
		}
		if route.State == "applied" {
			if _, err := os.Lstat(path); err == nil {
				continue
			}
			route.State = "pending"
		}
		operationCtx, release, lockErr := a.acquireSiteMutationLocksContext(ctx, route.Site, "vhost:"+route.Name)
		if lockErr != nil {
			route.LastError = lockErr.Error()
			failed[route.Name] = recordFailure(route, lockErr)
			continue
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
			route.State, route.LastError, route.UpdatedAt = "applied", "", time.Now().UTC()
			err = a.Routes.save(route)
			if err == nil {
				if ctxErr := operationCtx.Err(); ctxErr != nil {
					route.State, route.LastError = "pending", ctxErr.Error()
					failed[route.Name] = ctxErr.Error()
					if saveErr := a.SaveRouteState(route); saveErr != nil {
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
