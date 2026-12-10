package mcpserver

import (
	"context"
	"errors"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/habitat-network/habitat/internal/authn"
)

// sessionExtraKey is the key under which verifyToken keeps a request's
// [authn.MCPSession] in its auth.TokenInfo's Extra.
const sessionExtraKey = "habitat"

// errNoSession means a request carries no verified MCP session, which only a
// request that bypassed the bearer check can.
var errNoSession = errors.New("request carries no verified MCP session")

// sessionOf returns the session the token of req verified as. It is read per
// request: a later request on the same MCP session may carry another token.
func sessionOf(req mcp.Request) (authn.MCPSession, error) {
	extra := req.GetExtra()
	if extra == nil {
		return authn.MCPSession{}, errNoSession
	}
	return sessionFrom(extra.TokenInfo)
}

// ctxSession returns the session of the request ctx belongs to, for handlers
// that are given only a context.
func ctxSession(ctx context.Context) (authn.MCPSession, error) {
	return sessionFrom(auth.TokenInfoFromContext(ctx))
}

// sessionFrom reads the session verifyToken put in info. go-sdk keeps the
// verifier's own data in an any-typed map, so this is the one place it is
// asserted back to its type.
func sessionFrom(info *auth.TokenInfo) (authn.MCPSession, error) {
	if info == nil {
		return authn.MCPSession{}, errNoSession
	}
	session, ok := info.Extra[sessionExtraKey].(authn.MCPSession)
	if !ok {
		return authn.MCPSession{}, errNoSession
	}
	return session, nil
}

// sessionAt is the session of req at the endpoint of org. A session bound to
// no org, as a person's own is, acts in org; sameOrgMiddleware has already
// refused one bound to another org.
func sessionAt(req mcp.Request, org syntax.DID) (authn.MCPSession, error) {
	s, err := sessionOf(req)
	if err != nil {
		return authn.MCPSession{}, err
	}
	return atOrg(s, org), nil
}

// ctxSessionAt is sessionAt for handlers given only a context.
func ctxSessionAt(ctx context.Context, org syntax.DID) (authn.MCPSession, error) {
	s, err := ctxSession(ctx)
	if err != nil {
		return authn.MCPSession{}, err
	}
	return atOrg(s, org), nil
}

func atOrg(s authn.MCPSession, org syntax.DID) authn.MCPSession {
	if s.Org == "" {
		s.Org = org
	}
	return s
}
