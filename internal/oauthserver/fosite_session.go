package oauthserver

import (
	"slices"
	"time"

	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/handler/rfc7523"
	"github.com/ory/fosite/token/jwt"
)

// authorizerClaim is the access token claim naming the account that authorized
// a group session.
const authorizerClaim = "authorizer"

// clientIDClaim is the access token claim naming the client the token was
// issued to (RFC 9068 section 2.2).
const clientIDClaim = "client_id"

// session is the single fosite.Session implementation used by every grant type
// Habitat's OAuth server supports: authorization code, refresh token, and
// RFC 7523 (JWT bearer).
//
// Because it implements oauth2.JWTSessionContainer, DefaultJWTStrategy mints
// signed access tokens straight from it — the "sub" claim comes from Subject,
// which is why SetSubject (used by the JWT bearer handler) is all that's needed
// to get the subject into the issued token.
type session struct {
	Subject string
	// Authorizer is the personal account that authorized a group session, whose
	// roles bound it. Empty for every other session.
	Authorizer string
	ClientID   string
	Scopes     []string
	// Audience is the granted audience: an MCP client's org endpoint (see
	// OAuthServer.mcpOrgResource), empty for every other session.
	Audience              []string
	AuthCodeExpiresAt     time.Time
	AccessTokenExpiresAt  time.Time
	RefreshTokenExpiresAt time.Time
}

// GetAuthorizer returns the account that authorized the session, if any.
func (s *session) GetAuthorizer() string { return s.Authorizer }

var (
	_ fosite.Session             = (*session)(nil)
	_ rfc7523.Session            = (*session)(nil)
	_ oauth2.JWTSessionContainer = (*session)(nil)
)

// newSession returns the empty session handed to the token endpoint. Grant
// handlers either populate it in place (the JWT bearer handler calls
// SetSubject/SetExpiresAt) or replace it outright with one loaded from storage.
func newSession() *session {
	return &session{}
}

// GetJWTClaims implements oauth2.JWTSessionContainer. DefaultJWTStrategy calls
// this to seed the access token's claims, then layers on the granted scopes,
// audience, and expiry: its JWTClaims.With replaces Audience with the
// request's granted audience, so "aud" is exactly that (and absent when none
// was granted). Audience is set here to the same value for consistency. We
// mainly need to surface the subject here so that a subject set via
// SetSubject lands in the token's "sub" claim.
func (s *session) GetJWTClaims() jwt.JWTClaimsContainer {
	claims := &jwt.JWTClaims{
		Subject:   s.Subject,
		ExpiresAt: s.AccessTokenExpiresAt,
		Audience:  slices.Clone(s.Audience),
	}
	if s.Authorizer != "" {
		claims.Add(authorizerClaim, s.Authorizer)
	}
	if s.ClientID != "" {
		// RFC 9068's client_id claim, which fosite's stateless introspection
		// reads back as the request's client.
		claims.Add(clientIDClaim, s.ClientID)
	}
	return claims
}

// GetJWTHeader implements oauth2.JWTSessionContainer.
func (s *session) GetJWTHeader() *jwt.Headers {
	return &jwt.Headers{
		Extra: map[string]any{
			"typ": "oauth+JWT",
		},
	}
}

// Clone implements [fosite.Session].
func (s *session) Clone() fosite.Session {
	clone := *s
	clone.Scopes = append([]string{}, s.Scopes...)
	clone.Audience = slices.Clone(s.Audience)
	return &clone
}

// GetExpiresAt implements [fosite.Session].
func (s *session) GetExpiresAt(key fosite.TokenType) time.Time {
	switch key {
	case fosite.AccessToken:
		return s.AccessTokenExpiresAt
	case fosite.RefreshToken:
		return s.RefreshTokenExpiresAt
	case fosite.AuthorizeCode:
		return s.AuthCodeExpiresAt
	}
	return time.Time{}
}

// SetExpiresAt implements [fosite.Session].
func (s *session) SetExpiresAt(key fosite.TokenType, exp time.Time) {
	switch key {
	case fosite.AccessToken:
		s.AccessTokenExpiresAt = exp
	case fosite.RefreshToken:
		s.RefreshTokenExpiresAt = exp
	case fosite.AuthorizeCode:
		s.AuthCodeExpiresAt = exp
	}
}

// GetSubject implements [fosite.Session].
func (s *session) GetSubject() string {
	return s.Subject
}

// SetSubject implements [rfc7523.Session].
func (s *session) SetSubject(subject string) {
	s.Subject = subject
}

// GetUsername implements [fosite.Session].
func (s *session) GetUsername() string {
	return ""
}
