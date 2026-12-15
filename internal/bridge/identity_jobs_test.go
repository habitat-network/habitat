package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/spaces"
	spaces_testutil "github.com/habitat-network/habitat/internal/spaces/testutil"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var memberChangedKind = bridge.MemberChangedArgs{}.Kind() //nolint:gochecknoglobals // test constant

// jobArgs returns the args of every job of kind, in any state, oldest first.
func jobArgs[T any](t *testing.T, env *bridgetest.Env, kind string) []T {
	t.Helper()
	res, err := env.Queue.Client().JobList(t.Context(),
		river.NewJobListParams().Kinds(kind).First(1000))
	require.NoError(t, err)
	out := make([]T, 0, len(res.Jobs))
	for _, j := range res.Jobs {
		var args T
		require.NoError(t, json.Unmarshal(j.EncodedArgs, &args))
		out = append(out, args)
	}
	return out
}

func memberJobs(t *testing.T, env *bridgetest.Env) []bridge.MemberChangedArgs {
	t.Helper()
	return jobArgs[bridge.MemberChangedArgs](t, env, memberChangedKind)
}

func identityJobs(t *testing.T, env *bridgetest.Env) []bridge.IdentityArgs {
	t.Helper()
	return jobArgs[bridge.IdentityArgs](t, env, bridge.IdentityArgs{}.Kind())
}

// clearJobs deletes every job of kind: those the environment's own setup
// inserted, for one.
func clearJobs(t *testing.T, env *bridgetest.Env, kind string) {
	t.Helper()
	res, err := env.Queue.Client().JobList(t.Context(),
		river.NewJobListParams().Kinds(kind).First(1000))
	require.NoError(t, err)
	for _, j := range res.Jobs {
		_, err := env.Queue.Client().JobDelete(t.Context(), j.ID)
		require.NoError(t, err)
	}
}

// runQueued runs, through h's host, every queued job of kind, as River
// would, and deletes it, so that the test runs the job the observer
// inserted rather than one it made up.
func runQueued(t *testing.T, h *harness, kind string) {
	t.Helper()
	res, err := h.queue.Client().JobList(t.Context(),
		river.NewJobListParams().Kinds(kind).First(1000))
	require.NoError(t, err)
	require.NotEmpty(t, res.Jobs, "no %s job queued", kind)
	for _, j := range res.Jobs {
		var args bridge.MemberChangedArgs
		require.NoError(t, json.Unmarshal(j.EncodedArgs, &args))
		require.NoError(t, h.run(args))
		_, err := h.queue.Client().JobDelete(t.Context(), j.ID)
		require.NoError(t, err)
	}
}

// afterQuery calls fn once, right after the next query of table on db once
// armed: a change made while a job runs, between two of its reads. Queries
// of db and every session made from it are watched.
func afterQuery(t *testing.T, db *gorm.DB, table string, fn func()) (arm func()) {
	t.Helper()
	var armed atomic.Bool
	name := "test:after-query-" + table
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(name,
		func(tx *gorm.DB) {
			if tx.Statement.Table == table && armed.CompareAndSwap(true, false) {
				fn()
			}
		}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
	return func() { armed.Store(true) }
}

// notifyFunc is a bridge.ReadersNotifier that calls itself.
type notifyFunc func(ctx context.Context, space habitat_syntax.SpaceURI)

func (f notifyFunc) NotifyReadersChanged(ctx context.Context, space habitat_syntax.SpaceURI) {
	f(ctx, space)
}

// TestObserverEnqueuesMemberChangedInTx pins that every way a membership is
// created or deleted inserts its job in the membership's transaction: a
// write rolled back leaves none.
func TestObserverEnqueuesMemberChangedInTx(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	clearJobs(t, env, memberChangedKind)
	dee := env.Dee.DID

	errRollback := errors.New("roll back")
	err := env.DB.Transaction(func(tx *gorm.DB) error {
		require.NoError(t, env.Groups.WithTx(tx).Admit(ctx, env.Group, dee))
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
	require.Empty(t, memberJobs(t, env), "a membership rolled back tells nobody")

	for _, tc := range []struct {
		name   string
		change func()
		joined bool
	}{
		{"admit", func() { require.NoError(t, env.Groups.Admit(ctx, env.Group, dee)) }, true},
		{"leave", func() { require.NoError(t, env.Groups.Leave(ctx, env.Group, dee)) }, false},
		{"create", func() {
			_, err := env.Groups.CreateMembership(ctx, env.Group, dee, nil)
			require.NoError(t, err)
		}, true},
		{"delete", func() {
			require.NoError(t, env.Groups.DeleteMembership(ctx, env.Group, dee))
		}, false},
	} {
		tc.change()
		require.Equal(t,
			[]bridge.MemberChangedArgs{{Group: env.Group, Member: dee, Joined: tc.joined}},
			memberJobs(t, env), tc.name)
		clearJobs(t, env, memberChangedKind)
	}
}

func TestObserverIgnoresRoleChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	env := bridgetest.NewEnv(t)
	clearJobs(t, env, memberChangedKind)
	k := env.Kit()
	role, err := k.Roles().Ensure(ctx, "readers")
	require.NoError(t, err)
	ana := resolve(t, k, env.Ana)
	require.NoError(t, k.Roles().Assign(ctx, ana, role))
	require.NoError(t, k.Roles().Unassign(ctx, ana.DID(), role))
	require.Empty(t, memberJobs(t, env), "a role change changes nobody's membership")
}

// TestObserverIgnoresForeignMemberships pins the members-space filter: a
// membership record tells the bridge of a member only when the group writes
// it in its own members space, here.
func TestObserverIgnoresForeignMemberships(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	membership := func(t *testing.T) spaces.Write {
		return spaces.Write{
			Action: spaces.WriteCreate, Collection: atgrp.MembershipCollection,
			Rkey: "did:plc:dee",
			Value: spaces_testutil.MustMarshalRecord(t, map[string]any{
				"$type": atgrp.MembershipCollection, "roles": []string{"member"},
				"createdAt": "2026-12-14T10:00:00.000Z",
			}),
		}
	}
	write := func(t *testing.T, env *bridgetest.Env, space habitat_syntax.SpaceURI, repo syntax.DID) {
		t.Helper()
		_, err := env.Spaces.ApplyWrites(ctx, space, repo, []spaces.Write{membership(t)})
		require.NoError(t, err)
	}
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, env *bridgetest.Env)
	}{
		{"a member, in the group's members space", func(t *testing.T, env *bridgetest.Env) {
			write(t, env, atgrp.MembersSpace(env.Group), env.Ana.DID)
		}},
		{"the group, in another space", func(t *testing.T, env *bridgetest.Env) {
			docs, err := env.Spaces.CreateSpace(ctx, env.Group, "network.habitat.docs", "x",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			write(t, env, docs, env.Group)
		}},
		{"the group, in a members space with another key", func(t *testing.T, env *bridgetest.Env) {
			other, err := env.Spaces.CreateSpace(ctx, env.Group, atgrp.MembersSpaceType, "other",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			write(t, env, other, env.Group)
		}},
		{"a user, in a space of their own", func(t *testing.T, env *bridgetest.Env) {
			own, err := env.Spaces.CreateSpace(ctx, env.Ana.DID, "network.habitat.docs", "self",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			write(t, env, own, env.Ana.DID)
		}},
		{"a user, in a members space of their own", func(t *testing.T, env *bridgetest.Env) {
			// The look-alike: a members space under the user's own DID
			// (which only group provisioning may create) makes the user a
			// group as IsGroup has it. The user has no connection, so
			// nothing is told.
			own, err := env.Spaces.CreateSpace(ctx, env.Ana.DID, atgrp.MembersSpaceType, "self",
				spaces.Policy{Type: spaces.PolicyMemberSpace})
			require.NoError(t, err)
			require.Equal(t, atgrp.MembersSpace(env.Ana.DID), own)
			write(t, env, own, env.Ana.DID)
		}},
		{"a group's members space hosted elsewhere", func(t *testing.T, env *bridgetest.Env) {
			const remote syntax.DID = "did:plc:elsewhere"
			write(t, env, atgrp.MembersSpace(remote), remote)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := bridgetest.NewEnv(t)
			clearJobs(t, env, memberChangedKind)
			tc.write(t, env)
			require.Empty(t, memberJobs(t, env))
		})
	}
}

// TestObserverClearingMembersSpaceTellsEveryMembership pins that a repo
// clear (and so an import) of a group's members space is observed like any
// batch: one job per membership it deletes.
func TestObserverClearingMembersSpaceTellsEveryMembership(t *testing.T) {
	t.Parallel()
	env := bridgetest.NewEnv(t)
	clearJobs(t, env, memberChangedKind)
	require.NoError(t, env.Spaces.ClearRepo(t.Context(), atgrp.MembersSpace(env.Group), env.Group))
	var want []bridge.MemberChangedArgs
	for _, did := range []syntax.DID{env.Admin, env.Ana.DID, env.Bo.DID, env.Cy.DID, env.Eve.DID} {
		want = append(want, bridge.MemberChangedArgs{Group: env.Group, Member: did})
	}
	require.ElementsMatch(t, want, memberJobs(t, env))
}

// TestMemberLeftRevokesThenTells pins the order of a leave: the grants go
// first, then the connections watching the member's linked principals are
// told.
func TestMemberLeftRevokesThenTells(t *testing.T) {
	env := bridgetest.NewEnv(t)
	var mu sync.Mutex
	var identityJobsAtRevoke []int
	env.Deps.ReadersChanged = notifyFunc(func(context.Context, habitat_syntax.SpaceURI) {
		mu.Lock()
		defer mu.Unlock()
		identityJobsAtRevoke = append(identityJobsAtRevoke, len(identityJobs(t, env)))
	})
	s := &stub{}
	host := bridgetest.NewHost(t, env, env.Deps, newAllStub(s))
	h := &harness{t: t, env: env, stub: s, clock: host.Clock, queue: host.Queue, host: host.Host}
	ctx, k := t.Context(), env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	// Resolving Ana links her email to her.
	require.NoError(t, k.Members(uri).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	require.NoError(t, k.Identity().Watch(ctx, emailOf(env.Ana), "general"))
	clearJobs(t, env, memberChangedKind)
	mu.Lock()
	identityJobsAtRevoke = nil
	mu.Unlock()

	env.RemoveMember(env.Ana.DID)
	runQueued(t, h, memberChangedKind)
	require.Equal(t, []int{0}, identityJobsAtRevoke, "revoked before anyone was told")
	require.Equal(t,
		[]bridge.IdentityArgs{{Connection: env.Conn.ID, Principal: emailOf(env.Ana)}},
		identityJobs(t, env))
	require.Empty(t, grantRows(t, env))
	require.False(t, env.CanRead(env.Ana.DID, uri))
}

// TestLeaveJobKeepsGrantsMadeAfterRejoin pins that a leave job that runs
// after the member rejoined revokes only what was granted under the
// membership that ended: a connector that granted again since keeps its
// grants.
func TestLeaveJobKeepsGrantsMadeAfterRejoin(t *testing.T) {
	for _, regrant := range []bool{false, true} {
		name := map[bool]string{false: "not granted again", true: "granted again"}[regrant]
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, newAllStub)
			ctx, env, k := t.Context(), h.env, h.env.Kit()
			listed := createSpace(t, k, "listed", memberPolicy())
			org := createSpace(t, k, "org", atgrpPolicyFor(bridge.RoleID(env.Conn.ID, "readers")))
			role, err := k.Roles().Ensure(ctx, "readers")
			require.NoError(t, err)
			grant := func() {
				ana := resolve(t, k, env.Ana)
				require.NoError(t, k.Members(listed).Put(ctx, []bridge.Member{ana}))
				require.NoError(t, k.Roles().Assign(ctx, ana, role))
			}
			grant()
			env.RemoveMember(env.Ana.DID)
			env.AddMember(env.Ana.DID)
			if regrant {
				grant()
			}

			require.NoError(t, h.run(bridge.MemberChangedArgs{
				Group: env.Group, Member: env.Ana.DID, Joined: false,
			}))
			require.Equal(t, regrant, env.CanRead(env.Ana.DID, listed))
			require.Equal(t, regrant, env.CanRead(env.Ana.DID, org))
			if regrant {
				require.Len(t, grantRows(t, env), 2)
			} else {
				require.Empty(t, grantRows(t, env))
			}
		})
	}
}

// TestLeaveDropsFormerMemberFromSearchReaders pins the leave end to end, from
// the membership's deletion to search: the job the observer inserted revokes
// the former member's grants, search is told of the space, and the readers
// it would recompute leave them out, after they rejoin too.
func TestLeaveDropsFormerMemberFromSearchReaders(t *testing.T) {
	r := newReadersHarness(t)
	ctx, env := t.Context(), r.env
	k := env.Kit()
	require.NoError(t, k.Members(r.a).Put(ctx, []bridge.Member{
		resolve(t, k, env.Ana), resolve(t, k, env.Bo),
	}))
	clearJobs(t, env, memberChangedKind)
	r.log.take()
	readers := func() []syntax.DID {
		audience, err := env.Enforcer.Readers(ctx, r.a)
		require.NoError(t, err)
		return audience.Users
	}

	env.RemoveMember(env.Ana.DID)
	runQueued(t, r.harness, memberChangedKind)
	require.Equal(t, []habitat_syntax.SpaceURI{r.a}, r.log.take())
	require.ElementsMatch(t, []syntax.DID{env.Bo.DID, env.Group}, readers())

	env.AddMember(env.Ana.DID)
	runQueued(t, r.harness, memberChangedKind)
	require.ElementsMatch(t, []syntax.DID{env.Bo.DID, env.Group}, readers(),
		"a member who rejoined reads nothing until a connector grants again")
}

// TestIdentityJobComputesResolutionAtRunTime pins that a bridge_identity
// job resolves its principal when it runs: a link removed after the job was
// inserted resolves to nobody.
func TestIdentityJobComputesResolutionAtRunTime(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	require.NoError(t, env.Kit().Identity().Watch(ctx, slackU1, "room"))
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))
	require.NoError(t, h.run(bridge.LinkChangedArgs{Group: env.Group, Principal: slackU1}))
	require.Equal(t,
		[]bridge.IdentityArgs{{Connection: env.Conn.ID, Principal: slackU1}},
		identityJobs(t, env))

	require.NoError(t, env.Links.Delete(ctx, env.Group, slackU1))
	var got []bridge.IdentityChange
	h.stub.onIdentity = func(_ context.Context, _ *bridge.Kit, c bridge.IdentityChange) error {
		got = append(got, c)
		return nil
	}
	require.NoError(t, h.run(bridge.IdentityArgs{Connection: env.Conn.ID, Principal: slackU1}))
	require.Equal(t, []bridge.IdentityChange{{Principal: slackU1, Tags: []string{"room"}}}, got)
}

// The jobs below are unique by args while running, so a change that commits
// while one runs is skipped as its duplicate: the running job sees the
// change at its end, and asks to run again at once.

func TestIdentityJobRunsAgainForAChangeWhileItRan(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	require.NoError(t, env.Kit().Identity().Watch(ctx, slackU1, "room"))
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))
	var told []syntax.DID
	h.stub.onIdentity = func(ctx context.Context, _ *bridge.Kit, c bridge.IdentityChange) error {
		told = append(told, c.Member)
		if len(told) == 1 {
			// Bo signs in to the same account meanwhile.
			require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Bo.DID)))
		}
		return nil
	}
	args := bridge.IdentityArgs{Connection: env.Conn.ID, Principal: slackU1}
	require.Zero(t, snoozedFor(t, h.run(args)))
	require.NoError(t, h.run(args))
	require.Equal(t, []syntax.DID{env.Ana.DID, env.Bo.DID}, told)
}

// tellsConnector requires that the job run since the identity jobs were
// last cleared inserted one for the environment's connection and p, and
// that running it tells the connector want, then clears them again.
func tellsConnector(t *testing.T, h *harness, p bridge.Principal, want bridge.IdentityChange) {
	t.Helper()
	require.Equal(t,
		[]bridge.IdentityArgs{{Connection: h.env.Conn.ID, Principal: p}},
		identityJobs(t, h.env), "the connector is told again")
	var got []bridge.IdentityChange
	h.stub.onIdentity = func(_ context.Context, _ *bridge.Kit, c bridge.IdentityChange) error {
		got = append(got, c)
		return nil
	}
	require.NoError(t, h.run(bridge.IdentityArgs{Connection: h.env.Conn.ID, Principal: p}))
	require.Equal(t, []bridge.IdentityChange{want}, got)
	clearJobs(t, h.env, bridge.IdentityArgs{}.Kind())
}

func TestLinkChangedJobRunsAgainForAChangeWhileItRan(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	require.NoError(t, env.Kit().Identity().Watch(ctx, slackU1, "room"))
	require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Ana.DID)))
	arm := afterQuery(t, env.DB, "identity_links", func() {
		// Bo signs in to the same account meanwhile.
		require.NoError(t, env.Links.Put(ctx, newLink(env, slackU1, env.Bo.DID)))
	})
	args := bridge.LinkChangedArgs{Group: env.Group, Principal: slackU1}
	arm()
	require.Zero(t, snoozedFor(t, h.run(args)))
	clearJobs(t, env, bridge.IdentityArgs{}.Kind())
	require.NoError(t, h.run(args))
	tellsConnector(t, h, slackU1, bridge.IdentityChange{
		Principal: slackU1, Tags: []string{"room"}, Member: env.Bo.DID, Resolved: true,
	})
}

func TestMemberJoinedJobRunsAgainForALeaveWhileItRan(t *testing.T) {
	h := newHarness(t, newAllStub)
	env := h.env
	resolve(t, env.Kit(), env.Ana) // links her email
	require.NoError(t, env.Kit().Identity().Watch(t.Context(), emailOf(env.Ana), "room"))
	arm := afterQuery(t, env.DB, "identity_links", func() { env.RemoveMember(env.Ana.DID) })
	args := bridge.MemberChangedArgs{Group: env.Group, Member: env.Ana.DID, Joined: true}
	arm()
	require.Zero(t, snoozedFor(t, h.run(args)))
	clearJobs(t, env, bridge.IdentityArgs{}.Kind())
	require.NoError(t, h.run(args))
	tellsConnector(t, h, emailOf(env.Ana), bridge.IdentityChange{
		Principal: emailOf(env.Ana), Tags: []string{"room"},
	})
}

func TestMemberLeftJobRunsAgainForAChangeWhileItRan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(env *bridgetest.Env, space habitat_syntax.SpaceURI)
		// member: Ana is a member at the end, and her email resolves.
		member bool
	}{
		{"rejoined", func(env *bridgetest.Env, _ habitat_syntax.SpaceURI) {
			env.AddMember(env.Ana.DID)
		}, true},
		{"rejoined, granted and left again", func(
			env *bridgetest.Env, space habitat_syntax.SpaceURI,
		) {
			env.AddMember(env.Ana.DID)
			k := env.Kit()
			require.NoError(t, k.Members(space).Put(t.Context(),
				[]bridge.Member{resolve(t, k, env.Ana)}))
			env.RemoveMember(env.Ana.DID)
		}, false},
	} {
		change := tc.change
		t.Run(tc.name, func(t *testing.T) {
			env := bridgetest.NewEnv(t)
			var once sync.Once
			var space habitat_syntax.SpaceURI
			env.Deps.ReadersChanged = notifyFunc(func(context.Context, habitat_syntax.SpaceURI) {
				once.Do(func() { change(env, space) })
			})
			s := &stub{}
			host := bridgetest.NewHost(t, env, env.Deps, newAllStub(s))
			h := &harness{
				t: t, env: env, stub: s, clock: host.Clock, queue: host.Queue, host: host.Host,
			}
			k := env.Kit()
			space = createSpace(t, k, "general", memberPolicy())
			require.NoError(t, k.Members(space).Put(t.Context(),
				[]bridge.Member{resolve(t, k, env.Ana)}))
			require.NoError(t, k.Identity().Watch(t.Context(), emailOf(env.Ana), "room"))
			env.RemoveMember(env.Ana.DID)

			args := bridge.MemberChangedArgs{Group: env.Group, Member: env.Ana.DID}
			require.Zero(t, snoozedFor(t, h.run(args)))
			clearJobs(t, env, bridge.IdentityArgs{}.Kind())
			require.NoError(t, h.run(args))
			want := bridge.IdentityChange{Principal: emailOf(env.Ana), Tags: []string{"room"}}
			if tc.member {
				want.Member, want.Resolved = env.Ana.DID, true
			}
			tellsConnector(t, h, emailOf(env.Ana), want)
			require.Empty(t, grantRows(t, env))
			require.False(t, env.CanRead(env.Ana.DID, space))
		})
	}
}

// TestMixedCaseWatchIsTold pins that a watch is keyed by the normalized
// principal: a connector that watches an email as the source spells it is
// still told when the group's link of that email changes, under the
// normalized principal.
func TestMixedCaseWatchIsTold(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	mixed := bridge.Principal{Kind: bridge.PrincipalEmail, Value: "Ana@ACME.test"}
	require.NoError(t, env.Kit().Identity().Watch(ctx, mixed, "room"))
	clearJobs(t, env, bridge.IdentityArgs{}.Kind())

	require.NoError(t, env.DB.Transaction(func(tx *gorm.DB) error {
		return h.host.IdentityChanged(ctx, tx, env.Group, emailOf(env.Ana))
	}))
	tellsConnector(t, h, emailOf(env.Ana), bridge.IdentityChange{
		Principal: emailOf(env.Ana), Tags: []string{"room"}, Member: env.Ana.DID, Resolved: true,
	})

	require.NoError(t, env.Kit().Identity().Unwatch(ctx, mixed, "room"))
	var n int64
	require.NoError(t, env.DB.Model(&bridge.Watch{}).Count(&n).Error)
	require.Zero(t, n, "unwatching the mixed-case spelling removes the watch")
}

func TestWatchRefusesInvalidPrincipal(t *testing.T) {
	env := bridgetest.NewEnv(t)
	k := env.Kit()
	bad := bridge.Principal{Kind: bridge.PrincipalEmail, Value: "not an email"}
	require.ErrorIs(t, k.Identity().Watch(t.Context(), bad, "t"), bridge.ErrInvalidPrincipal)
	require.ErrorIs(t, k.Identity().Unwatch(t.Context(), bad, "t"), bridge.ErrInvalidPrincipal)
}
