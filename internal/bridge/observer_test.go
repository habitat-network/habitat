package bridge_test

import (
	"errors"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// linkValue is a well-formed link record for Ana's Slack account U1.
func linkValue(env *bridgetest.Env) map[string]any {
	return map[string]any{
		"$type":   habitat_syntax.IdentityLinkCollection.String(),
		"subject": env.Ana.DID.String(),
		"identity": map[string]any{
			"kind": "account", "source": "slack", "externalId": "U1",
		},
		"attestation": map[string]any{
			"method": "oauth", "issuer": "https://slack.com", "at": "2026-12-14T10:00:00.000Z",
		},
	}
}

var slackU1 = accountPrincipal("slack", "U1") //nolint:gochecknoglobals // test constant

// putRaw writes value as a link record at rkey in repo's repo of space,
// straight through the spaces store: no guard stands in its way, as none
// stands in the way of host code.
func putRaw(
	t *testing.T,
	env *bridgetest.Env,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	rkey syntax.RecordKey,
	value map[string]any,
) {
	t.Helper()
	_, _, err := env.Spaces.PutRecord(t.Context(), space, repo,
		habitat_syntax.IdentityLinkCollection, rkey, spaces_testutil.MustMarshalRecord(t, value))
	require.NoError(t, err)
}

func identitySpace(t *testing.T, env *bridgetest.Env) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := env.Groups.EnsureIdentitySpace(t.Context(), env.Group)
	require.NoError(t, err)
	return uri
}

func requireNotIndexed(t *testing.T, env *bridgetest.Env) {
	t.Helper()
	require.Empty(t, linkRows(t, env))
	require.Empty(t, linkChangedJobs(t, env))
}

// TestObserverIndexesTheGroupsOwnWrites is the positive case the other
// observer tests differ from by one thing.
func TestObserverIndexesTheGroupsOwnWrites(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	putRaw(t, env, identitySpace(t, env), env.Group, bridge.LinkKey(slackU1), linkValue(env))
	rows := linkRows(t, env)
	require.Len(t, rows, 1)
	require.Equal(t, env.Ana.DID, rows[0].DID)
	require.Equal(t, []bridge.LinkChangedArgs{{Group: env.Group, Principal: slackU1}},
		linkChangedJobs(t, env))
}

// TestObserverIgnoresForeignSpaces pins review focus 3 and D9: a link record
// enters the index only from the group's own identity space, written in the
// group's own repo.
func TestObserverIgnoresForeignSpaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rkey := bridge.LinkKey(slackU1)
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, env *bridgetest.Env)
	}{
		{"the group, in another space", func(t *testing.T, env *bridgetest.Env) {
			docs, err := env.Spaces.CreateSpace(ctx, env.Group, "network.habitat.docs", "x",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			putRaw(t, env, docs, env.Group, rkey, linkValue(env))
		}},
		{"the group, in an identity space with another key", func(t *testing.T, env *bridgetest.Env) {
			other, err := env.Spaces.CreateSpace(ctx, env.Group,
				habitat_syntax.IdentitySpaceType, "other",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			putRaw(t, env, other, env.Group, rkey, linkValue(env))
		}},
		{"a member, in the group's identity space", func(t *testing.T, env *bridgetest.Env) {
			putRaw(t, env, identitySpace(t, env), env.Ana.DID, rkey, linkValue(env))
		}},
		{"a user, in their own identity space", func(t *testing.T, env *bridgetest.Env) {
			own, err := env.Spaces.CreateSpace(ctx, env.Ana.DID,
				habitat_syntax.IdentitySpaceType, "self",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			putRaw(t, env, own, env.Ana.DID, rkey, linkValue(env))
		}},
		{"an account hosted elsewhere, in its identity space", func(t *testing.T, env *bridgetest.Env) {
			// The store keeps repos of spaces hosted elsewhere, and observes
			// their batches: their authority is no group here.
			const remote syntax.DID = "did:plc:elsewhere"
			putRaw(t, env, habitat_syntax.ConstructSpaceURI(
				remote, habitat_syntax.IdentitySpaceType, "self"), remote, rkey, linkValue(env))
		}},
		{"a group's members space mirrored from elsewhere", func(t *testing.T, env *bridgetest.Env) {
			// A remote authority's repo kept here, in its members space and
			// its identity space: neither has a space row here.
			const remote syntax.DID = "did:plc:elsewhere"
			_, err := env.Spaces.ApplyWrites(ctx, atgrp.MembersSpace(remote), remote,
				[]spaces.Write{{
					Action: spaces.WriteCreate, Collection: "org.atgrp.membership",
					Rkey:  syntax.RecordKey(env.Ana.DID),
					Value: spaces_testutil.MustMarshalRecord(t, map[string]any{"role": "member"}),
				}})
			require.NoError(t, err)
			putRaw(t, env, atgrp.IdentitySpace(remote), remote, rkey, linkValue(env))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bridgetest.NewEnv(t)
			tc.write(t, env)
			requireNotIndexed(t, env)
		})
	}
}

func TestObserverSkipsAdminMethod(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	v := linkValue(env)
	v["attestation"] = map[string]any{"method": "admin", "at": "2026-12-14T10:00:00.000Z"}
	putRaw(t, env, identitySpace(t, env), env.Group, bridge.LinkKey(slackU1), v)
	requireNotIndexed(t, env)
}

func TestObserverSkipsWrongRkey(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	space := identitySpace(t, env)
	putRaw(t, env, space, env.Group, bridge.LinkKey(accountPrincipal("slack", "U2")),
		linkValue(env))
	putRaw(t, env, space, env.Group, "self", linkValue(env))
	requireNotIndexed(t, env)
}

// TestObserverSkipsMalformedRecords pins that the observer ignores, and
// does not refuse, a record the index cannot take: the write stands, and
// the record is as good as absent. The lexicon cannot require these fields
// per kind.
func TestObserverSkipsMalformedRecords(t *testing.T) {
	t.Parallel()
	email := emailPrincipal("ana@acme.test")
	for _, tc := range []struct {
		name     string
		rkey     syntax.RecordKey
		identity map[string]any
		change   func(v map[string]any)
	}{
		{name: "email without value", rkey: bridge.LinkKey(email),
			identity: map[string]any{"kind": "email"}},
		{name: "email that does not parse", rkey: bridge.LinkKey(emailPrincipal("ana")),
			identity: map[string]any{"kind": "email", "value": "ana"}},
		{name: "email with an external id", rkey: bridge.LinkKey(email),
			identity: map[string]any{
				"kind": "email", "value": "ana@acme.test", "externalId": "U1",
			}},
		{name: "account without source", rkey: bridge.LinkKey(accountPrincipal("", "U1")),
			identity: map[string]any{"kind": "account", "externalId": "U1"}},
		{name: "account without external id", rkey: bridge.LinkKey(accountPrincipal("slack", "")),
			identity: map[string]any{"kind": "account", "source": "slack"}},
		{name: "account with a value", rkey: bridge.LinkKey(slackU1),
			identity: map[string]any{
				"kind": "account", "source": "slack", "externalId": "U1", "value": "x",
			}},
		{name: "unknown kind", rkey: bridge.LinkKey(slackU1),
			identity: map[string]any{"kind": "phone", "value": "+1555"}},
		{name: "bad subject", rkey: bridge.LinkKey(slackU1),
			change: func(v map[string]any) { v["subject"] = "ana" }},
		{name: "bad time", rkey: bridge.LinkKey(slackU1),
			change: func(v map[string]any) {
				v["attestation"] = map[string]any{"method": "oauth", "at": "yesterday"}
			}},
		{name: "unknown method", rkey: bridge.LinkKey(slackU1),
			change: func(v map[string]any) {
				v["attestation"] = map[string]any{"method": "guess", "at": "2026-12-14T10:00:00Z"}
			}},
		{name: "not an object", rkey: bridge.LinkKey(slackU1),
			change: func(v map[string]any) { v["identity"] = "account:slack:U1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bridgetest.NewEnv(t)
			v := linkValue(env)
			if tc.identity != nil {
				v["identity"] = tc.identity
			}
			if tc.change != nil {
				tc.change(v)
			}
			putRaw(t, env, identitySpace(t, env), env.Group, tc.rkey, v)
			requireNotIndexed(t, env)
		})
	}
}

// TestObserverDropsALinkMadeMalformed pins that a record replaced by one the
// index cannot take leaves the index, as Rebuild would have it.
func TestObserverDropsALinkMadeMalformed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))
	_, err := env.Queue.Client().JobDelete(ctx, firstJobID(t, env))
	require.NoError(t, err)

	v := linkValue(env)
	v["attestation"] = map[string]any{"method": "admin", "at": "2026-12-14T10:00:00.000Z"}
	putRaw(t, env, identitySpace(t, env), env.Group, bridge.LinkKey(slackU1), v)
	require.Empty(t, linkRows(t, env))
	require.Equal(t, []bridge.LinkChangedArgs{{Group: env.Group, Principal: slackU1}},
		linkChangedJobs(t, env))
}

// TestObserverCommitsWithTheWrite pins that the row and the job are written
// in the write's transaction: a write rolled back leaves neither.
func TestObserverCommitsWithTheWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	space := identitySpace(t, env)
	errRollback := errors.New("roll back")
	err := env.DB.Transaction(func(tx *gorm.DB) error {
		_, _, err := env.Spaces.WithTx(tx).PutRecord(ctx, space, env.Group,
			habitat_syntax.IdentityLinkCollection, bridge.LinkKey(slackU1),
			spaces_testutil.MustMarshalRecord(t, linkValue(env)))
		require.NoError(t, err)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	requireNotIndexed(t, env)
}

// TestObserverLinkWithoutConnectionTellsNobody pins that a link written for
// a group with no bridge connection is indexed but inserts no job: there is
// no connector to tell. A connection made later reads the index when it
// resolves, so its first access sync finds the link.
func TestObserverLinkWithoutConnectionTellsNobody(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	require.NoError(t, env.DB.Where(`"group" = ?`, env.Group).Delete(&bridge.Connection{}).Error)
	putRaw(t, env, identitySpace(t, env), env.Group, bridge.LinkKey(slackU1), linkValue(env))
	require.Len(t, linkRows(t, env), 1, "the link is indexed")
	require.Empty(t, linkChangedJobs(t, env), "nobody to tell")

	later := env.NewConnection()
	m, ok, err := env.KitFor(later, env.Fence).Identity().Resolve(t.Context(), slackU1)
	require.NoError(t, err)
	require.True(t, ok, "a connection made later resolves the link")
	require.Equal(t, env.Ana.DID, m.DID())
}
