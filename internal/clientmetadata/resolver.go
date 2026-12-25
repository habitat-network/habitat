// Package clientmetadata resolves AT Proto OAuth client-id-metadata-documents
// and their published JWKS, and verifies the JWTs a client signs with its own
// key: RFC 7523 JWT-bearer client authentication (internal/oauthserver) and
// AT Proto client attestation (internal/pear/handlers/space). See
// https://atproto.com/specs/oauth#client-id-metadata-document.
package clientmetadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/utils"
	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	metadataCacheSize = 1000
	metadataCacheTTL  = 5 * time.Minute
)

// ErrKeyNotFound is returned by ResolveKey when the client's published JWKS
// (inline or via jwks_uri) has no key matching the requested kid.
var ErrKeyNotFound = errors.New("no matching key in client jwks")

// ErrClientIDMismatch is returned when the document at a client_id URL names
// another client_id, so it isn't that client's metadata.
var ErrClientIDMismatch = errors.New("client metadata names a different client_id")

// Resolver fetches client metadata documents and JWKS over HTTP. It remembers
// each metadata document for metadataCacheTTL.
type Resolver struct {
	httpClient *http.Client
	// metadata is by client_id. expirable.LRU would do the expiring, but starts
	// a goroutine that never ends.
	metadata *lru.Cache[string, cachedMetadata]
}

type cachedMetadata struct {
	metadata *oauth.ClientMetadata
	expires  time.Time
}

// WithClient sets the client whose transport documents are fetched with. Its
// other settings are replaced by [httpx.NewDocumentClient]'s.
func WithClient(client *http.Client) utils.Opt[Resolver] {
	return func(r *Resolver) {
		r.httpClient = client
	}
}

// NewResolver constructs a Resolver whose fetches are bounded by
// [httpx.NewDocumentClient]: in time, in size, and to the URL asked for.
func NewResolver(opts ...utils.Opt[Resolver]) *Resolver {
	// New only refuses a size below one.
	cache, _ := lru.New[string, cachedMetadata](metadataCacheSize)
	r := utils.ResolveOptions(Resolver{httpClient: httpx.NewClient(), metadata: cache}, opts)
	r.httpClient = httpx.NewDocumentClient(r.httpClient)
	return &r
}

// FetchMetadata fetches and decodes the client metadata document published
// at clientID (the client's client_id URL). Localhost development client_ids
// are the exception: nothing is fetched, the metadata is derived from the
// client_id itself. See
// https://atproto.com/specs/oauth#localhost-client-development.
//
// The result is cached and shared between callers, who must not modify it.
func (r *Resolver) FetchMetadata(
	ctx context.Context,
	clientID string,
) (*oauth.ClientMetadata, error) {
	parsed, err := url.Parse(clientID)
	if err != nil {
		return nil, fmt.Errorf("failed to parse client id: %w", err)
	}
	if isLocalhostClientId(parsed) {
		return localhostClientMetadata(clientID, parsed)
	}

	if cached, ok := r.metadata.Get(clientID); ok && time.Now().Before(cached.expires) {
		return cached.metadata, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to make request: %w", err)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch client metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch client metadata: status %d", resp.StatusCode)
	}

	var metadata oauth.ClientMetadata
	if err := json.NewDecoder(resp.Body).Decode(&metadata); err != nil {
		return nil, fmt.Errorf("failed to decode client metadata: %w", err)
	}
	if metadata.ClientID != clientID {
		return nil, ErrClientIDMismatch
	}
	r.metadata.Add(clientID, cachedMetadata{&metadata, time.Now().Add(metadataCacheTTL)})
	return &metadata, nil
}

// fetchJWKS returns metadata's JWKS keys, from the inline jwks field if
// present, otherwise by fetching jwks_uri. Returns an empty, nil-error result
// if the client publishes neither.
func (r *Resolver) fetchJWKS(
	ctx context.Context,
	metadata *oauth.ClientMetadata,
) (*oauth.JWKS, error) {
	if metadata.JWKS != nil {
		return metadata.JWKS, nil
	}
	if metadata.JWKSURI == nil || *metadata.JWKSURI == "" {
		return nil, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *metadata.JWKSURI, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to make jwks_uri request: %w", err)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch jwks_uri: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to fetch jwks_uri: status %d", resp.StatusCode)
	}

	var jwks oauth.JWKS
	if err := json.NewDecoder(resp.Body).Decode(&jwks); err != nil {
		return nil, fmt.Errorf("failed to decode jwks_uri response: %w", err)
	}
	return &jwks, nil
}

// findJWK fetches clientID's metadata and returns the raw atproto JWK
// identified by kid from its published JWKS (inline jwks, or fetched from
// jwks_uri). Returns ErrKeyNotFound if the client has no matching key.
func (r *Resolver) findJWK(ctx context.Context, clientID, kid string) (atcrypto.JWK, error) {
	metadata, err := r.FetchMetadata(ctx, clientID)
	if err != nil {
		return atcrypto.JWK{}, err
	}
	jwks, err := r.fetchJWKS(ctx, metadata)
	if err != nil {
		return atcrypto.JWK{}, err
	}
	if jwks == nil {
		return atcrypto.JWK{}, ErrKeyNotFound
	}
	for _, key := range jwks.Keys {
		if key.KeyID == nil || *key.KeyID != kid {
			continue
		}
		return key, nil
	}
	return atcrypto.JWK{}, ErrKeyNotFound
}

// ResolveAtprotoKey fetches clientID's metadata and returns the key
// identified by kid from its published JWKS as an atcrypto.PublicKey, usable
// for signature verification with golang-jwt/v5's atproto-registered ES256
// signing method (see github.com/bluesky-social/indigo/atproto/auth).
// Returns ErrKeyNotFound if the client has no matching key.
func (r *Resolver) ResolveAtprotoKey(
	ctx context.Context,
	clientID, kid string,
) (atcrypto.PublicKey, error) {
	jwk, err := r.findJWK(ctx, clientID, kid)
	if err != nil {
		return nil, err
	}
	return atcrypto.ParsePublicJWK(jwk)
}
