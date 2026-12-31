package stepanel

import (
	"path/filepath"
	"testing"
	"time"
)

func openTwoRouteHandles(t *testing.T) (path string, panel, worker *RouteStore) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "control-plane.db")
	panelDB, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { panelDB.Close() })
	workerDB, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { workerDB.Close() })
	panel = &RouteStore{values: map[string]RouteDesired{}}
	worker = &RouteStore{values: map[string]RouteDesired{}}
	if err := bindRoutes(panel, panelDB); err != nil {
		t.Fatal(err)
	}
	confirmed := routeTestValue("site-demo-one_example_com.caddy", "demo", "one.example.com", "applied")
	confirmed.VisitorAccessVerifiedAt = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	confirmed.VisitorAccessEvidence = "evidence-v1"
	if err := panel.save(confirmed); err != nil {
		t.Fatal(err)
	}
	if err := bindRoutes(worker, workerDB); err != nil {
		t.Fatal(err)
	}
	return path, panel, worker
}

func reopenRoutes(t *testing.T, path string) map[string]RouteDesired {
	t.Helper()
	db, err := openControlPlaneDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &RouteStore{values: map[string]RouteDesired{}}
	if err := bindRoutes(store, db); err != nil {
		t.Fatal(err)
	}
	return store.values
}

// A peer changes a confirmed route's settings and adds a route while the
// panel's revisions are stale. Invalidation must recompute from the refreshed
// rows instead of restoring its pre-attempt map over them, and a later
// unrelated save must not revert either peer change.
func TestRouteInvalidationKeepsRefreshedPeerSnapshot(t *testing.T) {
	path, panel, worker := openTwoRouteHandles(t)
	const firstName = "site-demo-one_example_com.caddy"
	peer := worker.values[firstName]
	peer.OriginTransport = "https_verified"
	if err := worker.save(peer); err != nil {
		t.Fatal(err)
	}
	added := routeTestValue("site-demo-two_example_com.caddy", "demo", "two.example.com", "applied")
	if err := worker.save(added); err != nil {
		t.Fatal(err)
	}

	count, err := panel.invalidateVisitorConfirmations()
	if err != nil {
		// Keep going: the stale-map defect only shows as data loss once a
		// later save computes its delta against the refreshed baseline.
		t.Errorf("invalidation after a refreshed conflict failed: %v", err)
	} else if count != 1 {
		t.Fatalf("invalidated %d confirmations, want 1 recomputed from refreshed state", count)
	}
	check := func(label string, values map[string]RouteDesired) {
		t.Helper()
		if err != nil {
			if first := values[firstName]; first.OriginTransport != "https_verified" {
				t.Fatalf("%s: peer settings change lost: %#v", label, first)
			}
			if _, ok := values[added.Name]; !ok {
				t.Fatalf("%s: route added by the peer is missing", label)
			}
			return
		}
		first, ok := values[firstName]
		if !ok || first.OriginTransport != "https_verified" {
			t.Fatalf("%s: peer settings change lost: %#v", label, first)
		}
		if !first.VisitorAccessVerifiedAt.IsZero() || first.VisitorAccessEvidence != "" {
			t.Fatalf("%s: confirmation was not invalidated: %#v", label, first)
		}
		if _, ok := values[added.Name]; !ok {
			t.Fatalf("%s: route added by the peer is missing", label)
		}
	}
	check("live values", panel.values)
	check("reopened database", reopenRoutes(t, path))

	unrelated := routeTestValue("site-demo-three_example_com.caddy", "demo", "three.example.com", "pending")
	if err := panel.save(unrelated); err != nil {
		t.Fatalf("unrelated save after invalidation: %v", err)
	}
	check("after an unrelated save", reopenRoutes(t, path))
}

func TestRouteInvalidationAfterPeerDeletionCountsNothing(t *testing.T) {
	path, panel, worker := openTwoRouteHandles(t)
	if err := worker.remove("site-demo-one_example_com.caddy"); err != nil {
		t.Fatal(err)
	}
	count, err := panel.invalidateVisitorConfirmations()
	if err != nil || count != 0 {
		t.Fatalf("invalidation after peer deletion = %d, %v; want 0, nil", count, err)
	}
	if len(panel.values) != 0 || len(reopenRoutes(t, path)) != 0 {
		t.Fatalf("peer deletion was reverted: live=%#v", panel.values)
	}
}

// An ordinary write failure (not a refreshed conflict) still restores the
// pre-attempt values.
func TestRouteInvalidationRestoresValuesOnWriteFailure(t *testing.T) {
	_, panel, _ := openTwoRouteHandles(t)
	if err := panel.rows.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := panel.invalidateVisitorConfirmations(); err == nil {
		t.Fatal("invalidation succeeded on a closed database")
	}
	if panel.values["site-demo-one_example_com.caddy"].VisitorAccessEvidence != "evidence-v1" {
		t.Fatalf("failed write left the confirmation cleared in memory: %#v", panel.values)
	}
}
