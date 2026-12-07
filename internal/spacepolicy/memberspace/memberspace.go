// Package memberspace implements com.atproto.memberspace.policy: access is
// checked against a member list the host maintains (0016, "memberspace").
package memberspace

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	comatproto "github.com/bluesky-social/indigo/api/atproto"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/opt"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Type is the policy object's $type.
const Type syntax.NSID = "com.atproto.memberspace.policy"

// Member is one member-list entry.
type Member struct {
	Read  bool
	Write bool
}

// Members is a space's member list.
type Members interface {
	// ListMembers returns the space's members.
	ListMembers(ctx context.Context, space habitat_syntax.SpaceURI) ([]Entry, error)
	// GetMember returns did's entry in the space's member list, or false if
	// did isn't on it.
	GetMember(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		did syntax.DID,
	) (Member, bool, error)
}

// Policy is the memberspace [spacepolicy.Policy].
type Policy struct {
	spacepolicy.Hooks
	members Members
}

// New returns the memberspace policy, which reads member lists from members
// and keeps its published records with hooks.
func New(members Members, hooks spacepolicy.Hooks) Policy {
	return Policy{Hooks: hooks, members: members}
}

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// Parse implements [spacepolicy.Policy].
func (p Policy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var lexicon comatproto.MemberspacePolicy
	if err := json.Unmarshal(raw, &lexicon); err != nil {
		return nil, fmt.Errorf("%w: %w", spacepolicy.ErrInvalidPolicy, err)
	}
	return Config{Lexicon: lexicon, members: p.members}, nil
}

// Config is a parsed memberspace policy object.
type Config struct {
	Lexicon comatproto.MemberspacePolicy
	members Members
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) {
	lexicon := c.Lexicon
	lexicon.LexiconTypeID = Type.String()
	return json.Marshal(lexicon)
}

// Check implements [spacepolicy.Config].
//
// Reads are allowed for anyone under publicRead and otherwise for members
// with read, and in both cases only for a listed app when allowedApps is set.
// Writes are allowed for members with write, and under publicWrite for anyone
// not on the list with write set to false. allowedApps doesn't apply to
// writes. Only the authority manages the space.
func (c Config) Check(ctx context.Context, req spacepolicy.Request) (spacepolicy.Decision, error) {
	switch req.Action {
	case spacepolicy.ActionRead:
		// Membership is checked before the app, so an account that isn't a
		// member learns nothing about which apps the space allows.
		if !opt.Val(c.Lexicon.PublicRead) {
			member, err := c.checkMember(ctx, req, func(m Member) bool { return m.Read }, false)
			if err != nil || !member.Allowed {
				return member, err
			}
		}
		if len(c.Lexicon.AllowedApps) > 0 &&
			(req.Client == nil || !slices.Contains(c.Lexicon.AllowedApps, string(*req.Client))) {
			return spacepolicy.Deny(spacepolicy.DenyAppNotAuthorized), nil
		}
		return spacepolicy.Allow(), nil
	case spacepolicy.ActionWrite:
		return c.checkMember(
			ctx,
			req,
			func(m Member) bool { return m.Write },
			opt.Val(c.Lexicon.PublicWrite),
		)
	default:
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
}

// checkMember decides by the actor's member entry, or by nonMember for an
// actor that isn't on the list.
func (c Config) checkMember(
	ctx context.Context,
	req spacepolicy.Request,
	granted func(Member) bool,
	nonMember bool,
) (spacepolicy.Decision, error) {
	did, ok := req.Actor.Account()
	if !ok {
		return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
	}
	member, ok, err := c.members.GetMember(ctx, req.Space, did)
	if err != nil {
		return spacepolicy.Decision{}, fmt.Errorf("get member: %w", err)
	}
	if (ok && granted(member)) || (!ok && nonMember) {
		return spacepolicy.Allow(), nil
	}
	return spacepolicy.Deny(spacepolicy.DenyNotMember), nil
}

// Readers implements [spacepolicy.Config]: anyone under publicRead, otherwise
// the members with read.
func (c Config) Readers(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (spacepolicy.Audience, error) {
	if opt.Val(c.Lexicon.PublicRead) {
		return spacepolicy.Audience{Public: true}, nil
	}
	entries, err := c.members.ListMembers(ctx, space)
	if err != nil {
		return spacepolicy.Audience{}, fmt.Errorf("list members: %w", err)
	}
	var users []syntax.DID
	for _, e := range entries {
		if e.Read {
			users = append(users, e.DID)
		}
	}
	return spacepolicy.Audience{Users: users}, nil
}
