package authn

import (
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// MCPSession is who an access token presented to an org's MCP endpoint
// identifies, the org it is bound to, and what it grants on connected MCP
// servers.
type MCPSession struct {
	// Caller answers what the token may do with Habitat's own data. Its
	// scopes are always enforced.
	Caller Caller
	// Actor is whose connected servers the session uses: the token's subject,
	// or the member who authorized a group session.
	Actor syntax.DID
	// Org is the org the token is bound to: the org of an MCP client's token's
	// audience, or a group session's group. Empty means the token is bound to
	// no org, as a person's own atproto session is, and is valid at any org's
	// endpoint.
	Org syntax.DID
	// Grant is what the token's mcp_* scopes allow on connected servers.
	Grant scope.MCPGrant
	// Scopes are the token's granted scopes as issued.
	Scopes []string
	// ClientID is the OAuth client the token was issued to; empty for a token
	// that names none.
	ClientID ClientID
}
