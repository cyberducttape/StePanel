package stepanel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	OriginTransport         string                  `json:"origin_transport"`
	VisitorAccessVerifiedAt time.Time               `json:"visitor_access_verified_at,omitempty"`
	Collected               time.Time               `json:"collected_at"`
	Checks                  []domainConnectionCheck `json:"checks"`
	HTTPURL                 string                  `json:"http_url"`
	HTTPSURL                string                  `json:"https_url"`
	Readiness               domainReadiness         `json:"readiness"`
	// CanConfirmVisitorAccess says whether the confirmation endpoint would
	// accept a browser confirmation of this result; when it would not,
	// ConfirmationBlockedReason says why. Clients use these instead of
	// reconstructing the server's rules. (Whether the caller may save is
	// a separate permission.)
	CanConfirmVisitorAccess   bool   `json:"can_confirm_visitor_access"`
	ConfirmationBlockedReason string `json:"confirmation_blocked_reason,omitempty"`
	// Withdrawn is set when this observation contradicted the stored
	// browser confirmation and withdrew it durably.
	Withdrawn bool `json:"-"`
}

// domainReadiness is the single readiness verdict for a connected domain,
// derived from one observation. Clients (the WordPress Admin link) use it
// instead of combining separately collected snapshots.
type domainReadiness struct {
	// RouteState is the route's lifecycle state; only "applied" can be ready.
	RouteState string `json:"route_state"`
	// DNS and Certificate are what this server observed: "ready", "failed"
	// or "unconfirmed"; DNS is "unavailable" when the resolver gave no
	// answer, and is "unverified" for a direct connection whose
	// IPv4 matches but whose published IPv6 address has no expected value
	// to compare with. A browser confirmation never upgrades them. For a
	// direct connection Certificate is the certificate this server holds for
	// the domain, or "uninspected" where the web server manages its own
	// certificate and this server does not read it; behind a proxy or load
	// balancer the visitor-facing certificate is outside this server's view
	// and stays "unconfirmed".
	DNS         string `json:"dns"`
	Certificate string `json:"certificate"`
	// DNSProblem tells DNS failures apart, each with its own guidance:
	// "mismatch" (records point elsewhere), "no_records" (DNS returned no
	// usable A or AAAA record: the name may not exist, or may exist without
	// address records; the two are not told apart) or "resolver_failure"
	// (this server's resolver gave no answer;
	// DNS is then "unavailable", which is not evidence the records are
	// wrong). Empty when DNS has no problem.
	DNSProblem string `json:"dns_problem,omitempty"`
	// OriginCertificate is the certificate status on this server when a
	// proxy or load balancer terminates visitor HTTPS ("" when not inspected).
	OriginCertificate string `json:"origin_certificate,omitempty"`
	// OriginTransport, behind a proxy, is how it reaches this server:
	// "http", "https", "https_verified" or "unknown" (not yet chosen).
	OriginTransport string `json:"origin_transport,omitempty"`
	// OriginProblem is set when the origin certificate fails and that
	// matters: "certificate_rejected" (the proxy verifies it) or
	// "transport_unknown" (StePanel cannot tell whether it matters until
	// the customer says how the proxy connects). Either keeps the domain
	// from counting as configured.
	OriginProblem string `json:"origin_problem,omitempty"`
	// Availability is "not_monitored": a browser confirmation is
	// historical evidence that visitors could open the website, not a
	// check that they can now. StePanel does not probe public availability.
	Availability string `json:"availability"`
	// VisitorAccess is "confirmed", "pending" (never or no longer within
	// seven days), "stale" (an observed component contradicts it) or
	// "unverified" (some component could not be observed just now, and
	// none that was observed contradicts it).
	VisitorAccess string `json:"visitor_access"`
	// Configured is true when the server-side configuration checks pass:
	// the route is published and nothing this server observed fails (for a
	// direct connection, DNS points here). It does not show that the public
	// internet can reach the website.
	Configured bool `json:"configured"`
	// Ready is Configured plus a browser confirmation of visitor access
	// (within seven days) that nothing observed since contradicts. It says
	// visitors could open the website when it was confirmed; it is not
	// current availability (see Availability).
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

// How a proxy, CDN or NAT gateway reaches this server (RouteDesired.
// OriginTransport). "" means the customer has not said.
const (
	originTransportHTTP          = "http"
	originTransportHTTPS         = "https"
	originTransportHTTPSVerified = "https_verified"
)

func validOriginTransport(transport string) bool {
	switch transport {
	case "", originTransportHTTP, originTransportHTTPS, originTransportHTTPSVerified:
		return true
	default:
		return false
	}
}

func validDomainNetworkMode(mode string) bool {
	switch mode {
	case "", domainNetworkDirect, domainNetworkProxy, domainNetworkNAT:
		return true
	default:
		return false
	}
}

// lookupFailureCheck is the status and guidance for a failed lookup. An
// answer without usable address records is a DNS problem ("pending"); no
// answer from this server's resolver says nothing about the records
// ("unknown").
func lookupFailureCheck(lookupErr error, record string) (string, string) {
	if domainLookupProblem(lookupErr) == "no_records" {
		return "pending", "No usable A or AAAA records were returned for this domain. Check your DNS configuration: your DNS provider should publish the domain's " + record + " record pointing to this server."
	}
	return "unknown", "This server's DNS resolver did not answer, so StePanel could not check the " + record + " record. This does not mean the record is wrong; check again in a few minutes before changing DNS."
}

func domainRoutingChecks(ips []net.IPAddr, lookupErr error, expectedIPv4, expectedIPv6, networkMode string) []domainConnectionCheck {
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
		aCheck.Status, aCheck.Detail = lookupFailureCheck(lookupErr, "A")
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
			aCheck.Status, aCheck.Detail = lookupFailureCheck(lookupErr, "A")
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
		AAAA.Status, AAAA.Detail = lookupFailureCheck(lookupErr, "AAAA")
	} else if networkMode == domainNetworkProxy {
		AAAA.Status = "unconfirmed"
		AAAA.Detail = "IPv6 routing is managed by your CDN or reverse proxy. Confirm its IPv6 setting with that provider; an address here does not reveal the origin server's IPv6 configuration."
	} else if networkMode == domainNetworkNAT {
		AAAA.Status = "unconfirmed"
		AAAA.Detail = "This website uses a NAT gateway or load balancer. Confirm IPv6 forwarding with your hosting provider; an address here does not reveal the server's IPv6 configuration."
	} else if expectedIPv6 != "" {
		AAAA.Expected = expectedIPv6
		switch {
		case len(ipv6) == 0:
			AAAA.Detail = "No IPv6 record is published. Visitors reach this website over IPv4."
		case len(ipv6) == 1 && net.ParseIP(ipv6[0]).Equal(net.ParseIP(expectedIPv6)):
			AAAA.Detail = "The AAAA record seen by this server matches its configured public IPv6 address."
		default:
			AAAA.Status = "attention"
			AAAA.Detail = "The AAAA record does not resolve only to this server's IPv6 address. Visitors using IPv6 may reach another server; update or remove records that point elsewhere."
		}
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

	// The observation withdraws a confirmation it contradicts; it changes
	// no setting of the customer's.
	result := a.observeDomainConnection(r.Context(), matched, networkMode)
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
// from that single snapshot. It changes no configuration; its only write is
// the reconciliation of operational evidence: it withdraws a visitor
// confirmation the observation contradicts (or holds that withdrawal as
// pending when it cannot be saved).
func (a *App) observeDomainConnection(ctx context.Context, route RouteDesired, networkMode string) domainConnectionDiagnostics {
	if networkMode == "" {
		networkMode = domainNetworkDirect
	}
	domain := strings.ToLower(route.Domain)
	dnsCtx, cancelDNS := context.WithTimeout(ctx, 3*time.Second)
	ips, lookupErr := lookupDomainIPAddresses(dnsCtx, domain)
	cancelDNS()
	checks := domainRoutingChecks(ips, lookupErr, a.Config.PublicIPv4, a.Config.PublicIPv6, networkMode)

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
			detail := "This is the certificate your proxy or load balancer sees when it connects to this server, not necessarily the one visitors see. "
			switch route.OriginTransport {
			case originTransportHTTP:
				detail += "Your proxy connects over HTTP, so this certificate is not used. Connecting over HTTPS with certificate verification is the recommended, more secure setup. "
			case originTransportHTTPS:
				detail += "Your proxy connects over HTTPS without verifying this certificate. Verifying it is the recommended, more secure setup. "
			case originTransportHTTPSVerified:
				detail += "Your proxy verifies this certificate, so it must be valid for this domain. "
			default:
				detail += "Choose how your proxy connects to this server so StePanel can tell whether this certificate matters; HTTPS with certificate verification is recommended. "
			}
			originCertificate = &domainConnectionCheck{
				Key: "origin_https", Label: "Origin certificate on this server", Status: tls.Status,
				Detail: detail + tls.Detail,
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
	visitor, visitorState, reason := visitorAccessCheck(route, evidence, checks, networkMode, now)
	// A contradiction whose withdrawal is not saved yet still withdraws the
	// confirmation: fail closed, whatever this observation shows.
	pending, held, retryDue := a.pendingVisitorWithdrawal(route)
	if held && (visitorState == "confirmed" || visitorState == "unverified") {
		visitor, visitorState, reason = pendingWithdrawalCheck(route, pending)
	}
	checks = append(checks, visitor)
	result := domainConnectionDiagnostics{
		Site: route.Site, Domain: domain, NetworkMode: networkMode, OriginTransport: route.OriginTransport, VisitorAccessVerifiedAt: route.VisitorAccessVerifiedAt,
		Collected: now, Checks: checks,
		HTTPURL: "http://" + domain, HTTPSURL: "https://" + domain,
		Readiness: domainReadinessFrom(route, networkMode, checks, visitorState, evidence, domainLookupProblem(lookupErr), now),
	}
	result.ConfirmationBlockedReason = visitorConfirmationBlock(route, result.Readiness)
	result.CanConfirmVisitorAccess = result.ConfirmationBlockedReason == ""
	if visitorState == "stale" && !route.VisitorAccessVerifiedAt.IsZero() {
		// Withdraw durably now, before answering: a contradiction held
		// anywhere else could be lost to a restart or outlived by a DNS
		// rollback. The compare-and-swap only ever clears this exact
		// confirmation.
		contradiction := visitorContradiction{
			Route: route.Name, Site: route.Site, Domain: route.Domain,
			VerifiedAt: route.VisitorAccessVerifiedAt, ConfirmedEvidence: route.VisitorAccessEvidence,
			ObservedEvidence: evidence, ObservedAt: now, Reason: reason,
		}
		switch {
		case held && retryDue:
			// Retry the pending withdrawal as first observed.
			result.Withdrawn = a.enforceVisitorContradiction(ctx, pending)
		case held:
			// Backing off after a failed save: it stays withdrawn, and
			// the retry worker tries again when it is due.
		default:
			result.Withdrawn = a.enforceVisitorContradiction(ctx, contradiction)
		}
	}
	return result
}

// pendingWithdrawalCheck reports a confirmation that a pending
// contradiction withdraws: stale, with the reason first observed.
func pendingWithdrawalCheck(route RouteDesired, c visitorContradiction) (domainConnectionCheck, string, string) {
	reason := c.Reason
	if reason == "" {
		reason = "current evidence contradicted it."
	}
	return domainConnectionCheck{
		Key: "visitor_access", Label: "Visitor access", Status: "attention",
		Detail: "Visitor access was confirmed from a browser on " + route.VisitorAccessVerifiedAt.UTC().Format(time.RFC1123) +
			", but a check on " + c.ObservedAt.UTC().Format(time.RFC1123) + " found that " + reason +
			" That confirmation no longer counts, even if the original setup has returned. Test HTTPS from your browser again and confirm again.",
	}, "stale", reason
}

// domainLookupProblem classifies a DNS lookup failure: "no_records" for an
// answer without usable address records (net.DNSError.IsNotFound covers
// both a name that does not exist and one without A or AAAA records, so
// the guidance does not claim either), "resolver_failure" for no answer at
// all (a timeout or resolver error), "" for success.
func domainLookupProblem(lookupErr error) string {
	if lookupErr == nil {
		return ""
	}
	var dnsErr *net.DNSError
	if errors.As(lookupErr, &dnsErr) && dnsErr.IsNotFound {
		return "no_records"
	}
	return "resolver_failure"
}

// visitorConfirmationBlock returns why the confirmation endpoint would
// refuse a browser confirmation of this observation, or "" when it would
// accept one. The endpoint and the diagnostics response share it.
func visitorConfirmationBlock(route RouteDesired, readiness domainReadiness) string {
	if route.State != "applied" {
		return "This domain's web-server route is not published yet. Visitor access can be confirmed once StePanel finishes publishing it."
	}
	if readiness.DNS == "failed" || readiness.Certificate == "failed" {
		return "Current DNS or certificate checks show a problem. Fix it before confirming visitor access."
	}
	switch readiness.OriginProblem {
	case "certificate_rejected":
		return "Your proxy verifies this server's certificate, and the origin certificate check shows a problem. Fix the origin certificate before confirming visitor access."
	case "transport_unknown":
		return "The origin certificate check shows a problem. Choose how your proxy connects to this server (HTTP, HTTPS, or HTTPS with certificate verification) so StePanel can tell whether it matters."
	}
	evidence, ok := parseDomainEvidence(readiness.Evidence)
	switch {
	case !ok:
		return "StePanel could not record this check. Check the domain again."
	case evidence.DNS == domainEvidenceUnobserved:
		return "DNS lookup unavailable: StePanel could not look up this domain just now. Check the domain again before confirming visitor access."
	case evidence.Certificate == domainEvidenceUnobserved:
		return "Certificate inspection unavailable: StePanel could not read this domain's certificate just now. Check the domain again before confirming visitor access."
	}
	return ""
}

// Domain evidence is per component, so a component this server could not
// observe never hides a contradiction from another one:
//
//	v3.<route>.<dns>.<certificate>
//
// Each component is a 16-hex-digit digest, or "-" when it could not be
// observed (a resolver timeout or failure, a certificate that could not be
// inspected). An answer without address records is an observation.
const domainEvidenceUnobserved = "-"

type domainEvidence struct {
	Route, DNS, Certificate string
}

func (e domainEvidence) String() string {
	return "v3." + e.Route + "." + e.DNS + "." + e.Certificate
}

// complete reports whether every component was observed.
func (e domainEvidence) complete() bool {
	return e.DNS != domainEvidenceUnobserved && e.Certificate != domainEvidenceUnobserved
}

func parseDomainEvidence(value string) (domainEvidence, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] != "v3" {
		return domainEvidence{}, false
	}
	evidence := domainEvidence{Route: parts[1], DNS: parts[2], Certificate: parts[3]}
	valid := func(component string, unobservable bool) bool {
		if component == domainEvidenceUnobserved {
			return unobservable
		}
		if len(component) != 16 {
			return false
		}
		_, err := hex.DecodeString(component)
		return err == nil
	}
	if !valid(evidence.Route, false) || !valid(evidence.DNS, true) || !valid(evidence.Certificate, true) {
		return domainEvidence{}, false
	}
	return evidence, true
}

func evidenceDigest(parts ...string) string {
	digest := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(digest[:8])
}

// domainConnectionEvidence fingerprints what a visitor confirmation vouches
// for. Route: the route, its state and the network mode. DNS: for a direct
// connection the sorted answers; behind a proxy or load balancer edge
// addresses rotate and are not this server's, so only whether the name
// resolves. Certificate: the SHA-256 of the leaf, recorded as the origin
// certificate behind a proxy or load balancer (the visitor-facing one is
// outside this server's view), or "uninspected" where the web server
// manages its own certificate.
func domainConnectionEvidence(route RouteDesired, networkMode string, ips []net.IPAddr, lookupErr error, certificate *siteTLSDiagnostic) string {
	routeParts := []string{route.Name, route.State, networkMode}
	if networkMode != domainNetworkDirect && route.OriginTransport != "" {
		// Appended only when set, so evidence recorded before the setting
		// existed still matches while it stays unset.
		routeParts = append(routeParts, "origin="+route.OriginTransport)
	}
	evidence := domainEvidence{Route: evidenceDigest(append([]string{"route"}, routeParts...)...)}
	var dnsErr *net.DNSError
	switch {
	case lookupErr != nil && errors.As(lookupErr, &dnsErr) && dnsErr.IsNotFound:
		// The digest input predates the "no_records" name; it is kept so
		// existing evidence stays comparable.
		evidence.DNS = evidenceDigest("dns", "nxdomain")
	case lookupErr != nil:
		evidence.DNS = domainEvidenceUnobserved
	case networkMode == domainNetworkDirect:
		records := make([]string, 0, len(ips))
		for _, address := range ips {
			records = append(records, address.IP.String())
		}
		sort.Strings(records)
		evidence.DNS = evidenceDigest("dns", strings.Join(records, ","))
	default:
		evidence.DNS = evidenceDigest("dns", "answered")
	}
	label := "certificate"
	if networkMode != domainNetworkDirect {
		label = "origin_certificate"
	}
	switch {
	case networkMode != domainNetworkDirect && route.OriginTransport == originTransportHTTP:
		// The proxy reaches this server over HTTP, so the origin
		// certificate plays no part in a visit: its renewal, expiry or an
		// inspection that failed neither contradicts nor blocks a
		// confirmation. Changing the transport clears the confirmation.
		evidence.Certificate = evidenceDigest(label, "not_applicable")
	case certificate == nil:
		evidence.Certificate = evidenceDigest(label, "uninspected")
	case certificate.Status == "unknown":
		evidence.Certificate = domainEvidenceUnobserved
	default:
		state := "ok"
		if domainConnectionFailureStatuses[certificate.Status] {
			state = "failing"
		}
		identity := "unidentified"
		if certificate.Fingerprint != "" {
			identity = "sha256:" + certificate.Fingerprint
		}
		evidence.Certificate = evidenceDigest(label, identity, state)
	}
	return evidence.String()
}

func domainReadinessFrom(route RouteDesired, networkMode string, checks []domainConnectionCheck, visitorState, evidence, lookupProblem string, now time.Time) domainReadiness {
	status := map[string]string{}
	for _, check := range checks {
		status[check.Key] = check.Status
	}
	failing := func(key string) bool { return domainConnectionFailureStatuses[status[key]] }
	confirmed := visitorState == "confirmed"
	readiness := domainReadiness{RouteState: route.State, DNS: "unconfirmed", Certificate: "unconfirmed", VisitorAccess: visitorState, Availability: "not_monitored", Evidence: evidence, CollectedAt: now}
	if networkMode == domainNetworkDirect {
		observed := status["ipv4"] == "ready" && (status["ipv6"] == "ready" || status["ipv6"] == "not_applicable")
		switch {
		case lookupProblem == "resolver_failure":
			readiness.DNS, readiness.DNSProblem = "unavailable", "resolver_failure"
		case lookupProblem == "no_records":
			readiness.DNS, readiness.DNSProblem = "failed", "no_records"
		case failing("ipv4") || failing("ipv6"):
			readiness.DNS, readiness.DNSProblem = "failed", "mismatch"
		case observed:
			readiness.DNS = "ready"
		case status["ipv4"] == "ready" && status["ipv6"] == "unconfirmed":
			// IPv4 matches; a published IPv6 address cannot be compared
			// without STEPANEL_PUBLIC_IPV6. Unverified, not misconfigured.
			readiness.DNS = "unverified"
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
		switch lookupProblem {
		case "resolver_failure":
			readiness.DNS, readiness.DNSProblem = "unavailable", "resolver_failure"
		case "no_records":
			readiness.DNS, readiness.DNSProblem = "failed", "no_records"
		}
		readiness.OriginCertificate = status["origin_https"]
		readiness.OriginTransport = route.OriginTransport
		if readiness.OriginTransport == "" {
			readiness.OriginTransport = "unknown"
		}
		// The origin certificate matters only when the proxy connects over
		// HTTPS and verifies it; whether it does is the customer's setting.
		if failing("origin_https") {
			switch readiness.OriginTransport {
			case originTransportHTTPSVerified:
				readiness.OriginProblem = "certificate_rejected"
			case "unknown":
				readiness.OriginProblem = "transport_unknown"
			}
		}
	}
	readiness.Configured = route.State == "applied" && readiness.DNS != "failed" && readiness.DNS != "unavailable" && readiness.Certificate != "failed" && readiness.OriginProblem == ""
	if networkMode == domainNetworkDirect {
		readiness.Configured = readiness.Configured && (readiness.DNS == "ready" || readiness.DNS == "unverified") &&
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

// visitorAccessCheck reports the operator's browser confirmation, its state
// ("confirmed", "pending", "stale" or "unverified") and, when stale, why. The
// confirmation is historical evidence bound to the observation it was given
// for, component by component: it counts only while the route is published,
// within seven days, and while every component matches. A component this
// server observed that changed, or whose check fails, contradicts it; a
// component it could not observe neither confirms nor contradicts it. The
// check stays read-only.
func visitorAccessCheck(route RouteDesired, evidence string, checks []domainConnectionCheck, networkMode string, now time.Time) (domainConnectionCheck, string, string) {
	check := domainConnectionCheck{Key: "visitor_access", Label: "Visitor access", Status: "pending", Detail: "Open the HTTPS test below from your browser. Confirm this website loads without a certificate warning before using WordPress Admin."}
	verifiedAt := route.VisitorAccessVerifiedAt
	if verifiedAt.IsZero() || now.Sub(verifiedAt) >= visitorConfirmationLifetime {
		return check, "pending", ""
	}
	stale := func(detail string) (domainConnectionCheck, string, string) {
		check.Status = "attention"
		check.Detail = "Visitor access was confirmed from a browser on " + verifiedAt.UTC().Format(time.RFC1123) + ", but " + detail + " Test HTTPS from your browser again and confirm again."
		return check, "stale", detail
	}
	if route.State != "applied" {
		return stale("this domain's web-server route is not currently published.")
	}
	confirmed, okConfirmed := parseDomainEvidence(route.VisitorAccessEvidence)
	current, okCurrent := parseDomainEvidence(evidence)
	if !okConfirmed || !okCurrent || !confirmed.complete() {
		return stale("it was recorded before the current evidence format.")
	}
	if current.Route != confirmed.Route {
		return stale("the route or network setup has changed since then.")
	}
	dnsObserved := current.DNS != domainEvidenceUnobserved
	certificateObserved := current.Certificate != domainEvidenceUnobserved
	for _, observed := range checks {
		relevant := false
		switch observed.Key {
		case "ipv4", "ipv6":
			relevant = dnsObserved && (networkMode == domainNetworkDirect || observed.Status == "pending")
		case "https":
			relevant = certificateObserved && networkMode == domainNetworkDirect
		}
		if relevant && domainConnectionFailureStatuses[observed.Status] {
			return stale("the current " + observed.Label + " check shows a problem. Fix it first.")
		}
	}
	if dnsObserved && current.DNS != confirmed.DNS {
		return stale("the domain's DNS answers have changed since then.")
	}
	if certificateObserved && current.Certificate != confirmed.Certificate {
		return stale("the certificate has changed since then.")
	}
	if !dnsObserved || !certificateObserved {
		check.Detail = "Visitor access was confirmed from a browser on " + verifiedAt.UTC().Format(time.RFC1123) + ", but StePanel could not re-check the DNS or certificate just now. Check again shortly."
		return check, "unverified", ""
	}
	check.Status = "ready"
	check.Detail = "An administrator or account owner confirmed the website loaded over HTTPS from their browser within the last seven days, and the DNS and certificate checks have not changed since. This is an operator check, not independent monitoring."
	return check, "confirmed", ""
}

// visitorConfirmationLifetime is how long a browser confirmation counts.
const visitorConfirmationLifetime = 7 * 24 * time.Hour

var (
	errDomainNetworkModeChanged = errors.New("domain network mode changed")
	errDomainEvidenceChanged    = errors.New("domain connection evidence changed")
)

type domainNetworkModeRequest struct {
	Domain                string `json:"domain"`
	NetworkMode           string `json:"network_mode"`
	VisitorAccessVerified bool   `json:"visitor_access_verified"`
	// OriginTransport, when present, sets how a proxy reaches this server
	// ("http", "https", "https_verified" or "" for unknown). Absent keeps
	// the saved value; a direct connection has none.
	OriginTransport *string `json:"origin_transport"`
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
	if input.OriginTransport != nil {
		transport := strings.TrimSpace(*input.OriginTransport)
		if !validOriginTransport(transport) || (input.NetworkMode == domainNetworkDirect && transport != "") || input.VisitorAccessVerified {
			http.Error(w, "invalid origin transport: use http, https or https_verified behind a proxy or NAT gateway, and save it separately from a visitor confirmation", http.StatusUnprocessableEntity)
			return
		}
		input.OriginTransport = &transport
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
		if !current.CanConfirmVisitorAccess {
			http.Error(w, current.ConfirmationBlockedReason, http.StatusConflict)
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
		transport := current.OriginTransport
		if input.OriginTransport != nil {
			transport = *input.OriginTransport
		}
		if input.NetworkMode == domainNetworkDirect {
			transport = ""
		}
		if currentMode != input.NetworkMode || transport != current.OriginTransport {
			current.VisitorAccessVerifiedAt = time.Time{}
			current.VisitorAccessEvidence = ""
		}
		current.NetworkMode = input.NetworkMode
		current.OriginTransport = transport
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
	writeJSON(w, http.StatusOK, map[string]any{"site": site, "domain": input.Domain, "network_mode": saved.NetworkMode, "origin_transport": saved.OriginTransport, "visitor_access_verified_at": saved.VisitorAccessVerifiedAt})
}
