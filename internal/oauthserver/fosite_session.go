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

// session is what a code or token stands for, whichever grant it came from.
// fosite's own session keeps the subject, the expiry times and the header of
// the access token. Its JWTClaims stay empty: see GetJWTClaims.
type session struct {
	*oauth2.JWTSession
	// Authorizer is the personal account that authorized a group session, whose
	// roles bound it. Empty for every other session.
	Authorizer string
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

// GetJWTClaims implements oauth2.JWTSessionContainer. The claims are new each
// time, because fosite writes a token's own into them, such as when it was
// issued, and the session's next token would keep those. fosite's own session
// would also leave out a subject set with SetSubject.
func (s *session) GetJWTClaims() jwt.JWTClaimsContainer {
	claims := &jwt.JWTClaims{Subject: s.Subject}
	if s.Authorizer != "" {
		claims.Add(authorizerClaim, s.Authorizer)
	}
	return claims
}

// Clone implements fosite.Session. Without it a clone would be fosite's own
// session, which has no authorizer.
func (s *session) Clone() fosite.Session {
	return &session{
		JWTSession: s.JWTSession.Clone().(*oauth2.JWTSession),
		Authorizer: s.Authorizer,
	}
}
