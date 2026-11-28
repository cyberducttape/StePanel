package stepanel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRedisAllocation(t *testing.T) {
	valid := RedisAllocation{Site: "example", Database: 3, Namespace: "example:", MemoryMB: 64, Eviction: "allkeys-lru"}
	if err := validateRedisAllocation(valid, "example"); err != nil {
		t.Fatalf("validateRedisAllocation rejected a valid allocation: %v", err)
	}

	cases := []struct {
		name  string
		alloc RedisAllocation
		site  string
	}{
		{"site mismatch", valid, "other"},
		{"invalid site name", RedisAllocation{Site: "../etc", Namespace: "ns", MemoryMB: 64, Eviction: "allkeys-lru"}, "../etc"},
		{"negative database", RedisAllocation{Site: "example", Database: -1, Namespace: "ns", MemoryMB: 64, Eviction: "allkeys-lru"}, "example"},
		{"database too high", RedisAllocation{Site: "example", Database: 16, Namespace: "ns", MemoryMB: 64, Eviction: "allkeys-lru"}, "example"},
		{"memory too low", RedisAllocation{Site: "example", Namespace: "ns", MemoryMB: 8, Eviction: "allkeys-lru"}, "example"},
		{"memory too high", RedisAllocation{Site: "example", Namespace: "ns", MemoryMB: 2000000, Eviction: "allkeys-lru"}, "example"},
		{"empty namespace", RedisAllocation{Site: "example", Namespace: "", MemoryMB: 64, Eviction: "allkeys-lru"}, "example"},
		{"unsupported eviction policy", RedisAllocation{Site: "example", Namespace: "ns", MemoryMB: 64, Eviction: "volatile-lru"}, "example"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := validateRedisAllocation(c.alloc, c.site); err == nil {
				t.Fatalf("validateRedisAllocation accepted an invalid allocation: %#v", c.alloc)
			}
		})
	}
}

// TestCustomerRedisMutationsFailClosed: an allocation is only metadata until
// a reviewed adapter gives each site its own ACL user, keyspace and memory
// limit, so a customer may read but not record or remove one, even for a
// site they own (docs/SHARED_HOSTING.md).
func TestCustomerRedisMutationsFailClosed(t *testing.T) {
	a := &App{Config: Config{WebRoot: t.TempDir()}, Auth: Auth{Username: "admin"}, Redis: &RedisAllocationStore{values: map[string]RedisAllocation{}}}
	a.Accounts = &AccountStore{accounts: map[string]HostingAccount{
		"alice": {Username: "alice", Plan: "starter", Sites: []string{"alice-site"}},
	}}
	asAlice := func(r *http.Request) *http.Request {
		return r.WithContext(context.WithValue(r.Context(), apiTokenUsernameKey{}, "alice"))
	}
	body := `{"database":3,"namespace":"alice:","memory_mb":64,"eviction":"allkeys-lru"}`
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		w := httptest.NewRecorder()
		a.siteRedis(w, asAlice(httptest.NewRequest(method, "/api/sites/redis/alice-site", strings.NewReader(body))))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "isolation adapter") {
			t.Fatalf("customer %s of their own site's Redis allocation = %d %s, want 503", method, w.Code, w.Body.String())
		}
	}
	if len(a.Redis.values) != 0 {
		t.Fatalf("a refused customer mutation recorded an allocation: %#v", a.Redis.values)
	}
	w := httptest.NewRecorder()
	a.siteRedis(w, httptest.NewRequest(http.MethodPut, "/api/sites/redis/alice-site", strings.NewReader(body)))
	if w.Code == http.StatusServiceUnavailable {
		t.Fatalf("the administrator was refused by the customer isolation gate: %s", w.Body.String())
	}
}
