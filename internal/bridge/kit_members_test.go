package bridge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

func grantRows(t *testing.T, env *bridgetest.Env) []bridge.Grant {
	t.Helper()
	var rows []bridge.Grant
	require.NoError(t, env.DB.Order("target, member").Find(&rows).Error)
	return rows
}

func TestMembersPutGrantsReadOnly(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.False(t, env.CanRead(env.Ana.DID, uri))

	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, env.CanRead(env.Bo.DID, uri))
	require.False(t, env.CanWrite(env.Ana.DID, uri))
	require.False(t, env.CanRead(env.Cy.DID, uri))
	rows := grantRows(t, env)
	for i := range rows {
		require.NotEmpty(t, rows[i].Membership, "a grant records the membership it was made under")
		rows[i].Membership = ""
	}
	require.Equal(t, []bridge.Grant{
		{
			Connection: env.Conn.ID,
			Target:     string(uri),
			Member:     env.Ana.DID,
			Kind:       bridge.GrantKindMember,
		},
		{
			Connection: env.Conn.ID,
			Target:     string(uri),
			Member:     env.Bo.DID,
			Kind:       bridge.GrantKindMember,
		},
	}, rows)

	got, err := k.Members(uri).List(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, []syntax.DID{env.Ana.DID, env.Bo.DID}, got)
}

func TestMembersPutIsIdempotent(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	ana := resolve(t, k, env.Ana)
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{ana}))
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{ana}))
	require.Len(t, grantRows(t, env), 1)
	require.True(t, env.CanRead(env.Ana.DID, uri))
}

func TestMembersRemove(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	ana, bo := resolve(t, k, env.Ana), resolve(t, k, env.Bo)
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{ana, bo}))

	require.NoError(t, k.Members(uri).Remove(t.Context(), []bridge.Member{ana}))
	require.False(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, env.CanRead(env.Bo.DID, uri))
	require.Len(t, grantRows(t, env), 1)
	require.Equal(t, env.Bo.DID, grantRows(t, env)[0].Member)

	require.NoError(t, k.Members(uri).Remove(t.Context(), []bridge.Member{ana}), "idempotent")
}

func TestMembersRemoveDIDsForPeopleWhoLeft(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	env.RemoveMember(env.Ana.DID)
	_, ok, err := k.Identity().Resolve(t.Context(), emailOf(env.Ana))
	require.NoError(t, err)
	require.False(t, ok, "Ana no longer resolves, so only her DID is left to remove")

	require.NoError(t, k.Members(uri).RemoveDIDs(t.Context(), []syntax.DID{env.Ana.DID}))
	require.Len(t, grantRows(t, env), 1)
	got, err := k.Members(uri).List(t.Context())
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{env.Bo.DID}, got)
	env.AddMember(env.Ana.DID)
	require.False(t, env.CanRead(env.Ana.DID, uri), "rejoining grants nothing")
}

func TestMembersOnlyRemovesWhatTheConnectionGranted(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	// Someone else (an admin through the memberspace API) listed Cy.
	require.NoError(t, env.MemberManager.PutMembers(t.Context(), uri, []memberspace.Entry{
		{DID: env.Cy.DID, Member: memberspace.Member{Read: true}},
	}))
	require.NoError(t, k.Members(uri).RemoveDIDs(t.Context(), []syntax.DID{env.Cy.DID}))
	require.True(t, env.CanRead(env.Cy.DID, uri), "not the connection's grant to take away")
}

func TestMembersPutSkipsPeopleWhoLeft(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	ana := resolve(t, k, env.Ana)
	env.RemoveMember(env.Ana.DID)

	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{ana}))
	require.Empty(t, grantRows(t, env), "a stale Member is not granted anything")
	env.AddMember(env.Ana.DID)
	require.False(t, env.CanRead(env.Ana.DID, uri))
}

func TestMembersRefusals(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ana := resolve(t, k, env.Ana)
	ctx := t.Context()

	t.Run("a space of another connection", func(t *testing.T) {
		other := env.KitFor(env.NewConnection(), env.Fence)
		uri := createSpace(t, other, "general", memberPolicy())
		require.ErrorIs(t, k.Members(uri).Put(ctx, []bridge.Member{ana}), bridge.ErrNotOwned)
		require.ErrorIs(t, k.Members(uri).Remove(ctx, []bridge.Member{ana}), bridge.ErrNotOwned)
		require.ErrorIs(t, k.Members(uri).RemoveDIDs(ctx, nil), bridge.ErrNotOwned)
		_, err := k.Members(uri).List(ctx)
		require.ErrorIs(t, err, bridge.ErrNotOwned)
	})
	t.Run("a space that is not a memberspace", func(t *testing.T) {
		uri := createSpace(t, k, "org", atgrpPolicy())
		require.ErrorIs(t, k.Members(uri).Put(ctx, []bridge.Member{ana}), bridge.ErrNotMemberSpace)
	})
	t.Run("the group's own members space", func(t *testing.T) {
		uri := habitat_syntax.ConstructSpaceURI(env.Group, "org.atgrp.members", "self")
		require.ErrorIs(t, k.Members(uri).Put(ctx, []bridge.Member{ana}), bridge.ErrNotOwned)
	})
}

func TestMembersPutIsFenced(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	ana := resolve(t, k, env.Ana)
	// Resolving writes the group's domain link, which is not the
	// connection's to fence, so Bo is resolved before the fence closes.
	bo := resolve(t, k, env.Bo)
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{ana}))
	before := env.Snapshot()
	env.CloseFence()
	require.ErrorIs(t, k.Members(uri).Put(t.Context(), []bridge.Member{bo}), bridge.ErrFenced)
	require.ErrorIs(t, k.Members(uri).Remove(t.Context(), []bridge.Member{ana}), bridge.ErrFenced)
	require.ErrorIs(t, k.Members(uri).RemoveDIDs(t.Context(), []syntax.DID{ana.DID()}),
		bridge.ErrFenced)
	// Resolving someone not yet linked is fenced too: no link, no mint.
	_, _, err := k.Identity().Resolve(t.Context(), emailOf(env.Cy))
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.Equal(t, before, env.Snapshot())
	require.True(t, env.CanRead(env.Ana.DID, uri))
}

// failingMembers wraps the real member lists and runs hooks around them, to
// stand in for a crash between the host's SQL state and the relationship
// tuple memberspace writes outside the transaction.
type failingMembers struct {
	bridge.MemberLists
	failPutAfter    bool // write the tuple, then fail
	failPutBefore   bool // fail before anything is written
	failRemoveAfter bool
	failRemove      bool
}

var errCrash = errors.New("crash")

func (f failingMembers) PutMembers(
	ctx context.Context, uri habitat_syntax.SpaceURI, entries []memberspace.Entry,
) error {
	if f.failPutBefore {
		return errCrash
	}
	if err := f.MemberLists.PutMembers(ctx, uri, entries); err != nil {
		return err
	}
	if f.failPutAfter {
		return errCrash
	}
	return nil
}

func (f failingMembers) RemoveMembers(
	ctx context.Context, uri habitat_syntax.SpaceURI, dids []syntax.DID,
) error {
	if f.failRemove {
		return errCrash
	}
	if err := f.MemberLists.RemoveMembers(ctx, uri, dids); err != nil {
		return err
	}
	if f.failRemoveAfter {
		return errCrash
	}
	return nil
}

func kitWithMembers(
	env *bridgetest.Env,
	wrap func(bridge.MemberLists) bridge.MemberLists,
) *bridge.Kit {
	deps := env.Deps
	inner := deps.Members
	deps.Members = func(tx *gorm.DB) bridge.MemberLists { return wrap(inner(tx)) }
	return bridge.NewKit(deps, env.Conn, env.SpaceTypes, env.Fence, time.Now().Add(time.Hour))
}

// A crash while granting may leave the ledger saying "granted" with nobody
// granted (narrower than the ledger), never a grant the ledger does not know.
func TestMembersPutCrashLeavesAccessNarrower(t *testing.T) {
	for name, f := range map[string]failingMembers{
		"before the tuple": {failPutBefore: true},
		"after the tuple":  {failPutAfter: true},
	} {
		t.Run(name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			uri := createSpace(t, env.Kit(), "general", memberPolicy())
			ana := resolve(t, env.Kit(), env.Ana)
			crashing := kitWithMembers(env, func(real bridge.MemberLists) bridge.MemberLists {
				f.MemberLists = real
				return f
			})

			require.ErrorIs(
				t,
				crashing.Members(uri).Put(t.Context(), []bridge.Member{ana}),
				errCrash,
			)
			require.Len(t, grantRows(t, env), 1, "the ledger row is written first and stays")
			require.False(t, env.CanRead(env.Ana.DID, uri), "but nobody can read yet")

			// The retry finishes the grant.
			require.NoError(t, env.Kit().Members(uri).Put(t.Context(), []bridge.Member{ana}))
			require.True(t, env.CanRead(env.Ana.DID, uri))

			// Whatever the crash left, revoking through the ledger clears it.
			require.NoError(
				t,
				env.Store.RevokeMemberGrants(t.Context(), env.Deps, env.Group, env.Ana.DID),
			)
			require.False(t, env.CanRead(env.Ana.DID, uri))
			require.Empty(t, grantRows(t, env))
		})
	}
}

// A failed revoke keeps the ledger row, so the grant stays known and a retry
// removes it.
func TestMembersRemoveCrashKeepsLedgerRow(t *testing.T) {
	for name, f := range map[string]failingMembers{
		"before removal": {failRemove: true},
		"after removal":  {failRemoveAfter: true},
	} {
		t.Run(name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			uri := createSpace(t, env.Kit(), "general", memberPolicy())
			ana := resolve(t, env.Kit(), env.Ana)
			require.NoError(t, env.Kit().Members(uri).Put(t.Context(), []bridge.Member{ana}))
			crashing := kitWithMembers(env, func(real bridge.MemberLists) bridge.MemberLists {
				f.MemberLists = real
				return f
			})

			require.ErrorIs(
				t,
				crashing.Members(uri).Remove(t.Context(), []bridge.Member{ana}),
				errCrash,
			)
			require.Len(t, grantRows(t, env), 1, "the grant is still in the ledger")

			require.NoError(t, env.Kit().Members(uri).Remove(t.Context(), []bridge.Member{ana}))
			require.False(t, env.CanRead(env.Ana.DID, uri))
			require.Empty(t, grantRows(t, env))
		})
	}
}

func TestRevokeMemberGrantsThenRejoin(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	listed := createSpace(t, k, "listed", memberPolicy())
	org := createSpace(t, k, "org", atgrpPolicyFor(bridge.RoleID(env.Conn.ID, "readers")))
	ana := resolve(t, k, env.Ana)
	roleID, err := k.Roles().Ensure(ctx, "readers")
	require.NoError(t, err)
	require.NoError(t, k.Members(listed).Put(ctx, []bridge.Member{ana}))
	require.NoError(t, k.Roles().Assign(ctx, ana, roleID))
	require.True(t, env.CanRead(env.Ana.DID, listed))
	require.True(t, env.CanRead(env.Ana.DID, org))

	env.RemoveMember(env.Ana.DID)
	require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Ana.DID))
	require.Empty(t, grantRows(t, env))

	env.AddMember(env.Ana.DID)
	require.False(t, env.CanRead(env.Ana.DID, listed), "the member list entry is gone")
	require.False(t, env.CanRead(env.Ana.DID, org), "the connection role is gone")

	// Until a connector grants again.
	ana = resolve(t, k, env.Ana)
	require.NoError(t, k.Members(listed).Put(ctx, []bridge.Member{ana}))
	require.NoError(t, k.Roles().Assign(ctx, ana, roleID))
	require.True(t, env.CanRead(env.Ana.DID, listed))
	require.True(t, env.CanRead(env.Ana.DID, org))
}

func TestRevokeMemberGrantsIsIdempotentAndScoped(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(ctx, []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))

	for range 2 {
		require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Ana.DID))
	}
	require.False(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, env.CanRead(env.Bo.DID, uri), "only Ana's grants go")
	require.Len(t, grantRows(t, env), 1)
	// Someone with no grants, or never in the group, is not an error.
	require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Cy.DID))
	require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, "did:plc:stranger"))
}

func TestRevokeMemberGrantsWhoseSpaceIsGone(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	// A grant row left by a space that no longer exists.
	require.NoError(t, env.DB.Create(&bridge.Grant{
		Connection: env.Conn.ID,
		Target: string(
			habitat_syntax.ConstructSpaceURI(env.Group, bridgetest.ChannelType, "gone"),
		),
		Member: env.Ana.DID,
		Kind:   bridge.GrantKindMember,
	}).Error)
	require.NoError(t, env.Store.RevokeMemberGrants(ctx, env.Deps, env.Group, env.Ana.DID))
	require.Empty(t, grantRows(t, env))
}

func TestRevokeMemberGrantsFailureKeepsRows(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{resolve(t, k, env.Ana)}))
	deps := env.Deps
	inner := deps.Members
	deps.Members = func(tx *gorm.DB) bridge.MemberLists {
		return failingMembers{MemberLists: inner(tx), failRemoveAfter: true}
	}
	require.Error(t, env.Store.RevokeMemberGrants(t.Context(), deps, env.Group, env.Ana.DID))
	require.Len(t, grantRows(t, env), 1, "the row stays so a retry finds the grant")
	require.NoError(t, env.Store.RevokeMemberGrants(t.Context(), env.Deps, env.Group, env.Ana.DID))
	require.False(t, env.CanRead(env.Ana.DID, uri))
}

// Until RevokeMemberGrants runs, someone who left still has a list entry: the
// gate keeps them out, and out of the audience the search index is built from.
func TestReadersLeaveWithTheGroup(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(t.Context(), []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	audience, err := env.Enforcer.Readers(t.Context(), uri)
	require.NoError(t, err)
	require.ElementsMatch(t, []syntax.DID{env.Ana.DID, env.Bo.DID, env.Group}, audience.Users)

	env.RemoveMember(env.Ana.DID)
	audience, err = env.Enforcer.Readers(t.Context(), uri)
	require.NoError(t, err)
	require.ElementsMatch(t, []syntax.DID{env.Bo.DID, env.Group}, audience.Users)
}
