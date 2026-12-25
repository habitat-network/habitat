package oauthserver

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	jose "github.com/go-jose/go-jose/v3"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/clientmetadata"
)

// clientAnswers is everything fosite and the consent pages ask of a client.
type clientAnswers struct {
	id                                string
	secret                            []byte
	redirectURIs, requestURIs         []string
	grantTypes, responseTypes         fosite.Arguments
	scopes, audience                  fosite.Arguments
	public                            bool
	authMethod, signingAlg, objectAlg string
	keys                              *jose.JSONWebKeySet
	keysURI                           string
	responseModes                     []fosite.ResponseModeType
	info                              ClientInfo
}

func answersOf(c *client) clientAnswers {
	return clientAnswers{
		id:            c.GetID(),
		secret:        c.GetHashedSecret(),
		redirectURIs:  c.GetRedirectURIs(),
		requestURIs:   c.GetRequestURIs(),
		grantTypes:    c.GetGrantTypes(),
		responseTypes: c.GetResponseTypes(),
		scopes:        c.GetScopes(),
		audience:      c.GetAudience(),
		public:        c.IsPublic(),
		authMethod:    c.GetTokenEndpointAuthMethod(),
		signingAlg:    c.GetTokenEndpointAuthSigningAlgorithm(),
		objectAlg:     c.GetRequestObjectSigningAlgorithm(),
		keys:          c.GetJSONWebKeys(),
		keysURI:       c.GetJSONWebKeysURI(),
		responseModes: c.GetResponseModes(),
		info:          c.info,
	}
}

var queryAndFragment = []fosite.ResponseModeType{
	fosite.ResponseModeDefault, fosite.ResponseModeQuery, fosite.ResponseModeFragment,
}

func TestClientFromMetadata(t *testing.T) {
	private, err := atcrypto.GeneratePrivateKeyP256()
	require.NoError(t, err)
	public, err := private.PublicKey()
	require.NoError(t, err)
	jwk, err := public.JWK()
	require.NoError(t, err)

	kid, unusable := "key-1", "key-2"
	named := *jwk
	named.KeyID = &kid
	nameless := *jwk
	nameless.KeyID = nil
	otherCurve := *jwk
	otherCurve.KeyID, otherCurve.Curve = &unusable, "secp256k1"

	converted, err := clientmetadata.ConvertJWK(named)
	require.NoError(t, err)
	converted.Use = "sig"

	const id = "https://client.example/client-metadata.json"
	str := func(s string) *string { return &s }

	for name, tt := range map[string]struct {
		metadata oauth.ClientMetadata
		want     clientAnswers
	}{
		"everything": {
			oauth.ClientMetadata{
				ClientID:                    id,
				RedirectURIs:                []string{"https://client.example/callback"},
				GrantTypes:                  []string{"authorization_code", "refresh_token"},
				ResponseTypes:               []string{"code"},
				Scope:                       "atproto transition:generic",
				TokenEndpointAuthMethod:     "private_key_jwt",
				TokenEndpointAuthSigningAlg: str("ES256"),
				JWKS:                        &oauth.JWKS{Keys: []atcrypto.JWK{nameless, otherCurve, named}},
				JWKSURI:                     str("https://client.example/jwks.json"),
				ClientName:                  str("Client"),
				ClientURI:                   str("https://client.example"),
				LogoURI:                     str("https://client.example/logo.png"),
				TosURI:                      str("https://client.example/tos"),
				PolicyURI:                   str("https://client.example/policy"),
			},
			clientAnswers{
				id:            id,
				redirectURIs:  []string{"https://client.example/callback"},
				grantTypes:    fosite.Arguments{"authorization_code", "refresh_token"},
				responseTypes: fosite.Arguments{"code"},
				scopes:        fosite.Arguments{"atproto", "transition:generic"},
				audience:      fosite.Arguments{},
				public:        true,
				authMethod:    "private_key_jwt",
				signingAlg:    "ES256",
				keys:          &jose.JSONWebKeySet{Keys: []jose.JSONWebKey{*converted}},
				keysURI:       "https://client.example/jwks.json",
				responseModes: queryAndFragment,
				info: ClientInfo{
					ID:        id,
					Name:      "Client",
					URI:       "https://client.example",
					LogoURI:   "https://client.example/logo.png",
					TosURI:    "https://client.example/tos",
					PolicyURI: "https://client.example/policy",
				},
			},
		},
		// Nothing is filled in: it can't use a grant or response type it
		// didn't declare, or sign with an algorithm it didn't name.
		"nothing but its ID": {
			oauth.ClientMetadata{ClientID: id},
			clientAnswers{
				id:            id,
				scopes:        fosite.Arguments{""},
				audience:      fosite.Arguments{},
				public:        true,
				authMethod:    "none",
				responseModes: queryAndFragment,
				info:          ClientInfo{ID: id},
			},
		},
		"no usable key": {
			oauth.ClientMetadata{
				ClientID: id,
				JWKS:     &oauth.JWKS{Keys: []atcrypto.JWK{nameless, otherCurve}},
			},
			clientAnswers{
				id:            id,
				scopes:        fosite.Arguments{""},
				audience:      fosite.Arguments{},
				public:        true,
				authMethod:    "none",
				responseModes: queryAndFragment,
				info:          ClientInfo{ID: id},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := clientFromMetadata(&tt.metadata)
			require.Equal(t, tt.want, answersOf(c))
			require.Same(t, &tt.metadata, c.metadata)
		})
	}
}

func TestClientFromRow(t *testing.T) {
	for name, tt := range map[string]struct {
		row  RegisteredClient
		want clientAnswers
	}{
		"everything": {
			RegisteredClient{
				ClientID:     "mcp-1",
				ClientName:   "Client",
				RedirectURIs: []byte(`["http://127.0.0.1/callback"]`),
				GrantTypes:   []byte(`["authorization_code","refresh_token"]`),
			},
			clientAnswers{
				id:            "mcp-1",
				redirectURIs:  []string{"http://127.0.0.1/callback"},
				grantTypes:    fosite.Arguments{"authorization_code", "refresh_token"},
				responseTypes: fosite.Arguments{"code"},
				scopes:        fosite.Arguments{"mcp"},
				audience:      fosite.Arguments{},
				public:        true,
				authMethod:    "none",
				responseModes: queryAndFragment,
				info:          ClientInfo{ID: "mcp-1", Name: "Client", Registered: true},
			},
		},
		"null lists": {
			RegisteredClient{
				ClientID:     "mcp-2",
				RedirectURIs: []byte("null"),
				GrantTypes:   []byte("null"),
			},
			clientAnswers{
				id:            "mcp-2",
				responseTypes: fosite.Arguments{"code"},
				scopes:        fosite.Arguments{"mcp"},
				audience:      fosite.Arguments{},
				public:        true,
				authMethod:    "none",
				responseModes: queryAndFragment,
				info:          ClientInfo{ID: "mcp-2", Registered: true},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := clientFromRow(&tt.row)
			require.NoError(t, err)
			require.Equal(t, tt.want, answersOf(c))
			require.Nil(t, c.metadata)
		})
	}

	_, err := clientFromRow(&RegisteredClient{RedirectURIs: []byte("x")})
	require.ErrorContains(t, err, "decode redirect uris")
	_, err = clientFromRow(&RegisteredClient{RedirectURIs: []byte("[]"), GrantTypes: []byte("x")})
	require.ErrorContains(t, err, "decode grant types")
}
