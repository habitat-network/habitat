package bridge_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	groupA = syntax.DID("did:plc:groupa")
	groupB = syntax.DID("did:plc:groupb")
	alice  = syntax.DID("did:plc:alice")
	bob    = syntax.DID("did:plc:bob")
)

func newStore(t *testing.T) (*bridge.Store, *gorm.DB) {
	t.Helper()
	db := db_testutil.NewDB(t, bridge.Models())
	return bridge.NewStore(db), db
}

func newConnection(t *testing.T, s *bridge.Store, group syntax.DID) bridge.Connection {
	t.Helper()
	c := bridge.Connection{
		ID:         bridge.NewConnectionID(),
		Group:      group,
		Source:     "fake",
		Name:       "Fake",
		AccessMode: bridge.AccessModeMirror,
	}
	require.NoError(t, s.CreateConnection(t.Context(), c))
	return c
}

func spaceURI(key string) habitat_syntax.SpaceURI {
	return habitat_syntax.ConstructSpaceURI(
		groupA, "network.habitat.bridge.fake", habitat_syntax.SpaceKey(key),
	)
}

func TestNewConnectionID(t *testing.T) {
	re := regexp.MustCompile(`^[a-z]{16}$`)
	seen := map[bridge.ConnectionID]bool{}
	for range 100 {
		id := bridge.NewConnectionID()
		require.Regexp(t, re, string(id))
		require.False(t, seen[id], "duplicate id %s", id)
		seen[id] = true
	}
}

func TestStoreConnectionRoundTrip(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()

	created := time.Now().UTC().Truncate(time.Second)
	c := bridge.Connection{
		ID:             bridge.NewConnectionID(),
		Group:          groupA,
		Source:         "fake",
		Name:           "Fake source",
		CredentialsEnc: []byte{1, 2, 3},
		Config:         []byte(`{"a":1}`),
		Enabled:        true,
		AccessMode:     bridge.AccessModeOrg,
		MirrorPublic:   true,
		AccessEvery:    10 * time.Minute,
		CrawlEvery:     15 * time.Minute,
		PruneEvery:     24 * time.Hour,
		FullEvery:      24 * time.Hour,
		CreatedAt:      created,
	}
	require.NoError(t, s.CreateConnection(ctx, c))

	got, err := s.GetConnection(ctx, c.ID)
	require.NoError(t, err)
	require.Equal(t, c.Group, got.Group)
	require.Equal(t, c.Source, got.Source)
	require.Equal(t, c.CredentialsEnc, got.CredentialsEnc)
	require.JSONEq(t, `{"a":1}`, string(got.Config))
	require.True(t, got.Enabled)
	require.False(t, got.Suspended)
	require.Equal(t, bridge.AccessModeOrg, got.AccessMode)
	require.True(t, got.MirrorPublic)
	require.Equal(t, 10*time.Minute, got.AccessEvery)
	require.Equal(t, 24*time.Hour, got.FullEvery)
	require.Nil(t, got.LockedUntil)

	other := newConnection(t, s, groupB)
	all, err := s.ListConnections(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	ids := []bridge.ConnectionID{all[0].ID, all[1].ID}
	require.ElementsMatch(t, []bridge.ConnectionID{c.ID, other.ID}, ids)

	_, err = s.GetConnection(ctx, "nosuchconnection")
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

func TestStoreDefaultAccessMode(t *testing.T) {
	s, db := newStore(t)
	id := bridge.NewConnectionID()
	require.NoError(t, db.Create(&bridge.Connection{ID: id, Group: groupA, Source: "fake"}).Error)
	got, err := s.GetConnection(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, bridge.AccessModeMirror, got.AccessMode)
}

func TestStoreSetSuspended(t *testing.T) {
	s, _ := newStore(t)
	ctx := t.Context()
	c := newConnection(t, s, groupA)

	require.NoError(t, s.SetSuspended(ctx, c.ID, true, "bad token"))
	got, err := s.GetConnection(ctx, c.ID)
	require.NoError(t, err)
	require.True(t, got.Suspended)
	require.Equal(t, "bad token", got.SuspendReason)
	require.Empty(t, got.SuspendRemedy)

	require.NoError(t, s.SetSuspendedWithRemedy(ctx, c.ID, true, "bad token", "reconnect"))
	got, err = s.GetConnection(ctx, c.ID)
	require.NoError(t, err)
	require.Equal(t, "reconnect", got.SuspendRemedy)

	require.NoError(t, s.SetSuspended(ctx, c.ID, false, ""))
	got, err = s.GetConnection(ctx, c.ID)
	require.NoError(t, err)
	require.False(t, got.Suspended)
	require.Empty(t, got.SuspendReason)
	require.Empty(t, got.SuspendRemedy)

	require.ErrorIs(
		t,
		s.SetSuspended(ctx, "nosuchconnection", true, "x"),
		bridge.ErrConnectionNotFound,
	)
}

func TestStoreSpaceUniqueness(t *testing.T) {
	s, db := newStore(t)
	c1 := newConnection(t, s, groupA)
	c2 := newConnection(t, s, groupA)

	sp := func(c bridge.Connection, key string, uri habitat_syntax.SpaceURI) bridge.Space {
		return bridge.Space{
			Connection: c.ID, Key: key, Space: uri,
			PolicyKind: "atgrp", State: bridge.SpaceStateActive,
		}
	}
	require.NoError(t, db.Create(ptr(sp(c1, "k", spaceURI("one")))).Error)
	require.Error(t, db.Create(ptr(sp(c1, "k", spaceURI("two")))).Error, "same (connection, key)")
	require.NoError(
		t,
		db.Create(ptr(sp(c2, "k", spaceURI("three")))).Error,
		"same key, other connection",
	)
	require.Error(t, db.Create(ptr(sp(c2, "other", spaceURI("one")))).Error, "same space URI")
}

func TestStoreItemUniqueness(t *testing.T) {
	s, db := newStore(t)
	c := newConnection(t, s, groupA)
	item := func(ext string, coll syntax.NSID, rkey syntax.RecordKey) *bridge.Item {
		return &bridge.Item{
			Connection: c.ID, ExternalID: ext, Space: spaceURI("one"),
			Collection: coll, Rkey: rkey,
		}
	}
	const coll = syntax.NSID("network.habitat.bridge.document")
	require.NoError(t, db.Create(item("e1", coll, "r1")).Error)
	require.Error(
		t,
		db.Create(item("e1", coll, "r2")).Error,
		"same (connection, external id, collection)",
	)
	require.Error(t, db.Create(item("e2", coll, "r1")).Error, "same (space, collection, rkey)")
	require.NoError(t, db.Create(item("e1", "network.habitat.bridge.message", "r1")).Error)
}

func TestStoreDeleteConnectionRows(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	doomed := newConnection(t, s, groupA)
	kept := newConnection(t, s, groupA)

	for i, c := range []bridge.Connection{doomed, kept} {
		uri := spaceURI(string(c.ID))
		require.NoError(t, db.Create(&bridge.Space{
			Connection: c.ID, Key: "k", Space: uri,
			PolicyKind: "atgrp", State: bridge.SpaceStateActive,
		}).Error)
		require.NoError(t, db.Create(&bridge.Grant{
			Connection: c.ID, Target: string(uri), Member: alice, Kind: bridge.GrantKindMember,
		}).Error)
		require.NoError(t, db.Create(&bridge.Role{Connection: c.ID, RoleID: "bridge-x-r"}).Error)
		require.NoError(
			t,
			db.Create(&bridge.Watch{Connection: c.ID, Principal: "p", Tag: "t"}).Error,
		)
		require.NoError(t, db.Create(&bridge.Item{
			Connection: c.ID, ExternalID: "e", Space: uri,
			Collection: "network.habitat.bridge.document", Rkey: "r",
		}).Error)
		require.NoError(
			t,
			db.Create(
				&bridge.State{Connection: c.ID, Key: "cp/access/all", Value: []byte{byte(i)}},
			).Error,
		)
		require.NoError(
			t,
			db.Create(&bridge.FailureRow{Connection: c.ID, ExternalID: "e", Attempts: 1}).Error,
		)
	}

	require.NoError(t, s.DeleteConnectionRows(ctx, doomed.ID))

	tables := []any{
		&bridge.Space{}, &bridge.Grant{}, &bridge.Role{}, &bridge.Watch{},
		&bridge.Item{}, &bridge.State{}, &bridge.FailureRow{},
	}
	for _, model := range tables {
		var doomedRows, keptRows int64
		require.NoError(
			t,
			db.Model(model).Where("connection = ?", doomed.ID).Count(&doomedRows).Error,
		)
		require.NoError(t, db.Model(model).Where("connection = ?", kept.ID).Count(&keptRows).Error)
		require.Zero(t, doomedRows, "%T rows of the deleted connection", model)
		require.EqualValues(t, 1, keptRows, "%T rows of the other connection", model)
	}
	_, err := s.GetConnection(ctx, doomed.ID)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
	_, err = s.GetConnection(ctx, kept.ID)
	require.NoError(t, err)
}

func TestStoreSpaceBySpaceURI(t *testing.T) {
	s, db := newStore(t)
	c := newConnection(t, s, groupA)
	uri := spaceURI("one")
	require.NoError(t, db.Create(&bridge.Space{
		Connection: c.ID, Key: "k", Space: uri,
		PolicyKind: "atgrp", State: bridge.SpaceStateActive,
	}).Error)

	sp, conn, err := s.SpaceBySpaceURI(t.Context(), uri)
	require.NoError(t, err)
	require.Equal(t, "k", sp.Key)
	require.Equal(t, c.ID, conn.ID)
	require.Equal(t, groupA, conn.Group)

	_, _, err = s.SpaceBySpaceURI(t.Context(), spaceURI("unknown"))
	require.ErrorIs(t, err, bridge.ErrNotBridged)
}

func TestStoreGrants(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	a1 := newConnection(t, s, groupA)
	a2 := newConnection(t, s, groupA)
	b1 := newConnection(t, s, groupB)

	grant := func(c bridge.Connection, target string, m syntax.DID, kind string) {
		require.NoError(t, db.Create(&bridge.Grant{
			Connection: c.ID, Target: target, Member: m, Kind: kind,
		}).Error)
	}
	grant(a1, "space1", alice, bridge.GrantKindMember)
	grant(a1, "role1", alice, bridge.GrantKindRole)
	grant(a2, "space2", alice, bridge.GrantKindMember)
	grant(a2, "space2", bob, bridge.GrantKindMember)
	grant(b1, "space3", alice, bridge.GrantKindMember)
	require.Error(t, db.Create(&bridge.Grant{
		Connection: a1.ID, Target: "space1", Member: alice, Kind: bridge.GrantKindMember,
	}).Error, "duplicate (connection, target, member)")

	got, err := s.GrantsForMember(ctx, groupA, alice)
	require.NoError(t, err)
	var targets []string
	for _, g := range got {
		targets = append(targets, g.Target)
	}
	require.ElementsMatch(t, []string{"space1", "role1", "space2"}, targets)

	got, err = s.GrantsForMember(ctx, groupB, bob)
	require.NoError(t, err)
	require.Empty(t, got)

	members, err := s.Grantees(ctx, groupA)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{alice, bob}, members)

	members, err = s.Grantees(ctx, "did:plc:nobody")
	require.NoError(t, err)
	require.Empty(t, members)
}

func TestStoreWithTx(t *testing.T) {
	s, db := newStore(t)
	ctx := t.Context()
	c := newConnection(t, s, groupA)

	tx := db.Begin()
	require.NoError(t, s.WithTx(tx).SetSuspended(ctx, c.ID, true, "x"))
	require.NoError(t, tx.Rollback().Error)

	got, err := s.GetConnection(ctx, c.ID)
	require.NoError(t, err)
	require.False(t, got.Suspended)
}

func ptr[T any](v T) *T { return &v }
