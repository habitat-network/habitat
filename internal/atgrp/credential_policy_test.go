package atgrp

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const financier = syntax.DID("did:plc:financier")

// financeMember is admitted to a "finance" role holding permissions.
func financeMember(t *testing.T, s *Store, permissions ...string) {
	t.Helper()
	putTestRole(t, s.spaces, "finance", atgrp_api.OrgAtgrpRole{})
	require.NoError(t, s.PutCredentialRolePolicy(t.Context(), testGroup, "finance", permissions))
	admit(t, s, financier, MemberRole, "finance")
}

func allowsCredential(
	t *testing.T, s *Store, actor syntax.DID, provider, connection string,
	action scope.CredentialAction,
) bool {
	t.Helper()
	allowed, err := s.AllowsCredential(t.Context(), testGroup, actor, provider, connection, action)
	require.NoError(t, err)
	return allowed
}

func TestCredentialPolicyNewGroupAdminHoldsEverything(t *testing.T) {
	s, _ := testGroupStore(t)
	for _, action := range []scope.CredentialAction{
		scope.CredentialProxy, scope.CredentialToken, scope.CredentialVerify, scope.CredentialManage,
	} {
		require.True(t, allowsCredential(t, s, creator, "github.com", "c1", action), action)
	}
	admit(t, s, member, MemberRole)
	require.False(t, allowsCredential(t, s, member, "github.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyGrantsToRoleHolders(t *testing.T) {
	s, _ := testGroupStore(t)
	financeMember(t, s, "credential:adp.com?action=proxy")

	require.True(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialToken))
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialManage))
	require.False(t, allowsCredential(t, s, financier, "github.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyNarrowsToNamedConnections(t *testing.T) {
	s, _ := testGroupStore(t)
	financeMember(t, s, "credential:adp.com?connection=c1")

	require.True(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c2", scope.CredentialProxy))
}

func TestCredentialPolicyUnionsRoles(t *testing.T) {
	s, _ := testGroupStore(t)
	putTestRole(t, s.spaces, "payroll", atgrp_api.OrgAtgrpRole{})
	putTestRole(t, s.spaces, "engineer", atgrp_api.OrgAtgrpRole{})
	ctx := t.Context()
	require.NoError(
		t,
		s.PutCredentialRolePolicy(ctx, testGroup, "payroll", []string{"credential:adp.com"}),
	)
	require.NoError(
		t,
		s.PutCredentialRolePolicy(ctx, testGroup, "engineer", []string{"credential:github.com"}),
	)
	admit(t, s, member, MemberRole, "payroll", "engineer")

	require.True(t, allowsCredential(t, s, member, "adp.com", "c1", scope.CredentialProxy))
	require.True(t, allowsCredential(t, s, member, "github.com", "c1", scope.CredentialProxy))
	require.False(t, allowsCredential(t, s, member, "openai.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyRejectsOtherScopes(t *testing.T) {
	s, _ := testGroupStore(t)
	putTestRole(t, s.spaces, "finance", atgrp_api.OrgAtgrpRole{})
	ctx := t.Context()

	for _, raw := range []string{
		"rpc:app.example.method?aud=*", "credential:x.com?action=write", "not a scope",
	} {
		err := s.PutCredentialRolePolicy(ctx, testGroup, "finance", []string{raw})
		require.ErrorIs(t, err, ErrNotCredentialPermission, raw)
	}
	err := s.PutCredentialRolePolicy(ctx, testGroup, "nobody", []string{"credential:x.com"})
	require.ErrorIs(t, err, ErrRoleNotFound)
	policies, err := s.ListCredentialRolePolicies(ctx, testGroup)
	require.NoError(t, err)
	require.NotContains(t, policies, "finance")
	require.NotContains(t, policies, "nobody")
}

func TestCredentialPolicyDeletedWithRole(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "finance", atgrp_api.OrgAtgrpRole{})
	ctx := t.Context()
	require.NoError(
		t,
		s.PutCredentialRolePolicy(ctx, testGroup, "finance", []string{"credential:adp.com"}),
	)
	policies, err := s.ListCredentialRolePolicies(ctx, testGroup)
	require.NoError(t, err)
	require.Contains(t, policies, "finance")

	_, err = s.ApplyGroupWrites(
		ctx,
		MembersSpace(testGroup),
		creator,
		held([]string{memberAdminScope}),
		[]spaces.Write{{Action: spaces.WriteDelete, Collection: RoleCollection, Rkey: "finance"}},
	)
	require.NoError(t, err)

	policies, err = s.ListCredentialRolePolicies(ctx, testGroup)
	require.NoError(t, err)
	require.NotContains(t, policies, "finance")
	require.Contains(t, policies, AdminRole)
}

func TestCredentialPolicyOrphanGrantsNothing(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	// A policy for a role that was never created, or was deleted by a write
	// that did not clean up after it.
	_, _, err := repo.PutRecord(
		ctx, MembersSpace(testGroup), testGroup, CredentialRolePolicyCollection, "ghost",
		spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatCredentialRolePolicy{
			Permissions: []string{"credential:*"},
		}),
	)
	require.NoError(t, err)
	_, _, err = repo.PutRecord(
		ctx, MembersSpace(testGroup), testGroup, MembershipCollection, syntax.RecordKey(member),
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpMembership{
			CreatedAt: "2026-12-17T00:00:00Z", Roles: []string{"ghost"},
		}),
	)
	require.NoError(t, err)

	require.False(t, allowsCredential(t, s, member, "adp.com", "c1", scope.CredentialProxy))
	policies, err := s.ListCredentialRolePolicies(ctx, testGroup)
	require.NoError(t, err)
	require.NotContains(t, policies, "ghost")
	require.Contains(t, policies, AdminRole)
}

func TestCredentialPolicyAuthorizeGroupScopes(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	financeMember(t, s, "credential:adp.com?action=proxy")
	requested := []string{"credential:adp.com?action=proxy&action=token", "credential:github.com"}

	got, err := s.AuthorizeGroupScopes(ctx, testGroup, financier, requested)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:adp.com?action=proxy"}, got)

	require.NoError(t, s.PutCredentialRolePolicy(ctx, testGroup, "finance",
		[]string{"credential:adp.com?connection=c1"}))
	got, err = s.AuthorizeGroupScopes(ctx, testGroup, financier, requested)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:adp.com?action=proxy&connection=c1"}, got)

	got, err = s.AuthorizeGroupScopes(ctx, testGroup, creator,
		[]string{"credential:adp.com?action=manage"})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestCredentialPolicySessionPermissions(t *testing.T) {
	s, repo := testGroupStore(t)
	ctx := t.Context()
	financeMember(t, s, "credential:adp.com")
	token, err := scope.ParseSet([]string{"credential:adp.com"}, testGroup)
	require.NoError(t, err)

	live, err := s.SessionPermissions(ctx, testGroup, financier, token, "")
	require.NoError(t, err)
	require.True(t, live.AllowsCredential("adp.com", "c1", scope.CredentialProxy))

	// The authorizer loses the role after the token was issued.
	_, _, err = repo.PutRecord(
		ctx, MembersSpace(testGroup), testGroup, MembershipCollection, syntax.RecordKey(financier),
		spaces_testutil.MustMarshalRecord(t, atgrp_api.OrgAtgrpMembership{
			CreatedAt: "2026-12-17T00:00:00Z", Roles: []string{MemberRole},
		}),
	)
	require.NoError(t, err)
	live, err = s.SessionPermissions(ctx, testGroup, financier, token, "")
	require.NoError(t, err)
	require.False(t, live.AllowsCredential("adp.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyRolePolicyWritesAreRefused(t *testing.T) {
	s, _ := canonicalMembers(t)
	write := spaces.Write{
		Action: spaces.WriteCreate, Collection: CredentialRolePolicyCollection, Rkey: "admin",
		Value: spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatCredentialRolePolicy{
			Permissions: []string{"credential:*"},
		}),
	}
	err := runGroupWrites(
		t,
		s,
		creator,
		[]string{"space:*?collection=*&manage=create&manage=update&manage=delete"},
		write,
	)
	require.ErrorIs(t, err, ErrWriteForbidden)
}

func TestCredentialPolicyOfferedToSessions(t *testing.T) {
	require.True(t, offeredToSessions(scope.Credential{
		Provider: "adp.com", Action: scope.CredentialProxy, Connection: scope.Any,
	}))
	require.False(t, offeredToSessions(scope.Credential{
		Provider: "adp.com", Action: scope.CredentialManage, Connection: scope.Any,
	}))
}

// Credentials come only from a role's policy record, never the role's own
// permissions or a space policy's.
func TestCredentialPolicyRoleRecordsCannotHoldCredentials(t *testing.T) {
	s, repo := canonicalMembers(t)
	ctx := t.Context()
	token := []string{memberAdminScope}

	// Writing one is refused, even by an admin who holds everything.
	write := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{
		Permissions: []string{"credential:openai.com"},
	})
	write.Action = spaces.WriteCreate
	require.ErrorIs(t, runGroupWrites(t, s, creator, token, write), ErrInvalidRecord)

	// One already in a record, inserted raw, grants nothing.
	putTestRole(t, repo, "legacy", atgrp_api.OrgAtgrpRole{
		Permissions: []string{"credential:openai.com"},
	})
	admit(t, s, member, MemberRole, "legacy")
	require.False(t, allowsCredential(t, s, member, "openai.com", "c1", scope.CredentialProxy))

	// A space policy cannot name one either.
	space := habitat_syntax.ConstructSpaceURI(testGroup, "com.example.space", "self")
	actor, err := s.LoadAccess(ctx, testGroup, creator)
	require.NoError(t, err)
	policy := spaces.Policy{Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{
		{Role: MemberRole, Permissions: []string{"credential:openai.com"}},
	}}
	err = s.ValidatePolicyChange(ctx, space, actor, spaces.Policy{Type: spaces.PolicyAtgrp}, policy)
	require.ErrorIs(t, err, ErrInvalidRecord)
}
