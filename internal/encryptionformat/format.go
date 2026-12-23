// Package encryptionformat records, per secret store, whether every secret
// has been re-sealed in secretbox's context-bound format, after which legacy
// ciphertexts are refused.
package encryptionformat

import (
	"database/sql"
	"errors"
	"fmt"
)

// Stores whose secrets are sealed with internal/secretbox. Each records in
// encryption_formats when all of its values have been re-sealed in the
// context-bound format.
const (
	StoreEnvironment = "environment"
	StoreAccountTOTP = "account-totp"
	StoreJobPayloads = "job-payloads"

	ContextBoundVersion = 2
)

// LegacyCiphertextAllowed reports whether store may still read secrets sealed
// without context binding. It is true only until the store has completed its
// migration; without a control-plane database (development file stores)
// there is nowhere to record completion, so legacy values stay readable.
func LegacyCiphertextAllowed(db *sql.DB, store string) (bool, error) {
	if db == nil {
		return true, nil
	}
	var version int
	err := db.QueryRow(`SELECT version FROM encryption_formats WHERE store = ?`, store).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s encryption format: %w", store, err)
	}
	return version < ContextBoundVersion, nil
}

// MarkContextBound records that every secret in store is sealed in the
// context-bound format, after which legacy ciphertexts are refused.
func MarkContextBound(db *sql.DB, store string) error {
	if db == nil {
		return nil
	}
	_, err := db.Exec(`INSERT INTO encryption_formats (store, version, updated_at) VALUES (?, ?, unixepoch())
		ON CONFLICT(store) DO UPDATE SET version = excluded.version, updated_at = excluded.updated_at`,
		store, ContextBoundVersion)
	if err != nil {
		return fmt.Errorf("record %s encryption format: %w", store, err)
	}
	return nil
}

// KeyBytes converts configured previous master keys for secretbox.
func KeyBytes(keys []string) [][]byte {
	if len(keys) == 0 {
		return nil
	}
	out := make([][]byte, len(keys))
	for i, key := range keys {
		out[i] = []byte(key)
	}
	return out
}
