package bridge_test

import (
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func memberPolicy() spaces.Policy { return spaces.Policy{Type: spaces.PolicyMemberSpace} }

func atgrpPolicy() spaces.Policy {
	return spaces.Policy{
		Type:   spaces.PolicyAtgrp,
		Grants: []spaces.AtgrpGrant{{Role: atgrp.MemberRole, Read: true}},
	}
}

func info(name string) bridge.SpaceInfo {
	return bridge.SpaceInfo{Name: name, URL: "https://fake.test/" + name}
}

func createSpace(
	t *testing.T, k *bridge.Kit, key string, policy spaces.Policy,
) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := k.Spaces().Create(t.Context(), bridgetest.ChannelType, key, policy, info(key))
	require.NoError(t, err)
	return uri
}

func ledger(t *testing.T, env *bridgetest.Env, conn bridge.ConnectionID) []bridge.Space {
	t.Helper()
	var rows []bridge.Space
	require.NoError(t, env.DB.Where("connection = ?", conn).Order("key").Find(&rows).Error)
	return rows
}

func spaceExists(t *testing.T, env *bridgetest.Env, uri habitat_syntax.SpaceURI) bool {
	t.Helper()
	ok, err := env.Spaces.CheckSpaceExists(t.Context(), uri)
	require.NoError(t, err)
	return ok
}

func storedPolicy(t *testing.T, env *bridgetest.Env, uri habitat_syntax.SpaceURI) spaces.Policy {
	t.Helper()
	p, err := env.Spaces.GetSpacePolicy(t.Context(), uri)
	require.NoError(t, err)
	return p
}

func TestSpaceKeyStableAndNamespaced(t *testing.T) {
	a, b := bridge.NewConnectionID(), bridge.NewConnectionID()
	key := bridge.SpaceKey(a, "C024BE91L")
	require.Equal(t, key, bridge.SpaceKey(a, "C024BE91L"))
	require.NotEqual(t, key, bridge.SpaceKey(b, "C024BE91L"))
	require.NotEqual(t, key, bridge.SpaceKey(a, "C024BE91M"))
	require.Regexp(t, `^[a-z2-7]{52}$`, string(key))
	parsed, err := habitat_syntax.ParseSkey(string(key))
	require.NoError(t, err)
	require.Equal(t, key, parsed)
}

func TestCreateSpaceUnderGroup(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())

	require.Equal(t, env.Group, uri.SpaceAuthority())
	require.Equal(t, bridgetest.ChannelType, uri.SpaceType())
	require.Equal(t, bridge.SpaceKey(env.Conn.ID, "general"), uri.SpaceKey())
	require.Equal(t, spaces.PolicyMemberSpace, storedPolicy(t, env, uri).Type)

	record, err := env.Spaces.GetRecord(
		t.Context(), uri, env.Group, "network.habitat.bridge.scope", "self")
	require.NoError(t, err)
	require.Equal(t, "general", record.Value["name"])
	require.Equal(t, bridgetest.SourceName, record.Value["source"])
	require.Equal(t, "https://fake.test/general", record.Value["url"])

	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
	require.Equal(t, uri, rows[0].Space)
	require.Equal(t, spaces.PolicyMemberSpace, rows[0].PolicyKind)
	require.Equal(t, "general", rows[0].Name)

	// The space is not suspended and not active-gated: the group reads it, and
	// nobody else does until a member list grants it.
	require.True(t, env.CanRead(env.Group, uri))
	require.False(t, env.CanRead(env.Ana.DID, uri))
}

func TestCreateRejectsUndeclaredType(t *testing.T) {
	env := bridgetest.NewEnv(t)
	for name, tc := range map[string]struct {
		declared []syntax.NSID
		typ      syntax.NSID
	}{
		"undeclared": {
			declared: []syntax.NSID{bridgetest.ChannelType},
			typ:      "network.habitat.bridge.other.channel",
		},
		"declared but not a bridge type": {
			declared: []syntax.NSID{bridgetest.ChannelType, "com.example.space"},
			typ:      "com.example.space",
		},
	} {
		env.SpaceTypes = tc.declared
		_, err := env.Kit().
			Spaces().
			Create(t.Context(), tc.typ, "general", memberPolicy(), info("g"))
		require.ErrorIs(t, err, bridge.ErrSpaceTypeNotDeclared, name)
	}
	require.Empty(t, ledger(t, env, env.Conn.ID))
}

func TestCreateRejectsWriteGrants(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	for name, policy := range map[string]spaces.Policy{
		"public write": {Type: spaces.PolicyMemberSpace, PublicWrite: true},
		"role write": {Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{
			{Role: atgrp.MemberRole, Read: true, Write: true},
		}},
	} {
		_, err := k.Spaces().
			Create(t.Context(), bridgetest.ChannelType, "general", policy, info("g"))
		require.ErrorIs(t, err, bridge.ErrWriteGrant, name)
	}
	require.Empty(t, ledger(t, env, env.Conn.ID))
}

func TestCreateIsIdempotent(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	first := createSpace(t, k, "general", memberPolicy())
	again, err := k.Spaces().Create(t.Context(), bridgetest.ChannelType, "general",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublishPolicy: true}, info("renamed"))
	require.NoError(t, err)
	require.Equal(t, first, again)

	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, "renamed", rows[0].Name)
	require.True(t, storedPolicy(t, env, first).PublishPolicy, "the new policy is applied")
	record, err := env.Spaces.GetRecord(
		t.Context(), first, env.Group, "network.habitat.bridge.scope", "self")
	require.NoError(t, err)
	require.Equal(t, "renamed", record.Value["name"])
}

func TestCreateRejectsKeyOfAnotherType(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	createSpace(t, k, "general", memberPolicy())
	_, err := k.Spaces().Create(
		t.Context(), bridgetest.FolderType, "general", memberPolicy(), info("g"))
	require.ErrorIs(t, err, bridge.ErrSpaceKeyTypeMismatch)
	require.Len(t, ledger(t, env, env.Conn.ID), 1)
}

func TestCreateResumesHalfCreated(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := habitat_syntax.ConstructSpaceURI(
		env.Group, bridgetest.ChannelType, bridge.SpaceKey(env.Conn.ID, "general"))
	require.NoError(t, env.DB.Create(&bridge.Space{
		Connection: env.Conn.ID, Key: "general", Space: uri,
		PolicyKind: spaces.PolicyMemberSpace, State: bridge.SpaceStateCreating,
	}).Error)
	require.False(t, env.CanRead(env.Group, uri), "no space yet")

	got := createSpace(t, env.Kit(), "general", memberPolicy())
	require.Equal(t, uri, got)
	require.True(t, spaceExists(t, env, uri))
	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
}

func TestCreateAdoptsSpaceWithoutLedgerRow(t *testing.T) {
	env := bridgetest.NewEnv(t)
	// The space exists, as if its ledger row had been lost.
	uri, err := env.Deps.Lifecycle.Create(t.Context(), env.Group, bridgetest.ChannelType,
		bridge.SpaceKey(env.Conn.ID, "general"), memberPolicy())
	require.NoError(t, err)

	got := createSpace(t, env.Kit(), "general", memberPolicy())
	require.Equal(t, uri, got)
	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
	_, err = env.Spaces.GetRecord(
		t.Context(), uri, env.Group, "network.habitat.bridge.scope", "self")
	require.NoError(t, err)
}

func TestCreateAtgrpIsUnlisted(t *testing.T) {
	env := bridgetest.NewEnv(t)
	uri := createSpace(t, env.Kit(), "general", atgrpPolicy())

	p := storedPolicy(t, env, uri)
	require.Equal(t, spaces.PolicyAtgrp, p.Type)
	require.True(t, p.Unlisted)
	collection := habitat_syntax.AtgrpSpaceCollection
	index, err := env.Spaces.ListRecords(
		t.Context(), atgrp.MembersSpace(env.Group), env.Group, &collection)
	require.NoError(t, err)
	for _, entry := range index {
		require.NotEqual(t, uri.AtSpace().String(), entry.Value["space"])
	}

	// Members read through the role grant; Dee, who is not a member, does not.
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.False(t, env.CanWrite(env.Ana.DID, uri))
	require.False(t, env.CanRead(env.Dee.DID, uri))
}

func TestGetAndList(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	general := createSpace(t, k, "general", memberPolicy())
	random := createSpace(t, k, "random", atgrpPolicy())
	createSpace(t, env.KitFor(env.NewConnection(), env.Fence), "other", memberPolicy())

	got, ok, err := k.Spaces().Get(t.Context(), "general")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, general, got)
	_, ok, err = k.Spaces().Get(t.Context(), "other")
	require.NoError(t, err)
	require.False(t, ok, "another connection's key")

	list, err := k.Spaces().List(t.Context())
	require.NoError(t, err)
	require.Len(t, list, 2)
	require.Equal(t, general, list[0].Space)
	require.Equal(t, random, list[1].Space)
}

func TestSetPolicyNotOwned(t *testing.T) {
	env := bridgetest.NewEnv(t)
	other := createSpace(t, env.KitFor(env.NewConnection(), env.Fence), "general", memberPolicy())
	k := env.Kit()
	require.ErrorIs(t, k.Spaces().SetPolicy(t.Context(), other, memberPolicy()), bridge.ErrNotOwned)
	require.ErrorIs(t, k.Spaces().Delete(t.Context(), other), bridge.ErrNotOwned)
	require.True(t, spaceExists(t, env, other))

	// Nor a group space no connection made.
	members := atgrp.MembersSpace(env.Group)
	require.ErrorIs(
		t,
		k.Spaces().SetPolicy(t.Context(), members, atgrpPolicy()),
		bridge.ErrNotOwned,
	)
}

func TestSetPolicyKindChangeAcrossAtgrp(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	members := createSpace(t, k, "general", memberPolicy())
	org := createSpace(t, k, "random", atgrpPolicy())

	require.ErrorIs(t, k.Spaces().SetPolicy(t.Context(), members, atgrpPolicy()),
		bridge.ErrPolicyKindChange)
	require.Equal(t, spaces.PolicyMemberSpace, storedPolicy(t, env, members).Type)
	require.ErrorIs(t, k.Spaces().SetPolicy(t.Context(), org, memberPolicy()),
		bridge.ErrPolicyKindChange)
	require.Equal(t, spaces.PolicyAtgrp, storedPolicy(t, env, org).Type)
	_, err := k.Spaces().
		Create(t.Context(), bridgetest.ChannelType, "general", atgrpPolicy(), info("g"))
	require.ErrorIs(t, err, bridge.ErrPolicyKindChange, "Create re-applying a policy too")
}

func TestSetPolicyWithinAtgrp(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", atgrpPolicy())
	require.True(t, env.CanRead(env.Ana.DID, uri))

	require.NoError(t, k.Spaces().SetPolicy(t.Context(), uri, spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: atgrp.AdminRole, Read: true}},
	}))
	require.False(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, storedPolicy(t, env, uri).Unlisted, "still unlisted")
}

func TestSetPolicyKindChangeRevokesGrants(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	// A member list grant, as the kit's member part makes them.
	require.NoError(t, env.MemberManager.PutMembers(t.Context(), uri, []memberspace.Entry{
		{DID: env.Ana.DID, Member: memberspace.Member{Read: true}},
	}))
	require.NoError(t, env.DB.Create(&bridge.Grant{
		Connection: env.Conn.ID,
		Target:     string(uri),
		Member:     env.Ana.DID,
		Kind:       bridge.GrantKindMember,
	}).Error)
	require.True(t, env.CanRead(env.Ana.DID, uri))

	require.NoError(t, k.Spaces().SetPolicy(t.Context(), uri,
		spaces.Policy{Type: spaces.PolicyRelationSpace}))
	require.False(t, env.CanRead(env.Ana.DID, uri), "the old kind's grants are gone")
	var grants int64
	require.NoError(t, env.DB.Model(&bridge.Grant{}).Count(&grants).Error)
	require.Zero(t, grants)
	require.Equal(t, spaces.PolicyRelationSpace, ledger(t, env, env.Conn.ID)[0].PolicyKind)

	require.NoError(t, k.Spaces().SetPolicy(t.Context(), uri, memberPolicy()))
	require.False(t, env.CanRead(env.Ana.DID, uri), "moving back grants nothing")
}

func TestDeleteRemovesLedger(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	for _, policy := range []spaces.Policy{memberPolicy(), atgrpPolicy()} {
		uri := createSpace(t, k, "general", policy)
		require.NoError(t, env.DB.Create(&bridge.Grant{
			Connection: env.Conn.ID, Target: string(uri), Member: env.Ana.DID,
			Kind: bridge.GrantKindMember,
		}).Error)
		require.NoError(t, env.DB.Create(&bridge.Item{
			Connection: env.Conn.ID, ExternalID: "m1", Collection: "network.habitat.bridge.message",
			Space: uri, Rkey: "m1",
		}).Error)

		require.NoError(t, k.Spaces().Delete(t.Context(), uri))
		require.False(t, spaceExists(t, env, uri))
		require.Empty(t, ledger(t, env, env.Conn.ID))
		for _, model := range []any{&bridge.Grant{}, &bridge.Item{}} {
			var n int64
			require.NoError(t, env.DB.Model(model).Count(&n).Error)
			require.Zero(t, n, "%T rows", model)
		}
		require.ErrorIs(t, k.Spaces().Delete(t.Context(), uri), bridge.ErrNotOwned,
			"a deleted space is no longer owned")
	}
}

func TestCredentialsRoundTrip(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	type token struct {
		Access  string
		Refresh string
	}
	var got token
	require.ErrorIs(t, k.Credentials().Get(t.Context(), &got), bridge.ErrNoCredentials)

	want := token{Access: "xoxb-secret-access", Refresh: "xoxe-secret-refresh"}
	require.NoError(t, k.Credentials().Set(t.Context(), want))
	require.NoError(t, k.Credentials().Get(t.Context(), &got))
	require.Equal(t, want, got)

	conn, err := env.Store.GetConnection(t.Context(), env.Conn.ID)
	require.NoError(t, err)
	require.NotEmpty(t, conn.CredentialsEnc)
	require.NotContains(t, string(conn.CredentialsEnc), "secret")
}

func TestConfig(t *testing.T) {
	env := bridgetest.NewEnv(t)
	settings := env.Kit().Config()
	require.Equal(t, bridge.AccessModeMirror, settings.AccessMode)
	require.False(t, settings.MirrorPublic)
}

func TestFencedWriteChangesNothing(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	before := env.Snapshot()

	env.CloseFence()
	ctx := t.Context()
	_, err := k.Spaces().Create(ctx, bridgetest.ChannelType, "random", memberPolicy(), info("r"))
	require.ErrorIs(t, err, bridge.ErrFenced)
	_, err = k.Spaces().Create(ctx, bridgetest.ChannelType, "general", memberPolicy(), info("g"))
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.ErrorIs(t, k.Spaces().SetPolicy(ctx, uri,
		spaces.Policy{Type: spaces.PolicyRelationSpace}), bridge.ErrFenced)
	require.ErrorIs(t, k.Spaces().Delete(ctx, uri), bridge.ErrFenced)
	require.ErrorIs(t, k.Credentials().Set(ctx, "token"), bridge.ErrFenced)

	require.Equal(t, before, env.Snapshot())
}

// setState sets the ledger state of the connection's row for key, as a crash
// partway through a kit call would leave it.
func setState(t *testing.T, env *bridgetest.Env, key, state string) {
	t.Helper()
	require.NoError(t, env.DB.Model(&bridge.Space{}).
		Where("connection = ? AND key = ?", env.Conn.ID, key).Update("state", state).Error)
}

func TestCreateFinishesDeletion(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	uri := createSpace(t, k, "general", memberPolicy())
	old := spaces_testutil.MustMarshalRecord(t, map[string]any{
		"$type": "network.habitat.bridge.message", "text": "old",
	})
	_, _, err := env.Spaces.PutRecord(
		ctx,
		uri,
		env.Group,
		"network.habitat.bridge.message",
		"m1",
		old,
	)
	require.NoError(t, err)
	require.NoError(t, env.DB.Create(&bridge.Grant{
		Connection: env.Conn.ID, Target: string(uri), Member: env.Ana.DID,
		Kind: bridge.GrantKindMember,
	}).Error)
	require.NoError(t, env.DB.Create(&bridge.Item{
		Connection: env.Conn.ID, ExternalID: "m1", Collection: "network.habitat.bridge.message",
		Space: uri, Rkey: "m1",
	}).Error)
	setState(t, env, "general", bridge.SpaceStateDeleting)

	got := createSpace(t, k, "general", memberPolicy())
	require.Equal(t, uri, got)
	require.True(t, spaceExists(t, env, uri))
	require.True(t, env.CanRead(env.Group, uri))
	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
	for _, model := range []any{&bridge.Grant{}, &bridge.Item{}} {
		var n int64
		require.NoError(t, env.DB.Model(model).Count(&n).Error)
		require.Zero(t, n, "%T rows", model)
	}
	_, err = env.Spaces.GetRecord(ctx, uri, env.Group, "network.habitat.bridge.message", "m1")
	require.ErrorIs(t, err, spaces.ErrRecordNotFound, "the old records are gone")
	_, err = env.Spaces.GetRecord(ctx, uri, env.Group, bridge.ScopeCollection, "self")
	require.NoError(t, err, "the new space is described")
}

func TestCreateFinishesCreatingRowWhoseSpaceExists(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", atgrpPolicy())
	setState(t, env, "general", bridge.SpaceStateCreating)
	require.False(t, env.CanRead(env.Ana.DID, uri), "gated while creating")

	got := createSpace(t, k, "general", atgrpPolicy())
	require.Equal(t, uri, got)
	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
	require.True(t, env.CanRead(env.Ana.DID, uri))
}

func TestCreateRecreatesMissingSpaceOfActiveRow(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	// The space goes, but its row stays active.
	require.NoError(t, env.Deps.Lifecycle.Delete(t.Context(), uri))
	require.False(t, spaceExists(t, env, uri))

	got := createSpace(t, k, "general", memberPolicy())
	require.Equal(t, uri, got)
	require.True(t, spaceExists(t, env, uri))
	require.True(t, env.CanRead(env.Group, uri))
	rows := ledger(t, env, env.Conn.ID)
	require.Len(t, rows, 1)
	require.Equal(t, bridge.SpaceStateActive, rows[0].State)
}

func TestCreateAgainWritesNothing(t *testing.T) {
	for name, policy := range map[string]spaces.Policy{
		"memberspace": memberPolicy(),
		"atgrp":       atgrpPolicy(),
	} {
		t.Run(name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			k := env.Kit()
			ctx := t.Context()
			uri := createSpace(t, k, "general", policy)
			// The group's repo heads in the space and in the members space,
			// which holds the group's space index.
			revs := func() []string {
				var out []string
				for _, space := range []habitat_syntax.SpaceURI{uri, atgrp.MembersSpace(env.Group)} {
					rev, _, found, err := env.Spaces.RepoHead(ctx, space, env.Group)
					require.NoError(t, err)
					require.True(t, found)
					out = append(out, rev)
				}
				return out
			}
			before := revs()
			createSpace(t, k, "general", policy)
			require.Equal(t, before, revs())

			// The probe sees a real change: a rename rewrites the description.
			_, err := k.Spaces().
				Create(ctx, bridgetest.ChannelType, "general", policy, info("renamed"))
			require.NoError(t, err)
			require.NotEqual(t, before, revs())
		})
	}
}
