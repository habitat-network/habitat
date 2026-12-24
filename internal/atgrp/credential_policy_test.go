package atgrp

import (
	"errors"
	"strings"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const financier = syntax.DID("did:plc:financier")

// policyAdminScope lets a group session write role policies.
const policyAdminScope = "space:org.atgrp.members?skey=self&collection=network.habitat.credential.rolePolicy"

// financeMember is admitted to a "finance" role holding permissions.
func financeMember(t *testing.T, s *Store, permissions ...string) {
	t.Helper()
	putTestRole(t, s.spaces, "finance", atgrp_api.OrgAtgrpRole{})
	putTestPolicy(t, s.spaces, "finance", permissions...)
	admit(t, s, financier, MemberRole, "finance")
}

// putTestPolicy stores role's policy raw, as the group, past the write guard.
func putTestPolicy(t *testing.T, repo *spaces.Store, role string, permissions ...string) {
	t.Helper()
	_, _, err := repo.PutRecord(
		t.Context(), MembersSpace(testGroup), testGroup, CredentialRolePolicyCollection,
		syntax.RecordKey(role),
		spaces_testutil.MustMarshalRecord(t, habitat_api.NetworkHabitatCredentialRolePolicy{
			Permissions: append([]string{}, permissions...),
		}),
	)
	require.NoError(t, err)
}

// storedPolicy returns role's stored policy, and whether there is one.
func storedPolicy(t *testing.T, repo *spaces.Store, role string) ([]string, bool) {
	t.Helper()
	record, err := repo.GetRecord(
		t.Context(), MembersSpace(testGroup), testGroup, CredentialRolePolicyCollection,
		syntax.RecordKey(role),
	)
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return nil, false
	}
	require.NoError(t, err)
	var policy habitat_api.NetworkHabitatCredentialRolePolicy
	require.NoError(t, decodeRecord(
		record.Value, CredentialRolePolicyCollection.String(), &policy))
	return policy.Permissions, true
}

// policyWrite is a write of role's policy.
func policyWrite(
	t *testing.T, action spaces.WriteAction, role string, permissions ...string,
) spaces.Write {
	t.Helper()
	write := spaces.Write{
		Action: action, Collection: CredentialRolePolicyCollection, Rkey: syntax.RecordKey(role),
	}
	if action != spaces.WriteDelete {
		write.Value = spaces_testutil.MustMarshalRecord(
			t, habitat_api.NetworkHabitatCredentialRolePolicy{
				Permissions: append([]string{}, permissions...),
			})
	}
	return write
}

// applyPolicyWrites applies writes to the members space through the group
// write path, as actor's group session holding token.
func applyPolicyWrites(
	t *testing.T, s *Store, actor syntax.DID, token []string, writes ...spaces.Write,
) error {
	t.Helper()
	_, err := s.ApplyGroupWrites(
		t.Context(), MembersSpace(testGroup), groupactor.Member{DID: actor}, held(token), writes,
	)
	return err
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
	putTestPolicy(t, s.spaces, "payroll", "credential:adp.com")
	putTestPolicy(t, s.spaces, "engineer", "credential:github.com")
	admit(t, s, member, MemberRole, "payroll", "engineer")

	require.True(t, allowsCredential(t, s, member, "adp.com", "c1", scope.CredentialProxy))
	require.True(t, allowsCredential(t, s, member, "github.com", "c1", scope.CredentialProxy))
	require.False(t, allowsCredential(t, s, member, "openai.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyDeletedWithRole(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "finance", atgrp_api.OrgAtgrpRole{})
	putTestPolicy(t, repo, "finance", "credential:adp.com")
	ctx := t.Context()

	_, err := s.ApplyGroupWrites(
		ctx,
		MembersSpace(testGroup),
		groupactor.Member{DID: creator},
		held([]string{memberAdminScope}),
		[]spaces.Write{{Action: spaces.WriteDelete, Collection: RoleCollection, Rkey: "finance"}},
	)
	require.NoError(t, err)

	_, ok := storedPolicy(t, repo, "finance")
	require.False(t, ok)
	_, ok = storedPolicy(t, repo, AdminRole)
	require.True(t, ok)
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
}

func TestCredentialPolicyAuthorizeGroupScopes(t *testing.T) {
	s, _ := testGroupStore(t)
	ctx := t.Context()
	financeMember(t, s, "credential:adp.com?action=proxy")
	requested := []string{"credential:adp.com?action=proxy&action=token", "credential:github.com"}

	got, err := s.AuthorizeGroupScopes(ctx, testGroup, financier, requested)
	require.NoError(t, err)
	require.Equal(t, []string{"credential:adp.com?action=proxy"}, got)

	putTestPolicy(t, s.spaces, "finance", "credential:adp.com?connection=c1")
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

	live, err := s.SessionPermissions(ctx, testGroup, groupactor.Member{DID: financier}, token, "")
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
	live, err = s.SessionPermissions(ctx, testGroup, groupactor.Member{DID: financier}, token, "")
	require.NoError(t, err)
	require.False(t, live.AllowsCredential("adp.com", "c1", scope.CredentialProxy))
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

// An admin edits a role's policy with ordinary record writes, and the member
// holding the role gets exactly what the record says.
func TestCredentialPolicyRecordWritesGrant(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "finance", atgrp_api.OrgAtgrpRole{})
	admit(t, s, financier, MemberRole, "finance")
	token := []string{policyAdminScope}

	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WritePut, "finance", "credential:adp.com?action=proxy")))
	require.True(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialToken))

	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WritePut, "finance", "credential:adp.com?connection=c2")))
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))
	require.True(t, allowsCredential(t, s, financier, "adp.com", "c2", scope.CredentialProxy))

	// An empty policy is a policy: the role grants nothing.
	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WritePut, "finance")))
	got, ok := storedPolicy(t, repo, "finance")
	require.True(t, ok)
	require.Empty(t, got)

	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WriteDelete, "finance")))
	_, ok = storedPolicy(t, repo, "finance")
	require.False(t, ok)
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c2", scope.CredentialProxy))
}

// A manager who may assign helper, and holds proxy on openai.com, edits
// helper's policy as they would edit the role itself.
func TestCredentialPolicyRecordWritesAreGuarded(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "manager", atgrp_api.OrgAtgrpRole{
		Permissions: []string{policyAdminScope}, CanAssign: []string{"helper"},
	})
	putTestPolicy(t, repo, "manager", "credential:openai.com?action=proxy")
	putTestRole(t, repo, "helper", atgrp_api.OrgAtgrpRole{})
	putTestRole(t, repo, "finance", atgrp_api.OrgAtgrpRole{})
	admit(t, s, member, "manager")
	token := []string{policyAdminScope}
	missing := spaces.Write{
		Action: spaces.WriteCreate, Collection: CredentialRolePolicyCollection, Rkey: "helper",
		Value: spaces_testutil.MustMarshalRecord(t, map[string]any{
			"$type": CredentialRolePolicyCollection.String(),
		}),
	}
	tooMany := make([]string, maxPolicyPermissions+1)
	for i := range tooMany {
		tooMany[i] = "credential:openai.com?action=proxy"
	}
	tooLong := "credential:" + strings.Repeat("a", maxPolicyPermissionLen) + ".com"

	cases := []struct {
		name  string
		actor syntax.DID
		token []string
		write spaces.Write
		want  error
	}{
		{"not a credential permission", creator, token,
			policyWrite(t, spaces.WritePut, "helper", "rpc:app.example.method?aud=*"),
			ErrInvalidRecord},
		{"unknown credential action", creator, token,
			policyWrite(t, spaces.WritePut, "helper", "credential:x.com?action=write"),
			ErrInvalidRecord},
		{"not a scope", creator, token,
			policyWrite(t, spaces.WritePut, "helper", "not a scope"), ErrInvalidRecord},
		{"missing permissions", creator, token, missing, ErrInvalidRecord},
		{"too many permissions", creator, token,
			policyWrite(t, spaces.WritePut, "helper", tooMany...), ErrInvalidRecord},
		{"permission too long", creator, token,
			policyWrite(t, spaces.WritePut, "helper", tooLong), ErrInvalidRecord},
		{"role does not exist", creator, token,
			policyWrite(t, spaces.WritePut, "nobody", "credential:adp.com"), ErrInvalidRecord},
		{"invalid role ID", creator, token,
			policyWrite(t, spaces.WriteDelete, "Not-A-Role"), ErrInvalidRecord},
		{"token lacks the collection", creator, []string{memberAdminScope},
			policyWrite(t, spaces.WritePut, "helper", "credential:adp.com"), ErrWriteForbidden},
		{"cannot assign the role", member, token,
			policyWrite(t, spaces.WritePut, "finance", "credential:openai.com?action=proxy"),
			ErrWriteForbidden},
		{"cannot delete a policy of a role they cannot assign", member, token,
			policyWrite(t, spaces.WriteDelete, AdminRole), ErrWriteForbidden},
		{"adds an action the authorizer lacks", member, token,
			policyWrite(t, spaces.WritePut, "helper", "credential:openai.com?action=token"),
			ErrWriteForbidden},
		{"adds every provider", member, token,
			policyWrite(t, spaces.WritePut, "helper", "credential:*?action=proxy"),
			ErrWriteForbidden},
		{"adds another provider", member, token,
			policyWrite(t, spaces.WritePut, "helper", "credential:github.com?action=proxy"),
			ErrWriteForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, applyPolicyWrites(t, s, tc.actor, tc.token, tc.write), tc.want)
		})
	}
	_, ok := storedPolicy(t, repo, "helper")
	require.False(t, ok)
	_, ok = storedPolicy(t, repo, "nobody")
	require.False(t, ok)

	// What they hold, they may grant, narrowed or not.
	require.NoError(t, applyPolicyWrites(t, s, member, token, policyWrite(
		t, spaces.WritePut, "helper", "credential:openai.com?action=proxy&connection=c1")))

	// An entry already in the policy stays, though they don't hold it.
	putTestPolicy(t, repo, "helper", "credential:github.com")
	require.NoError(t, applyPolicyWrites(t, s, member, token, policyWrite(
		t, spaces.WritePut, "helper",
		"credential:github.com", "credential:openai.com?action=proxy")))
	got, _ := storedPolicy(t, repo, "helper")
	require.Equal(t, []string{"credential:github.com", "credential:openai.com?action=proxy"}, got)
	// And may be narrowed, which grants nothing new.
	require.NoError(t, applyPolicyWrites(t, s, member, token, policyWrite(
		t, spaces.WritePut, "helper", "credential:github.com?action=proxy&connection=c1")))

	require.NoError(t, applyPolicyWrites(t, s, member, token,
		policyWrite(t, spaces.WriteDelete, "helper")))
	_, ok = storedPolicy(t, repo, "helper")
	require.False(t, ok)

	// A policy left behind by a deleted role can still be cleaned up.
	putTestPolicy(t, repo, "ghost", "credential:*")
	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WriteDelete, "ghost")))
}

// A role and its policy are made, and removed, in one batch.
func TestCredentialPolicyWrittenWithItsRole(t *testing.T) {
	s, repo := canonicalMembers(t)
	token := []string{memberAdminScope, policyAdminScope}
	role := roleWrite(t, "finance", atgrp_api.OrgAtgrpRole{DisplayName: "Finance"})
	role.Action = spaces.WriteCreate

	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		role, policyWrite(t, spaces.WriteCreate, "finance", "credential:adp.com")))
	admit(t, s, financier, MemberRole, "finance")
	require.True(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))

	// The policy names the same record twice.
	require.ErrorIs(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WritePut, "finance", "credential:adp.com"),
		policyWrite(t, spaces.WritePut, "finance", "credential:github.com"),
	), ErrInvalidRecord)

	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		membershipWrite(t, s, financier, MemberRole),
		policyWrite(t, spaces.WriteDelete, "finance"),
		spaces.Write{Action: spaces.WriteDelete, Collection: RoleCollection, Rkey: "finance"},
	))
	_, ok := storedPolicy(t, repo, "finance")
	require.False(t, ok)
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))
}

func TestCredentialPolicyRecordLocation(t *testing.T) {
	require.NoError(t, checkRecordLocation(MembersSpace(testGroup), CredentialRolePolicyCollection))
	for _, space := range []habitat_syntax.SpaceURI{
		habitat_syntax.ConstructSpaceURI(testGroup, "com.example.space", "self"),
		habitat_syntax.ConstructSpaceURI(testGroup, habitat_syntax.AtgrpMetaSpaceType, "self"),
	} {
		require.ErrorIs(
			t, checkRecordLocation(space, CredentialRolePolicyCollection), ErrWriteForbidden, space)
	}
}

// Making a role a default hands its credential policy to every invitee, so
// the authorizer must hold all of it, as the policy stands after the batch.
func TestCredentialPolicyDefaultRoleNeedsHeldPolicy(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "manager", atgrp_api.OrgAtgrpRole{
		Permissions: []string{memberAdminScope, policyAdminScope},
		CanAssign:   []string{"helper", "fresh"},
	})
	putTestPolicy(t, repo, "manager", "credential:openai.com?action=proxy")
	putTestRole(t, repo, "helper", atgrp_api.OrgAtgrpRole{})
	putTestPolicy(t, repo, "helper", "credential:github.com")
	admit(t, s, member, "manager")
	token := []string{memberAdminScope, policyAdminScope}
	makeDefault := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{Default: true})

	require.ErrorIs(t, applyPolicyWrites(t, s, member, token, makeDefault), ErrWriteForbidden)
	role, err := s.getRole(t.Context(), testGroup, "helper")
	require.NoError(t, err)
	require.False(t, role.Default)

	// The admin holds credential:* and may.
	require.NoError(t, applyPolicyWrites(t, s, creator, token, makeDefault))
	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{})))

	// In one batch, the policy is judged as the batch leaves it. Deleting it
	// first leaves nothing to delegate; replacing it with an entry the
	// member holds keeps only that. A put the member may keep (the entry is
	// already there) is still not theirs to hand to invitees.
	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		policyWrite(t, spaces.WriteDelete, "helper")))
	putTestPolicy(t, repo, "helper", "credential:github.com")
	require.ErrorIs(t, applyPolicyWrites(t, s, member, token,
		policyWrite(t, spaces.WritePut, "helper", "credential:github.com"), makeDefault,
	), ErrWriteForbidden)
	require.NoError(t, applyPolicyWrites(t, s, member, token,
		policyWrite(t, spaces.WritePut, "helper", "credential:openai.com?action=proxy"),
		makeDefault,
	))
	require.NoError(t, applyPolicyWrites(t, s, creator, token,
		roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{})))
	require.NoError(t, applyPolicyWrites(t, s, member, token,
		policyWrite(t, spaces.WriteDelete, "helper"), makeDefault))

	// A new default role, with a policy in the same batch.
	fresh := roleWrite(t, "fresh", atgrp_api.OrgAtgrpRole{Default: true})
	fresh.Action = spaces.WriteCreate
	require.ErrorIs(t, applyPolicyWrites(t, s, member, token,
		fresh, policyWrite(t, spaces.WriteCreate, "fresh", "credential:github.com"),
	), ErrWriteForbidden)
	require.NoError(t, applyPolicyWrites(t, s, member, token,
		fresh, policyWrite(t, spaces.WriteCreate, "fresh", "credential:openai.com?action=proxy"),
	))
}

// A policy left at a role ID with no role, as a group-authored write could
// leave one, does not come back to life when a role is made under that ID.
func TestCredentialPolicyOrphanClearedWhenRoleCreated(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestPolicy(t, repo, "finance", "credential:*")
	role := roleWrite(t, "finance", atgrp_api.OrgAtgrpRole{DisplayName: "Finance"})
	role.Action = spaces.WriteCreate

	require.NoError(t, applyPolicyWrites(t, s, creator, []string{memberAdminScope}, role))
	_, ok := storedPolicy(t, repo, "finance")
	require.False(t, ok)
	admit(t, s, financier, MemberRole, "finance")
	require.False(t, allowsCredential(t, s, financier, "adp.com", "c1", scope.CredentialProxy))

	// Nor does an orphan stop a member making a new default role there,
	// since it will not be delegated.
	putTestRole(t, repo, "manager", atgrp_api.OrgAtgrpRole{
		Permissions: []string{memberAdminScope}, CanAssign: []string{"helper"},
	})
	admit(t, s, member, "manager")
	putTestPolicy(t, repo, "helper", "credential:*")
	helper := roleWrite(t, "helper", atgrp_api.OrgAtgrpRole{Default: true})
	helper.Action = spaces.WriteCreate
	require.NoError(t, applyPolicyWrites(t, s, member, []string{memberAdminScope}, helper))
	_, ok = storedPolicy(t, repo, "helper")
	require.False(t, ok)
}

// Adding to the policy of a role that is already a default, the implicit
// member role included, needs what is added to be held, as any policy edit.
func TestCredentialPolicyDefaultRolePolicyEditNeedsHeld(t *testing.T) {
	s, repo := canonicalMembers(t)
	putTestRole(t, repo, "manager", atgrp_api.OrgAtgrpRole{
		Permissions: []string{policyAdminScope}, CanAssign: []string{"helper", MemberRole},
	})
	putTestPolicy(t, repo, "manager", "credential:openai.com?action=proxy")
	putTestRole(t, repo, "helper", atgrp_api.OrgAtgrpRole{Default: true})
	admit(t, s, member, "manager")
	token := []string{policyAdminScope}

	for _, role := range []string{"helper", MemberRole} {
		t.Run(role, func(t *testing.T) {
			require.ErrorIs(t, applyPolicyWrites(t, s, member, token,
				policyWrite(t, spaces.WritePut, role, "credential:github.com"),
			), ErrWriteForbidden)
			_, ok := storedPolicy(t, repo, role)
			require.False(t, ok)
		})
	}
}
