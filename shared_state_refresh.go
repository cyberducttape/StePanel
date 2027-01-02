package stepanel

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The panel and the external worker each hold the keyed-row stores in memory
// (keyed_rows.go). Triggers count every change to a store's table in
// state_table_versions, so a process can tell cheaply and exactly whether the
// other one changed a table, and reload only that one. Row revisions cannot
// answer this: a row deleted and created again starts at revision 1.

// sharedStateTables are the tables behind the keyed-row stores. Child tables
// (SSH keys, variables, task output) change only together with their parent.
var sharedStateTables = []string{
	"backup_schedules", "composer_operations", "desired_routes", "dns_desired_records",
	"domain_claims", "environment_sites", "php_profiles", "redis_allocations",
	"resource_profiles", "scheduled_tasks", "site_access", "site_workers",
}

func migrateStateTableVersions(tx *sql.Tx) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS state_table_versions (
		name TEXT PRIMARY KEY,
		version INTEGER NOT NULL DEFAULT 1
	)`); err != nil {
		return err
	}
	for _, table := range sharedStateTables {
		if _, err := tx.Exec(`INSERT INTO state_table_versions (name) VALUES (?) ON CONFLICT(name) DO NOTHING`, table); err != nil {
			return err
		}
		for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err := tx.Exec(`CREATE TRIGGER IF NOT EXISTS state_version_` + table + `_` + strings.ToLower(event) + `
				AFTER ` + event + ` ON ` + table + `
				BEGIN
					UPDATE state_table_versions SET version = version + 1 WHERE name = '` + table + `';
				END`); err != nil {
				return err
			}
		}
	}
	return nil
}

// stateTableVersion reads one table's change count.
func stateTableVersion(ctx context.Context, queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, table string) (int64, error) {
	var version int64
	if err := queryer.QueryRowContext(ctx, `SELECT version FROM state_table_versions WHERE name = ?`, table).Scan(&version); err != nil {
		return 0, fmt.Errorf("read the change count of %s: %w", table, err)
	}
	return version, nil
}

// refresh reloads values when another process changed the table since this
// one last read or wrote it. Caller holds the store lock.
func (t keyedRowTable[V]) refresh(parent context.Context, state *keyedRowState[V], values map[string]V) error {
	if !state.bound() {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, controlPlaneStateReadTimeout)
	defer cancel()
	// Read before the rows: a change in between is loaded now and only costs
	// another reload later.
	version, err := stateTableVersion(ctx, state.db, t.table)
	if err != nil {
		if parent.Err() != nil {
			return fmt.Errorf("refresh %s: %w", t.name, err)
		}
		return fmt.Errorf("refresh %s: %w", t.name, classifyIfStorageError(err))
	}
	if version == state.version {
		return nil
	}
	loaded, revisions, err := t.loadWithin(parent, state.db)
	if err != nil {
		return err
	}
	t.replace(state, values, loaded, revisions)
	state.version = version
	return nil
}

// refreshStore takes a pointer because a store may replace its map: the map must
// be read only once the lock is held.
func refreshStore[V any](ctx context.Context, mu sync.Locker, table keyedRowTable[V], state *keyedRowState[V], values *map[string]V) error {
	mu.Lock()
	defer mu.Unlock()
	return table.refresh(ctx, state, *values)
}

// refreshSharedState brings every keyed-row store up to date with what the
// other process (panel or worker) has written.
func (a *App) refreshSharedState(ctx context.Context) error {
	var steps []func() error
	if s := a.Access; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, siteAccessRows, s.rows, &s.values) })
	}
	if s := a.Environments; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, s.environmentRows(), s.rows, &s.values) })
	}
	if s := a.Redis; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, redisAllocationRows, s.rows, &s.values) })
	}
	if s := a.Resources; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, resourceProfileRows, s.rows, &s.values) })
	}
	if s := a.PHP; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, phpProfileRows, s.rows, &s.values) })
	}
	if s := a.Composer; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, composerOperationRows, s.rows, &s.latest) })
	}
	if s := a.Workers; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, workerRows, s.rows, &s.values) })
	}
	if s := a.Tasks; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, scheduledTaskRows, s.rows, &s.values) })
	}
	if s := a.Schedules; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, backupScheduleRows, s.rows, &s.items) })
	}
	if s := a.DNSDesired; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, dnsDesiredRows, s.rows, &s.values) })
	}
	if s := a.Routes; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, routeRows, s.rows, &s.values) })
	}
	if s := a.Domains; s != nil {
		steps = append(steps, func() error { return refreshStore(ctx, &s.mu, domainClaimRows, s.rows, &s.values) })
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("refresh settings shared with the other process: %w", err)
		}
	}
	return nil
}

// refreshSharedStateBefore shows API requests what the worker has written,
// for example the route of a site it just created. A failed refresh does not
// fail the request: reads then show the last known state, and mutations
// refresh again, failing closed, once they hold the site's lock.
func (a *App) refreshSharedStateBefore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if err := a.refreshSharedState(r.Context()); err != nil && r.Context().Err() == nil {
				log.Printf("%v", err)
			}
		}
		next.ServeHTTP(w, r)
	})
}

const sharedStateRefreshInterval = 5 * time.Second

// runSharedStateRefreshLoop keeps the panel's background readers (visitor
// confirmations, runtime metrics, schedules) current between requests.
func (a *App) runSharedStateRefreshLoop(ctx context.Context) {
	ticker := time.NewTicker(sharedStateRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := a.refreshSharedState(ctx); err != nil && ctx.Err() == nil {
				log.Printf("%v", err)
			}
		}
	}
}
