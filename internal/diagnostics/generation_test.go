package diagnostics

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

const diagnosticGenerationHelperDB = "STEPANEL_TEST_DIAGNOSTIC_GENERATION_DB"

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

// TestDiagnosticGenerationAcrossProcesses exercises the shared epoch through
// two OS processes. The parent represents the HTTP process holding the
// diagnostic database handle; the child represents the worker that commits a
// database mutation and invalidates observations.
func TestDiagnosticGenerationAcrossProcesses(t *testing.T) {
	if path := os.Getenv(diagnosticGenerationHelperDB); path != "" {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := Invalidate(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		return
	}

	path := filepath.Join(t.TempDir(), "control.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(GenerationSchema); err != nil {
		t.Fatal(err)
	}
	before, err := Generation(context.Background(), db)
	if err != nil || before != 0 {
		t.Fatalf("initial generation=%d: %v", before, err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestDiagnosticGenerationAcrossProcesses$")
	cmd.Env = append(os.Environ(), diagnosticGenerationHelperDB+"="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("worker process invalidation failed: %v\n%s", err, output)
	}

	after, err := Generation(context.Background(), db)
	if err != nil || after != before+1 {
		t.Fatalf("HTTP process saw generation=%d after worker invalidation (before=%d): %v", after, before, err)
	}
}
