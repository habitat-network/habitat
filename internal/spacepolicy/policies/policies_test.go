package policies_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	host  = syntax.DID("did:web:pear.example")
	owner = syntax.DID("did:plc:owner")
	alice = syntax.DID("did:plc:alice")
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

// noRoles holds no relationships.
type noRoles struct{}

func (noRoles) CheckUserHasSpaceRole(
	_ context.Context, _ syntax.DID, _ habitat_syntax.SpaceURI, _ habitat_syntax.SpaceRole,
) (bool, error) {
	return false, nil
}

func enforcerFor(t *testing.T, source fakeSource) *spacepolicy.Enforcer {
	t.Helper()
	registry, err := policies.NewRegistry(policies.Deps{
		Members:     noMembers{},
		MemberHooks: spacepolicy.NoHooks{},
		Roles:       noRoles{},
		Managing:    managedspace.Disabled{},
	})
	require.NoError(t, err)
	return policies.NewEnforcer(registry, source, noRoles{}, host)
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

func TestNewEnforcerRefusesAtgrpUntilItIsRegistered(t *testing.T) {
	enforcer := enforcerFor(t, fakeSource{space: `{"$type":"org.atgrp.policy"}`})

	_, err := enforcer.Authorize(t.Context(), spacepolicy.Request{
		Space: space, Actor: spacepolicy.UserActor{DID: alice}, Action: spacepolicy.ActionRead,
	})
	require.ErrorIs(t, err, spacepolicy.ErrUnsupportedPolicy)
}

// noMembers has no members.
type noMembers struct{}

func (noMembers) GetMember(
	context.Context, habitat_syntax.SpaceURI, syntax.DID,
) (memberspace.Member, bool, error) {
	return memberspace.Member{}, false, nil
}
