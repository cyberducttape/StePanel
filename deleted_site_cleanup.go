package stepanel

import (
	"context"
	"errors"
	"fmt"
	"log"
)

// Releases in which a deletion worked from the worker's outdated copies left
// settings, routes and domain claims behind for sites that no longer exist.
// Left in place, they are applied again at every start, which fails and keeps
// the panel unready, and a claimed domain can never be used by another site.

// cleanUpDeletedSites removes what deleted sites left behind. It acts only on
// sites with a completed deletion job: a missing directory alone could also
// mean that a filesystem is not mounted.
func (a *App) cleanUpDeletedSites(ctx context.Context) error {
	if a.Jobs == nil || a.Jobs.db == nil {
		return nil
	}
	rows, err := a.Jobs.db.QueryContext(ctx, `SELECT DISTINCT owner FROM jobs WHERE kind = 'site.terminate' AND state = 'completed'`)
	if err != nil {
		return fmt.Errorf("list deleted sites: %w", err)
	}
	defer rows.Close()
	leftovers := a.sitesWithStoredState()
	var sites []string
	for rows.Next() {
		var site string
		if err := rows.Scan(&site); err != nil {
			return fmt.Errorf("list deleted sites: %w", err)
		}
		if leftovers[site] {
			sites = append(sites, site)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list deleted sites: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list deleted sites: %w", err)
	}
	var failures []error
	for _, site := range sites {
		if err := a.cleanUpDeletedSite(ctx, site); err != nil {
			failures = append(failures, fmt.Errorf("remove what deleted site %s left behind: %w", site, err))
		}
	}
	return errors.Join(failures...)
}

func (a *App) cleanUpDeletedSite(ctx context.Context, site string) error {
	operationCtx, release, err := a.acquireSiteMutationLockContext(ctx, site)
	if err != nil {
		return err
	}
	defer release()
	// The name may be in use again, or assigned to an account whose new site
	// is still being created.
	location, err := siteLocationFor(a.Config, site)
	if err != nil {
		return err
	}
	exists, err := a.siteExists(site)
	if err != nil {
		return err
	}
	if exists || location.Placed {
		return nil
	}
	if a.Accounts != nil {
		if _, owned, err := a.Accounts.OwnerOfSiteWithError(site); err != nil || owned {
			return err
		}
	}
	access, err := a.authorizeDurableSiteJob(site, a.administratorJobOwner(), false)
	if err != nil {
		return err
	}
	host := &terminationHost{app: a, access: access, site: site}
	if err := host.RemoveRoutes(operationCtx); err != nil {
		return err
	}
	if a.Webhooks != nil {
		if err := a.Webhooks.RevokeWebhookConfig(site); err != nil {
			return fmt.Errorf("revoke webhook authorization: %w", err)
		}
	}
	if err := a.clearInheritedSiteSettings(operationCtx, site); err != nil {
		return err
	}
	if a.Resources != nil {
		a.Resources.mu.Lock()
		err := persistMapKeyChange(a.Resources.values, site, (*ResourceProfile)(nil), a.Resources.persistLocked)
		a.Resources.mu.Unlock()
		if err != nil {
			return fmt.Errorf("remove resource profile state: %w", err)
		}
	}
	if a.Domains != nil {
		if err := a.Domains.removeConfirmed(site); err != nil {
			return fmt.Errorf("remove domain claims: %w", err)
		}
	}
	RevocationAudit(a.Config.AuditLog, "system", "site.leftovers.removed", site, "settings, routes and domain claims of a deleted site")
	log.Printf("removed settings, routes and domain claims left behind by deleted site %s", site)
	return nil
}

// sitesWithStoredState lists the site names any shared store has a record for.
func (a *App) sitesWithStoredState() map[string]bool {
	sites := map[string]bool{}
	if s := a.Access; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.values)
		s.mu.RUnlock()
	}
	if s := a.Environments; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.values)
		s.mu.RUnlock()
	}
	if s := a.Redis; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.values)
		s.mu.RUnlock()
	}
	if s := a.Resources; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.values)
		s.mu.RUnlock()
	}
	if s := a.PHP; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.values)
		s.mu.RUnlock()
	}
	if s := a.Composer; s != nil {
		s.mu.RLock()
		addSiteKeys(sites, s.latest)
		s.mu.RUnlock()
	}
	if s := a.Schedules; s != nil {
		s.mu.Lock()
		addSiteKeys(sites, s.items)
		s.mu.Unlock()
	}
	// Workers and tasks are keyed by site and name.
	if s := a.Workers; s != nil {
		s.mu.RLock()
		for _, worker := range s.values {
			sites[worker.Site] = true
		}
		s.mu.RUnlock()
	}
	if s := a.Tasks; s != nil {
		s.mu.RLock()
		for _, task := range s.values {
			sites[task.Site] = true
		}
		s.mu.RUnlock()
	}
	if a.Routes != nil {
		for _, route := range a.Routes.list() {
			sites[route.Site] = true
		}
	}
	if s := a.Domains; s != nil {
		s.mu.RLock()
		for _, claim := range s.values {
			if claim.ExpiresAt.IsZero() {
				sites[claim.Site] = true
			}
		}
		s.mu.RUnlock()
	}
	return sites
}

func addSiteKeys[V any](sites map[string]bool, values map[string]V) {
	for site := range values {
		sites[site] = true
	}
}
