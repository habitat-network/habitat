package oauthserver

import (
	"testing"
	"time"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

func TestSessionSubjectReachesTheToken(t *testing.T) {
	person := newSession()
	person.SetSubject("did:plc:person")
	claims := person.GetJWTClaims().ToMapClaims()
	require.Equal(t, "did:plc:person", claims["sub"])
	require.NotContains(t, claims, authorizerClaim)
	person.ClientID = "https://app.example/client-metadata.json"
	require.NotContains(t, person.GetJWTClaims().ToMapClaims(), clientIDClaim)

	group := newSession()
	group.SetSubject("did:plc:group")
	group.Authorizer = "did:plc:person"
	group.ClientID = "https://app.example/client-metadata.json"
	// What the token doesn't say.
	group.Door, group.RedirectURI = MCP, "http://127.0.0.1/callback"
	claims = group.GetJWTClaims().ToMapClaims()
	require.Equal(t, "did:plc:group", claims["sub"])
	require.Equal(t, "did:plc:person", claims[authorizerClaim])
	require.Equal(t, "https://app.example/client-metadata.json", claims[clientIDClaim])
	require.Len(t, claims, 5, claims) // and its ID and audience

	// The JWT bearer handler names the subject last, once fosite has the
	// session.
	service := newSession()
	require.NotContains(t, service.GetJWTClaims().ToMapClaims(), "sub")
	service.SetSubject("did:web:service.example")
	require.Equal(t, "did:web:service.example", service.GetJWTClaims().ToMapClaims()["sub"])
}

// Issuing a token writes into the claims, which mustn't be in the next one.
func TestSessionClaimsAreForOneToken(t *testing.T) {
	sess := newSession()
	sess.SetSubject("did:plc:person")
	sess.Authorizer = "did:plc:other"
	sess.ClientID = "https://app.example/client-metadata.json"
	first := sess.GetJWTClaims().
		With(time.Now(), []string{"atproto"}, []string{"https://habitat.example/mcp"}).
		WithDefaults(time.Now(), "issuer").
		ToMapClaims()
	require.Contains(t, first, "iat")

	next := sess.GetJWTClaims().ToMapClaims()
	delete(next, "jti")
	require.Equal(t, map[string]any{
		"sub": "did:plc:person", authorizerClaim: "did:plc:other",
		clientIDClaim: "https://app.example/client-metadata.json", "aud": []string{},
	}, map[string]any(next))
}

func TestSessionClone(t *testing.T) {
	expires := time.Now().Add(time.Hour)
	original := newSession()
	original.SetSubject("did:plc:group")
	original.Authorizer = "did:plc:person"
	original.Door = MCP
	original.RedirectURI = "http://127.0.0.1/callback"
	original.SetExpiresAt(fosite.RefreshToken, expires)

	clone, ok := original.Clone().(*session)
	require.True(t, ok)
	require.Equal(t, original, clone)

	clone.SetSubject("did:plc:other")
	clone.Authorizer = "did:plc:other"
	clone.SetExpiresAt(fosite.RefreshToken, expires.Add(time.Hour))
	clone.SetExpiresAt(fosite.AccessToken, expires)
	clone.GetJWTHeader().Add("typ", "another")

	require.Equal(t, "did:plc:group", original.GetSubject())
	require.Equal(t, "did:plc:person", original.GetJWTClaims().ToMapClaims()[authorizerClaim])
	require.Equal(t, expires, original.GetExpiresAt(fosite.RefreshToken))
	require.Zero(t, original.GetExpiresAt(fosite.AccessToken))
	require.Equal(t, "oauth+JWT", original.GetJWTHeader().Get("typ"))
}
