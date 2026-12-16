package diagnostics

import (
	"context"
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

func TestPersistedInvalidationRejectsUnavailableState(t *testing.T) {
	for _, scenario := range []string{"normal", "missing epoch", "read-only storage"} {
		t.Run(scenario, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			if _, err := db.Exec(GenerationSchema); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing epoch":
				if _, err := db.Exec("DELETE FROM diagnostic_generation"); err != nil {
					t.Fatal(err)
				}
			case "read-only storage":
				if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
					t.Fatal(err)
				}
			}
			err = Invalidate(context.Background(), db)
			if scenario == "normal" {
				if err != nil {
					t.Fatal(err)
				}
				value, err := Generation(context.Background(), db)
				if err != nil || value != 1 {
					t.Fatalf("persisted epoch=%d: %v", value, err)
				}
			} else if err == nil {
				t.Fatal("invalidation reported success without persisting an epoch")
			}
			if scenario == "read-only storage" {
				value, err := Generation(context.Background(), db)
				if err != nil || value != 0 {
					t.Fatalf("failed write changed epoch=%d: %v", value, err)
				}
			}
		})
	}
}
