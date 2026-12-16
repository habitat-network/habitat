package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/db"
	db_testutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/keyval/keyvaltest"
	"github.com/habitat-network/habitat/internal/spaceevents"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/managedspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spacepolicy/policies"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	owner = syntax.DID("did:plc:owner")
	alice = syntax.DID("did:plc:alice")
	bob   = syntax.DID("did:plc:bob")
	group = syntax.DID("did:plc:group")
)

func models() []any {
	var all []any
	all = append(all, spaces.Models()...)
	all = append(all, memberspace.Models()...)
	return append(all, Models()...)
}

// dialects runs test on a fresh SQLite database and a fresh Postgres one.
func dialects(t *testing.T, test func(t *testing.T, d *gorm.DB)) {
	t.Run("SQLite", func(t *testing.T) { test(t, db_testutil.NewDB(t, models())) })
	t.Run("Postgres", func(t *testing.T) {
		if testing.Short() {
			t.Skip("starts Postgres")
		}
		d := keyvaltest.NewDB(t)
		require.NoError(t, db.Migrate(t.Context(), d, nil, models()))
		test(t, d)
	})
}

// fixture is pear's stores and policies over one database, with the
// projector listening.
type fixture struct {
	db        *gorm.DB
	events    *spaceevents.Dispatcher
	spaces    *spaces.Store
	members   *memberspace.Store
	groups    *atgrp.Store
	projector *Projector
	registry  *spacepolicy.Registry
	// changed is every AccessChanged emitted, in order.
	changed *[]habitat_syntax.SpaceURI
}

func setup(t *testing.T, d *gorm.DB, queue *jobs.Queue) fixture {
	t.Helper()
	events := spaceevents.New(queue)
	store := spaces_testutil.NewTestStore(t,
		spaces_testutil.WithDB(d), spaces_testutil.WithEvents(events))
	members := memberspace.NewStore(d, events)
	groups := atgrp.NewStore(d, store)
	registry, err := policies.NewRegistry(policies.Deps{
		Spaces:      store,
		Members:     members,
		MemberHooks: spacepolicy.NoHooks{},
		Managing:    managedspace.Disabled{},
		Groups:      groups,
	})
	require.NoError(t, err)
	projector := NewProjector(store, registry,
		func(tx *gorm.DB) GroupRoles { return groups.WithTx(tx) }, events)
	projector.Listen()
	changed := &[]habitat_syntax.SpaceURI{}
	events.AccessChanged.Sync(
		func(_ context.Context, _ *gorm.DB, e spaceevents.AccessChanged) error {
			*changed = append(*changed, e.Space)
			return nil
		},
	)
	return fixture{
		db: d, events: events, spaces: store, members: members, groups: groups,
		projector: projector, registry: registry, changed: changed,
	}
}

func (f fixture) createSpace(
	t *testing.T,
	authority syntax.DID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) habitat_syntax.SpaceURI {
	t.Helper()
	uri, err := f.spaces.CreateSpace(t.Context(), authority, "com.example.docs", skey, policy)
	require.NoError(t, err)
	return uri
}

func (f fixture) put(
	t *testing.T,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value map[string]any,
) {
	t.Helper()
	_, _, err := f.spaces.PutRecord(t.Context(), space, repo, collection, rkey,
		spaces_testutil.MustMarshalRecord(t, value))
	require.NoError(t, err)
}

// grants lists space's grant rows as "access kind subject[/type/skey] detail".
func (f fixture) grants(t *testing.T, space habitat_syntax.SpaceURI) []string {
	t.Helper()
	var rows []spaceGrant
	require.NoError(t, f.db.Scopes(habitat_syntax.InSpace(space)).Find(&rows).Error)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		subject := r.Subject
		if r.SubjectKind == SubjectSpace {
			subject += "/" + r.SubjectType + "/" + r.SubjectSkey
		}
		out = append(out, fmt.Sprintf("%s %s %s %s", r.Access, r.SubjectKind, subject, r.Detail))
	}
	slices.Sort(out)
	return out
}

func (f fixture) blocks(t *testing.T, space habitat_syntax.SpaceURI) []syntax.DID {
	t.Helper()
	var rows []spaceWriteBlock
	require.NoError(t, f.db.Scopes(habitat_syntax.InSpace(space)).Order("did").Find(&rows).Error)
	out := make([]syntax.DID, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Did)
	}
	return out
}

func (f fixture) assignees(t *testing.T) []string {
	t.Helper()
	var rows []roleAssignee
	require.NoError(t, f.db.Order("group_did, role, member").Find(&rows).Error)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, fmt.Sprintf("%s %s %s", r.GroupDid, r.Role, r.Member))
	}
	return out
}

func (f fixture) changes(space habitat_syntax.SpaceURI) int {
	n := 0
	for _, s := range *f.changed {
		if s == space {
			n++
		}
	}
	return n
}

func authorityRow(did syntax.DID) string { return "* user " + string(did) + " " }

func TestProjectorAuthorityRowOnCreate(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))
		require.Equal(t, 1, f.changes(space))
	})
}

func TestProjectorPolicySaveReprojects(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})
		before := f.changes(space)

		require.NoError(t, f.spaces.SetSpacePolicy(t.Context(), space,
			spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}))
		require.Equal(t, []string{authorityRow(owner), "read public  "}, f.grants(t, space))
		require.Equal(t, before+1, f.changes(space))
	})
}

func TestProjectorNoChangeEmitsNothing(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})
		public := spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true}
		require.NoError(t, f.spaces.SetSpacePolicy(t.Context(), space, public))
		after := f.changes(space)
		require.NoError(t, f.spaces.SetSpacePolicy(t.Context(), space, public))
		require.Equal(t, after, f.changes(space), "the same policy again changes nothing")
	})
}

func TestProjectorMemberListChange(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		ctx := t.Context()
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})

		require.NoError(t, f.members.PutMember(ctx, space, alice,
			memberspace.Member{Read: true, Write: true}))
		require.Equal(t, []string{
			authorityRow(owner),
			"create user did:plc:alice ", "delete user did:plc:alice ",
			"read user did:plc:alice ", "update user did:plc:alice ",
		}, f.grants(t, space))

		require.NoError(t, f.members.DeleteMember(ctx, space, alice))
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))

		// Under publicWrite, a member listed without write is spared.
		require.NoError(t, f.spaces.SetSpacePolicy(ctx, space,
			spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true}))
		require.NoError(t, f.members.PutMember(ctx, space, bob, memberspace.Member{Read: true}))
		require.Equal(t, []string{
			authorityRow(owner),
			"create public  ", "delete public  ", "read user did:plc:bob ", "update public  ",
		}, f.grants(t, space))
		require.Equal(t, []syntax.DID{bob}, f.blocks(t, space))

		require.NoError(t, f.members.DeleteMember(ctx, space, bob))
		require.Empty(t, f.blocks(t, space))
	})
}

func TestProjectorRelationRecordGrantsAndRevokes(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyRelationSpace})
		team := f.createSpace(t, owner, "team", spaces.Policy{Type: spaces.PolicyRelationSpace})

		require.NoError(t, d.Transaction(func(tx *gorm.DB) error {
			_, _, err := f.spaces.WithTx(tx).PutRecord(t.Context(), space, owner,
				habitat_syntax.UserRelationCollection, "a",
				spaces_testutil.MustMarshalRecord(t, map[string]any{
					"subject": string(alice), "access": []any{"read"},
				}))
			require.NoError(t, err)
			var n int64
			require.NoError(t, tx.Model(&spaceGrant{}).Where("subject = ?", alice).Count(&n).Error)
			require.Equal(t, int64(1), n, "the row is written in the record's transaction")
			return nil
		}))
		f.put(t, space, owner, habitat_syntax.SpaceRelationCollection, "t", map[string]any{
			"subject": team.String(), "subjectAccess": "read", "access": []any{"create"},
		})
		require.Equal(t, []string{
			authorityRow(owner),
			"create space did:plc:owner/com.example.docs/team read",
			"read user did:plc:alice ",
		}, f.grants(t, space))

		require.NoError(t, f.spaces.DeleteRecord(t.Context(), space, owner,
			habitat_syntax.UserRelationCollection, "a"))
		require.Equal(t, []string{
			authorityRow(owner),
			"create space did:plc:owner/com.example.docs/team read",
		}, f.grants(t, space))
	})
}

func TestProjectorIgnoresNonAuthorityRelationRecords(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyRelationSpace})
		before := f.changes(space)
		f.put(t, space, alice, habitat_syntax.UserRelationCollection, "self", map[string]any{
			"subject": string(alice), "access": []any{"manage:delete"},
		})
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))
		require.Equal(t, before, f.changes(space))
	})
}

func now() string { return time.Now().UTC().Format(time.RFC3339) }

func (f fixture) putRole(t *testing.T, role syntax.RecordKey) {
	t.Helper()
	f.put(t, atgrp.MembersSpace(group), group, atgrp.RoleCollection, role,
		map[string]any{"$type": atgrp.RoleCollection, "displayName": string(role)})
}

func (f fixture) putMembership(t *testing.T, member syntax.DID, roles ...string) {
	t.Helper()
	f.put(t, atgrp.MembersSpace(group), group, atgrp.MembershipCollection,
		syntax.RecordKey(member), map[string]any{
			"$type": atgrp.MembershipCollection, "roles": roles, "createdAt": now(),
		})
}

func TestProjectorMembershipAndRoleRecords(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		_, err := f.spaces.CreateSpace(t.Context(), group, habitat_syntax.AtgrpMembersSpaceType,
			"self", spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.NoError(t, err)
		f.putRole(t, "editor")
		f.putRole(t, "viewer")

		f.putMembership(t, alice, "editor")
		f.putMembership(t, bob, "viewer")
		require.Equal(t, []string{
			"did:plc:group editor did:plc:alice", "did:plc:group viewer did:plc:bob",
		}, f.assignees(t))

		f.putMembership(t, alice, "viewer")
		require.Equal(t, []string{
			"did:plc:group viewer did:plc:alice", "did:plc:group viewer did:plc:bob",
		}, f.assignees(t), "alice's roles moved from editor to viewer")

		require.NoError(t, f.spaces.DeleteRecord(t.Context(), atgrp.MembersSpace(group), group,
			atgrp.RoleCollection, "viewer"))
		require.Empty(t, f.assignees(t), "a deleted role is held by nobody")
	})
}

func TestProjectorRoleAssigneeChangeEmitsNothing(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		members, err := f.spaces.CreateSpace(t.Context(), group,
			habitat_syntax.AtgrpMembersSpaceType, "self",
			spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.NoError(t, err)
		f.putRole(t, "editor")
		before := len(*f.changed)
		f.putMembership(t, alice, "editor")
		require.NotEmpty(t, f.assignees(t))
		require.Len(t, *f.changed, before, "no space's grants changed")
		require.Equal(t, []string{authorityRow(group)}, f.grants(t, members))
	})
}

func TestProjectorDeleteSpaceKeepsDownstreamRows(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		a := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyRelationSpace})
		b := f.createSpace(t, owner, "b", spaces.Policy{Type: spaces.PolicyRelationSpace})
		f.put(t, b, owner, habitat_syntax.SpaceRelationCollection, "a", map[string]any{
			"subject": a.String(), "subjectAccess": "read", "access": []any{"read"},
		})
		before := f.changes(a)

		require.NoError(t, f.spaces.DeleteSpace(t.Context(), a))
		require.Empty(t, f.grants(t, a))
		require.Equal(t, before+1, f.changes(a))
		require.Equal(t, []string{
			authorityRow(owner), "read space did:plc:owner/com.example.docs/a read",
		}, f.grants(t, b), "the record that names a still exists")
	})
}

func TestProjectorDeleteThenRecreate(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a",
			spaces.Policy{Type: spaces.PolicyMemberSpace, PublicRead: true})
		require.NoError(t, f.spaces.DeleteSpace(t.Context(), space))
		require.Empty(t, f.grants(t, space))

		again := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.Equal(t, space, again)
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))
	})
}

func TestProjectorBadDataGrantsNothing(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyRelationSpace})
		f.put(t, space, owner, habitat_syntax.UserRelationCollection, "bad", map[string]any{
			"subject": "nobody", "access": []any{"read"},
		})
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))

		// A policy this host can't parse leaves the authority alone.
		require.NoError(t, d.Model(&struct{}{}).Table("spaces").
			Where("owner = ? AND skey = ?", owner, "a").
			Update("policy", `{"$type":"com.example.unknown"}`).Error)
		require.NoError(t, f.events.PolicyChanged.Emit(t.Context(), d,
			spaceevents.PolicyChanged{Space: space}))
		require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))
	})
}

func TestProjectorRollbackLeavesNothing(t *testing.T) {
	d := db_testutil.NewDB(t, models())
	require.NoError(t, jobs.Migrate(t.Context(), d))
	q, err := jobs.New(d)
	require.NoError(t, err)
	f := setup(t, d, q)
	f.events.AccessChanged.Async("test", func(context.Context, spaceevents.AccessChanged) error {
		return nil
	})
	space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyRelationSpace})
	var jobsBefore int64
	require.NoError(t, d.Table("river_job").Count(&jobsBefore).Error)

	errRollback := errors.New("roll back")
	err = d.Transaction(func(tx *gorm.DB) error {
		_, _, err := f.spaces.WithTx(tx).PutRecord(t.Context(), space, owner,
			habitat_syntax.UserRelationCollection, "a",
			spaces_testutil.MustMarshalRecord(t, map[string]any{
				"subject": string(alice), "access": []any{"read"},
			}))
		require.NoError(t, err)
		// The projector ran: the row and the dispatch job exist until rollback.
		var rows, jobsInTx int64
		require.NoError(t, tx.Model(&spaceGrant{}).Where("subject = ?", alice).
			Count(&rows).Error)
		require.Equal(t, int64(1), rows)
		require.NoError(t, tx.Table("river_job").Count(&jobsInTx).Error)
		require.Greater(t, jobsInTx, jobsBefore, "AccessChanged was dispatched in the tx")
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Equal(t, []string{authorityRow(owner)}, f.grants(t, space))
	var jobsAfter int64
	require.NoError(t, d.Table("river_job").Count(&jobsAfter).Error)
	require.Equal(t, jobsBefore, jobsAfter, "no AccessChanged was dispatched")
}

func TestProjectorProjectAllRebuilds(t *testing.T) {
	dialects(t, func(t *testing.T, d *gorm.DB) {
		f := setup(t, d, nil)
		ctx := t.Context()
		a := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})
		require.NoError(t, f.members.PutMember(ctx, a, alice, memberspace.Member{Read: true}))
		b := f.createSpace(t, owner, "b", spaces.Policy{Type: spaces.PolicyRelationSpace})
		f.put(t, b, owner, habitat_syntax.UserRelationCollection, "x", map[string]any{
			"subject": string(bob), "relation": "writer",
		})
		_, err := f.spaces.CreateSpace(ctx, group, habitat_syntax.AtgrpMembersSpaceType,
			"self", spaces.Policy{Type: spaces.PolicyPersonalSpace})
		require.NoError(t, err)
		f.putRole(t, "editor")
		f.putMembership(t, alice, "editor")

		wantA, wantB, wantRoles := f.grants(t, a), f.grants(t, b), f.assignees(t)
		for _, m := range Models() {
			require.NoError(t, d.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(m).Error)
		}
		require.Empty(t, f.grants(t, a))
		// Rows of a space and a group that no longer exist are dropped.
		gone := uri(owner, "gone")
		seed(t, d, userGrant(gone, read, alice),
			&spaceWriteBlock{Space: habitat_syntax.ToModel(gone), Did: bob},
			&roleAssignee{GroupDid: "did:plc:gonegroup", Role: "editor", Member: bob})

		require.NoError(t, d.Transaction(func(tx *gorm.DB) error {
			return f.projector.ProjectAll(ctx, tx)
		}))
		require.Empty(t, f.grants(t, gone))
		require.Empty(t, f.blocks(t, gone))
		require.Equal(t, wantA, f.grants(t, a))
		require.Equal(t, wantB, f.grants(t, b))
		require.Equal(t, wantRoles, f.assignees(t))
	})
}

// Two member writes on one memberspace in concurrent transactions both
// succeed, and the rows end up granting both members.
func TestProjectorConcurrentMemberWritesPostgres(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Postgres")
	}
	d := keyvaltest.NewDB(t)
	require.NoError(t, db.Migrate(t.Context(), d, nil, models()))
	f := setup(t, d, nil)
	ctx := t.Context()
	space := f.createSpace(t, owner, "a", spaces.Policy{Type: spaces.PolicyMemberSpace})

	tx1 := d.Begin()
	require.NoError(t, tx1.Error)
	require.NoError(t, f.members.WithTx(tx1).PutMember(ctx, space, alice,
		memberspace.Member{Read: true}))
	second := make(chan error, 1)
	go func() {
		second <- f.members.PutMember(ctx, space, bob, memberspace.Member{Read: true})
	}()
	// Commit only once the second write is waiting on the first.
	require.Eventually(t, func() bool {
		var waiting int64
		require.NoError(t, d.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).
			Scan(&waiting).Error)
		return waiting > 0
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, tx1.Commit().Error)
	require.NoError(t, <-second)
	require.Equal(t, []string{
		authorityRow(owner), "read user did:plc:alice ", "read user did:plc:bob ",
	}, f.grants(t, space))
}
