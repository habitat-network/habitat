package testutil

import (
	"context"
	"net/http"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Verifier implements [authn.Verifier] for tests: it handles every request
// and authenticates it as Caller, or fails with Err when that is set. A test
// may change either between requests.
type Verifier struct {
	Caller authn.Caller
	Err    error
}

var _ authn.Verifier = (*Verifier)(nil)

// CanHandle implements [authn.Verifier].
func (v *Verifier) CanHandle(*http.Request) bool { return true }

// Authenticate implements [authn.Verifier].
func (v *Verifier) Authenticate(*http.Request) (authn.Caller, error) {
	if v.Err != nil {
		return nil, v.Err
	}
	return v.Caller, nil
}

// AuthenticatesAs returns an [authn.Authenticator] that authenticates every
// OAuth request as caller, for handlers outside internal/pear/handlers that ask who is
// calling. The caller answers against a host with no spaces, no relationship
// roles and only the given groups.
func AuthenticatesAs(caller authn.Caller, groups ...Group) *authn.Authenticator {
	access := authn.NewAccess(nothing{}, nothing{}, hostGroups(groups))
	return authn.NewAuthenticator(access, &Verifier{Caller: caller}, nil, nil)
}

// Group is a group account and its current members, for [AuthenticatesAs].
type Group struct {
	DID     syntax.DID
	Members []syntax.DID
}

// nothing is a host with no spaces and no relations.
type nothing struct{}

func (nothing) Authorize(context.Context, spacepolicy.Request) (spacepolicy.Decision, error) {
	return spacepolicy.Decision{}, spaces.ErrSpaceNotFound
}

func (nothing) Check(
	context.Context, syntax.DID, habitat_syntax.Access, habitat_syntax.SpaceURI,
) (bool, error) {
	return false, nil
}

// hostGroups are a host's groups.
type hostGroups []Group

func (g hostGroups) IsGroup(_ context.Context, did syntax.DID) (bool, error) {
	return slices.ContainsFunc(g, func(group Group) bool { return group.DID == did }), nil
}

func (g hostGroups) IsMember(_ context.Context, group, actor syntax.DID) (bool, error) {
	return slices.ContainsFunc(g, func(held Group) bool {
		return held.DID == group && slices.Contains(held.Members, actor)
	}), nil
}

func (hostGroups) AllowsMethod(context.Context, syntax.DID, syntax.DID, syntax.NSID) (bool, error) {
	return false, nil
}

// ActsForGroup takes only members: these groups have no apps installed.
func (g hostGroups) ActsForGroup(
	ctx context.Context, group syntax.DID, actor groupactor.Actor,
) (bool, error) {
	switch actor := actor.(type) {
	case groupactor.Member:
		return g.IsMember(ctx, group, actor.DID)
	default:
		return false, nil
	}
}

// SessionPermissions lets a member's session do whatever its token allows,
// as if the member's roles granted everything.
func (g hostGroups) SessionPermissions(
	ctx context.Context,
	group syntax.DID,
	actor groupactor.Actor,
	token scope.Set,
	_ habitat_syntax.SpaceURI,
) (scope.Set, error) {
	if acts, _ := g.ActsForGroup(ctx, group, actor); !acts {
		return scope.Set{}, nil
	}
	return token, nil
}

// Refuses returns an [authn.Authenticator] that refuses every OAuth request
// as carrying an invalid access token.
func Refuses() *authn.Authenticator {
	return authn.NewAuthenticator(nil, &Verifier{Err: authn.ErrInvalidToken}, nil, nil)
}
