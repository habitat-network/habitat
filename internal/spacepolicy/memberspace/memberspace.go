// Package memberspace implements com.atproto.memberspace.policy: access is
// checked against a member list the host maintains (0016, "memberspace").
package memberspace

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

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
	members Members
}

// New returns the memberspace policy, which reads member lists from members.
func New(members Members) Policy { return Policy{members: members} }

// Type implements [spacepolicy.Policy].
func (Policy) Type() syntax.NSID { return Type }

// Parse implements [spacepolicy.Policy].
func (p Policy) Parse(raw json.RawMessage) (spacepolicy.Config, error) {
	var fields Fields
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: %w", spacepolicy.ErrInvalidPolicy, err)
	}
	return Config{Fields: fields, members: p.members}, nil
}

// Fields is a memberspace policy object's configuration.
type Fields struct {
	// PublicRead lets anyone read, rather than only members.
	PublicRead bool `json:"publicRead,omitempty"`
	// PublicWrite tracks any account's writes, rather than only members'.
	PublicWrite bool `json:"publicWrite,omitempty"`
	// AllowedApps are the OAuth client IDs that may read. Any app when empty.
	AllowedApps []string `json:"allowedApps,omitempty"`
	// PublishPolicy publishes the policy to readers as a record.
	PublishPolicy bool `json:"publishPolicy,omitempty"`
	// PublishMembers publishes the member list to readers as records.
	PublishMembers bool `json:"publishMembers,omitempty"`
}

// Config is a parsed memberspace policy object.
type Config struct {
	Fields
	members Members
}

// Type implements [spacepolicy.Config].
func (Config) Type() syntax.NSID { return Type }

// MarshalJSON implements [spacepolicy.Config].
func (c Config) MarshalJSON() ([]byte, error) {
	type withType struct {
		Type syntax.NSID `json:"$type"`
		Fields
	}
	return json.Marshal(withType{Type: Type, Fields: c.Fields})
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
		if len(c.AllowedApps) > 0 &&
			(req.Client == nil || !slices.Contains(c.AllowedApps, string(*req.Client))) {
			return spacepolicy.Deny(spacepolicy.DenyAppNotAuthorized), nil
		}
		if c.PublicRead {
			return spacepolicy.Allow(), nil
		}
		return c.checkMember(ctx, req, func(m Member) bool { return m.Read }, false)
	case spacepolicy.ActionWrite:
		return c.checkMember(ctx, req, func(m Member) bool { return m.Write }, c.PublicWrite)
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
