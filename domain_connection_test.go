package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDomainRoutingChecksCompareConfiguredIPv4AndFlagUnverifiedIPv6(t *testing.T) {
	ips := []net.IPAddr{
		{IP: net.ParseIP("203.0.113.20")},
		{IP: net.ParseIP("2001:db8::20")},
	}
	checks := domainRoutingChecks(ips, nil, "203.0.113.20", domainNetworkDirect)
	if checks[0].Status != "ready" || checks[0].Expected != "203.0.113.20" {
		t.Fatalf("IPv4 check = %+v", checks[0])
	}
	if checks[1].Status != "unconfirmed" || len(checks[1].Records) != 1 {
		t.Fatalf("IPv6 check = %+v", checks[1])
	}
	if checks[2].Status != "not_tested" || checks[3].Status != "not_tested" {
		t.Fatalf("external checks overclaim reachability: %+v", checks[2:])
	}
}

func TestDomainRoutingChecksFlagMismatchedOrUnknownAddresses(t *testing.T) {
	t.Run("mismatched A record", func(t *testing.T) {
		checks := domainRoutingChecks([]net.IPAddr{{IP: net.ParseIP("198.51.100.8")}}, nil, "203.0.113.20", domainNetworkDirect)
		if checks[0].Status != "attention" {
			t.Fatalf("IPv4 check = %+v", checks[0])
		}
	})
	t.Run("expected address not configured", func(t *testing.T) {
		checks := domainRoutingChecks([]net.IPAddr{{IP: net.ParseIP("198.51.100.8")}}, nil, "", domainNetworkDirect)
		if checks[0].Status != "unknown" || len(checks[0].Records) != 1 {
			t.Fatalf("IPv4 check = %+v", checks[0])
		}
	})
	t.Run("resolver failure remains pending", func(t *testing.T) {
		checks := domainRoutingChecks(nil, errors.New("resolver unavailable"), "203.0.113.20", domainNetworkDirect)
		if checks[0].Status != "pending" || checks[1].Status != "pending" {
			t.Fatalf("DNS checks = %+v", checks[:2])
		}
	})
}

func TestDomainRoutingChecksDoNotMisclassifyProxyOrNATAddresses(t *testing.T) {
	ips := []net.IPAddr{{IP: net.ParseIP("198.51.100.8")}, {IP: net.ParseIP("2001:db8::8")}}
	for _, mode := range []string{domainNetworkProxy, domainNetworkNAT} {
		t.Run(mode, func(t *testing.T) {
			checks := domainRoutingChecks(ips, nil, "203.0.113.20", mode)
			if checks[0].Status != "unconfirmed" || checks[1].Status != "unconfirmed" {
				t.Fatalf("network mode %s incorrectly classifies edge addresses: %+v", mode, checks[:2])
			}
			if checks[0].Expected != "" {
				t.Fatalf("network mode %s incorrectly advertises origin comparison: %+v", mode, checks[0])
			}
		})
	}
}

func TestDomainConnectionStatusRequiresOwnedConnectedRoute(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	if err := app.Routes.save(routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	app.Config.PublicIPv4 = "203.0.113.20"
	previousLookup := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.20")}}, nil
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previousLookup })

	request := httptest.NewRequest(http.MethodGet, "/api/sites/domain-connection/demo?domain=example.com", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
	response := httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owned domain diagnostics status = %d: %s", response.Code, response.Body.String())
	}
	var result domainConnectionDiagnostics
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Domain != "example.com" || len(result.Checks) != 5 || result.Checks[1].Status != "ready" {
		t.Fatalf("domain diagnostics = %+v", result)
	}
	if result.Checks[2].Status != "ready" || result.Checks[3].Status != "not_tested" || result.Checks[4].Status != "not_tested" {
		t.Fatalf("diagnostic evidence overclaims reachability: %+v", result.Checks)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/sites/domain-connection/demo?domain=other.example.com", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
	response = httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("unconnected domain diagnostics status = %d, want 404", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/sites/domain-connection/demo?domain=example.com", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "rival"))
	response = httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("other tenant domain diagnostics status = %d, want 403", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/api/sites/domain-connection/demo?domain=example.com&network_mode=invalid", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
	response = httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid network mode status = %d, want 422", response.Code)
	}
}
