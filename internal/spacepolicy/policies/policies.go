// Package policies assembles the space policies this host implements into a
// [spacepolicy.Enforcer].
package policies

import (
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/personalspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
)

// RoleChecker resolves relationship roles. [perms.Store] implements it.
type RoleChecker interface {
	relationspace.RoleChecker
}

// NewEnforcer returns the enforcer for the spaces of the host whose DID is
// host, reading policies from source, managedspace decisions from managing, memberspace member lists from members and
// relationships from roles.
func NewEnforcer(
	source spacepolicy.PolicySource,
	members memberspace.Members,
	roles RoleChecker,
	managing managedspace.Checker,
	host syntax.DID,
) (*spacepolicy.Enforcer, error) {
	registry, err := spacepolicy.NewRegistry(
		personalspace.New(),
		memberspace.New(members),
		relationspace.New(roles),
		managedspace.New(managing),
	)
	if err != nil {
		return nil, fmt.Errorf("space policies: %w", err)
	}
	return spacepolicy.NewEnforcer(
		source, registry, spacepolicy.NewHostedAuthorities(host, roles),
	), nil
}
