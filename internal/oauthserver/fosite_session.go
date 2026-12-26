package oauthserver

import (
	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/handler/rfc7523"
	"github.com/ory/fosite/token/jwt"
)

// authorizerClaim is the access token claim naming the account that authorized
// a group session.
const authorizerClaim = "authorizer"

// clientIDClaim is the access token claim naming the client a group session was
// issued to (RFC 9068's client_id). Introspecting a token loads no client, so
// this is how a request names the app that uses the group's credentials. Other
// tokens leave it out, as nothing reads it and a loopback client's ID can be as
// long as the scopes it carries.
const clientIDClaim = "client_id"

// session is what a code or token stands for, whichever grant it came from.
// fosite's own session keeps the subject, the expiry times and the header of
// the access token. Its JWTClaims stay empty: see GetJWTClaims. Its
// GetExtraClaims, which only fosite's introspection response asks for, would
// leave out the subject and authorizer, so don't use it.
type session struct {
	*oauth2.JWTSession
	// Authorizer is the personal account that authorized a group session, whose
	// roles bound it. Empty for every other session.
	Authorizer string
	// ClientID is the client a code or refresh token was issued to, and so an
	// access token made from it.
	ClientID string

	// The rest is kept for the token endpoint, and isn't in access tokens. It
	// is empty for one issued to a service for its own assertion.

	// Door is the door the client signed in at.
	Door Door
	// ClientKey is the thumbprint of the key its client signs in with. It is empty
	// for a client that doesn't sign, for one that hasn't come to the token
	// endpoint yet, and in a session from before it was stored.
	ClientKey string
	// RedirectURI is the one the authorization request named, or "". Only a
	// code's session has it.
	RedirectURI string
}

var (
	_ rfc7523.Session            = (*session)(nil)
	_ oauth2.JWTSessionContainer = (*session)(nil)
)

// newSession returns an empty session. At the token endpoint, a grant handler
// either fills it in or replaces it with one from storage.
func newSession() *session {
	return &session{JWTSession: &oauth2.JWTSession{
		JWTHeader: &jwt.Headers{Extra: map[string]any{"typ": "oauth+JWT"}},
	}}
}

// sessionOf is the session of a request that was made with newSession, or read
// from storage.
func sessionOf(r fosite.Requester) *session { return r.GetSession().(*session) }

// GetJWTClaims implements oauth2.JWTSessionContainer. The claims are new each
// time, because fosite writes a token's own into them, such as when it was
// issued, and the session's next token would keep those. fosite's own session
// would also leave out a subject set with SetSubject.
func (s *session) GetJWTClaims() jwt.JWTClaimsContainer {
	claims := &jwt.JWTClaims{Subject: s.Subject}
	if s.Authorizer != "" {
		claims.Add(authorizerClaim, s.Authorizer)
		claims.Add(clientIDClaim, s.ClientID)
	}
	return claims
}

// Clone implements fosite.Session. Without it a clone would be fosite's own
// session, without the fields added here.
func (s *session) Clone() fosite.Session {
	clone := *s
	clone.JWTSession = s.JWTSession.Clone().(*oauth2.JWTSession)
	return &clone
}
