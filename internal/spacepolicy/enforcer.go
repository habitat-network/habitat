package spacepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// PolicySource is where the [Enforcer] reads each space's stored policy.
// [spaces.Store] implements it.
type PolicySource interface {
	// GetRawSpacePolicy returns the stored policy object, or
	// spaces.ErrSpaceNotFound.
	GetRawSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (json.RawMessage, error)
	// IsSpaceDeleted reports whether the space was deleted and not recreated.
	IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
}

// Authorities decides who is a space's authority, which 0016 always admits.
type Authorities interface {
	IsAuthority(ctx context.Context, space habitat_syntax.SpaceURI, did syntax.DID) (bool, error)
}

// SpaceOwnerAuthority makes a space's owner DID its only authority, as 0016
// defines it.
type SpaceOwnerAuthority struct{}

// IsAuthority implements [Authorities].
func (SpaceOwnerAuthority) IsAuthority(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) (bool, error) {
	return did == space.SpaceAuthority(), nil
}

// hostOnly reports whether only space's authority may read, write or manage
// it, whatever its stored policy says: a group's identity space, whose
// links only host code reads and writes. A bridge space type is not host
// only: its granted readers read it.
func hostOnly(space habitat_syntax.SpaceURI) bool {
	return space.SpaceType() == habitat_syntax.IdentitySpaceType
}

// Enforcer makes every access decision for spaces on this host.
type Enforcer struct {
	source      PolicySource
	registry    *Registry
	authorities Authorities
	gate        Gate
}

// NewEnforcer returns an Enforcer that reads policies from source, parses
// them with registry, and admits the accounts authorities names.
func NewEnforcer(source PolicySource, registry *Registry, authorities Authorities) *Enforcer {
	return &Enforcer{source: source, registry: registry, authorities: authorities}
}

// Config returns the space's parsed policy. Every space must have one: a
// space stored without a policy returns [ErrInvalidPolicy], and one whose
// $type is no longer registered returns [ErrUnsupportedPolicy], so callers
// fail closed.
func (e *Enforcer) Config(ctx context.Context, uri habitat_syntax.SpaceURI) (Config, error) {
	deleted, err := e.source.IsSpaceDeleted(ctx, uri)
	if err != nil {
		return nil, fmt.Errorf("check space deleted: %w", err)
	}
	if deleted {
		return nil, ErrSpaceDeleted
	}
	raw, err := e.source.GetRawSpacePolicy(ctx, uri)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("%w: space %s has no policy", ErrInvalidPolicy, uri)
	}
	return e.registry.Parse(raw)
}

// Authorize decides req. It applies the rules 0016 sets for every policy and
// then asks the space's policy:
//
//  1. a deleted space returns [ErrSpaceDeleted] and a missing one
//     spaces.ErrSpaceNotFound;
//  2. the space's authority may read, write and manage;
//  3. on a host-only space (a group's identity space) everyone else is
//     denied with [DenyHostOnly], for every action;
//  4. if a [Gate] is set and blocks the actor, the request is denied with
//     [DenyGated]; a gate error is returned, so the decision fails closed;
//  5. everyone else is decided by the space's policy.
func (e *Enforcer) Authorize(ctx context.Context, req Request) (Decision, error) {
	if req.Actor == nil {
		return Decision{}, errors.New("authorize: request has no actor")
	}
	cfg, err := e.Config(ctx, req.Space)
	if err != nil {
		return Decision{}, err
	}
	if did, ok := req.Actor.Account(); ok {
		authority, err := e.authorities.IsAuthority(ctx, req.Space, did)
		if err != nil {
			return Decision{}, fmt.Errorf("check authority: %w", err)
		}
		if authority {
			return Allow(), nil
		}
	}
	if hostOnly(req.Space) {
		return Deny(DenyHostOnly), nil
	}
	if e.gate != nil {
		blocked, err := e.gate.Blocked(ctx, req.Space, req.Actor)
		if err != nil {
			return Decision{}, fmt.Errorf("check gate: %w", err)
		}
		if blocked {
			return Deny(DenyGated), nil
		}
	}
	return cfg.Check(ctx, req)
}

// Gated reports whether the gate blocks did from reading space whatever the
// space's policy says. The authority is never gated; on a host-only space
// everyone else is; otherwise with no gate nobody is. Read paths that answer from relationship tuples rather than through
// [Enforcer.Authorize] (relationship methods, role checks) must ask it too.
// A gate error is returned, so callers fail closed.
func (e *Enforcer) Gated(
	ctx context.Context, space habitat_syntax.SpaceURI, did syntax.DID,
) (bool, error) {
	if did == space.SpaceAuthority() {
		return false, nil
	}
	if hostOnly(space) {
		return true, nil
	}
	if e.gate == nil {
		return false, nil
	}
	blocked, err := e.gate.Blocked(ctx, space, UserActor{DID: did})
	if err != nil {
		return false, fmt.Errorf("check gate: %w", err)
	}
	return blocked, nil
}

// Ungated returns those of users the gate does not block from reading space,
// in order, asking the gate once for all of them. The authority is never
// gated; on a host-only space only the authority is kept; otherwise with no
// gate users is returned as is.
func (e *Enforcer) Ungated(
	ctx context.Context, space habitat_syntax.SpaceURI, users []syntax.DID,
) ([]syntax.DID, error) {
	if hostOnly(space) {
		kept := []syntax.DID{}
		if slices.Contains(users, space.SpaceAuthority()) {
			kept = append(kept, space.SpaceAuthority())
		}
		return kept, nil
	}
	if e.gate == nil {
		return users, nil
	}
	asked := make([]syntax.DID, 0, len(users))
	for _, did := range users {
		if did != space.SpaceAuthority() {
			asked = append(asked, did)
		}
	}
	var blocked map[syntax.DID]bool
	if len(asked) > 0 {
		var err error
		blocked, err = e.gate.BlockedAmong(ctx, space, asked)
		if err != nil {
			return nil, fmt.Errorf("check gate: %w", err)
		}
	}
	kept := make([]syntax.DID, 0, len(users))
	for _, did := range users {
		if !blocked[did] {
			kept = append(kept, did)
		}
	}
	return kept, nil
}

// Readers returns who may read space: its policy's audience plus the
// authority, which 0016 always admits. A host-only space's only reader is
// its authority. When a [Gate] reports the space closed, only the authority
// is returned. When the gate narrows public read
// ([Gate.PublicReaders]), a public audience is reported as the roles the gate
// admits in its place: the readers search indexes must never be wider than
// those [Enforcer.Authorize] admits.
func (e *Enforcer) Readers(ctx context.Context, space habitat_syntax.SpaceURI) (Audience, error) {
	cfg, err := e.Config(ctx, space)
	if err != nil {
		return Audience{}, err
	}
	if hostOnly(space) {
		return Audience{Users: []syntax.DID{space.SpaceAuthority()}}, nil
	}
	if e.gate != nil {
		closed, err := e.gate.Closed(ctx, space)
		if err != nil {
			return Audience{}, fmt.Errorf("check gate: %w", err)
		}
		if closed {
			return Audience{Users: []syntax.DID{space.SpaceAuthority()}}, nil
		}
	}
	audience, err := cfg.Readers(ctx, space)
	if err != nil {
		return Audience{}, fmt.Errorf("list readers: %w", err)
	}
	if e.gate != nil {
		// The gate may veto individual readers (the bridge gate admits only
		// current members of the group), so the audience must not list them.
		audience.Users, err = e.Ungated(ctx, space, audience.Users)
		if err != nil {
			return Audience{}, err
		}
		if audience.Public {
			roles, narrowed, err := e.gate.PublicReaders(ctx, space)
			if err != nil {
				return Audience{}, fmt.Errorf("check gate: %w", err)
			}
			if narrowed {
				audience.Public = false
				for _, role := range roles {
					if !slices.Contains(audience.Roles, role) {
						audience.Roles = append(audience.Roles, role)
					}
				}
			}
		}
	}
	if !slices.Contains(audience.Users, space.SpaceAuthority()) {
		audience.Users = append(audience.Users, space.SpaceAuthority())
	}
	return audience, nil
}
