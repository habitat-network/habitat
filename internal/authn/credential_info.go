package authn

import (
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// CredentialInfo is what the OAuth server reads from an access token it
// verified. Handlers do not see it: they ask the [Caller] the token
// authenticates as.
type CredentialInfo struct {
	// Subject is the account the token was issued for.
	Subject syntax.DID
	// Method names the auth method that produced this credential.
	Method ValidatorMethod
	// ExpiresAt is when the token expires.
	ExpiresAt time.Time
	// Scopes are the OAuth scopes granted to the token.
	Scopes []string
	// Authorizer is the member who authorized a group's OAuth session, the one
	// whose roles bound its scopes; empty for any other credential.
	Authorizer syntax.DID
	// ClientID is the OAuth client the token was issued to; empty for a
	// credential that is not an OAuth access token.
	ClientID string
}
