package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
	"github.com/cyberducttape/StePanel/internal/state"
)

type domainConnectionCheck struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Status   string   `json:"status"`
	Detail   string   `json:"detail"`
	Expected string   `json:"expected,omitempty"`
	Records  []string `json:"records,omitempty"`
}

type domainConnectionDiagnostics struct {
	Site                    string                  `json:"site"`
	Domain                  string                  `json:"domain"`
	NetworkMode             string                  `json:"network_mode"`
	VisitorAccessVerifiedAt time.Time               `json:"visitor_access_verified_at,omitempty"`
	Collected               time.Time               `json:"collected_at"`
	Checks                  []domainConnectionCheck `json:"checks"`
	HTTPURL                 string                  `json:"http_url"`
	HTTPSURL                string                  `json:"https_url"`
	Readiness               domainReadiness         `json:"readiness"`
	// incomplete marks an observation that could not see DNS or the
	// certificate (a resolver timeout, an uninspectable certificate). It is
	// not evidence against a confirmation, so it never invalidates one.
	incomplete bool
}

// domainReadiness is the single readiness verdict for a connected domain,
// derived from one observation. Clients (the WordPress Admin link) use it
// instead of combining separately collected snapshots.
type domainReadiness struct {
	// RouteState is the route's lifecycle state; only "applied" can be ready.
	RouteState string `json:"route_state"`
	// DNS and Certificate are what this server observed: "ready", "failed"
	// or "unconfirmed". A browser confirmation never upgrades them. For a
	// direct connection Certificate is the certificate this server holds for
	// the domain, or "uninspected" where the web server manages its own
	// certificate and this server does not read it; behind a proxy or load
	// balancer the visitor-facing certificate is outside this server's view
	// and stays "unconfirmed".
	DNS         string `json:"dns"`
	Certificate string `json:"certificate"`
	// OriginCertificate is the certificate status on this server when a
	// proxy or load balancer terminates visitor HTTPS ("" when not inspected).
	OriginCertificate string `json:"origin_certificate,omitempty"`
	// VisitorAccess is "confirmed", "pending" (never or no longer within
	// seven days) or "stale" (the evidence it vouched for has changed).
	VisitorAccess string `json:"visitor_access"`
	// Configured is true when the server-side configuration checks pass:
	// the route is published and nothing this server observed fails (for a
	// direct connection, DNS points here). It does not show that the public
	// internet can reach the website.
	Configured bool `json:"configured"`
	// Ready is Configured plus a current browser confirmation of visitor
	// access: only then is the website known to be publicly reachable.
	Ready bool `json:"ready"`
	// Evidence fingerprints this observation. A visitor confirmation names
	// it, so it can only vouch for the result the customer reviewed.
	Evidence    string    `json:"evidence"`
	CollectedAt time.Time `json:"collected_at"`
}

var lookupDomainIPAddresses = func(ctx context.Context, domain string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, domain)
}

const (
	domainNetworkDirect = "direct"
	domainNetworkProxy  = "proxy"
	domainNetworkNAT    = "nat"
)

func validDomainNetworkMode(mode string) bool {
	switch mode {
	case "", domainNetworkDirect, domainNetworkProxy, domainNetworkNAT:
		return true
	default:
		return false
	}
}

func domainRoutingChecks(ips []net.IPAddr, lookupErr error, expectedIPv4, networkMode string) []domainConnectionCheck {
	if networkMode == "" {
		networkMode = domainNetworkDirect
	}
	var ipv4, ipv6 []string
	for _, address := range ips {
		if v4 := address.IP.To4(); v4 != nil {
			ipv4 = append(ipv4, v4.String())
		} else if address.IP.To16() != nil {
			ipv6 = append(ipv6, address.IP.String())
		}
	}
	sort.Strings(ipv4)
	sort.Strings(ipv6)

	aCheck := domainConnectionCheck{Key: "ipv4", Label: "IPv4 address", Status: "unknown", Records: ipv4}
	if lookupErr != nil {
		aCheck.Status = "pending"
		aCheck.Detail = "The server could not get an A/AAAA answer from its DNS resolver. Check the record at your DNS provider and try again."
	} else if networkMode == domainNetworkProxy {
		aCheck.Status = "unconfirmed"
		aCheck.Detail = "This domain uses a CDN or reverse proxy. The DNS addresses belong to that provider and cannot be compared with this server. Confirm the origin address in your provider's dashboard and test the website from your browser."
	} else if networkMode == domainNetworkNAT {
		aCheck.Status = "unconfirmed"
		aCheck.Detail = "This website uses a NAT gateway or load balancer. DNS may correctly point to the public edge instead of this server. Confirm that the edge forwards web traffic to this host, then test the website from your browser."
	} else if expectedIPv4 == "" {
		aCheck.Detail = "StePanel has no expected public IPv4 configured. Ask your hosting provider for this server's website IP, then compare it with the A record at your DNS provider."
	} else {
		aCheck.Expected = expectedIPv4
		switch {
		case lookupErr != nil:
			aCheck.Status = "pending"
			aCheck.Detail = "The server could not get an A/AAAA answer from its DNS resolver. Check the record at your DNS provider and try again."
		case len(ipv4) == 1 && ipv4[0] == expectedIPv4:
			aCheck.Status = "ready"
			aCheck.Detail = "The A record seen by this server matches its configured public IPv4 address."
		case len(ipv4) == 0:
			aCheck.Status = "attention"
			aCheck.Detail = "No IPv4 A record was found. Add an A record for this domain with the expected server address."
		default:
			aCheck.Status = "attention"
			aCheck.Detail = "The A record does not resolve only to the expected server address. Update or remove records that point elsewhere."
		}
	}

	AAAA := domainConnectionCheck{Key: "ipv6", Label: "IPv6 address", Status: "ready", Records: ipv6}
	if lookupErr != nil {
		AAAA.Status = "pending"
		AAAA.Detail = "The server could not read the domain's DNS answers. Check the AAAA record at your DNS provider and try again."
	} else if networkMode == domainNetworkProxy {
		AAAA.Status = "unconfirmed"
		AAAA.Detail = "IPv6 routing is managed by your CDN or reverse proxy. Confirm its IPv6 setting with that provider; an address here does not reveal the origin server's IPv6 configuration."
	} else if networkMode == domainNetworkNAT {
		AAAA.Status = "unconfirmed"
		AAAA.Detail = "This website uses a NAT gateway or load balancer. Confirm IPv6 forwarding with your hosting provider; an address here does not reveal the server's IPv6 configuration."
	} else if len(ipv6) > 0 {
		AAAA.Status = "unconfirmed"
		if networkMode == domainNetworkNAT {
			AAAA.Detail = "An IPv6 address is published, but StePanel cannot compare it with the public address of your NAT gateway or load balancer. Confirm it with your hosting provider before changing this record."
		} else {
			AAAA.Detail = "An IPv6 address is published, but StePanel has no expected public IPv6 address to compare it with. Confirm it with your hosting provider before changing this record."
		}
	} else {
		AAAA.Detail = "No IPv6 record is published. This is fine when your hosting provider gave you only an IPv4 address."
	}

	return []domainConnectionCheck{
		aCheck,
		AAAA,
		{Key: "http", Label: "Public HTTP connection", Status: "not_tested", Detail: "This server cannot prove inbound public reachability. Open the HTTP test from your browser and check that the page loads; if it does not, ask your hosting provider to allow inbound port 80."},
		{Key: "https", Label: "HTTPS certificate", Status: "not_tested", Detail: "A local certificate record is not proof that visitors can complete an HTTPS connection. Open the HTTPS test from your browser after DNS and port 443 are ready."},
	}
}

func (a *App) domainConnectionStatus(w http.ResponseWriter, r *http.Request) {
	site := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/sites/domain-connection/"), "/")
	if r.Method == http.MethodPost {
		a.updateDomainNetworkMode(w, r, site)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	domain := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("domain")))

	if !safeDomainConnectionSite(site) || !domainname.Valid(domain) {
		http.Error(w, "invalid site or domain", http.StatusUnprocessableEntity)
		return
	}
	access, ok := a.requireSiteAccess(w, r, site, "invalid or inaccessible site", http.StatusForbidden)
	if !ok || !a.requireCustomerScope(w, r, "site:read") {
		return
	}
	if a.Routes == nil {
		http.Error(w, "domain route inventory is unavailable", http.StatusServiceUnavailable)
		return
	}
	matched, found := a.connectedRoute(site, domain)
	if !found {
		http.Error(w, "domain is not connected to this website", http.StatusNotFound)
		return
	}
	networkMode := matched.NetworkMode
	if networkMode == "" {
		// Old persisted routes predate server-side network mode. Accept the
		// query during migration, but every new UI selection is persisted.
		networkMode = strings.TrimSpace(r.URL.Query().Get("network_mode"))
	}
	if !validDomainNetworkMode(networkMode) {
		http.Error(w, "invalid site or domain", http.StatusUnprocessableEntity)
		return
	}

	ownership := domainConnectionCheck{Key: "ownership", Label: "Domain ownership", Status: "not_applicable", Detail: "This domain was connected by the hosting administrator; customer TXT proof is not recorded for it."}
	if !a.Auth.IsAdministrator(r) {
		ownership.Status = "attention"
		ownership.Detail = "StePanel does not have a verified TXT ownership record for this website. Ask your hosting provider to review the domain setup."
	}
	if a.Domains != nil {
		if claim, claimed := a.Domains.get(domain); claimed {
			owned := claim.Site == site && !claim.expired(time.Now()) && claim.State == "verified" && !claim.VerifiedAt.IsZero()
			if !a.Auth.IsAdministrator(r) {
				owned = owned && claim.Tenant == access.TenantID()
			}
			if owned {
				ownership.Status = "ready"
				ownership.Detail = "StePanel recorded a successful TXT ownership check for this domain."
			} else {
				ownership.Status = "attention"
				ownership.Detail = "The domain's TXT ownership check is not verified for this website. Contact your hosting provider before changing ownership records."
			}
		}
	}

	result := a.observeDomainConnection(r.Context(), matched, networkMode)
	if result.Readiness.VisitorAccess == "stale" && !result.incomplete {
		// This request stays read-only; the reconciler observes again on
		// its own and withdraws the confirmation if the contradiction holds.
		a.requestVisitorConfirmationReview(matched.Name)
	}
	result.Checks = append([]domainConnectionCheck{ownership}, result.Checks...)
	writeJSON(w, http.StatusOK, result)
}

func (a *App) connectedRoute(site, domain string) (RouteDesired, bool) {
	for _, route := range a.Routes.list() {
		if route.Site == site && strings.EqualFold(route.Domain, domain) {
			return route, true
		}
	}
	return RouteDesired{}, false
}

// observeDomainConnection collects one DNS and certificate observation for a
// connected route and derives its checks, evidence fingerprint and readiness
// from that single snapshot. It never writes.
func (a *App) observeDomainConnection(ctx context.Context, route RouteDesired, networkMode string) domainConnectionDiagnostics {
	if networkMode == "" {
		networkMode = domainNetworkDirect
	}
	domain := strings.ToLower(route.Domain)
	dnsCtx, cancelDNS := context.WithTimeout(ctx, 3*time.Second)
	ips, lookupErr := lookupDomainIPAddresses(dnsCtx, domain)
	cancelDNS()
	checks := domainRoutingChecks(ips, lookupErr, a.Config.PublicIPv4, networkMode)

	var certificate *siteTLSDiagnostic
	var originCertificate *domainConnectionCheck
	if a.Config.WebServer == "apache" {
		tlsCtx, cancelTLS := context.WithTimeout(ctx, 2*time.Second)
		tls := a.inspectSiteCertificate(tlsCtx, route.Site, domain, route.State)
		cancelTLS()
		certificate = &tls
		if networkMode == domainNetworkDirect {
			checks[len(checks)-1] = domainConnectionCheck{
				Key: "https", Label: "HTTPS certificate", Status: tls.Status,
				Detail: tls.Detail,
			}
		} else {
			// Behind a proxy or load balancer the certificate on this server
			// is the origin certificate; visitors may see a different one.
			originCertificate = &domainConnectionCheck{
				Key: "origin_https", Label: "Origin certificate on this server", Status: tls.Status,
				Detail: "This is the certificate your proxy or load balancer sees when it connects to this server, not necessarily the one visitors see. " + tls.Detail,
			}
		}
	}
	if networkMode == domainNetworkProxy || networkMode == domainNetworkNAT {
		checks[len(checks)-1] = domainConnectionCheck{
			Key: "https", Label: "HTTPS certificate", Status: "unconfirmed",
			Detail: "Visitor-facing HTTPS may terminate at your CDN, reverse proxy, NAT gateway, or load balancer. Open the HTTPS test from your browser and confirm the certificate and page load there.",
		}
	}
	if originCertificate != nil {
		checks = append(checks, *originCertificate)
	}
	if route.State != "applied" {
		checks = append(checks, domainConnectionCheck{
			Key: "route", Label: "Website route", Status: "attention",
			Detail: "StePanel has not finished publishing this domain's web-server route (state: " + route.State + "). Visitors may not reach this website until it is published.",
		})
	}
	now := time.Now().UTC()
	evidence := domainConnectionEvidence(route, networkMode, ips, lookupErr, certificate)
	visitor, visitorState := visitorAccessCheck(route, evidence, checks, networkMode, now)
	checks = append(checks, visitor)
	return domainConnectionDiagnostics{
		Site: route.Site, Domain: domain, NetworkMode: networkMode, VisitorAccessVerifiedAt: route.VisitorAccessVerifiedAt,
		Collected: now, Checks: checks,
		HTTPURL: "http://" + domain, HTTPSURL: "https://" + domain,
		Readiness:  domainReadinessFrom(route, networkMode, checks, visitorState, evidence, now),
		incomplete: domainObservationIncomplete(lookupErr, certificate),
	}
}

// domainObservationIncomplete reports whether this server failed to see
// DNS or the certificate at all. A definite NXDOMAIN answer is an
// observation (the name does not resolve); a timeout or resolver failure is
// not, and neither is a certificate that could not be inspected.
func domainObservationIncomplete(lookupErr error, certificate *siteTLSDiagnostic) bool {
	if lookupErr != nil {
		var dnsErr *net.DNSError
		if !errors.As(lookupErr, &dnsErr) || !dnsErr.IsNotFound {
			return true
		}
	}
	return certificate != nil && certificate.Status == "unknown"
}

// domainConnectionEvidence fingerprints what a visitor confirmation vouches
// for: the published route, the network mode, the DNS answers and the
// certificate's identity (the SHA-256 of its leaf). Behind a proxy or load
// balancer, edge addresses rotate and are not this server's, so DNS counts
// only as answered, and the certificate on this server is recorded as the
// origin certificate, separately from the visitor-facing one, which this
// server cannot see. A certificate that was not inspected (web servers that
// manage their own certificates) is recorded as uninspected.
func domainConnectionEvidence(route RouteDesired, networkMode string, ips []net.IPAddr, lookupErr error, certificate *siteTLSDiagnostic) string {
	parts := []string{"v2", route.Name, route.State, networkMode}
	switch {
	case lookupErr != nil:
		parts = append(parts, "dns=unavailable")
	case networkMode == domainNetworkDirect:
		records := make([]string, 0, len(ips))
		for _, address := range ips {
			records = append(records, address.IP.String())
		}
		sort.Strings(records)
		parts = append(parts, "dns="+strings.Join(records, ","))
	default:
		parts = append(parts, "dns=answered")
	}
	label := "certificate"
	if networkMode != domainNetworkDirect {
		label = "origin_certificate"
	}
	if certificate == nil {
		parts = append(parts, label+"=uninspected")
	} else {
		state := "ok"
		if domainConnectionFailureStatuses[certificate.Status] {
			state = "failing"
		}
		identity := "unidentified"
		if certificate.Fingerprint != "" {
			identity = "sha256:" + certificate.Fingerprint
		}
		parts = append(parts, label+"="+identity+":"+state)
	}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(digest[:16])
}

func domainReadinessFrom(route RouteDesired, networkMode string, checks []domainConnectionCheck, visitorState, evidence string, now time.Time) domainReadiness {
	status := map[string]string{}
	for _, check := range checks {
		status[check.Key] = check.Status
	}
	failing := func(key string) bool { return domainConnectionFailureStatuses[status[key]] }
	confirmed := visitorState == "confirmed"
	readiness := domainReadiness{RouteState: route.State, DNS: "unconfirmed", Certificate: "unconfirmed", VisitorAccess: visitorState, Evidence: evidence, CollectedAt: now}
	if networkMode == domainNetworkDirect {
		observed := status["ipv4"] == "ready" && (status["ipv6"] == "ready" || status["ipv6"] == "not_applicable")
		switch {
		case failing("ipv4") || failing("ipv6"):
			readiness.DNS = "failed"
		case observed:
			readiness.DNS = "ready"
		}
		switch {
		case failing("https"):
			readiness.Certificate = "failed"
		case status["https"] == "valid" || status["https"] == "expiring":
			readiness.Certificate = "ready"
		case status["https"] == "not_tested":
			readiness.Certificate = "uninspected"
		}
	} else {
		if status["ipv4"] == "pending" {
			readiness.DNS = "failed"
		}
		readiness.OriginCertificate = status["origin_https"]
	}
	readiness.Configured = route.State == "applied" && readiness.DNS != "failed" && readiness.Certificate != "failed"
	if networkMode == domainNetworkDirect {
		readiness.Configured = readiness.Configured && readiness.DNS == "ready" &&
			(readiness.Certificate == "ready" || readiness.Certificate == "uninspected")
	}
	readiness.Ready = readiness.Configured && confirmed
	return readiness
}

// domainConnectionFailureStatuses are current observations that contradict a
// working visitor connection.
var domainConnectionFailureStatuses = map[string]bool{
	"attention": true, "pending": true, "missing": true, "failed": true, "expired": true, "hostname_mismatch": true,
}

// visitorAccessCheck reports the operator's browser confirmation and its
// state: "confirmed", "pending" or "stale". The confirmation is historical
// evidence bound to the observation it was given for: it counts only while
// the route is published, within seven days, while the current evidence
// fingerprint matches, and while no current check fails. Once the evidence
// changes (DNS answers, certificate, network mode or route state), the
// customer must test and confirm again; the check stays read-only.
func visitorAccessCheck(route RouteDesired, evidence string, checks []domainConnectionCheck, networkMode string, now time.Time) (domainConnectionCheck, string) {
	check := domainConnectionCheck{Key: "visitor_access", Label: "Visitor access", Status: "pending", Detail: "Open the HTTPS test below from your browser. Confirm this website loads without a certificate warning before using WordPress Admin."}
	verifiedAt := route.VisitorAccessVerifiedAt
	if verifiedAt.IsZero() || now.Sub(verifiedAt) >= 7*24*time.Hour {
		return check, "pending"
	}
	stale := func(detail string) (domainConnectionCheck, string) {
		check.Status = "attention"
		check.Detail = "Visitor access was confirmed from a browser on " + verifiedAt.UTC().Format(time.RFC1123) + ", but " + detail + " Test HTTPS from your browser again and confirm again."
		return check, "stale"
	}
	if route.State != "applied" {
		return stale("this domain's web-server route is not currently published.")
	}
	for _, current := range checks {
		relevant := false
		switch current.Key {
		case "ipv4", "ipv6":
			relevant = networkMode == domainNetworkDirect || current.Status == "pending"
		case "https":
			relevant = networkMode == domainNetworkDirect
		}
		if relevant && domainConnectionFailureStatuses[current.Status] {
			return stale("the current " + current.Label + " check shows a problem. Fix it first.")
		}
	}
	if route.VisitorAccessEvidence == "" || route.VisitorAccessEvidence != evidence {
		return stale("the DNS, certificate or network setup has changed since then.")
	}
	check.Status = "ready"
	check.Detail = "An administrator or account owner confirmed the website loaded over HTTPS from their browser within the last seven days, and the DNS and certificate checks have not changed since. This is an operator check, not independent monitoring."
	return check, "confirmed"
}

var (
	errDomainNetworkModeChanged = errors.New("domain network mode changed")
	errDomainEvidenceChanged    = errors.New("domain connection evidence changed")
)

type domainNetworkModeRequest struct {
	Domain                string `json:"domain"`
	NetworkMode           string `json:"network_mode"`
	VisitorAccessVerified bool   `json:"visitor_access_verified"`
	// Evidence is the readiness.evidence of the diagnostic result the
	// customer reviewed; required with visitor_access_verified.
	Evidence string `json:"evidence"`
}

func safeDomainConnectionSite(site string) bool {
	return site != "" && !strings.Contains(site, "/") && safeUser(site) != ""
}

func (a *App) updateDomainNetworkMode(w http.ResponseWriter, r *http.Request, site string) {
	if !a.Auth.CSRF(r) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	var input domainNetworkModeRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid domain connection settings", http.StatusBadRequest)
		return
	}
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	input.NetworkMode = strings.TrimSpace(input.NetworkMode)
	if !safeDomainConnectionSite(site) || !domainname.Valid(input.Domain) || !validDomainNetworkMode(input.NetworkMode) || input.NetworkMode == "" {
		http.Error(w, "invalid site, domain, or network mode", http.StatusUnprocessableEntity)
		return
	}
	if _, ok := a.requireSiteAccess(w, r, site, "invalid or inaccessible site", http.StatusForbidden); !ok || !a.requireCustomerScope(w, r, "site:deploy") {
		return
	}
	if a.Routes == nil {
		http.Error(w, "domain route inventory is unavailable", http.StatusServiceUnavailable)
		return
	}
	var routeName string
	for _, route := range a.Routes.list() {
		if route.Site == site && strings.EqualFold(route.Domain, input.Domain) {
			routeName = route.Name
			break
		}
	}
	if routeName == "" {
		http.Error(w, "domain is not connected to this website", http.StatusNotFound)
		return
	}
	_, release, err := a.acquireSiteMutationLocksContext(r.Context(), site, "domain-connection:"+routeName)
	if err != nil {
		http.Error(w, "domain settings are busy; try again", http.StatusConflict)
		return
	}
	defer release()
	// A browser confirmation vouches for exactly the result the customer
	// reviewed. Observe again now (under the site lock) and accept it only
	// for a published route, with no current failure, whose evidence still
	// matches what was reviewed.
	var confirmedEvidence string
	if input.VisitorAccessVerified {
		route, found := a.connectedRoute(site, input.Domain)
		if !found || route.Name != routeName {
			http.Error(w, "domain is no longer connected to this website", http.StatusNotFound)
			return
		}
		mode := route.NetworkMode
		if mode == "" {
			mode = domainNetworkDirect
		}
		if mode != input.NetworkMode {
			http.Error(w, "the network setup changed after this check; check the domain again before confirming visitor access", http.StatusConflict)
			return
		}
		if route.State != "applied" {
			http.Error(w, "this domain's web-server route is not published; visitor access cannot be confirmed until it is", http.StatusConflict)
			return
		}
		current := a.observeDomainConnection(r.Context(), route, mode)
		if current.Readiness.DNS == "failed" || current.Readiness.Certificate == "failed" {
			http.Error(w, "current DNS or certificate checks show a problem; fix it before confirming visitor access", http.StatusConflict)
			return
		}
		if input.Evidence == "" || input.Evidence != current.Readiness.Evidence {
			http.Error(w, "the domain checks changed after you reviewed them; check the domain again before confirming visitor access", http.StatusConflict)
			return
		}
		confirmedEvidence = current.Readiness.Evidence
	}
	saved, err := a.Routes.updateSettings(routeName, site, input.Domain, func(current *RouteDesired) error {
		currentMode := current.NetworkMode
		if currentMode == "" {
			currentMode = domainNetworkDirect
		}
		if input.VisitorAccessVerified {
			// It must name the saved network mode; it never changes it.
			if currentMode != input.NetworkMode {
				return errDomainNetworkModeChanged
			}
			if current.State != "applied" {
				return errDomainEvidenceChanged
			}
			current.VisitorAccessVerifiedAt = time.Now().UTC()
			current.VisitorAccessEvidence = confirmedEvidence
			return nil
		}
		if currentMode != input.NetworkMode {
			current.VisitorAccessVerifiedAt = time.Time{}
			current.VisitorAccessEvidence = ""
		}
		current.NetworkMode = input.NetworkMode
		return nil
	})
	switch {
	case errors.Is(err, errDomainNetworkModeChanged):
		http.Error(w, "the network setup changed after this check; check the domain again before confirming visitor access", http.StatusConflict)
		return
	case errors.Is(err, errDomainEvidenceChanged):
		http.Error(w, "the domain checks changed after you reviewed them; check the domain again before confirming visitor access", http.StatusConflict)
		return
	case errors.Is(err, errRouteNotConnected):
		http.Error(w, "domain is no longer connected to this website", http.StatusNotFound)
		return
	case err != nil:
		stateErr := state.NewPersistenceError("save_route", err, "failed to persist domain connection settings for "+routeName)
		a.observeStateError(stateErr)
		a.recovery.set(stateErr)
		http.Error(w, "domain connection settings could not be saved", http.StatusServiceUnavailable)
		return
	}
	if input.VisitorAccessVerified {
		TelemetryAudit(a.Config.AuditLog, a.Auth.AuditActor(r), "domain.visitor_access.confirmed", routeName, fmt.Sprintf("site=%s domain=%s mode=%s evidence=%s", site, input.Domain, saved.NetworkMode, saved.VisitorAccessEvidence))
	}
	writeJSON(w, http.StatusOK, map[string]any{"site": site, "domain": input.Domain, "network_mode": saved.NetworkMode, "visitor_access_verified_at": saved.VisitorAccessVerifiedAt})
}

// errVisitorConfirmationReplaced means a newer confirmation or setting was
// saved while the reconciler was observing; it is left alone.
var errVisitorConfirmationReplaced = errors.New("visitor confirmation was replaced")

// visitorConfirmationReviewInterval is how often every confirmed route is
// observed again, in addition to reviews diagnostic requests ask for.
const visitorConfirmationReviewInterval = 15 * time.Minute

// requestVisitorConfirmationReview asks the reconciler to observe one route
// again soon. It never blocks and never writes.
func (a *App) requestVisitorConfirmationReview(routeName string) {
	if a.visitorConfirmationReviews == nil {
		return
	}
	select {
	case a.visitorConfirmationReviews <- routeName:
	default: // A sweep is already due; it covers this route.
	}
}

// runVisitorConfirmationReconciler withdraws browser confirmations that
// current evidence contradicts, so a confirmation never revives when a
// temporary DNS or certificate change is reversed. Diagnostic GETs stay
// read-only and only request reviews.
func (a *App) runVisitorConfirmationReconciler(ctx context.Context) {
	ticker := time.NewTicker(visitorConfirmationReviewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case name := <-a.visitorConfirmationReviews:
			a.reconcileVisitorConfirmations(ctx, map[string]bool{name: true})
		case <-ticker.C:
			a.reconcileVisitorConfirmations(ctx, nil)
		}
	}
}

// reconcileVisitorConfirmations observes each confirmed route (or only the
// named ones) independently and durably clears the confirmation when the
// observation contradicts it: the route is not published, a relevant check
// fails, or the evidence changed (DNS answers, an NXDOMAIN, the
// certificate's identity or the network mode). An observation that could
// not see DNS or the certificate is not a contradiction. It returns the
// routes whose confirmation was withdrawn.
func (a *App) reconcileVisitorConfirmations(ctx context.Context, only map[string]bool) []string {
	if a.Routes == nil {
		return nil
	}
	var withdrawn []string
	for _, route := range a.Routes.list() {
		if ctx.Err() != nil {
			break
		}
		if route.VisitorAccessVerifiedAt.IsZero() || (only != nil && !only[route.Name]) {
			continue
		}
		mode := route.NetworkMode
		if mode == "" {
			mode = domainNetworkDirect
		}
		observed := a.observeDomainConnection(ctx, route, mode)
		if observed.Readiness.VisitorAccess != "stale" || observed.incomplete {
			continue
		}
		if err := a.withdrawVisitorConfirmation(ctx, route, observed.Readiness.Evidence); err != nil {
			if !errors.Is(err, errVisitorConfirmationReplaced) && !errors.Is(err, errRouteNotConnected) {
				log.Printf("withdraw contradicted visitor confirmation for route %s: %v", route.Name, err)
			}
			continue
		}
		withdrawn = append(withdrawn, route.Name)
	}
	return withdrawn
}

// withdrawVisitorConfirmation clears the confirmation the reconciler
// observed, under the same site lock as the confirmation endpoint, and only
// if it is still exactly that confirmation.
func (a *App) withdrawVisitorConfirmation(ctx context.Context, observed RouteDesired, currentEvidence string) error {
	lockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, release, err := a.acquireSiteMutationLocksContext(lockCtx, observed.Site, "domain-connection:"+observed.Name)
	if err != nil {
		return fmt.Errorf("lock site: %w", err)
	}
	defer release()
	_, err = a.Routes.updateSettings(observed.Name, observed.Site, observed.Domain, func(current *RouteDesired) error {
		if !current.VisitorAccessVerifiedAt.Equal(observed.VisitorAccessVerifiedAt) || current.VisitorAccessEvidence != observed.VisitorAccessEvidence {
			return errVisitorConfirmationReplaced
		}
		current.VisitorAccessVerifiedAt = time.Time{}
		current.VisitorAccessEvidence = ""
		return nil
	})
	if err != nil {
		if !errors.Is(err, errVisitorConfirmationReplaced) && !errors.Is(err, errRouteNotConnected) {
			a.observeStateError(state.NewPersistenceError("save_route", err, "failed to withdraw a contradicted visitor confirmation for "+observed.Name))
		}
		return err
	}
	TelemetryAudit(a.Config.AuditLog, "system", "domain.visitor_access.withdrawn", observed.Name, fmt.Sprintf("site=%s domain=%s confirmed_evidence=%s observed_evidence=%s route_state=%s", observed.Site, observed.Domain, observed.VisitorAccessEvidence, currentEvidence, observed.State))
	return nil
}
