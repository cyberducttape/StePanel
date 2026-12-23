package accounts

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

const testTOTPSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// accountTablesSQL is the account schema the control-plane migrations create
// (controlplane.go). The root package's tests run the store against the real
// migrations; these tests need only its tables.
const accountTablesSQL = `
CREATE TABLE accounts (
    username TEXT PRIMARY KEY,
    payload BLOB NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE tenant_sites (
    site TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE INDEX tenant_sites_user_idx ON tenant_sites(username);
CREATE TABLE encryption_formats (
    store TEXT PRIMARY KEY,
    version INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE account_invitations (
    token_hash TEXT PRIMARY KEY,
    username TEXT NOT NULL,
    email TEXT NOT NULL,
    plan TEXT NOT NULL,
    created_by TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    redeemed_at INTEGER
);
CREATE UNIQUE INDEX account_invitations_pending_user_idx
    ON account_invitations(username) WHERE redeemed_at IS NULL;
`

// openTestDB opens a SQLite database at path with the control plane's
// connection settings and the account tables. Like the control plane it
// uses one connection, so transactions hold the only one.
func openTestDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'accounts'`).Scan(&tables); err != nil {
		db.Close()
		return nil, err
	}
	if tables == 0 {
		if _, err := db.Exec(accountTablesSQL); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

func openTestControlPlane(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openTestDB(filepath.Join(t.TempDir(), "control-plane.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func cachedAccount(t *testing.T, store *Store, username string) HostingAccount {
	t.Helper()
	account, ok := store.CachedAccount(username)
	if !ok {
		t.Fatalf("account %q is not cached", username)
	}
	return account
}

// breakAccountStatePath replaces a file-backed store's state file with a
// non-empty directory, which an atomic rename cannot replace, so the store's
// next write fails.
func breakAccountStatePath(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
