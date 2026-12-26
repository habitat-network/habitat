package oauthserver

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/go-jose/go-jose/v3"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/ory/fosite"
)

// client is an OAuth client: one described by the metadata document at its
// client ID, or one registered with pear. Both are public.
type client struct {
	*fosite.DefaultOpenIDConnectClient
	// info is how it presents itself. info.Registered is set for one
	// registered with pear.
	info ClientInfo
	// metadata is its document, or nil for one registered with pear.
	metadata *oauth.ClientMetadata
	// key is the thumbprint of the key that signed this request's client
	// assertion, or "" if it came with none (see authenticateClient).
	key string
}

var (
	_ fosite.Client              = (*client)(nil)
	_ fosite.ResponseModeClient  = (*client)(nil)
	_ fosite.OpenIDConnectClient = (*client)(nil)
)

// clientFromMetadata is the client m describes.
func clientFromMetadata(m *oauth.ClientMetadata) *client {
	return &client{
		DefaultOpenIDConnectClient: &fosite.DefaultOpenIDConnectClient{
			DefaultClient: &fosite.DefaultClient{
				ID:            m.ClientID,
				RedirectURIs:  m.RedirectURIs,
				GrantTypes:    m.GrantTypes,
				ResponseTypes: m.ResponseTypes,
				Scopes:        strings.Split(m.Scope, " "),
				Audience:      []string{},
				Public:        true,
			},
			TokenEndpointAuthMethod: cmp.Or(m.TokenEndpointAuthMethod, "none"),
			TokenEndpointAuthSigningAlgorithm: deref(
				m.TokenEndpointAuthSigningAlg,
			),
			JSONWebKeys:    signingKeys(m.JWKS),
			JSONWebKeysURI: deref(m.JWKSURI),
		},
		info: ClientInfo{
			ID:        m.ClientID,
			Name:      deref(m.ClientName),
			URI:       deref(m.ClientURI),
			LogoURI:   deref(m.LogoURI),
			TosURI:    deref(m.TosURI),
			PolicyURI: deref(m.PolicyURI),
		},
		metadata: m,
	}
}

// clientFromRow is the client registered as row. It may request any scope this
// server's ScopeStrategy grants an MCP client.
func clientFromRow(row *RegisteredClient) (*client, error) {
	var redirectURIs, grantTypes []string
	if err := json.Unmarshal(row.RedirectURIs, &redirectURIs); err != nil {
		return nil, fmt.Errorf("decode redirect uris: %w", err)
	}
	if err := json.Unmarshal(row.GrantTypes, &grantTypes); err != nil {
		return nil, fmt.Errorf("decode grant types: %w", err)
	}
	return &client{
		DefaultOpenIDConnectClient: &fosite.DefaultOpenIDConnectClient{
			DefaultClient: &fosite.DefaultClient{
				ID:            row.ClientID,
				RedirectURIs:  redirectURIs,
				GrantTypes:    grantTypes,
				ResponseTypes: []string{"code"},
				Scopes:        []string{scope.MCP},
				Audience:      []string{},
				Public:        true,
			},
			// Without it fosite refuses every token request of a public client.
			TokenEndpointAuthMethod: "none",
		},
		info: ClientInfo{ID: row.ClientID, Name: row.ClientName, Registered: true},
	}, nil
}

// signingKeys is the keys of jwks that can be used, or nil if none can.
func signingKeys(jwks *oauth.JWKS) *jose.JSONWebKeySet {
	if jwks == nil {
		return nil
	}
	var set jose.JSONWebKeySet
	for _, key := range jwks.Keys {
		if key.KeyID == nil {
			continue
		}
		converted, err := clientmetadata.ConvertJWK(key)
		if err != nil {
			continue
		}
		if converted.Use == "" {
			converted.Use = "sig"
		}
		set.Keys = append(set.Keys, *converted)
	}
	if len(set.Keys) == 0 {
		return nil
	}
	return &set
}

// deref is what s points at, or "" if it's nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// The next three answer with what the client declares. fosite's own fill in a
// default where it declares nothing, which would let it do what it never asked
// for.

// GetGrantTypes implements fosite.Client.
func (c *client) GetGrantTypes() fosite.Arguments { return c.GrantTypes }

// GetResponseTypes implements fosite.Client.
func (c *client) GetResponseTypes() fosite.Arguments { return c.ResponseTypes }

// GetTokenEndpointAuthSigningAlgorithm implements fosite.OpenIDConnectClient.
func (c *client) GetTokenEndpointAuthSigningAlgorithm() string {
	return c.TokenEndpointAuthSigningAlgorithm
}

// GetResponseModes implements fosite.ResponseModeClient. The atproto OAuth
// client always sends an explicit response_mode; without this method fosite
// rejects the request as unsupported_response_mode. We allow the query and
// fragment modes (browser clients use query) plus the default.
func (c *client) GetResponseModes() []fosite.ResponseModeType {
	return []fosite.ResponseModeType{
		fosite.ResponseModeDefault,
		fosite.ResponseModeQuery,
		fosite.ResponseModeFragment,
	}
}

// isRegistered reports whether c is a client registered with pear.
func isRegistered(c fosite.Client) bool {
	ours, ok := c.(*client)
	return ok && ours.info.Registered
}

// checkClientMetadata checks the document c was read from against the rules
// for atproto clients. Every new authorization request is checked, whether
// pushed, or started at the atproto or the MCP authorize endpoint. Nothing
// after that is, so a document that breaks a rule later doesn't end the sessions
// the app already has. But while the document names another client_id, redirects
// or is at a private address, GetClient fails, and so does every refresh. A
// client registered with pear has no document to check.
func checkClientMetadata(c fosite.Client) error {
	if ours, ok := c.(*client); ok && ours.metadata != nil {
		return ours.metadata.Validate(c.GetID())
	}
	return nil
}
