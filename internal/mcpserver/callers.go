package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/habitat-network/habitat/internal/authn"
	habitat_err "github.com/habitat-network/habitat/internal/error"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	errNoCaller = errors.New("missing authenticated caller")
	// errGroupSession answers a group session asking for what is a member's
	// own: their connected apps, and a search of everything they may read.
	errGroupSession = errors.New(
		"a group's session can only read records and blobs: sign in as a member instead",
	)
)

// callerKey is where verifyToken leaves the caller in [auth.TokenInfo.Extra].
const callerKey = "caller"

// verifyToken adapts a TokenVerifier to the go-sdk's auth.TokenVerifier
// shape, keeping the whole caller, checked against access, for callerOf.
func verifyToken(tokens TokenVerifier, access *authn.Access) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		caller, err := tokens.VerifyToken(ctx, token)
		if err != nil {
			slog.WarnContext(ctx, "mcp: invalid token", "err", err)
			return nil, fmt.Errorf("%w: %v", auth.ErrInvalidToken, err)
		}
		subject, ok := caller.Subject()
		if !ok {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{
			UserID: subject.String(),
			Extra:  map[string]any{callerKey: access.Bind(caller)},
		}, nil
	}
}

// callerOf is the caller req's own token identifies. It must come from req:
// the token in a handler's context is the one that opened the MCP session,
// and later requests in the session may carry another.
func callerOf(req mcp.Request) (authn.Caller, error) {
	extra := req.GetExtra()
	if extra == nil || extra.TokenInfo == nil {
		return nil, errNoCaller
	}
	// The SDK carries what a verifier learned only as an untyped value.
	caller, ok := extra.TokenInfo.Extra[callerKey].(authn.Caller)
	if !ok {
		return nil, errNoCaller
	}
	return caller, nil
}

// personOf is the person calling, for what is theirs rather than a space's:
// the apps they connected, and search. A group's session is refused, as it is
// by the rest of pear's per-member endpoints: the group is not one of its own
// members, and may read and reach more than the member who authorized the
// session.
func personOf(req mcp.Request) (authn.Caller, syntax.DID, error) {
	caller, err := callerOf(req)
	if err != nil {
		return nil, "", err
	}
	if _, isGroup := caller.AsGroupSession(); isGroup {
		return nil, "", errGroupSession
	}
	did, ok := caller.Subject()
	if !ok {
		return nil, "", errNoCaller
	}
	return caller, did, nil
}

// readSpace checks that caller may read space, answering ErrUnauthorized if
// not. A space that doesn't exist can't be read, and isn't told apart.
func readSpace(ctx context.Context, caller authn.Caller, space habitat_syntax.SpaceURI) error {
	err := caller.ReadSpace(ctx, space)
	if errors.Is(err, authn.ErrDenied) || errors.Is(err, authn.ErrSpaceNotFound) {
		return habitat_err.ErrUnauthorized
	}
	if err != nil {
		return fmt.Errorf("checking permission: %w", err)
	}
	return nil
}
