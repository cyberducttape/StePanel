package stepanel

import (
	"database/sql"
	"fmt"

	"github.com/cyberducttape/StePanel/internal/encryptionformat"
)

// Stores whose secrets are sealed with internal/secretbox; see
// internal/encryptionformat.
const (
	encryptionStoreEnvironment = encryptionformat.StoreEnvironment
	encryptionStoreAccountTOTP = encryptionformat.StoreAccountTOTP
	encryptionStoreJobPayloads = encryptionformat.StoreJobPayloads
)

func legacyCiphertextAllowed(db *sql.DB, store string) (bool, error) {
	return encryptionformat.LegacyCiphertextAllowed(db, store)
}

func markContextBoundEncryption(db *sql.DB, store string) error {
	return encryptionformat.MarkContextBound(db, store)
}

func keyBytes(keys []string) [][]byte { return encryptionformat.KeyBytes(keys) }

// auditKeyRotation records, as telemetry, that a store re-sealed secrets
// under the current master key because they opened only with a previous
// one (docs/AUDIT_CONTRACT.md, class B).
func auditKeyRotation(cfg Config, store string, resealed uint64) {
	if resealed == 0 {
		return
	}
	TelemetryAudit(cfg.AuditLog, "system", "security.key_rotation.resealed", store, fmt.Sprintf("%d secret(s) that opened only with a previous key were re-sealed under the current key", resealed))
}
