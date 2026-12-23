package stepanel

// The hosting account store lives in internal/accounts. These names keep the
// root package's callers unchanged.

import (
	"database/sql"

	"github.com/cyberducttape/StePanel/internal/accounts"
	"golang.org/x/crypto/bcrypt"
)

// AccountStore holds customer identities and site assignments; see
// accounts.Store.
type AccountStore = accounts.Store

// OpenAccountStore opens a development JSON account store.
func OpenAccountStore(path string, accountKey ...string) (*AccountStore, error) {
	return accounts.OpenStore(path, accountKey...)
}

// OpenAccountStoreDB opens the control-plane database account store.
func OpenAccountStoreDB(db *sql.DB, legacyPath string, accountKey ...string) (*AccountStore, error) {
	return accounts.OpenStoreDB(db, legacyPath, accountKey...)
}

func validateHostingAccount(account HostingAccount, requireCreated bool) error {
	return accounts.Validate(account, requireCreated)
}

func bcryptCost(hash string) (int, error) { return bcrypt.Cost([]byte(hash)) }

func decodeTOTPSecret(value string) ([]byte, error) { return accounts.DecodeTOTPSecret(value) }
