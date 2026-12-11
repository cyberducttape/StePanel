package stepanel

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDomainRoutingChecksCompareConfiguredIPv4AndFlagUnverifiedIPv6(t *testing.T) {
	ips := []net.IPAddr{
		{IP: net.ParseIP("203.0.113.20")},
		{IP: net.ParseIP("2001:db8::20")},
	}
	checks := domainRoutingChecks(ips, nil, "203.0.113.20", "", domainNetworkDirect)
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
		checks := domainRoutingChecks([]net.IPAddr{{IP: net.ParseIP("198.51.100.8")}}, nil, "203.0.113.20", "", domainNetworkDirect)
		if checks[0].Status != "attention" {
			t.Fatalf("IPv4 check = %+v", checks[0])
		}
	})
	t.Run("expected address not configured", func(t *testing.T) {
		checks := domainRoutingChecks([]net.IPAddr{{IP: net.ParseIP("198.51.100.8")}}, nil, "", "", domainNetworkDirect)
		if checks[0].Status != "unknown" || len(checks[0].Records) != 1 {
			t.Fatalf("IPv4 check = %+v", checks[0])
		}
	})
	// STP-1211-009: no answer from the resolver is not a DNS problem; an
	// answer without address records is, with its own guidance.
	t.Run("resolver failure is unknown, not a DNS problem", func(t *testing.T) {
		checks := domainRoutingChecks(nil, errors.New("resolver unavailable"), "203.0.113.20", "", domainNetworkDirect)
		if checks[0].Status != "unknown" || checks[1].Status != "unknown" || !strings.Contains(checks[0].Detail, "does not mean the record is wrong") {
			t.Fatalf("DNS checks = %+v", checks[:2])
		}
	})
	// STP-1211-015: IsNotFound covers both NXDOMAIN and a name without
	// address records, so the guidance claims neither.
	t.Run("no address records is a DNS problem", func(t *testing.T) {
		checks := domainRoutingChecks(nil, &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}, "203.0.113.20", "", domainNetworkDirect)
		if checks[0].Status != "pending" || !strings.Contains(checks[0].Detail, "No usable A or AAAA records") || strings.Contains(checks[0].Detail, "does not exist") || strings.Contains(checks[0].Detail, "expired") {
			t.Fatalf("DNS checks = %+v", checks[:2])
		}
	})
}

func TestDomainRoutingChecksDoNotMisclassifyProxyOrNATAddresses(t *testing.T) {
	ips := []net.IPAddr{{IP: net.ParseIP("198.51.100.8")}, {IP: net.ParseIP("2001:db8::8")}}
	for _, mode := range []string{domainNetworkProxy, domainNetworkNAT} {
		t.Run(mode, func(t *testing.T) {
			checks := domainRoutingChecks(ips, nil, "203.0.113.20", "", mode)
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

func evidenceOf(route, dns, certificate string) string {
	return domainEvidence{Route: route, DNS: dns, Certificate: certificate}.String()
}

const (
	evRoute   = "1111111111111111"
	evDNS     = "2222222222222222"
	evCert    = "3333333333333333"
	evChanged = "4444444444444444"
)

func TestVisitorConfirmationNeverOverridesCurrentDirectFailures(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	confirmedEvidence := evidenceOf(evRoute, evDNS, evCert)
	confirmed := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	confirmed.VisitorAccessVerifiedAt, confirmed.VisitorAccessEvidence = now.Add(-time.Hour), confirmedEvidence
	healthy := func() []domainConnectionCheck {
		return []domainConnectionCheck{
			{Key: "ownership", Label: "Domain ownership", Status: "attention"},
			{Key: "ipv4", Label: "IPv4 address", Status: "ready"},
			{Key: "ipv6", Label: "IPv6 address", Status: "ready"},
			{Key: "http", Label: "Public HTTP connection", Status: "not_tested"},
			{Key: "https", Label: "HTTPS certificate", Status: "valid"},
		}
	}
	state := func(route RouteDesired, evidence string, checks []domainConnectionCheck, mode string) string {
		t.Helper()
		_, got, _ := visitorAccessCheck(route, evidence, checks, mode, now)
		return got
	}
	if got := state(confirmed, confirmedEvidence, healthy(), domainNetworkDirect); got != "confirmed" {
		t.Fatalf("recent confirmation with unchanged evidence = %s", got)
	}
	expired := confirmed
	expired.VisitorAccessVerifiedAt = now.Add(-8 * 24 * time.Hour)
	if got := state(expired, confirmedEvidence, healthy(), domainNetworkDirect); got != "pending" {
		t.Fatalf("expired confirmation = %s", got)
	}
	// Each observed component that changed contradicts the confirmation.
	for name, evidence := range map[string]string{
		"route":       evidenceOf(evChanged, evDNS, evCert),
		"dns":         evidenceOf(evRoute, evChanged, evCert),
		"certificate": evidenceOf(evRoute, evDNS, evChanged),
	} {
		if got := state(confirmed, evidence, healthy(), domainNetworkDirect); got != "stale" {
			t.Fatalf("confirmation survived a %s change: %s", name, got)
		}
	}
	for name, stored := range map[string]string{"empty": "", "v2": "0123456789abcdef0123456789abcdef", "unobserved": evidenceOf(evRoute, domainEvidenceUnobserved, evCert)} {
		unbound := confirmed
		unbound.VisitorAccessEvidence = stored
		if got := state(unbound, confirmedEvidence, healthy(), domainNetworkDirect); got != "stale" {
			t.Fatalf("confirmation with %s stored evidence was accepted: %s", name, got)
		}
	}
	pending := confirmed
	pending.State = "pending"
	if got := state(pending, confirmedEvidence, healthy(), domainNetworkDirect); got != "stale" {
		t.Fatalf("confirmation counted for an unpublished route: %s", got)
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
		if got, s, _ := visitorAccessCheck(confirmed, confirmedEvidence, checks, domainNetworkDirect, now); got.Status != "attention" || s != "stale" {
			t.Fatalf("direct %s=%s kept a prior confirmation ready: %+v", failure.key, failure.status, got)
		}
	}
	// Behind a proxy the edge addresses and visitor certificate are outside
	// this server's view; only a failed lookup contradicts the confirmation.
	proxied := healthy()
	proxied[1].Status, proxied[2].Status, proxied[4].Status = "unconfirmed", "unconfirmed", "unconfirmed"
	proxied = append(proxied, domainConnectionCheck{Key: "origin_https", Status: "expired"})
	if got := state(confirmed, confirmedEvidence, proxied, domainNetworkProxy); got != "confirmed" {
		t.Fatalf("proxied confirmation was overridden by origin-only evidence: %s", got)
	}
	proxied[1].Status = "pending"
	if got := state(confirmed, confirmedEvidence, proxied, domainNetworkProxy); got != "stale" {
		t.Fatalf("proxied confirmation survived a failed DNS lookup: %s", got)
	}
}

// STP-1210-023: a component that could not be observed neither confirms
// nor contradicts; any observed component that contradicts withdraws.
func TestUnobservedComponentsNeverHideAContradiction(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	confirmed := routeState("site-demo-example_com.conf", "demo", "example.com", "applied")
	confirmed.VisitorAccessVerifiedAt, confirmed.VisitorAccessEvidence = now.Add(-time.Hour), evidenceOf(evRoute, evDNS, evCert)
	checks := func(ipv4, https string) []domainConnectionCheck {
		return []domainConnectionCheck{{Key: "ipv4", Label: "IPv4 address", Status: ipv4}, {Key: "ipv6", Label: "IPv6 address", Status: "ready"}, {Key: "https", Label: "HTTPS certificate", Status: https}}
	}
	for _, tc := range []struct {
		name, evidence string
		checks         []domainConnectionCheck
		want           string
	}{
		{"DNS changed, certificate timed out", evidenceOf(evRoute, evChanged, domainEvidenceUnobserved), checks("attention", "unknown"), "stale"},
		{"DNS changed (answers only), certificate timed out", evidenceOf(evRoute, evChanged, domainEvidenceUnobserved), checks("ready", "unknown"), "stale"},
		{"DNS timed out, certificate expired", evidenceOf(evRoute, domainEvidenceUnobserved, evChanged), checks("pending", "expired"), "stale"},
		{"DNS timed out, certificate replaced", evidenceOf(evRoute, domainEvidenceUnobserved, evChanged), checks("pending", "valid"), "stale"},
		{"DNS changed, certificate inspected", evidenceOf(evRoute, evChanged, evCert), checks("ready", "valid"), "stale"},
		{"DNS timed out, certificate unchanged", evidenceOf(evRoute, domainEvidenceUnobserved, evCert), checks("pending", "valid"), "unverified"},
		{"DNS unchanged, certificate timed out", evidenceOf(evRoute, evDNS, domainEvidenceUnobserved), checks("ready", "unknown"), "unverified"},
		{"both timed out", evidenceOf(evRoute, domainEvidenceUnobserved, domainEvidenceUnobserved), checks("pending", "unknown"), "unverified"},
	} {
		if _, got, _ := visitorAccessCheck(confirmed, tc.evidence, tc.checks, domainNetworkDirect, now); got != tc.want {
			t.Errorf("%s: state = %s, want %s", tc.name, got, tc.want)
		}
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
	// Unobservable components are marked, separately; NXDOMAIN is observed.
	timeout := &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}
	nxdomain := &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	for name, tc := range map[string]struct {
		evidence    string
		dns, certOK bool
	}{
		"dns timeout":         {domainConnectionEvidence(route, domainNetworkDirect, nil, timeout, cert), false, true},
		"nxdomain":            {domainConnectionEvidence(route, domainNetworkDirect, nil, nxdomain, cert), true, true},
		"certificate unknown": {domainConnectionEvidence(route, domainNetworkDirect, ips("203.0.113.20"), nil, &siteTLSDiagnostic{Status: "unknown"}), true, false},
	} {
		parsed, ok := parseDomainEvidence(tc.evidence)
		if !ok || (parsed.DNS != domainEvidenceUnobserved) != tc.dns || (parsed.Certificate != domainEvidenceUnobserved) != tc.certOK {
			t.Errorf("%s: evidence %q (parsed %+v)", name, tc.evidence, parsed)
		}
	}
	parsedBase, _ := parseDomainEvidence(base)
	parsedNX, _ := parseDomainEvidence(domainConnectionEvidence(route, domainNetworkDirect, nil, nxdomain, cert))
	if parsedNX.DNS == parsedBase.DNS || parsedNX.Certificate != parsedBase.Certificate {
		t.Fatal("NXDOMAIN must change only the DNS component")
	}
}

func TestDomainReadinessUsesOneObservation(t *testing.T) {
	now := time.Now()
	applied := routeState("site-demo-example_com.conf", "demo", "example.com", "applied")
	direct := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "not_applicable"}, {Key: "https", Status: "valid"}}
	// Healthy server-side checks are configuration, not public reachability.
	if got := domainReadinessFrom(applied, domainNetworkDirect, direct, "pending", "e", "", now); !got.Configured || got.Ready || got.DNS != "ready" || got.Certificate != "ready" {
		t.Fatalf("healthy unconfirmed direct domain = %+v", got)
	}
	if got := domainReadinessFrom(applied, domainNetworkDirect, direct, "confirmed", "e", "", now); !got.Configured || !got.Ready {
		t.Fatalf("healthy confirmed direct domain = %+v", got)
	}
	// A confirmation never stands in for an observation this server lacks.
	uninspected := []domainConnectionCheck{{Key: "ipv4", Status: "unknown"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "not_tested"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, uninspected, "confirmed", "e", "", now); got.Configured || got.Ready || got.DNS != "unconfirmed" || got.Certificate != "uninspected" {
		t.Fatalf("confirmation upgraded unobserved checks: %+v", got)
	}
	// A web server that manages its own certificate (not read here) can be
	// configured; one whose certificate could not be inspected cannot.
	selfManaged := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "not_tested"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, selfManaged, "pending", "e", "", now); !got.Configured || got.Ready || got.Certificate != "uninspected" {
		t.Fatalf("self-managed certificate = %+v", got)
	}
	unreadable := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "unknown"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, unreadable, "confirmed", "e", "", now); got.Configured || got.Ready || got.Certificate != "unconfirmed" {
		t.Fatalf("uninspectable certificate = %+v", got)
	}
	unpublished := applied
	unpublished.State = "pending"
	if got := domainReadinessFrom(unpublished, domainNetworkDirect, direct, "confirmed", "e", "", now); got.Ready || got.Configured {
		t.Fatalf("unpublished route reported ready: %+v", got)
	}
	expired := []domainConnectionCheck{{Key: "ipv4", Status: "ready"}, {Key: "ipv6", Status: "ready"}, {Key: "https", Status: "expired"}}
	if got := domainReadinessFrom(applied, domainNetworkDirect, expired, "confirmed", "e", "", now); got.Ready || got.Configured || got.Certificate != "failed" {
		t.Fatalf("expired certificate reported ready: %+v", got)
	}
	// STP-1211-014: behind a proxy, a failing origin certificate counts
	// according to how the proxy connects.
	proxied := []domainConnectionCheck{{Key: "ipv4", Status: "unconfirmed"}, {Key: "https", Status: "unconfirmed"}, {Key: "origin_https", Status: "expired"}}
	for transport, want := range map[string]struct {
		configured bool
		problem    string
	}{
		"":                           {false, "transport_unknown"},
		originTransportHTTPSVerified: {false, "certificate_rejected"},
		originTransportHTTPS:         {true, ""},
		originTransportHTTP:          {true, ""},
	} {
		route := applied
		route.OriginTransport = transport
		got := domainReadinessFrom(route, domainNetworkProxy, proxied, "confirmed", "e", "", now)
		if got.Configured != want.configured || got.Ready != want.configured || got.OriginProblem != want.problem || got.OriginCertificate != "expired" || got.DNS != "unconfirmed" {
			t.Fatalf("proxied domain, transport %q, expired origin certificate = %+v", transport, got)
		}
		if block := visitorConfirmationBlock(route, got); strings.Contains(block, "proxy") == want.configured {
			t.Fatalf("transport %q: confirmation block %q", transport, block)
		}
	}
	healthy := []domainConnectionCheck{{Key: "ipv4", Status: "unconfirmed"}, {Key: "https", Status: "unconfirmed"}, {Key: "origin_https", Status: "valid"}}
	if got := domainReadinessFrom(applied, domainNetworkProxy, healthy, "pending", "e", "", now); got.Ready || !got.Configured || got.OriginTransport != "unknown" || got.OriginProblem != "" {
		t.Fatalf("unconfirmed proxied domain with a valid origin certificate = %+v", got)
	}
	if got := domainReadinessFrom(applied, domainNetworkProxy, healthy, "confirmed", "e", "", now); !got.Ready || got.Availability != "not_monitored" {
		t.Fatalf("confirmed proxied domain = %+v", got)
	}
}

// STP-1211-014: the origin transport is saved per route, survives a
// restart, is cleared for a direct connection, and changing it withdraws
// the visitor confirmation.
func TestOriginTransportIsSavedAndChangesTheEvidence(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	route := routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")
	if err := app.Routes.save(route); err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(body))
		req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "customer"))
		response := httptest.NewRecorder()
		app.domainConnectionStatus(response, req)
		return response
	}
	if response := post(`{"domain":"example.com","network_mode":"proxy","origin_transport":"https_verified"}`); response.Code != http.StatusOK {
		t.Fatalf("save transport = %d %s", response.Code, response.Body.String())
	}
	if got := storedRoute(t, app); got.OriginTransport != originTransportHTTPSVerified || got.NetworkMode != domainNetworkProxy {
		t.Fatalf("saved route = %+v", got)
	}
	if got := reopenedRoutes(t, app); func() string {
		for _, r := range got.list() {
			if r.Name == route.Name {
				return r.OriginTransport
			}
		}
		return "missing"
	}() != originTransportHTTPSVerified {
		t.Fatal("the origin transport did not survive a restart")
	}
	// Omitting it keeps it; a lifecycle transition keeps it.
	if response := post(`{"domain":"example.com","network_mode":"proxy"}`); response.Code != http.StatusOK || storedRoute(t, app).OriginTransport != originTransportHTTPSVerified {
		t.Fatalf("saving without origin_transport changed it: %d %+v", response.Code, storedRoute(t, app))
	}
	if _, err := app.Routes.transition(route.Name, "demo", "example.com", "applied", ""); err != nil || storedRoute(t, app).OriginTransport != originTransportHTTPSVerified {
		t.Fatalf("a route transition lost the origin transport: %v", err)
	}
	// Changing it changes the route evidence and clears a confirmation.
	withConfirmation := storedRoute(t, app)
	before := domainConnectionEvidence(withConfirmation, domainNetworkProxy, nil, errors.New("x"), nil)
	if _, err := app.Routes.updateSettings(route.Name, "demo", "example.com", func(r *RouteDesired) error {
		r.VisitorAccessVerifiedAt, r.VisitorAccessEvidence = time.Now().UTC(), before
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if response := post(`{"domain":"example.com","network_mode":"proxy","origin_transport":"http"}`); response.Code != http.StatusOK {
		t.Fatalf("change transport = %d", response.Code)
	}
	changed := storedRoute(t, app)
	if !changed.VisitorAccessVerifiedAt.IsZero() || changed.OriginTransport != originTransportHTTP {
		t.Fatalf("changing the origin transport kept the confirmation: %+v", changed)
	}
	if after := domainConnectionEvidence(changed, domainNetworkProxy, nil, errors.New("x"), nil); after == before {
		t.Fatal("the origin transport is not part of the route evidence")
	}
	// Unset transport keeps the evidence recorded before the setting existed.
	unset := changed
	unset.OriginTransport = ""
	legacy := domainEvidence{Route: evidenceDigest("route", unset.Name, unset.State, domainNetworkProxy)}
	if parsed, _ := parseDomainEvidence(domainConnectionEvidence(unset, domainNetworkProxy, nil, errors.New("x"), nil)); parsed.Route != legacy.Route {
		t.Fatal("an unset origin transport changed existing route evidence")
	}
	// A direct connection has none; invalid values are refused.
	if response := post(`{"domain":"example.com","network_mode":"direct"}`); response.Code != http.StatusOK || storedRoute(t, app).OriginTransport != "" {
		t.Fatalf("switching to direct kept the origin transport: %+v", storedRoute(t, app))
	}
	for _, body := range []string{
		`{"domain":"example.com","network_mode":"proxy","origin_transport":"ftp"}`,
		`{"domain":"example.com","network_mode":"direct","origin_transport":"http"}`,
		`{"domain":"example.com","network_mode":"proxy","origin_transport":"http","visitor_access_verified":true,"evidence":"x"}`,
	} {
		if response := post(body); response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s = %d, want 422", body, response.Code)
		}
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

// reopenedRoutes reads the route store back from its durable storage, as a
// restarted panel would.
func reopenedRoutes(t *testing.T, app *App) *RouteStore {
	t.Helper()
	reopened, err := OpenRouteStore(app.Routes.path)
	if err != nil {
		t.Fatal(err)
	}
	if app.Routes.rows.bound() {
		if err := bindRoutes(reopened, app.Routes.rows.db); err != nil {
			t.Fatal(err)
		}
	}
	return reopened
}

// STP-1210-014/020 and STP-1211-002/003: the observation that sees a
// contradiction withdraws the confirmation durably before it answers. A
// restart right after it, and a DNS rollback, cannot revive it, and no
// later request reports it as valid.
func TestContradictionIsWithdrawnDurablyBeforeTheResponse(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.Metrics = &Metrics{}
	stubDomainLookup(t, "198.51.100.8")
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("readiness with different DNS answers = %+v", got)
	}
	// Durable at once: a panel restarted now reads no confirmation.
	reopened := reopenedRoutes(t, app)
	for _, route := range reopened.list() {
		if route.Name == "site-demo-example_com.caddy" && (!route.VisitorAccessVerifiedAt.IsZero() || route.VisitorAccessEvidence != "") {
			t.Fatalf("the contradicted confirmation survived a restart: %+v", route)
		}
	}
	app.Routes = reopened
	// The original answers return: the confirmation stays withdrawn.
	stubDomainLookup(t, "203.0.113.20")
	got := getDomainConnection(t, app, "customer").Readiness
	if got.VisitorAccess != "pending" || got.Ready || !got.Configured {
		t.Fatalf("restored DNS revived the confirmation: %+v", got)
	}
	if app.Metrics.visitorWithdrawals.Load() != 1 {
		t.Fatalf("withdrawals = %d, want 1", app.Metrics.visitorWithdrawals.Load())
	}
	confirmVisitorAccess(t, app)
	if got := getDomainConnection(t, app, "customer").Readiness; !got.Ready {
		t.Fatalf("a new confirmation was not accepted: %+v", got)
	}
}

func TestSweepWithdrawsWithoutADiagnosticRequestAndSkipsExpired(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.Metrics = &Metrics{}
	expired := routeState("site-demo-old_example_com.caddy", "demo", "old.example.com", "applied")
	expired.VisitorAccessVerifiedAt, expired.VisitorAccessEvidence = time.Now().Add(-8*24*time.Hour), evidenceOf(evRoute, evDNS, evCert)
	if err := app.Routes.save(expired); err != nil {
		t.Fatal(err)
	}
	previous := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
	// A definite NXDOMAIN answer is contradictory evidence.
	withdrawn := app.sweepVisitorConfirmations(context.Background())
	if len(withdrawn) != 1 || withdrawn[0] != "site-demo-example_com.caddy" {
		t.Fatalf("sweep withdrew %v, want only the live confirmation", withdrawn)
	}
	if !storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("NXDOMAIN left the confirmation stored")
	}
	if app.Metrics.visitorSweepRoutes.Load() != 1 || app.Metrics.visitorSweeps.Load() != 1 || app.Metrics.visitorWithdrawals.Load() != 1 {
		t.Fatalf("sweep metrics: routes=%d sweeps=%d withdrawals=%d", app.Metrics.visitorSweepRoutes.Load(), app.Metrics.visitorSweeps.Load(), app.Metrics.visitorWithdrawals.Load())
	}
	var exported strings.Builder
	app.Metrics.Write(&exported)
	for _, metric := range []string{"stepanel_visitor_confirmation_sweep_duration_seconds", "stepanel_visitor_confirmations_withdrawn_total 1", "stepanel_visitor_confirmation_withdrawal_failures_total 0"} {
		if !strings.Contains(exported.String(), metric) {
			t.Fatalf("metrics lack %q", metric)
		}
	}
}

// STP-1211-007: a withdrawal takes no site lock, so a site busy with a long
// operation never delays it.
func TestWithdrawalDoesNotWaitForABusySite(t *testing.T) {
	app := newConfirmedDomainApp(t)
	_, release, err := app.acquireSiteMutationLocksContext(context.Background(), "demo", "long-operation")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	stubDomainLookup(t, "198.51.100.8")
	started := time.Now()
	getDomainConnection(t, app, "customer")
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the withdrawal waited %s for the site lock", elapsed)
	}
	if !storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("the confirmation was not withdrawn while the site was busy")
	}
}

func TestReconcilerKeepsConfirmationsWhenItCannotObserve(t *testing.T) {
	app := newConfirmedDomainApp(t)
	previous := lookupDomainIPAddresses
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true}
	}
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
	result := getDomainConnection(t, app, "customer")
	got := result.Readiness
	if got.VisitorAccess != "unverified" || got.Ready || got.Configured {
		t.Fatalf("readiness during a resolver timeout = %+v", got)
	}
	// STP-1211-009: no answer is not evidence the records are wrong.
	if got.DNS != "unavailable" || got.DNSProblem != "resolver_failure" {
		t.Fatalf("resolver timeout reported as dns=%q problem=%q", got.DNS, got.DNSProblem)
	}
	// STP-1211-004: the response says a confirmation would be refused.
	if result.CanConfirmVisitorAccess || !strings.Contains(result.ConfirmationBlockedReason, "DNS lookup unavailable") {
		t.Fatalf("confirmation eligibility during a resolver timeout: %v %q", result.CanConfirmVisitorAccess, result.ConfirmationBlockedReason)
	}
	if withdrawn := app.sweepVisitorConfirmations(context.Background()); len(withdrawn) != 0 {
		t.Fatalf("a resolver timeout withdrew %v", withdrawn)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/sites/domain-connection/demo", strings.NewReader(`{"domain":"example.com","network_mode":"direct","visitor_access_verified":true,"evidence":"`+got.Evidence+`"}`))
	req = req.WithContext(context.WithValue(req.Context(), apiTokenUsernameKey{}, "customer"))
	response := httptest.NewRecorder()
	app.domainConnectionStatus(response, req)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), result.ConfirmationBlockedReason) {
		t.Fatalf("confirmation of an incomplete observation = %d %q, want 409 with the advertised reason", response.Code, response.Body.String())
	}
	stubDomainLookup(t, "203.0.113.20")
	if got := getDomainConnection(t, app, "customer"); got.Readiness.VisitorAccess != "confirmed" || !got.CanConfirmVisitorAccess {
		t.Fatalf("confirmation lost to an observation failure: %+v", got)
	}
}

func TestDNSProblemsAreToldApart(t *testing.T) {
	app := newConfirmedDomainApp(t)
	previous := lookupDomainIPAddresses
	t.Cleanup(func() { lookupDomainIPAddresses = previous })
	lookupDomainIPAddresses = func(context.Context, string) ([]net.IPAddr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.DNS != "failed" || got.DNSProblem != "no_records" {
		t.Fatalf("no address records = dns %q problem %q", got.DNS, got.DNSProblem)
	}
	stubDomainLookup(t, "198.51.100.8")
	if got := getDomainConnection(t, app, "customer").Readiness; got.DNS != "failed" || got.DNSProblem != "mismatch" {
		t.Fatalf("other address = dns %q problem %q", got.DNS, got.DNSProblem)
	}
	stubDomainLookup(t, "203.0.113.20")
	if got := getDomainConnection(t, app, "customer").Readiness; got.DNS != "ready" || got.DNSProblem != "" {
		t.Fatalf("matching address = dns %q problem %q", got.DNS, got.DNSProblem)
	}
}

func TestWithdrawalNeverClearsANewerConfirmation(t *testing.T) {
	app := newConfirmedDomainApp(t)
	observed := storedRoute(t, app)
	contradiction := visitorContradiction{Route: observed.Name, Site: observed.Site, Domain: observed.Domain, VerifiedAt: observed.VisitorAccessVerifiedAt, ConfirmedEvidence: observed.VisitorAccessEvidence, ObservedEvidence: "other", ObservedAt: time.Now()}
	// The customer confirms again before this withdrawal is applied.
	time.Sleep(time.Millisecond)
	confirmVisitorAccess(t, app)
	if err := app.withdrawVisitorConfirmation(context.Background(), contradiction); !errors.Is(err, errVisitorConfirmationReplaced) {
		t.Fatalf("withdrawal of a superseded confirmation = %v, want errVisitorConfirmationReplaced", err)
	}
	if storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("the newer confirmation was cleared")
	}
}

// STP-1210-022: a working dual-stack website is configured once IPv4
// matches; its IPv6 is verified exactly when STEPANEL_PUBLIC_IPV6 is set,
// and otherwise reported as unverified rather than misconfigured.
func TestDualStackWebsiteCanBeConfiguredAndReady(t *testing.T) {
	journey := newCustomerJourney(t)
	app := journey.f.app
	if _, err := app.Accounts.AssignSite("customer", "demo"); err != nil {
		t.Fatal(err)
	}
	app.Config.PublicIPv4 = "203.0.113.20"
	stubDomainLookup(t, "203.0.113.20", "2001:db8:5::20")
	if err := app.Routes.save(routeState("site-demo-example_com.caddy", "demo", "example.com", "applied")); err != nil {
		t.Fatal(err)
	}
	got := getDomainConnection(t, app, "customer").Readiness
	if got.DNS != "unverified" || !got.Configured || got.Ready {
		t.Fatalf("dual-stack without an expected IPv6 = %+v", got)
	}
	confirmVisitorAccess(t, app)
	if got := getDomainConnection(t, app, "customer").Readiness; !got.Ready || got.DNS != "unverified" {
		t.Fatalf("confirmed dual-stack website = %+v", got)
	}
	app.Config.PublicIPv6 = "2001:db8:5::20"
	if got := getDomainConnection(t, app, "customer").Readiness; got.DNS != "ready" || !got.Configured {
		t.Fatalf("dual-stack with matching expected IPv6 = %+v", got)
	}
	app.Config.PublicIPv6 = "2001:db8:5::99"
	if got := getDomainConnection(t, app, "customer").Readiness; got.DNS != "failed" || got.Configured || got.Ready {
		t.Fatalf("dual-stack with a mismatched IPv6 = %+v", got)
	}
}

func TestPublicIPv6Validation(t *testing.T) {
	for value, want := range map[string]bool{
		"2606:4700::6810:84e5": true, "2a01:4f8:c17:1::1": true,
		"203.0.113.20": false, "::1": false, "fd00::1": false, "fe80::1": false,
		"2001:db8::1": false, "64:ff9b::1": false, "2002::1": false, "not-an-ip": false,
	} {
		if got := validPublicIPv6(value); got != want {
			t.Errorf("validPublicIPv6(%q) = %v, want %v", value, got, want)
		}
	}
}

// failVisitorWithdrawalSaves makes every withdrawal save fail, as during a
// control-plane database outage, until the returned function restores it.
func failVisitorWithdrawalSaves(t *testing.T) func() {
	t.Helper()
	previous := saveVisitorWithdrawal
	saveVisitorWithdrawal = func(*App, visitorContradiction, func(*RouteDesired) error) error {
		return errors.New("control-plane database unavailable")
	}
	restore := func() { saveVisitorWithdrawal = previous }
	t.Cleanup(restore)
	return restore
}

func pendingSpoolFiles(t *testing.T, app *App) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(app.Config.RecoveryRoot, visitorWithdrawalSpoolDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return entries
}

// STP-1211-011: a withdrawal that cannot be saved is held as pending, so the
// confirmation stays withdrawn through a DNS rollback and a restart, until
// the withdrawal is saved.
func TestFailedWithdrawalStaysWithdrawnThroughRollbackAndRestart(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.Metrics = &Metrics{}
	app.Config.RecoveryRoot = t.TempDir()
	restore := failVisitorWithdrawalSaves(t)
	stubDomainLookup(t, "198.51.100.8")
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("readiness with contradicting DNS = %+v", got)
	}
	if storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("the outage was not simulated: the confirmation was cleared")
	}
	if n := len(pendingSpoolFiles(t, app)); n != 1 {
		t.Fatalf("pending spool files = %d, want 1", n)
	}
	if app.Metrics.visitorWithdrawalFailures.Load() == 0 || app.Metrics.visitorWithdrawalsPending.Load() != 1 {
		t.Fatalf("failures=%d pending=%d", app.Metrics.visitorWithdrawalFailures.Load(), app.Metrics.visitorWithdrawalsPending.Load())
	}
	// DNS rolls back before the next save succeeds: still withdrawn.
	stubDomainLookup(t, "203.0.113.20")
	result := getDomainConnection(t, app, "customer")
	if got := result.Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("a DNS rollback revived an unsaved withdrawal: %+v", got)
	}
	if !strings.Contains(result.Checks[len(result.Checks)-1].Detail, "no longer counts") {
		t.Fatalf("visitor check does not explain the pending withdrawal: %+v", result.Checks[len(result.Checks)-1])
	}
	// A restart (empty memory, same spool) keeps it withdrawn.
	app.visitorPending.mu.Lock()
	app.visitorPending.pending = nil
	app.visitorPending.mu.Unlock()
	if n, err := app.loadPendingVisitorWithdrawals(); err != nil || n != 1 {
		t.Fatalf("loaded %d pending withdrawals: %v", n, err)
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("a restart revived an unsaved withdrawal: %+v", got)
	}
	// The database returns: the retry saves it and drops the spool.
	restore()
	app.retryPendingVisitorWithdrawals(context.Background())
	if !storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatal("the retried withdrawal was not saved")
	}
	if n := len(pendingSpoolFiles(t, app)); n != 0 || app.Metrics.visitorWithdrawalsPending.Load() != 0 {
		t.Fatalf("after the retry: spool files=%d pending=%d", n, app.Metrics.visitorWithdrawalsPending.Load())
	}
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "pending" || got.Ready {
		t.Fatalf("after the saved withdrawal = %+v", got)
	}
}

// STP-1211-011: with no spool (unwritable recovery root) the process still
// fails closed from memory.
func TestFailedWithdrawalFailsClosedWithoutTheSpool(t *testing.T) {
	app := newConfirmedDomainApp(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	app.Config.RecoveryRoot = blocker
	failVisitorWithdrawalSaves(t)
	stubDomainLookup(t, "198.51.100.8")
	getDomainConnection(t, app, "customer")
	stubDomainLookup(t, "203.0.113.20")
	if got := getDomainConnection(t, app, "customer").Readiness; got.VisitorAccess != "stale" || got.Ready {
		t.Fatalf("without a spool, a rollback revived the confirmation: %+v", got)
	}
}

// STP-1211-011: a request cancelled after the contradiction was observed
// does not abandon its withdrawal.
func TestCancelledRequestStillWithdraws(t *testing.T) {
	app := newConfirmedDomainApp(t)
	stubDomainLookup(t, "198.51.100.8")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := app.observeDomainConnection(ctx, storedRoute(t, app), domainNetworkDirect)
	if !result.Withdrawn || !storedRoute(t, app).VisitorAccessVerifiedAt.IsZero() {
		t.Fatalf("a cancelled request abandoned the withdrawal: withdrawn=%v", result.Withdrawn)
	}
}

// STP-1211-011: a confirmation given after the pending contradiction is
// newer; the pending withdrawal never clears it and is dropped.
func TestPendingWithdrawalPreservesANewerConfirmation(t *testing.T) {
	app := newConfirmedDomainApp(t)
	app.Config.RecoveryRoot = t.TempDir()
	restore := failVisitorWithdrawalSaves(t)
	stubDomainLookup(t, "198.51.100.8")
	getDomainConnection(t, app, "customer")
	// The customer confirms again while the old withdrawal is still pending.
	stubDomainLookup(t, "203.0.113.20")
	time.Sleep(time.Millisecond)
	confirmVisitorAccess(t, app)
	newer := storedRoute(t, app)
	restore()
	app.retryPendingVisitorWithdrawals(context.Background())
	if got := storedRoute(t, app); !got.VisitorAccessVerifiedAt.Equal(newer.VisitorAccessVerifiedAt) {
		t.Fatalf("the pending withdrawal cleared a newer confirmation: %+v", got)
	}
	if n := len(pendingSpoolFiles(t, app)); n != 0 {
		t.Fatalf("a pending withdrawal of a replaced confirmation was kept (%d files)", n)
	}
	if got := getDomainConnection(t, app, "customer").Readiness; !got.Ready {
		t.Fatalf("the newer confirmation does not count: %+v", got)
	}
}
