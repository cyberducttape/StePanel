package accounts

// NewMemoryStore returns a store that holds accounts only in memory: it has
// no database or state file, so every mutation succeeds without persisting.
// Callers outside this package use it for tests and for wiring that needs an
// account table without durable state. The map is used as given; its keys
// must be the account usernames.
func NewMemoryStore(accounts map[string]HostingAccount) *Store {
	if accounts == nil {
		accounts = make(map[string]HostingAccount)
	}
	return &Store{accounts: accounts, administratorUsername: "admin", memory: true}
}

// SetCachedAccount replaces the store's cached copy of an account without
// validating or persisting it. It exists so a test can put a store into a
// precise state, including the stale cache another process's write leaves
// behind; production code mutates accounts through the store's methods.
func (s *Store) SetCachedAccount(account HostingAccount) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts[account.Username] = account
}

// PersistCached writes the cached accounts the way a mutation does, refusing
// with ErrStateConflict a row another process changed since this store read
// it. Like SetCachedAccount it is a test hook.
func (s *Store) PersistCached() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked()
}

// CachedAccount returns the store's cached copy of an account, which for a
// database store may be older than the durable row Get reads. It is a test
// hook like SetCachedAccount.
func (s *Store) CachedAccount(username string) (HostingAccount, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	account, ok := s.accounts[username]
	return account, ok
}
