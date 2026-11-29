package spacepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// PolicySource is where the [Enforcer] reads each space's stored policy.
// [spaces.Store] implements it.
type PolicySource interface {
	// GetRawSpacePolicy returns the stored policy object, which is empty for
	// a space stored without one, or spaces.ErrSpaceNotFound.
	GetRawSpacePolicy(ctx context.Context, uri habitat_syntax.SpaceURI) (json.RawMessage, error)
	// IsSpaceDeleted reports whether the space was deleted and not recreated.
	IsSpaceDeleted(ctx context.Context, uri habitat_syntax.SpaceURI) (bool, error)
}

// Enforcer makes every access decision for spaces on this host.
type Enforcer struct {
	source   PolicySource
	registry *Registry
	fallback syntax.NSID
}

// NewEnforcer returns an Enforcer that reads policies from source and parses
// them with registry. A space stored without a policy is governed by the
// fallback policy type, configured with no fields.
func NewEnforcer(source PolicySource, registry *Registry, fallback syntax.NSID) *Enforcer {
	return &Enforcer{source: source, registry: registry, fallback: fallback}
}

// Config returns the space's parsed policy. A stored policy whose $type is no
// longer registered returns [ErrUnsupportedPolicy], so callers fail closed.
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
		raw, err = json.Marshal(map[string]syntax.NSID{"$type": e.fallback})
		if err != nil {
			return nil, err
		}
	}
	return e.registry.Parse(raw)
}

// Authorize decides req. It applies the rules 0016 sets for every policy and
// then asks the space's policy:
//
//  1. a deleted space returns [ErrSpaceDeleted] and a missing one
//     spaces.ErrSpaceNotFound;
//  2. the space's authority may read, write and manage;
//  3. everyone else is decided by the space's policy.
func (e *Enforcer) Authorize(ctx context.Context, req Request) (Decision, error) {
	if req.Actor == nil {
		return Decision{}, errors.New("authorize: request has no actor")
	}
	cfg, err := e.Config(ctx, req.Space)
	if err != nil {
		return Decision{}, err
	}
	if did, ok := req.Actor.Account(); ok && did == req.Space.SpaceOwner() {
		return Allow(), nil
	}
	return cfg.Check(ctx, req)
}
