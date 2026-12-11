package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestDomainNetworkModeAndVisitorConfirmationArePersistedPerRoute(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	if err := app.Routes.save(routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	post := func(username, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, username))
		response := httptest.NewRecorder()
		app.domainConnectionStatus(response, req)
		return response
	}
	response := post("customer", `{"domain":"example.com","network_mode":"proxy"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("save proxy mode status = %d: %s", response.Code, response.Body.String())
	}
	route := app.Routes.list()[0]
	if route.NetworkMode != domainNetworkProxy || !route.VisitorAccessVerifiedAt.IsZero() {
		t.Fatalf("saved proxy settings = %+v", route)
	}
	stubDomainLookup(t, "198.51.100.8")
	evidence := getDomainConnection(t, app, "customer").Readiness.Evidence
	response = post("customer", `{"domain":"example.com","network_mode":"proxy","visitor_access_verified":true}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("confirmation without evidence status = %d, want 409: %s", response.Code, response.Body.String())
	}
	response = post("customer", `{"domain":"example.com","network_mode":"proxy","visitor_access_verified":true,"evidence":"`+evidence+`"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("save visitor confirmation status = %d: %s", response.Code, response.Body.String())
	}
	route = app.Routes.list()[0]
	if route.VisitorAccessVerifiedAt.IsZero() || route.VisitorAccessEvidence != evidence {
		t.Fatalf("visitor access confirmation was not persisted with its evidence: %+v", route)
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "confirmed" || !got.Ready {
		t.Fatalf("confirmed proxied domain readiness = %+v", got)
	}
	response = post("customer", `{"domain":"example.com","network_mode":"direct"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("change network mode status = %d: %s", response.Code, response.Body.String())
	}
	route = app.Routes.list()[0]
	if route.NetworkMode != domainNetworkDirect || !route.VisitorAccessVerifiedAt.IsZero() || route.VisitorAccessEvidence != "" {
		t.Fatalf("changing network mode did not invalidate the prior visitor confirmation: %+v", route)
	}
	response = post("rival", `{"domain":"example.com","network_mode":"proxy"}`)
	if response.Code != http.StatusForbidden {
		t.Fatalf("other tenant updated domain settings: status=%d body=%s", response.Code, response.Body.String())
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
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	route.NetworkMode = "" // Exercise the compatibility path for pre-migration route rows.
	if err := app.Routes.save(route); err != nil {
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
	if result.Domain != "example.com" || len(result.Checks) != 6 || result.Checks[1].Status != "ready" {
		t.Fatalf("domain diagnostics = %+v", result)
	}
	if result.Checks[2].Status != "ready" || result.Checks[3].Status != "not_tested" || result.Checks[4].Status != "not_tested" || result.Checks[5].Status != "pending" {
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

func TestVisitorConfirmationNeverOverridesCurrentDirectFailures(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	confirmed := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	confirmed.VisitorAccessVerifiedAt, confirmed.VisitorAccessEvidence = now.Add(-time.Hour), "evidence-a"
	healthy := func() []domainConnectionCheck {
		return []domainConnectionCheck{
			{Key: "ownership", Label: "Domain ownership", Status: "attention"},
			{Key: "ipv4", Label: "IPv4 address", Status: "ready"},
			{Key: "ipv6", Label: "IPv6 address", Status: "ready"},
			{Key: "http", Label: "Public HTTP connection", Status: "not_tested"},
			{Key: "https", Label: "HTTPS certificate", Status: "valid"},
		}
	}
	if got, state := visitorAccessCheck(confirmed, "evidence-a", healthy(), domainNetworkDirect, now); got.Status != "ready" || state != "confirmed" {
		t.Fatalf("recent confirmation with unchanged evidence = %+v %s", got, state)
	}
	expired := confirmed
	expired.VisitorAccessVerifiedAt = now.Add(-8 * 24 * time.Hour)
	if got, state := visitorAccessCheck(expired, "evidence-a", healthy(), domainNetworkDirect, now); got.Status != "pending" || state != "pending" {
		t.Fatalf("expired confirmation = %+v %s", got, state)
	}
	// Changed evidence (DNS, certificate, mode or route) needs a new test,
	// even when the new observation itself looks healthy.
	if _, state := visitorAccessCheck(confirmed, "evidence-b", healthy(), domainNetworkDirect, now); state != "stale" {
		t.Fatalf("confirmation survived changed evidence: %s", state)
	}
	unbound := confirmed
	unbound.VisitorAccessEvidence = ""
	if _, state := visitorAccessCheck(unbound, "evidence-a", healthy(), domainNetworkDirect, now); state != "stale" {
		t.Fatalf("confirmation recorded before evidence binding was accepted: %s", state)
	}
	pending := confirmed
	pending.State = "pending"
	if _, state := visitorAccessCheck(pending, "evidence-a", healthy(), domainNetworkDirect, now); state != "stale" {
		t.Fatalf("confirmation counted for an unpublished route: %s", state)
	}
	for _, failure := range []struct{ key, status string }{
		{"ipv4", "attention"}, {"ipv4", "pending"}, {"https", "expired"}, {"https", "hostname_mismatch"}, {"https", "missing"},
	} {
		checks := healthy()
		for i := range checks {
			if checks[i].Key == failure.key {
				checks[i].Status = failure.status
			}
		}
		if got, state := visitorAccessCheck(confirmed, "evidence-a", checks, domainNetworkDirect, now); got.Status != "attention" || state != "stale" {
			t.Fatalf("direct %s=%s kept a prior confirmation ready: %+v", failure.key, failure.status, got)
		}
	}
	// Behind a proxy the edge addresses and visitor certificate are outside
	// this server's view; only a failed lookup contradicts the confirmation.
	proxied := healthy()
	proxied[1].Status, proxied[2].Status, proxied[4].Status = "unconfirmed", "unconfirmed", "unconfirmed"
	proxied = append(proxied, domainConnectionCheck{Key: "origin_https", Status: "expired"})
	if _, state := visitorAccessCheck(confirmed, "evidence-a", proxied, domainNetworkProxy, now); state != "confirmed" {
		t.Fatalf("proxied confirmation was overridden by origin-only evidence: %s", state)
	}
	proxied[1].Status = "pending"
	if _, state := visitorAccessCheck(confirmed, "evidence-a", proxied, domainNetworkProxy, now); state != "stale" {
		t.Fatalf("proxied confirmation survived a failed DNS lookup: %s", state)
	}
}

func TestDomainEvidenceTracksDNSCertificateAndRouteButNotEdgeAddresses(t *testing.T) {
	route := routeState("site-demo-example_com.conf", "demo", "example.com", "applied")
	ips := func(values ...string) []net.IPAddr {
		out := []net.IPAddr{}
		for _, value := range values {
			out = append(out, net.IPAddr{IP: net.ParseIP(value)})
		}
		return out
	}
	notAfter := time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)
	cert := &siteTLSDiagnostic{Status: "valid", NotAfter: notAfter, Fingerprint: strings.Repeat("a", 64)}
	base := domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, cert)
	if again := domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, &siteTLSDiagnostic{Status: "valid", NotAfter: notAfter, Fingerprint: strings.Repeat("a", 64)}); again != base {
		t.Fatal("identical observations produced different evidence")
	}
	// A different certificate with the same expiry and status is different
	// evidence: the leaf's identity counts, not its expiry.
	renewed := &siteTLSDiagnostic{Status: "valid", NotAfter: notAfter, Fingerprint: strings.Repeat("b", 64)}
	pending := route
	pending.State = "pending"
	for name, changed := range map[string]string{
		"dns":         domainConnectionEvidence(route, domainNetworkDirect, ips("198.51.100.8"), nil, cert),
		"certificate": domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, renewed),
		"route":       domainConnectionEvidence(pending, domainNetworkDirect, ips("203.0.113.20"), nil, cert),
		"mode":        domainConnectionEvidence(route, domainNetworkProxy, ips("203.0.113.20"), nil, cert),
		"inspection":  domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, nil),
		"failing":     domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, &siteTLSDiagnostic{Status: "expired", NotAfter: notAfter, Fingerprint: strings.Repeat("a", 64)}),
	} {
		if changed == base {
			t.Fatalf("evidence ignored a %s change", name)
		}
	}
	if domainConnectionEvidence(route, domainNetworkProxy, ips("198.51.100.1"), nil, nil) != domainConnectionEvidence(route, domainNetworkProxy, ips("198.51.100.2"), nil, nil) {
		t.Fatal("rotating proxy edge addresses invalidated the evidence")
	}
	// Behind a proxy the certificate on this server is origin evidence: a
	// changed origin certificate changes the evidence too.
	if domainConnectionEvidence(route, domainNetworkProxy, ips("198.51.100.1"), nil, cert) == domainConnectionEvidence(route, domainNetworkProxy, ips("198.51.100.1"), nil, renewed) {
		t.Fatal("a replaced origin certificate left proxy evidence unchanged")
	}
}

func TestDomainReadinessUsesOneObservation(t *testing.T) {
	now := time.Now()
	applied := routeState("site-demo-example_com.conf", "demo", "example.com", "applied")
	direct := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "not_applicable"}, {Key: "https", Status: "valid"}}
	// Healthy server-side checks are configuration, not public reachability.
	if got := domainReadinessFrom(applied, domainNetworkDirect, direct, "pending", "e", now); !got.Configured || got.Ready || got.DNS != "ready" || got.Certificate != "ready" {
		t.Fatalf("healthy unconfirmed direct domain = %+v", got)
	}
	if got := domainReadinessFrom(applied, domainNetworkDirect, direct, "confirmed", "e", now); !got.Configured || !got.Ready {
		t.Fatalf("healthy confirmed direct domain = %+v", got)
	}
	// A confirmation never stands in for an observation this server lacks.
	uninspected := []domainConnectionCheck{{Key: "ipv4", Status: "unknown"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "not_tested"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, uninspected, "confirmed", "e", now); got.Configured || got.Ready || got.DNS != "unconfirmed" || got.Certificate != "uninspected" {
		t.Fatalf("confirmation upgraded unobserved checks: %+v", got)
	}
	// A web server that manages its own certificate (not read here) can be
	// configured; one whose certificate could not be inspected cannot.
	selfManaged := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "not_tested"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, selfManaged, "pending", "e", now); !got.Configured || got.Ready || got.Certificate != "uninspected" {
		t.Fatalf("self-managed certificate = %+v", got)
	}
	unreadable := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "unknown"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, unreadable, "confirmed", "e", now); got.Configured || got.Ready || got.Certificate != "unconfirmed" {
		t.Fatalf("uninspectable certificate = %+v", got)
	}
	unpublished := applied
	unpublished.State = "pending"
	if got := domainReadinessFrom(unpublished, domainNetworkDirect, direct, "confirmed", "e", now); got.Ready || got.Configured {
		t.Fatalf("unpublished route reported ready: %+v", got)
	}
	expired := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "expired"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, expired, "confirmed", "e", now); got.Ready || got.Configured || got.Certificate != "failed" {
		t.Fatalf("expired certificate reported ready: %+v", got)
	}
	proxied := []domainConnectionCheck{{Key: "ipv4", Status: "unconfirmed"}, {Key: "https", Status: "unconfirmed"}, {Key: "origin_https", Status: "expired"}}
	if got := domainReadinessFrom(applied, domainNetworkProxy, proxied, "pending", "e", now); got.Ready || !got.Configured || got.OriginCertificate != "expired" || got.Certificate != "unconfirmed" {
		t.Fatalf("unconfirmed proxied domain = %+v", got)
	}
	if got := domainReadinessFrom(applied, domainNetworkProxy, proxied, "confirmed", "e", now); !got.Ready || got.DNS != "unconfirmed" {
		t.Fatalf("confirmed proxied domain = %+v", got)
	}
}

func TestVisitorConfirmationRequiresPublishedRouteAndReviewedEvidence(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	app.Config.PublicIPv4 = "203.0.113.20"
	stubDomainLookup(t, "203.0.113.20")
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	if err := app.Routes.save(route); err != nil {
		t.Fatal(err)
	}
	confirm := func(evidence string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(`{"domain":"example.com","network_mode":"direct","visitor_access_verified":true,"evidence":"`+evidence+`"}`))
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "customer"))
		response := httptest.NewRecorder()
		app.domainConnectionStatus(response, req)
		return response
	}
	reviewed := getDomainConnection(t, app, "customer").Readiness.Evidence
	// DNS changes between the review and the confirmation.
	stubDomainLookup(t, "198.51.100.8")
	if response := confirm(reviewed); response.Code != http.StatusConflict {
		t.Fatalf("confirmation for superseded evidence status = %d, want 409", response.Code)
	}
	stubDomainLookup(t, "203.0.113.20")
	if response := confirm(reviewed); response.Code != http.StatusOK {
		t.Fatalf("confirmation status = %d: %s", response.Code, response.Body.String())
	}
	if got := getDomainConnection(t, app, "customer"); got.Readiness.VisitorAccess != "confirmed" {
		t.Fatalf("readiness after confirmation = %+v", got.Readiness)
	}
	// A failed republication withdraws the confirmation for good.
	if _, err := app.Routes.transition(route.Name, "demo", "example.com", "pending", "reload failed"); err != nil {
		t.Fatal(err)
	}
	result := getDomainConnection(t, app, "customer")
	if result.Readiness.Ready || result.Readiness.RouteState != "pending" || result.Readiness.VisitorAccess == "confirmed" {
		t.Fatalf("pending route kept readiness: %+v", result.Readiness)
	}
	if response := confirm(result.Readiness.Evidence); response.Code != http.StatusConflict {
		t.Fatalf("confirmation for an unpublished route status = %d, want 409", response.Code)
	}
	if _, err := app.Routes.transition(route.Name, "demo", "example.com", "applied", ""); err != nil {
		t.Fatal(err)
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "pending" {
		t.Fatalf("republished route revived an old confirmation: %+v", got)
	}
}

func stubDomainLookup(t *testing.T, addresses ...string) {
	t.Helper()
	previous := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		out := []net.IPAddr{}
		for _, address := range addresses {
			out = append(out, net.IPAddr{IP: net.ParseIP(address)})
		}
		return out, nil
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
}

func getDomainConnection(t *testing.T, app *App, username string) domainConnectionDiagnostics {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/sites/domain-connection/demo?domain=example.com", nil)
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, username))
	response := httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("domain diagnostics status = %d: %s", response.Code, response.Body.String())
	}
	var result domainConnectionDiagnostics
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestVisitorConfirmationMustNameTheSavedNetworkMode(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	route.NetworkMode = domainNetworkProxy
	if err := app.Routes.save(route); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(`{"domain":"example.com","network_mode":"direct","visitor_access_verified":true}`))
	request = request.WithContext(context.WithValue(request.Context(), apiTokenUsernameKey{}, "customer"))
	response := httptest.NewRecorder()
	app.domainConnectionStatus(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("stale confirmation status = %d, want 409: %s", response.Code, response.Body.String())
	}
	saved := app.Routes.list()[0]
	if saved.NetworkMode != domainNetworkProxy || !saved.VisitorAccessVerifiedAt.IsZero() {
		t.Fatalf("stale confirmation changed the route: %+v", saved)
	}
}

// confirmVisitorAccess confirms the result the customer just reviewed.
func confirmVisitorAccess(t *testing.T, app *App) {
	t.Helper()
	reviewed := getDomainConnection(t, app, "customer").Readiness.Evidence
	req := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(`{"domain":"example.com","network_mode":"direct","visitor_access_verified":true,"evidence":"`+reviewed+`"}`))
	req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "customer"))
	response := httptest.NewRecorder()
	app.domainConnectionStatus(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("confirmation status = %d: %s", response.Code, response.Body.String())
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "confirmed" || !got.Ready {
		t.Fatalf("readiness after confirmation = %+v", got)
	}
}

func newConfirmedDomainApp(t *testing.T) *App {
	t.Helper()
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	app.Config.PublicIPv4 = "203.0.113.20"
	stubDomainLookup(t, "203.0.113.20")
	if err := app.Routes.save(routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	confirmVisitorAccess(t, app)
	return app
}

func storedRoute(t *testing.T, app *App) RouteDesired {
	t.Helper()
	route, ok := app.connectedRoute("demo", "example.com")
	if !ok {
		t.Fatal("route disappeared")
	}
	return route
}

// STP-1210-014: a confirmation contradicted by different DNS answers is
// withdrawn durably, so restoring the original answers does not revive it.
func TestContradictedVisitorConfirmationDoesNotReviveWhenDNSIsRestored(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.visitorConfirmationReviews = make(chan string, 1)

	stubDomainLookup(t, "198.51.100.8")
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("readiness with different DNS answers = %+v", got)
	}
	// The diagnostic request stays read-only: it asks for a review only.
	if storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("a diagnostic GET wrote to the route")
	}
	var requested string
	select {
	case requested = <-app.visitorConfirmationReviews:
	default:
		t.Fatal("the contradicted confirmation was not sent for review")
	}
	if withdrawn := app.reconcileVisitorConfirmations(context.Background(), map[string]bool{requested: true}); len(withdrawn) != 1 {
		t.Fatalf("reconciler withdrew %v, want the contradicted route", withdrawn)
	}
	if route := storedRoute(t, app); !route.VisitorAccessVerifiedAt.IsZero() || route.VisitorAccessEvidence != "" {
		t.Fatalf("withdrawn confirmation still stored: %+v", route)
	}

	stubDomainLookup(t, "203.0.113.20")
	got := getDomainConnection(t, app, "customer").Readiness
	if got.VisitorAccess != "pending" || got.Ready || !got.Configured {
		t.Fatalf("restored DNS revived the confirmation: %+v", got)
	}
	confirmVisitorAccess(t, app)
}

func TestReconcilerSweepWithdrawsWithoutADiagnosticRequest(t *testing.T) {
	app := newConfirmedDomainApp(t)
	previous := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
	// A definite NXDOMAIN answer is contradictory evidence.
	if withdrawn := app.reconcileVisitorConfirmations(context.Background(), nil); len(withdrawn) != 1 {
		t.Fatalf("sweep withdrew %v after NXDOMAIN", withdrawn)
	}
	if !storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("NXDOMAIN left the confirmation stored")
	}
}

func TestReconcilerKeepsConfirmationsWhenItCannotObserve(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.visitorConfirmationReviews = make(chan string, 1)
	previous := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
	getDomainConnection(t, app, "customer")
	select {
	case name := <-app.visitorConfirmationReviews:
		t.Fatalf("a resolver timeout requested a review of %s", name)
	default:
	}
	if withdrawn := app.reconcileVisitorConfirmations(context.Background(), nil); len(withdrawn) != 0 {
		t.Fatalf("a resolver timeout withdrew %v", withdrawn)
	}
	stubDomainLookup(t, "203.0.113.20")
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "confirmed" {
		t.Fatalf("confirmation lost to an observation failure: %+v", got)
	}
}

func TestWithdrawalNeverClearsANewerConfirmation(t *testing.T) {
	app := newConfirmedDomainApp(t)
	observed := storedRoute(t, app)
	// The customer confirms again while the reconciler was observing.
	time.Sleep(time.Millisecond)
	confirmVisitorAccess(t, app)
	err := app.withdrawVisitorConfirmation(context.Background(), observed, "other-evidence")
	if !errors.Is(err, errVisitorConfirmationReplaced) {
		t.Fatalf("withdrawal of a superseded confirmation = %v, want errVisitorConfirmationReplaced", err)
	}
	if storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("the newer confirmation was cleared")
	}
}
