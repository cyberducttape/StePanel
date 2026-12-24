package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/cyberducttape/StePanel/internal/safehttp"
)

func challengeFor(verifier string) string {
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func TestVerifyPKCE(t *testing.T) {
	verifier := strings.Repeat("a1-_.~", 8)
	challenge := challengeFor(verifier)
	if !ValidChallenge(challenge) || !VerifyPKCE(verifier, challenge) {
		t.Fatal("a matching verifier was refused")
	}
	for _, bad := range []string{strings.Repeat("b", 43), "short", strings.Repeat("a", 129), verifier + "!"} {
		if VerifyPKCE(bad, challenge) {
			t.Fatalf("verifier %q was accepted", bad)
		}
	}
	if VerifyPKCE(verifier, "not-a-challenge") || ValidChallenge("plain") {
		t.Fatal("a malformed challenge was accepted")
	}
}

func TestParseScopes(t *testing.T) {
	for raw, want := range map[string]string{
		"":                              ScopeRead,
		"openid profile":                ScopeRead,
		"stepanel:manage":               ScopeRead + " " + ScopeManage,
		"stepanel:manage stepanel:read": ScopeRead + " " + ScopeManage,
		"stepanel:read stepanel:read x": ScopeRead,
	} {
		if got := strings.Join(ParseScopes(raw), " "); got != want {
			t.Errorf("ParseScopes(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestRedirectRules(t *testing.T) {
	for _, valid := range []string{"https://claude.ai/api/mcp/auth_callback", "http://localhost:8765/callback", "http://127.0.0.1:1/callback", "http://[::1]:5/cb"} {
		if err := ValidRedirectURI(valid); err != nil {
			t.Errorf("ValidRedirectURI(%q) = %v", valid, err)
		}
	}
	for _, invalid := range []string{"", "/relative", "http://agent.stepanel.test/cb", "https://agent.stepanel.test/cb#frag", "https://user:pw@agent.stepanel.test/cb", "javascript:alert(1)", "custom://cb", "https://agent.stepanel.test/c b", strings.Repeat("a", 2049)} {
		if err := ValidRedirectURI(invalid); err == nil {
			t.Errorf("ValidRedirectURI(%q) accepted", invalid)
		}
	}
	registered := []string{"https://agent.stepanel.test/cb", "http://localhost:0/callback"}
	for requested, want := range map[string]bool{
		"https://agent.stepanel.test/cb":     true,
		"https://agent.stepanel.test/cb?x=1": false,
		"https://agent.stepanel.test/other":  false,
		"http://localhost:51234/callback":    true,
		"http://localhost:51234/callback/x":  false,
		"http://127.0.0.1:51234/callback":    false,
		"http://evil.stepanel.test/callback": false,
	} {
		if got := RedirectAllowed(registered, requested); got != want {
			t.Errorf("RedirectAllowed(%q) = %v, want %v", requested, got, want)
		}
	}
	if origin, err := RedirectOrigin("http://localhost:8765/callback?x"); err != nil || origin != "http://localhost:8765" {
		t.Fatalf("RedirectOrigin = %q, %v", origin, err)
	}
	if _, err := RedirectOrigin("/relative"); err == nil {
		t.Fatal("a relative redirect has an origin")
	}
}

func TestCanonicalResource(t *testing.T) {
	canonical := "https://panel.stepanel.test/mcp"
	for requested, want := range map[string]bool{
		"https://panel.stepanel.test/mcp":  true,
		"https://PANEL.stepanel.test/mcp/": true,
		"https://panel.stepanel.test":      false,
		"https://other.stepanel.test/mcp":  false,
		"":                                 false,
	} {
		if got := CanonicalResource(requested, canonical); got != want {
			t.Errorf("CanonicalResource(%q) = %v, want %v", requested, got, want)
		}
	}
}

func TestMetadataDocuments(t *testing.T) {
	issuer := "https://panel.stepanel.test"
	server := AuthorizationServerMetadata(issuer)
	if server["token_endpoint"] != issuer+"/oauth/token" || server["client_id_metadata_document_supported"] != true {
		t.Fatalf("authorization server metadata = %v", server)
	}
	resource := ProtectedResourceMetadata(issuer+"/mcp", issuer)
	if servers, _ := resource["authorization_servers"].([]string); len(servers) != 1 || servers[0] != issuer {
		t.Fatalf("protected resource metadata = %v", resource)
	}
}

func TestSecrets(t *testing.T) {
	secret, hash, err := NewSecret(AccessTokenPrefix)
	if err != nil || !strings.HasPrefix(secret, AccessTokenPrefix) || hash != HashSecret(secret) || len(hash) != 64 {
		t.Fatalf("NewSecret = %q %q %v", secret, hash, err)
	}
	id, err := NewID()
	if err != nil || len(id) != 32 {
		t.Fatalf("NewID = %q %v", id, err)
	}
}

func TestClientMetadataDocuments(t *testing.T) {
	const clientID = "https://agent.stepanel.test/oauth/client.json"
	if !IsMetadataDocumentClientID(clientID) || IsMetadataDocumentClientID("https://agent.stepanel.test/") || IsMetadataDocumentClientID("dyn_x") {
		t.Fatal("metadata document client IDs are misclassified")
	}
	metadata, err := ParseClientMetadataDocument(clientID, []byte(`{"client_id":"`+clientID+`","client_name":"  Agent\u202e\n Name ","redirect_uris":["https://agent.stepanel.test/cb"]}`))
	if err != nil || metadata.ClientName != "Agent Name" {
		t.Fatalf("metadata document = %+v %v", metadata, err)
	}
	for name, document := range map[string]string{
		"other client_id": `{"client_id":"https://elsewhere.stepanel.test/c.json","client_name":"A","redirect_uris":["https://agent.stepanel.test/cb"]}`,
		"confidential":    `{"client_id":"` + clientID + `","client_name":"A","redirect_uris":["https://agent.stepanel.test/cb"],"token_endpoint_auth_method":"client_secret_basic"}`,
		"no name":         `{"client_id":"` + clientID + `","redirect_uris":["https://agent.stepanel.test/cb"]}`,
		"no redirects":    `{"client_id":"` + clientID + `","client_name":"A","redirect_uris":[]}`,
		"plain http":      `{"client_id":"` + clientID + `","client_name":"A","redirect_uris":["http://agent.stepanel.test/cb"]}`,
		"not json":        `<html>`,
	} {
		if _, err := ParseClientMetadataDocument(clientID, []byte(document)); err == nil {
			t.Errorf("%s: document accepted", name)
		}
	}
	if name := CleanClientName(strings.Repeat("x", 200)); len(name) != 80 {
		t.Fatalf("CleanClientName did not bound length: %d", len(name))
	}
}

func TestMetadataFetcherRefusesPrivateDestinations(t *testing.T) {
	fetcher := NewMetadataFetcher(safehttp.Policy{})
	for _, clientID := range []string{"https://127.0.0.1/client.json", "https://localhost/client.json", "http://agent.stepanel.test/client.json", "dyn_abc"} {
		if _, err := fetcher.Fetch(context.Background(), clientID); err == nil {
			t.Errorf("Fetch(%q) succeeded", clientID)
		}
	}
}
