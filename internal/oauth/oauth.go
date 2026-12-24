// Package oauth holds the protocol pieces of StePanel's OAuth 2.1
// authorization server for AI agents (the MCP authorization profile): PKCE,
// redirect URI rules, scope parsing, discovery metadata, client ID metadata
// documents and token secrets. Storage lives in store.go; the HTTP handlers,
// which need the panel's sessions and audit ledger, live in the root package.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// The scopes an agent can be granted. Read sees sites, diagnostics, logs,
// files, backups and deployments; manage can also deploy, create backups and
// write files.
const (
	ScopeRead   = "stepanel:read"
	ScopeManage = "stepanel:manage"
)

// SupportedScopes lists the scopes in the order they are offered.
var SupportedScopes = []string{ScopeRead, ScopeManage}

// ParseScopes reads a space-separated scope parameter. Unknown scopes are
// dropped (RFC 6749 lets the server grant less than requested). No scope, or
// only unknown ones, means read. Manage implies read.
func ParseScopes(raw string) []string {
	var granted []string
	for _, scope := range strings.Fields(raw) {
		if slices.Contains(SupportedScopes, scope) && !slices.Contains(granted, scope) {
			granted = append(granted, scope)
		}
	}
	if slices.Contains(granted, ScopeManage) && !slices.Contains(granted, ScopeRead) {
		granted = append(granted, ScopeRead)
	}
	if len(granted) == 0 {
		granted = []string{ScopeRead}
	}
	slices.SortFunc(granted, func(a, b string) int { return slices.Index(SupportedScopes, a) - slices.Index(SupportedScopes, b) })
	return granted
}

// pkceVerifierPattern is RFC 7636's code_verifier: 43-128 unreserved
// characters.
var pkceVerifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

// pkceChallengePattern is an S256 challenge: the unpadded base64url SHA-256
// of the verifier, always 43 characters.
var pkceChallengePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ValidChallenge reports whether challenge is a well-formed S256 challenge.
func ValidChallenge(challenge string) bool { return pkceChallengePattern.MatchString(challenge) }

// VerifyPKCE checks an S256 code_verifier against its challenge.
func VerifyPKCE(verifier, challenge string) bool {
	if !pkceVerifierPattern.MatchString(verifier) || !ValidChallenge(challenge) {
		return false
	}
	digest := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(digest[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}

// ValidRedirectURI accepts the redirect URIs OAuth 2.1 allows: HTTPS, or
// plain HTTP to a loopback address for a native app on the user's computer
// (Claude Code). Fragments and credentials are refused.
func ValidRedirectURI(raw string) error {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t ") {
		return errors.New("redirect URI is malformed")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return errors.New("redirect URI must be an absolute URL")
	}
	if parsed.Fragment != "" || strings.Contains(raw, "#") || parsed.User != nil {
		return errors.New("redirect URI must not carry a fragment or credentials")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if IsLoopbackRedirect(raw) {
			return nil
		}
		return errors.New("a plain HTTP redirect URI must point to this computer (localhost)")
	default:
		return errors.New("redirect URI must use https, or http to localhost")
	}
}

// IsLoopbackRedirect reports a plain HTTP redirect to the user's own
// computer: the approval goes to a program running there.
func IsLoopbackRedirect(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "http" {
		return false
	}
	host := parsed.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RedirectAllowed reports whether requested exactly matches a registered
// redirect URI. For loopback URIs the port may differ (RFC 8252 section 7.3):
// a native app picks a free port each time it signs in.
func RedirectAllowed(registered []string, requested string) bool {
	if ValidRedirectURI(requested) != nil {
		return false
	}
	if slices.Contains(registered, requested) {
		return true
	}
	if !IsLoopbackRedirect(requested) {
		return false
	}
	want, err := url.Parse(requested)
	if err != nil {
		return false
	}
	for _, candidate := range registered {
		if !IsLoopbackRedirect(candidate) {
			continue
		}
		have, err := url.Parse(candidate)
		if err != nil {
			continue
		}
		if have.Hostname() == want.Hostname() && have.EscapedPath() == want.EscapedPath() && have.RawQuery == want.RawQuery {
			return true
		}
	}
	return false
}

// RedirectOrigin is the scheme://host[:port] of a redirect URI, for the
// consent page's form-action policy.
func RedirectOrigin(raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "", errors.New("redirect URI has no origin")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

// NewSecret returns a random bearer secret with prefix, and its storage hash.
// Only the hash is ever stored.
func NewSecret(prefix string) (secret, hash string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	secret = prefix + base64.RawURLEncoding.EncodeToString(raw)
	return secret, HashSecret(secret), nil
}

// HashSecret is the storage form of a bearer secret.
func HashSecret(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}

// NewID returns a random hexadecimal identifier.
func NewID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

// AuthorizationServerMetadata is the RFC 8414 document for issuer.
func AuthorizationServerMetadata(issuer string) map[string]any {
	return map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         issuer + "/oauth/authorize",
		"token_endpoint":                                 issuer + "/oauth/token",
		"registration_endpoint":                          issuer + "/oauth/register",
		"scopes_supported":                               SupportedScopes,
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	}
}

// ProtectedResourceMetadata is the RFC 9728 document for the MCP endpoint.
func ProtectedResourceMetadata(resource, issuer string) map[string]any {
	return map[string]any{
		"resource":                 resource,
		"authorization_servers":    []string{issuer},
		"scopes_supported":         SupportedScopes,
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "StePanel",
	}
}

// CanonicalResource compares a client's resource parameter with the server's
// canonical URI: scheme and host are case-insensitive and a trailing slash is
// ignored (RFC 8707, MCP canonical server URI).
func CanonicalResource(requested, canonical string) bool {
	if requested == "" {
		return false
	}
	normalize := func(raw string) string {
		parsed, err := url.Parse(strings.TrimRight(raw, "/"))
		if err != nil || parsed.Fragment != "" {
			return ""
		}
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		return parsed.String()
	}
	want := normalize(canonical)
	return want != "" && normalize(requested) == want
}
