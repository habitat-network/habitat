package policies_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	pear_testutil "github.com/habitat-network/habitat/cmd/pear/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/atgrp"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	host  = syntax.DID("did:web:pear.example")
	owner = syntax.DID("did:plc:owner")
	alice = syntax.DID("did:plc:alice")
	bob   = syntax.DID("did:plc:bob")
	carol = syntax.DID("did:plc:carol")
)

var space = habitat_syntax.ConstructSpaceURI(owner, "com.example.space", "self")

type fakeSource map[habitat_syntax.SpaceURI]string

func (f fakeSource) GetRawSpacePolicy(
	_ context.Context,
	uri habitat_syntax.SpaceURI,
) (json.RawMessage, error) {
	raw, ok := f[uri]
	if !ok {
		return nil, spaces.ErrSpaceNotFound
	}
	return json.RawMessage(raw), nil
}

func (f fakeSource) IsSpaceDeleted(context.Context, habitat_syntax.SpaceURI) (bool, error) {
	return false, nil
}

// noAccess holds nothing on any space.
type noAccess struct{}

func (noAccess) Check(
	context.Context, syntax.DID, habitat_syntax.Access, habitat_syntax.SpaceURI,
) (bool, error) {
	return false, nil
}

func (noAccess) CheckWrite(context.Context, syntax.DID, habitat_syntax.SpaceURI) (bool, error) {
	return false, nil
}

func noAccessIn(*gorm.DB) relationspace.AccessChecker { return noAccess{} }

func enforcerFor(t *testing.T, source fakeSource) *spacepolicy.Enforcer {
	t.Helper()
	return enforcerWith(t, source, groupRoles{})
}

func enforcerWith(t *testing.T, source fakeSource, groups groupRoles) *spacepolicy.Enforcer {
	t.Helper()
	registry, err := policies.NewRegistry(policies.Deps{
		Members:     noMembers{},
		MemberHooks: spacepolicy.NoHooks{},
		Access:      noAccessIn,
		Managing:    managedspace.Disabled{},
		Groups:      groups,
	})
	require.NoError(t, err)
	return policies.NewEnforcer(registry, source, noAccess{}, host)
}

func TestNewEnforcerRegistersTheHostedPolicies(t *testing.T) {
	enforcer := enforcerFor(t, fakeSource{
		space: `{"$type":"com.atproto.memberspace.policy","publicRead":true}`,
	})

	read, err := enforcer.Authorize(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: alice}, Action: spacepolicy.ActionRead,
	})
	require.NoError(t, err)
	require.True(t, read.Allowed)

	manage, err := enforcer.Authorize(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: owner}, Action: spacepolicy.ActionManage,
	})
	require.NoError(t, err)
	require.True(t, manage.Allowed, "the owner is the authority")
}

// groupRoles is each member's roles, the same in every group.
type groupRoles map[syntax.DID][]atgrp.RoleID

func (g groupRoles) MemberRoles(
	_ context.Context, _, member syntax.DID,
) ([]atgrp.RoleID, error) {
	return g[member], nil
}

func TestNewEnforcerEnforcesAtgrpGrants(t *testing.T) {
	enforcer := enforcerWith(t, fakeSource{
		space: `{"$type":"org.atgrp.policy","grants":[` +
			`{"role":"member","read":true},{"role":"editor","read":true,"write":true}]}`,
	}, groupRoles{alice: {"member"}, bob: {"editor"}})

	tests := []struct {
		name   string
		actor  syntax.DID
		action spacepolicy.Action
		want   bool
	}{
		{"member reads", alice, spacepolicy.ActionRead, true},
		{"member cannot write", alice, spacepolicy.ActionWrite, false},
		{"editor writes", bob, spacepolicy.ActionWrite, true},
		{"non-member cannot read", carol, spacepolicy.ActionRead, false},
		{"member cannot manage", alice, spacepolicy.ActionManage, false},
		{"the group account manages", owner, spacepolicy.ActionManage, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			decision, err := enforcer.Authorize(t.Context(), spacepolicy.Request{
				Space: space, Actor: spacepolicy.UserActor{DID: tt.actor}, Action: tt.action,
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, decision.Allowed)
		})
	}
}

// noMembers has no members.
type noMembers struct{}

func (noMembers) GetMember(
	context.Context, habitat_syntax.SpaceURI, syntax.DID,
) (memberspace.Member, bool, error) {
	return memberspace.Member{}, false, nil
}

func (m noMembers) InTx(*gorm.DB) memberspace.Members { return m }

func (noMembers) ListMembers(
	context.Context, habitat_syntax.SpaceURI,
) ([]memberspace.Entry, error) {
	return nil, nil
}

func TestNewHostedEnforcesStoredPolicies(t *testing.T) {
	db := pear_testutil.NewPearDB(t)
	store := spaces_testutil.NewTestStore(t, spaces_testutil.WithDB(db))
	registry, enforcer, err := policies.NewHosted(
		store,
		memberspace.NewStore(db, nil),
		noAccessIn,
		managedspace.Disabled{},
		groupRoles{},
		host,
	)
	require.NoError(t, err)
	for _, typ := range []string{
		spaces.PolicyPersonalSpace, spaces.PolicyMemberSpace,
		spaces.PolicyRelationSpace, spaces.PolicyManagedSpace,
	} {
		_, ok := registry.Lookup(syntax.NSID(typ))
		require.True(t, ok, typ)
	}

	uri, err := store.CreateSpace(t.Context(), owner, "com.example.space", "",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true})
	require.NoError(t, err)
	decision, err := enforcer.Authorize(t.Context(), spacepolicy.Request{
		Space: uri, Actor: spacepolicy.UserActor{DID: alice}, Action: spacepolicy.ActionRead,
	})
	require.NoError(t, err)
	require.True(t, decision.Allowed)
}
