// Package policies assembles the space policies this host implements into a
// [spacepolicy.Registry], and the [spacepolicy.Enforcer] over it.
package policies

import (
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/personalspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
)

// Access answers what users hold on spaces, reading through tx, or outside
// any transaction when tx is nil. [access.Queries.WithTx] gives one.
type Access func(tx *gorm.DB) relationspace.AccessChecker

// Deps is what the hosted policies are built over.
type Deps struct {
	// Spaces is where policies publish records, as [managedspace]'s hooks
	// do, and where relationspace reads its relation records.
	Spaces *spaces.Store
	// Members is memberspace's member lists, and MemberHooks its lifecycle
	// hooks ([memberspace.Publisher]).
	Members     memberspace.Members
	MemberHooks spacepolicy.Hooks
	// Access is what relationspace checks.
	Access Access
	// Managing asks managedspace's managing apps.
	Managing managedspace.Checker
	// Groups resolves a member's roles in an Atmosphere Group for org.atgrp.policy.
	Groups atgrp.Roles
}

// NewRegistry returns the registry of the policies this host implements.
func NewRegistry(d Deps) (*spacepolicy.Registry, error) {
	registry, err := spacepolicy.NewRegistry(
		personalspace.New(),
		memberspace.New(d.Members, d.MemberHooks),
		relationspace.New(d.Access, d.Spaces),
		managedspace.New(d.Managing, d.Spaces),
		atgrp.New(d.Groups),
	)
	if err != nil {
		return nil, fmt.Errorf("space policies: %w", err)
	}
	return registry, nil
}

// NewEnforcer returns the enforcer for the spaces of the host whose DID is
// host, reading policies from source and parsing them with registry. owners
// identifies the owners of the host's legacy spaces.
func NewEnforcer(
	registry *spacepolicy.Registry,
	source spacepolicy.PolicySource,
	owners spacepolicy.AccessChecker,
	host syntax.DID,
) *spacepolicy.Enforcer {
	return spacepolicy.NewEnforcer(
		source, registry, spacepolicy.NewHostedAuthorities(host, owners),
	)
}

// NewHosted returns the registry of the policies this host implements over
// store, members and groups, and the enforcer for the spaces of the host whose DID is
// host.
func NewHosted(
	store *spaces.Store,
	members *memberspace.Store,
	access Access,
	managing managedspace.Checker,
	groups atgrp.Roles,
	host syntax.DID,
) (*spacepolicy.Registry, *spacepolicy.Enforcer, error) {
	registry, err := NewRegistry(Deps{
		Spaces:      store,
		Members:     members,
		MemberHooks: memberspace.NewPublisher(store, members),
		Access:      access,
		Managing:    managing,
		Groups:      groups,
	})
	if err != nil {
		return nil, nil, err
	}
	return registry, NewEnforcer(registry, store, access(nil), host), nil
}
