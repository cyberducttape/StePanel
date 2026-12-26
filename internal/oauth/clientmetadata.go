package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/cyberducttape/StePanel/internal/safehttp"
)

// ClientMetadata is what the server knows about a client: from a client ID
// metadata document, a dynamic registration, or the built-in Claude Code
// client.
type ClientMetadata struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

// maxClientMetadataBytes bounds a fetched client metadata document.
const maxClientMetadataBytes = 64 << 10

// IsMetadataDocumentClientID reports a client_id that is itself the HTTPS
// URL of a client ID metadata document: an https URL with a path.
func IsMetadataDocumentClientID(clientID string) bool {
	parsed, err := url.Parse(clientID)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.Path != "" && parsed.Path != "/"
}

// CleanClientName makes a client-chosen display name safe to show: control
// characters removed, whitespace collapsed, length bounded. The consent page
// also HTML-escapes it.
func CleanClientName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if runes := []rune(name); len(runes) > 80 {
		name = string(runes[:80])
	}
	return name
}

// ValidateClientMetadata checks redirect URIs and the display name of a
// client, whatever its source.
func ValidateClientMetadata(metadata *ClientMetadata) error {
	metadata.ClientName = CleanClientName(metadata.ClientName)
	if metadata.ClientName == "" {
		return errors.New("client_name is required")
	}
	if len(metadata.RedirectURIs) == 0 || len(metadata.RedirectURIs) > 10 {
		return errors.New("redirect_uris must list between 1 and 10 URIs")
	}
	for _, uri := range metadata.RedirectURIs {
		if err := ValidRedirectURI(uri); err != nil {
			return err
		}
	}
	return nil
}

// MetadataFetcher fetches client ID metadata documents through StePanel's
// outbound policy (public destinations only, every redirect revalidated) and
// caches them briefly.
type MetadataFetcher struct {
	policy safehttp.Policy
	client *http.Client
	ttl    time.Duration
	now    func() time.Time

	mu      sync.Mutex
	cache   map[string]cachedMetadata
	flights map[string]*metadataFlight
	active  chan struct{}
}

type metadataFlight struct {
	done     chan struct{}
	metadata ClientMetadata
	err      error
}

type cachedMetadata struct {
	metadata ClientMetadata
	expires  time.Time
}

// maxCachedClients bounds the cache; it is cleared when full.
const maxCachedClients = 256

// NewMetadataFetcher returns a fetcher bound to policy.
func NewMetadataFetcher(policy safehttp.Policy) *MetadataFetcher {
	return &MetadataFetcher{
		policy:  policy,
		client:  policy.Client(10*time.Second, 0, safehttp.TransportOptions{DialTimeout: 5 * time.Second, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second}),
		ttl:     10 * time.Minute,
		now:     time.Now,
		cache:   map[string]cachedMetadata{},
		flights: map[string]*metadataFlight{},
		active:  make(chan struct{}, 8),
	}
}

// Fetch returns the validated metadata document whose URL is clientID.
func (f *MetadataFetcher) Fetch(ctx context.Context, clientID string) (ClientMetadata, error) {
	if !IsMetadataDocumentClientID(clientID) {
		return ClientMetadata{}, errors.New("client_id is not a metadata document URL")
	}
	if err := f.policy.ValidateURL(clientID); err != nil {
		return ClientMetadata{}, fmt.Errorf("client metadata URL is not allowed: %w", err)
	}
	return f.fetchURL(ctx, clientID)
}

// allowedURL reports whether a metadata document URL passes the outbound
// policy. The client's dialer re-checks every resolved address.
func (f *MetadataFetcher) allowedURL(raw string) bool {
	return IsMetadataDocumentClientID(raw) && f.policy.ValidateURL(raw) == nil
}

// fetchURL fetches, validates and caches a document whose URL has already
// passed the outbound policy.
func (f *MetadataFetcher) fetchURL(ctx context.Context, clientID string) (ClientMetadata, error) {
	f.mu.Lock()
	if cached, ok := f.cache[clientID]; ok && f.now().Before(cached.expires) {
		f.mu.Unlock()
		return cached.metadata, nil
	}
	if flight, ok := f.flights[clientID]; ok {
		f.mu.Unlock()
		select {
		case <-ctx.Done():
			return ClientMetadata{}, ctx.Err()
		case <-flight.done:
			return flight.metadata, flight.err
		}
	}
	flight := &metadataFlight{done: make(chan struct{})}
	f.flights[clientID] = flight
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.flights, clientID)
		close(flight.done)
		f.mu.Unlock()
	}()
	select {
	case f.active <- struct{}{}:
		defer func() { <-f.active }()
	default:
		flight.err = errors.New("client metadata service is busy; try again shortly")
		return ClientMetadata{}, flight.err
	}

	if !f.allowedURL(clientID) {
		flight.err = errors.New("client metadata URL is not allowed")
		return ClientMetadata{}, flight.err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		flight.err = err
		return ClientMetadata{}, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := f.client.Do(request)
	if err != nil {
		flight.err = fmt.Errorf("fetch client metadata: %w", err)
		return ClientMetadata{}, flight.err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		flight.err = fmt.Errorf("client metadata document returned HTTP %d", response.StatusCode)
		return ClientMetadata{}, flight.err
	}
	if mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err != nil || (mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json")) {
		flight.err = errors.New("client metadata document is not JSON")
		return ClientMetadata{}, flight.err
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxClientMetadataBytes+1))
	if err != nil {
		flight.err = fmt.Errorf("read client metadata: %w", err)
		return ClientMetadata{}, flight.err
	}
	if len(data) > maxClientMetadataBytes {
		flight.err = errors.New("client metadata document is too large")
		return ClientMetadata{}, flight.err
	}
	metadata, err := ParseClientMetadataDocument(clientID, data)
	if err != nil {
		flight.err = err
		return ClientMetadata{}, err
	}
	f.mu.Lock()
	if len(f.cache) >= maxCachedClients {
		f.cache = map[string]cachedMetadata{}
	}
	f.cache[clientID] = cachedMetadata{metadata: metadata, expires: f.now().Add(f.ttl)}
	flight.metadata = metadata
	f.mu.Unlock()
	return metadata, nil
}

// ParseClientMetadataDocument validates a client ID metadata document
// fetched from clientID: its client_id must equal the URL exactly, and it
// must name a public client.
func ParseClientMetadataDocument(clientID string, data []byte) (ClientMetadata, error) {
	var document struct {
		ClientMetadata
		TokenEndpointAuthMethod string `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return ClientMetadata{}, errors.New("client metadata document is not valid JSON")
	}
	if document.ClientID != clientID {
		return ClientMetadata{}, errors.New("client metadata document names a different client_id")
	}
	if method := document.TokenEndpointAuthMethod; method != "" && method != "none" {
		return ClientMetadata{}, errors.New("only public clients (token_endpoint_auth_method none) are supported")
	}
	metadata := document.ClientMetadata
	if err := ValidateClientMetadata(&metadata); err != nil {
		return ClientMetadata{}, err
	}
	return metadata, nil
}
