package accounts

import (
	"path/filepath"
	"testing"
)

func TestMemoryStoreCachesWithoutPersisting(t *testing.T) {
	store := NewMemoryStore(map[string]HostingAccount{"alice": {Username: "alice", Plan: "starter", Sites: []string{"shop"}}})
	if owner, ok := store.OwnerOfSite("shop"); !ok || owner != "alice" {
		t.Fatalf("OwnerOfSite(shop) = %q, %v", owner, ok)
	}
	store.SetCachedAccount(HostingAccount{Username: "alice", Plan: "starter", Suspended: true})
	if !store.TenantSuspended("alice") {
		t.Fatal("cached suspension was not visible")
	}
	if cached, ok := store.CachedAccount("alice"); !ok || !cached.Suspended || len(cached.Sites) != 0 {
		t.Fatalf("CachedAccount = %#v, %v", cached, ok)
	}
	if err := store.PersistCached(); err != nil {
		t.Fatalf("PersistCached on a memory store: %v", err)
	}
	if store.ResealedWithPreviousKey() != 0 {
		t.Fatal("a store without an account key reported re-sealed seeds")
	}
	if _, err := store.Create("admin", "a sufficiently long customer password", "", "starter", nil); err == nil {
		t.Fatal("memory store accepted the administrator's username for a customer")
	}
}

func TestFileStorePersistsCachedAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "accounts.json")
	store, err := OpenStore(path, "account-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("alice", "a sufficiently long customer password", "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", "starter", []string{"shop"}); err != nil {
		t.Fatal(err)
	}
	account, _ := store.CachedAccount("alice")
	account.Suspended = true
	store.SetCachedAccount(account)
	if err := store.PersistCached(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(path, "account-key")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Get("alice"); !ok || !got.Suspended || got.TOTPSecret != "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" {
		t.Fatalf("reopened account = %#v, %v", got, ok)
	}
}
