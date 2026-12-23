package stepanel

import (
	"testing"

	"github.com/cyberducttape/StePanel/internal/accounts"
)

const accountTOTPPrefix = accounts.TOTPPrefix

// newMemoryAccountStore returns an account store that is not persisted.
func newMemoryAccountStore(table map[string]HostingAccount) *AccountStore {
	return accounts.NewMemoryStore(table)
}

// cachedAccount returns the store's cached account, failing the test when it
// is absent.
func cachedAccount(t *testing.T, store *AccountStore, username string) HostingAccount {
	t.Helper()
	account, ok := store.CachedAccount(username)
	if !ok {
		t.Fatalf("account %q is not cached", username)
	}
	return account
}
