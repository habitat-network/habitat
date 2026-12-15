package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// rolePolicy is an org.atgrp.policy granting read to role alone.
func rolePolicy(role string) spaces.Policy {
	return spaces.Policy{
		Type: spaces.PolicyAtgrp, Grants: []spaces.AtgrpGrant{{Role: role, Read: true}},
	}
}

// listedSpace returns a memberspace of the connection listing Ana and Bo, and
// a connection role held by Ana alone.
func listedSpace(t *testing.T, env *bridgetest.Env) (habitat_syntax.SpaceURI, string) {
	t.Helper()
	k := env.Kit()
	ctx := t.Context()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(ctx, []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	role, err := k.Roles().Ensure(ctx, "team")
	require.NoError(t, err)
	require.NoError(t, k.Roles().Assign(ctx, resolve(t, k, env.Ana), role))
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, env.CanRead(env.Bo.DID, uri))
	return uri, role
}

// readerTuples returns who but the group holds a relationship role on uri,
// as OpenFGA has it.
func readerTuples(t *testing.T, env *bridgetest.Env, uri habitat_syntax.SpaceURI) []syntax.DID {
	t.Helper()
	var all []syntax.DID
	for _, role := range []habitat_syntax.SpaceRole{
		habitat_syntax.SpaceRoleReader, habitat_syntax.SpaceRoleWriter,
	} {
		dids, err := env.Perms.ListUserSubjects(t.Context(), uri, role)
		require.NoError(t, err)
		for _, did := range dids {
			if did != env.Group {
				all = append(all, did)
			}
		}
	}
	return all
}

func spaceGrants(t *testing.T, env *bridgetest.Env, uri habitat_syntax.SpaceURI) int64 {
	t.Helper()
	var n int64
	require.NoError(t, env.DB.Model(&bridge.Grant{}).
		Where("target = ?", string(uri)).Count(&n).Error)
	return n
}

// publishedPolicy returns the space's com.atproto.space.policy/self record.
func publishedPolicy(
	t *testing.T, env *bridgetest.Env, uri habitat_syntax.SpaceURI,
) (spaces.Policy, bool) {
	t.Helper()
	record, err := env.Spaces.GetRecord(
		t.Context(), uri, env.Group, habitat_syntax.SpacePolicyCollection, "self")
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return spaces.Policy{}, false
	}
	require.NoError(t, err)
	raw, err := json.Marshal(record.Value["policy"])
	require.NoError(t, err)
	policy, err := spaces.ParsePolicy(raw)
	require.NoError(t, err)
	return policy, true
}

func TestKindChangeMemberspaceToAtgrp(t *testing.T) {
	env := bridgetest.NewEnv(t)
	log := &readersLog{}
	env.Deps.ReadersChanged = log
	k := env.Kit()
	ctx := t.Context()
	uri, role := listedSpace(t, env)
	require.ElementsMatch(t, []syntax.DID{env.Ana.DID, env.Bo.DID}, readerTuples(t, env, uri))
	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{uri},
		listAll(t, env, env.Bo.DID, bridge.ListFilter{}, 10),
	)
	log.take()

	require.NoError(t, k.Spaces().SetPolicy(ctx, uri, rolePolicy(role)))

	require.True(t, env.CanRead(env.Ana.DID, uri), "the role's holder reads")
	require.False(t, env.CanRead(env.Bo.DID, uri), "the old member list grants nothing")
	require.False(t, env.CanRead(env.Cy.DID, uri))
	require.Empty(t, readerTuples(t, env, uri), "memberspace's reader tuples are gone")
	require.Zero(t, spaceGrants(t, env, uri), "no member grant is left in the ledger")
	listed, err := env.MemberManager.ListMembers(ctx, uri)
	require.NoError(t, err)
	require.Empty(t, listed)
	require.Equal(t, []habitat_syntax.SpaceURI{uri}, log.take())

	want := rolePolicy(role)
	want.Unlisted = true
	require.Equal(t, want, storedPolicy(t, env, uri))
	published, ok := publishedPolicy(t, env, uri)
	require.True(t, ok)
	require.Equal(t, want, published)

	// Discovery follows the new kind.
	row := ledger(t, env, env.Conn.ID)[0]
	require.Equal(t, spaces.PolicyAtgrp, row.PolicyKind)
	require.Equal(t, []bridge.SpaceRole{{Space: uri, RoleID: role, Group: env.Group}},
		spaceRoles(t, env))
	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{uri},
		listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10),
	)
	require.Empty(t, listAll(t, env, env.Bo.DID, bridge.ListFilter{}, 10))
}

func TestKindChangeAtgrpToMemberspace(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	org := atgrpPolicy()
	org.PublicRead = true
	uri := createSpace(t, k, "general", org)
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.True(t, ledger(t, env, env.Conn.ID)[0].PublicRead)
	require.Equal(
		t,
		[]habitat_syntax.SpaceURI{uri},
		listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10),
	)

	next := spaces.Policy{Type: spaces.PolicyMemberSpace, PublishPolicy: true}
	require.NoError(t, k.Spaces().SetPolicy(ctx, uri, next))

	for _, p := range []bridgetest.Person{env.Ana, env.Bo, env.Cy} {
		require.False(t, env.CanRead(p.DID, uri), "%s: nobody is listed yet", p.DID)
	}
	require.Empty(t, spaceRoles(t, env))
	row := ledger(t, env, env.Conn.ID)[0]
	require.Equal(t, spaces.PolicyMemberSpace, row.PolicyKind)
	require.False(t, row.PublicRead)
	require.Empty(t, listAll(t, env, env.Ana.DID, bridge.ListFilter{}, 10))
	require.Equal(t, next, storedPolicy(t, env, uri))
	published, ok := publishedPolicy(t, env, uri)
	require.True(t, ok, "memberspace publishes its policy when it says to")
	require.Equal(t, next, published)

	// The connector grants afterwards, on the new kind.
	require.NoError(t, k.Members(uri).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.False(t, env.CanRead(env.Bo.DID, uri))
}

// A group policy has no hooks: moving to a kind that publishes nothing must
// still take the group policy's record down.
func TestKindChangeAtgrpToPersonalspaceUnpublishes(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri := createSpace(t, k, "general", atgrpPolicy())
	_, ok := publishedPolicy(t, env, uri)
	require.True(t, ok)

	require.NoError(t, k.Spaces().SetPolicy(t.Context(), uri,
		spaces.Policy{Type: spaces.PolicyPersonalSpace}))
	require.False(t, env.CanRead(env.Ana.DID, uri))
	_, ok = publishedPolicy(t, env, uri)
	require.False(t, ok)
	require.Empty(t, spaceRoles(t, env))
	require.Equal(t, spaces.PolicyPersonalSpace, ledger(t, env, env.Conn.ID)[0].PolicyKind)
}

// TestKindChangeNeverWidensMidway watches the space from outside while the
// kind changes: every state another reader can see is either the old one
// (Ana and Bo listed) or the new one (Ana's role), never one where Bo reads
// under the group policy, and never one where Cy, allowed by neither, reads.
// The probe runs on every reader-change notification too, which fires only
// after the change committed.
func TestKindChangeNeverWidensMidway(t *testing.T) {
	env := bridgetest.NewEnv(t)
	ctx := t.Context()
	uri, role := listedSpace(t, env)

	var (
		mu       sync.Mutex
		problems []string
		seenNew  atomic.Bool
	)
	can := func(did syntax.DID) (bool, error) {
		decision, err := env.Enforcer.Authorize(ctx, spacepolicy.Request{
			Space: uri, Actor: spacepolicy.UserActor{DID: did}, Action: spacepolicy.ActionRead,
		})
		return decision.Allowed, err
	}
	probe := func(where string) {
		// The policy is read first: once it says atgrp, the change committed,
		// so every later read sees the new state.
		policy, err := env.Spaces.GetSpacePolicy(ctx, uri)
		if err != nil {
			return // a read racing the writer on SQLite; the next probe retries
		}
		bo, errBo := can(env.Bo.DID)
		cy, errCy := can(env.Cy.DID)
		if errBo != nil || errCy != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if policy.Type == spaces.PolicyAtgrp {
			seenNew.Store(true)
			if bo {
				problems = append(problems, where+": bo reads under the group policy")
			}
		}
		if cy {
			problems = append(problems, fmt.Sprintf("%s: cy reads under %s", where, policy.Type))
		}
	}
	env.Deps.ReadersChanged = notifyFunc(func(context.Context, habitat_syntax.SpaceURI) {
		probe("after commit")
	})
	k := env.Kit()

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				probe("concurrent")
			}
		}
	}()
	err := k.Spaces().SetPolicy(ctx, uri, rolePolicy(role))
	close(stop)
	<-done
	require.NoError(t, err)
	probe("end")

	require.True(t, seenNew.Load())
	require.Empty(t, problems)
	require.True(t, env.CanRead(env.Ana.DID, uri))
}

func TestKindChangeInvalidPolicyRollsBack(t *testing.T) {
	tooMany := spaces.Policy{Type: spaces.PolicyAtgrp}
	for i := range 101 {
		tooMany.Grants = append(tooMany.Grants,
			spaces.AtgrpGrant{Role: fmt.Sprintf("role-%d", i), Read: true})
	}
	cases := map[string]struct {
		policy spaces.Policy
		want   error
	}{
		"101 grants":   {tooMany, spaces.ErrInvalidPolicy},
		"unknown role": {rolePolicy("bridge-nobody-made-this"), spaces.ErrInvalidPolicy},
		"a write grant": {spaces.Policy{
			Type:   spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{{Role: "member", Read: true, Write: true}},
		}, bridge.ErrWriteGrant},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			k := env.Kit()
			uri, _ := listedSpace(t, env)
			tuples := readerTuples(t, env, uri)

			require.ErrorIs(t, k.Spaces().SetPolicy(t.Context(), uri, c.policy), c.want)
			require.True(t, env.CanRead(env.Ana.DID, uri), "old members still read")
			require.True(t, env.CanRead(env.Bo.DID, uri))
			require.ElementsMatch(t, tuples, readerTuples(t, env, uri),
				"validated before anything was revoked")
			require.EqualValues(t, 2, spaceGrants(t, env, uri))
			require.Equal(t, spaces.PolicyMemberSpace, storedPolicy(t, env, uri).Type)
			require.Equal(t, spaces.PolicyMemberSpace, ledger(t, env, env.Conn.ID)[0].PolicyKind)
		})
	}
}

func TestKindChangeFenced(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	uri, role := listedSpace(t, env)
	org := createSpace(t, k, "random", atgrpPolicy())
	before := env.Snapshot()

	env.CloseFence()
	ctx := t.Context()
	require.ErrorIs(t, k.Spaces().SetPolicy(ctx, uri, rolePolicy(role)), bridge.ErrFenced)
	require.ErrorIs(t, k.Spaces().SetPolicy(ctx, org, memberPolicy()), bridge.ErrFenced)
	_, err := k.Spaces().Create(ctx, bridgetest.ChannelType, "general", rolePolicy(role), info("g"))
	require.ErrorIs(t, err, bridge.ErrFenced)

	require.Equal(t, before, env.Snapshot())
	require.True(t, env.CanRead(env.Bo.DID, uri))
}

func TestKindChangeFromRelationspaceUnsupported(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	uri := createSpace(t, k, "general", memberPolicy())
	// A relationspace made before the kit refused that kind.
	relation := spaces.Policy{Type: spaces.PolicyRelationSpace}
	require.NoError(t, env.Deps.Lifecycle.ReplaceBridgeKind(ctx, uri, relation))
	require.NoError(t, env.DB.Model(&bridge.Space{}).Where("space = ?", uri).
		Update("policy_kind", spaces.PolicyRelationSpace).Error)

	for _, policy := range []spaces.Policy{memberPolicy(), atgrpPolicy(),
		{Type: spaces.PolicyPersonalSpace}} {
		require.ErrorIs(t, k.Spaces().SetPolicy(ctx, uri, policy),
			bridge.ErrUnsupportedKindChange, policy.Type)
		_, err := k.Spaces().Create(ctx, bridgetest.ChannelType, "general", policy, info("g"))
		require.ErrorIs(t, err, bridge.ErrUnsupportedKindChange, policy.Type)
	}
	require.Equal(t, relation, storedPolicy(t, env, uri))
}

func TestKitRefusesRelationAndManagedPolicies(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	ctx := t.Context()
	uri := createSpace(t, k, "general", memberPolicy())
	for _, policy := range []spaces.Policy{
		{Type: spaces.PolicyRelationSpace},
		{Type: spaces.PolicyManagedSpace, ManagingApp: "did:web:app.test#svc"},
		{},
	} {
		_, err := k.Spaces().Create(ctx, bridgetest.ChannelType, "other", policy, info("o"))
		require.ErrorIs(t, err, bridge.ErrUnsupportedPolicyKind, policy.Type)
		require.ErrorIs(t, k.Spaces().SetPolicy(ctx, uri, policy),
			bridge.ErrUnsupportedPolicyKind, policy.Type)
	}
	require.Len(t, ledger(t, env, env.Conn.ID), 1)
	require.Equal(t, memberPolicy(), storedPolicy(t, env, uri))
}
