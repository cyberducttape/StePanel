package stepanel

import (
	"context"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/cyberducttape/StePanel/internal/domainname"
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
	Site        string                  `json:"site"`
	Domain      string                  `json:"domain"`
	NetworkMode string                  `json:"network_mode"`
	Collected   time.Time               `json:"collected_at"`
	Checks      []domainConnectionCheck `json:"checks"`
	HTTPURL     string                  `json:"http_url"`
	HTTPSURL    string                  `json:"https_url"`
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
	domain := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("domain")))
	networkMode := strings.TrimSpace(r.URL.Query().Get("network_mode"))
	if !validDomainNetworkMode(networkMode) || safeUser(site) == "" || strings.Contains(site, "/") || !domainname.Valid(domain) {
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
	routeFound := false
	for _, route := range a.Routes.list() {
		if route.Site == site && strings.EqualFold(route.Domain, domain) {
			routeFound = true
			break
		}
	}
	if !routeFound {
		http.Error(w, "domain is not connected to this website", http.StatusNotFound)
		return
	}

	dnsCtx, cancelDNS := context.WithTimeout(r.Context(), 3*time.Second)
	ips, lookupErr := lookupDomainIPAddresses(dnsCtx, domain)
	cancelDNS()
	checks := domainRoutingChecks(ips, lookupErr, a.Config.PublicIPv4, networkMode)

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
	checks = append([]domainConnectionCheck{ownership}, checks...)

	if a.Config.WebServer == "apache" && (networkMode == "" || networkMode == domainNetworkDirect) {
		tlsCtx, cancelTLS := context.WithTimeout(r.Context(), 2*time.Second)
		tls := a.inspectSiteCertificate(tlsCtx, site, domain, "connected")
		cancelTLS()
		checks[len(checks)-1] = domainConnectionCheck{
			Key: "https", Label: "HTTPS certificate", Status: tls.Status,
			Detail: tls.Detail,
		}
	}

	if networkMode == domainNetworkProxy || networkMode == domainNetworkNAT {
		checks[len(checks)-1] = domainConnectionCheck{
			Key: "https", Label: "HTTPS certificate", Status: "unconfirmed",
			Detail: "Visitor-facing HTTPS may terminate at your CDN, reverse proxy, NAT gateway, or load balancer. Open the HTTPS test from your browser and confirm the certificate and page load there.",
		}
	}
	if networkMode == "" {
		networkMode = domainNetworkDirect
	}
	base := "https://" + domain
	writeJSON(w, http.StatusOK, domainConnectionDiagnostics{
		Site: site, Domain: domain, NetworkMode: networkMode, Collected: time.Now().UTC(), Checks: checks,
		HTTPURL: "http://" + domain, HTTPSURL: base,
	})
}
