package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

// stub is a connector whose passes record their calls and do what the test
// sets. Which passes a connector has is its type: see the *Stub types.
type stub struct {
	mu      sync.Mutex
	calls   []string
	mapping int
	checks  []bridge.Check

	onAccess, onCrawl, onFull, onPrune func(ctx context.Context, k *bridge.Kit) error
	onIdentity                         func(ctx context.Context, k *bridge.Kit, c bridge.IdentityChange) error
}

func (s *stub) record(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, name)
}

func (s *stub) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (s *stub) setMapping(v int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mapping = v
}

func (s *stub) pass(
	ctx context.Context, k *bridge.Kit, name string,
	f func(context.Context, *bridge.Kit) error,
) error {
	s.record(name)
	if f == nil {
		return nil
	}
	return f(ctx, k)
}

type baseStub struct{ s *stub }

func (b baseStub) Source() string { return bridgetest.SourceName }
func (b baseStub) SpaceTypes() []syntax.NSID {
	return []syntax.NSID{bridgetest.ChannelType, bridgetest.FolderType}
}

func (b baseStub) MappingVersion() int {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	return b.s.mapping
}

func (b baseStub) SettingsSchema() json.RawMessage { return nil }

func (b baseStub) Validate(context.Context, *bridge.Kit) []bridge.Check {
	b.s.record("validate")
	return b.s.checks
}

type accessPart struct{ s *stub }

func (p accessPart) SyncAccess(ctx context.Context, k *bridge.Kit) error {
	return p.s.pass(ctx, k, "access", p.s.onAccess)
}

type crawlPart struct{ s *stub }

func (p crawlPart) CrawlChanges(ctx context.Context, k *bridge.Kit) error {
	return p.s.pass(ctx, k, "crawl", p.s.onCrawl)
}

type fullPart struct{ s *stub }

func (p fullPart) CrawlAll(ctx context.Context, k *bridge.Kit) error {
	return p.s.pass(ctx, k, "full", p.s.onFull)
}

type prunePart struct{ s *stub }

func (p prunePart) Prune(ctx context.Context, k *bridge.Kit) error {
	return p.s.pass(ctx, k, "prune", p.s.onPrune)
}

type identityPart struct{ s *stub }

func (p identityPart) IdentityChanged(
	ctx context.Context, k *bridge.Kit, c bridge.IdentityChange,
) error {
	p.s.record("identity")
	if p.s.onIdentity == nil {
		return nil
	}
	return p.s.onIdentity(ctx, k, c)
}

// allStub has every pass.
type allStub struct {
	baseStub
	accessPart
	crawlPart
	fullPart
	prunePart
	identityPart
}

// fullOnlyStub has no incremental crawl.
type fullOnlyStub struct {
	baseStub
	accessPart
	fullPart
	prunePart
}

// backfillStub has only a full crawl: the schedule inserts nothing that
// waits in front of it.
type backfillStub struct {
	baseStub
	fullPart
}

// crawlStub has only an incremental crawl.
type crawlStub struct {
	baseStub
	crawlPart
}

func newAllStub(s *stub) bridge.Connector {
	return allStub{
		baseStub{s},
		accessPart{s},
		crawlPart{s},
		fullPart{s},
		prunePart{s},
		identityPart{s},
	}
}

func newFullOnlyStub(s *stub) bridge.Connector {
	return fullOnlyStub{baseStub{s}, accessPart{s}, fullPart{s}, prunePart{s}}
}

func newBackfillStub(s *stub) bridge.Connector { return backfillStub{baseStub{s}, fullPart{s}} }

func newCrawlStub(s *stub) bridge.Connector { return crawlStub{baseStub{s}, crawlPart{s}} }

// harness is a bridgetest.Env with a host running a stub connector, on a
// River queue that only runs if the test calls runQueue.
type harness struct {
	t     *testing.T
	env   *bridgetest.Env
	stub  *stub
	clock *bridgetest.Clock
	queue *jobs.Queue
	host  *bridge.Host
}

func newHarness(
	t *testing.T, connector func(*stub) bridge.Connector, opts ...bridge.HostOption,
) *harness {
	t.Helper()
	env := bridgetest.NewEnv(t)
	s := &stub{}
	h := bridgetest.NewHost(t, env, env.Deps, connector(s), opts...)
	return &harness{t: t, env: env, stub: s, clock: h.Clock, queue: h.Queue, host: h.Host}
}

// runQueue works the queue until the test ends.
func (h *harness) runQueue() {
	ctx, stop := context.WithCancel(h.t.Context())
	done := make(chan error, 1)
	go func() { done <- h.queue.Run(ctx) }()
	h.t.Cleanup(func() {
		stop()
		require.ErrorIs(h.t, <-done, context.Canceled)
	})
}

func (h *harness) run(args bridge.JobArgs) error {
	return h.host.RunNow(h.t.Context(), args)
}

func (h *harness) conn(id bridge.ConnectionID) bridge.Connection {
	h.t.Helper()
	c, err := h.env.Store.GetConnection(h.t.Context(), id)
	require.NoError(h.t, err)
	return c
}

func (h *harness) set(id bridge.ConnectionID, updates map[string]any) {
	h.t.Helper()
	require.NoError(h.t,
		h.env.DB.Model(&bridge.Connection{}).Where("id = ?", id).Updates(updates).Error)
}

// jobsFor returns the River jobs of kind for connection id, in any state.
func (h *harness) jobsFor(kind string, id bridge.ConnectionID) []*rivertype.JobRow {
	h.t.Helper()
	res, err := h.queue.Client().JobList(h.t.Context(),
		river.NewJobListParams().Kinds(kind).First(1000))
	require.NoError(h.t, err)
	var out []*rivertype.JobRow
	for _, j := range res.Jobs {
		var args struct {
			Connection bridge.ConnectionID `json:"connection"`
		}
		require.NoError(h.t, json.Unmarshal(j.EncodedArgs, &args))
		if args.Connection == id {
			out = append(out, j)
		}
	}
	return out
}

func snoozedFor(t *testing.T, err error) time.Duration {
	t.Helper()
	var snooze *river.JobSnoozeError
	require.ErrorAs(t, err, &snooze)
	return snooze.Duration
}

func requireCancelled(t *testing.T, err error) {
	t.Helper()
	var cancel *rivertype.JobCancelError
	require.ErrorAs(t, err, &cancel)
}

// writeItem writes a document for externalID in the space of key, creating
// the space.
func writeItem(ctx context.Context, k *bridge.Kit, key, externalID string) error {
	space, err := k.Spaces().Create(ctx, bridgetest.ChannelType, key, memberPolicy(), info(key))
	if err != nil {
		return err
	}
	_, err = k.Records(space).PutDocument(ctx, externalID, doc(externalID, ""), bridge.Origin{})
	return err
}

func hasItem(t *testing.T, env *bridgetest.Env, externalID string) bool {
	t.Helper()
	rows, err := env.Kit().Items().Get(t.Context(), externalID)
	require.NoError(t, err)
	return len(rows) > 0
}

func TestFullCrawlRunsInSlices(t *testing.T) {
	// Every slice ends at the connector's first check.
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "gone"))

	// Each slice writes one item, then stops if its slice is over; the third
	// finishes without asking.
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		for {
			var done int
			if _, err := k.State().Get(ctx, "done", &done); err != nil {
				return err
			}
			if done == 3 {
				return nil
			}
			if err := writeItem(ctx, k, "s", "item-"+string(rune('a'+done))); err != nil {
				return err
			}
			if err := k.State().Set(ctx, "done", done+1); err != nil {
				return err
			}
			if done+1 < 3 && k.SliceDone() {
				return nil
			}
		}
	}

	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})),
		"a slice that ended goes to the back of the queue at once")
	require.True(t, hasItem(t, h.env, "gone"), "no sweep before the crawl completes")

	// A crawl waiting in River goes first: the full crawl yields to it.
	res, err := h.queue.Insert(ctx, bridge.CrawlArgs{Connection: id}, nil)
	require.NoError(t, err)
	require.Equal(t, 30*time.Second, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	require.Equal(t, 1, h.stub.count("full"))
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.Equal(t, 1, h.stub.count("crawl"))
	_, err = h.queue.Client().JobCancel(ctx, res.Job.ID)
	require.NoError(t, err)

	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	require.True(t, hasItem(t, h.env, "gone"))
	require.Nil(t, h.conn(id).LastFullAt)

	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.Equal(t, 3, h.stub.count("full"))
	require.False(t, hasItem(t, h.env, "gone"), "the completed crawl swept what it did not see")
	for _, item := range []string{"item-a", "item-b", "item-c"} {
		require.True(t, hasItem(t, h.env, item))
	}
	require.NotNil(t, h.conn(id).LastFullAt)
	require.Equal(t, bridge.QueueBackfill, bridge.FullArgs{}.InsertOpts().Queue)
}

func TestFullCrawlSweepsOnlyWhenComplete(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	for _, item := range []string{"a", "b", "c"} {
		require.NoError(t, writeItem(ctx, h.env.Kit(), "s", item))
	}
	partial := true
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		for _, item := range []string{"a", "b"} {
			if err := k.Items().Touch(ctx, item, gen); err != nil {
				return err
			}
		}
		if partial {
			// 20 touches, 3 failures: over a tenth failed.
			for i := range 18 {
				if err := k.Items().Touch(ctx, "x"+string(rune('a'+i)), gen); err != nil {
					return err
				}
			}
			for _, f := range []string{"xa", "xb", "xc"} {
				k.Fail(bridge.Failure{ExternalID: f, Reason: "unreadable"})
			}
			if !k.Partial() {
				return errors.New("expected a partial run")
			}
		}
		return nil
	}

	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "c"), "a partial crawl deletes nothing")
	require.Nil(t, h.conn(id).LastFullAt)

	partial = false
	h.stub.setMapping(4)
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "a"))
	require.True(t, hasItem(t, h.env, "b"))
	require.False(t, hasItem(t, h.env, "c"))
	conn := h.conn(id)
	require.NotNil(t, conn.LastFullAt)
	require.Equal(t, 4, conn.FullMappingVersion)
}

func TestScheduleInsertsDueJobs(t *testing.T) {
	h := newHarness(t, newAllStub)
	id, now := h.env.Conn.ID, h.clock.Now()
	h.set(id, map[string]any{
		"last_access_at": now.Add(-11 * time.Minute),
		"last_crawl_at":  now.Add(-time.Minute),
		"last_prune_at":  now,
		"last_full_at":   now,
	})
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	access := h.jobsFor(bridge.AccessArgs{}.Kind(), id)
	require.Len(t, access, 1)
	require.Equal(t, bridge.QueueAccess, access[0].Queue)
	require.Empty(t, h.jobsFor(bridge.CrawlArgs{}.Kind(), id))
	require.Empty(t, h.jobsFor(bridge.PruneArgs{}.Kind(), id))
	require.Empty(t, h.jobsFor(bridge.FullArgs{}.Kind(), id))

	// The next tick finds the access job still waiting: no duplicate.
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Len(t, h.jobsFor(bridge.AccessArgs{}.Kind(), id), 1)

	// A disabled connection gets nothing.
	other := h.env.NewConnection()
	h.set(other.ID, map[string]any{"enabled": false})
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Empty(t, h.jobsFor(bridge.AccessArgs{}.Kind(), other.ID))
}

func TestAccessJobStampsAndResumes(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	require.NoError(t, h.host.Suspend(t.Context(), id, bridge.SuspendReasonStale))

	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	conn := h.conn(id)
	require.False(t, conn.Suspended)
	require.Empty(t, conn.SuspendReason)
	require.NotNil(t, conn.AccessSyncedAt)
	require.WithinDuration(t, h.clock.Now(), *conn.AccessSyncedAt, time.Second)
	require.NotNil(t, conn.LastAccessAt)
	require.Nil(t, conn.LockedUntil, "the lock is released")
}

func TestAccessJobDoesNotResumeCredentialSuspension(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	require.NoError(t, h.host.Suspend(t.Context(), id, bridge.SuspendReasonCredentials))

	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.Zero(t, h.stub.count("access"))
	conn := h.conn(id)
	require.True(t, conn.Suspended)
	require.Equal(t, bridge.SuspendReasonCredentials, conn.SuspendReason)

	require.NoError(t, h.host.Resume(t.Context(), id))
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.Equal(t, 1, h.stub.count("access"))
}

func TestOneJobPerConnection(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	started, release := make(chan struct{}), make(chan struct{})
	h.stub.onAccess = func(context.Context, *bridge.Kit) error {
		close(started)
		<-release
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- h.run(bridge.AccessArgs{Connection: id}) }()
	<-started

	require.Equal(t, 30*time.Second, snoozedFor(t, h.run(bridge.CrawlArgs{Connection: id})))
	require.Zero(t, h.stub.count("crawl"))

	close(release)
	require.NoError(t, <-done)
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.Equal(t, 1, h.stub.count("crawl"))

	// Access first: a content job waits while an access job of its
	// connection is waiting in River.
	_, err := h.queue.Insert(t.Context(), bridge.AccessArgs{Connection: id}, nil)
	require.NoError(t, err)
	require.Equal(t, 30*time.Second, snoozedFor(t, h.run(bridge.PruneArgs{Connection: id})))
	require.Zero(t, h.stub.count("prune"))
}

func TestRunningJobKeepsItsLock(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithLockTiming(time.Minute, 10*time.Millisecond))
	id := h.env.Conn.ID
	var before, after time.Time
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		before = *h.conn(id).LockedUntil
		// Time passes: the lock is pushed out, and the run's writes still
		// pass its fence.
		h.clock.Advance(time.Hour)
		require.Eventually(t, func() bool {
			return h.conn(id).LockedUntil.After(before)
		}, 5*time.Second, 10*time.Millisecond)
		after = *h.conn(id).LockedUntil
		return k.State().Set(ctx, "x", 1)
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.WithinDuration(t, before.Add(time.Hour), after, time.Second)
	require.Nil(t, h.conn(id).LockedUntil)
}

func TestStalledJobLosesItsLock(t *testing.T) {
	// The holder never extends: it is stalled.
	h := newHarness(t, newAllStub, bridge.WithLockTiming(time.Minute, time.Hour))
	id := h.env.Conn.ID
	var taker error
	var write error
	h.stub.onCrawl = func(ctx context.Context, stalled *bridge.Kit) error {
		h.clock.Advance(2 * time.Minute)
		// While the job that took over holds the lock, the stalled job writes.
		h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
			write = stalled.State().Set(ctx, "y", 1)
			return k.State().Set(ctx, "z", 1)
		}
		taker = h.run(bridge.AccessArgs{Connection: id})
		return write
	}
	requireCancelled(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.NoError(t, taker, "a lock that ran out is taken over")
	require.ErrorIs(t, write, bridge.ErrFenced)
	require.Equal(t, 1, h.stub.count("access"))
}

func TestCredentialsErrorSuspends(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onCrawl = func(context.Context, *bridge.Kit) error {
		return &bridge.CredentialsError{Err: errors.New("401")}
	}
	requireCancelled(t, h.run(bridge.CrawlArgs{Connection: id}))
	conn := h.conn(id)
	require.True(t, conn.Suspended)
	require.Equal(t, bridge.SuspendReasonCredentials, conn.SuspendReason)
	require.Nil(t, conn.LockedUntil)
}

func TestConfigErrorSuspendsWithRemedy(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onPrune = func(context.Context, *bridge.Kit) error {
		return &bridge.ConfigError{Reason: "app-uninstalled", Remedy: "Reinstall the app"}
	}
	requireCancelled(t, h.run(bridge.PruneArgs{Connection: id}))
	conn := h.conn(id)
	require.True(t, conn.Suspended)
	require.Equal(t, "app-uninstalled", conn.SuspendReason)
	require.Equal(t, "Reinstall the app", conn.SuspendRemedy)
}

func TestOtherErrorsAreRetried(t *testing.T) {
	h := newHarness(t, newAllStub)
	boom := errors.New("boom")
	h.stub.onCrawl = func(context.Context, *bridge.Kit) error { return boom }
	err := h.run(bridge.CrawlArgs{Connection: h.env.Conn.ID})
	require.ErrorIs(t, err, boom)
	var cancel *rivertype.JobCancelError
	require.False(t, errors.As(err, &cancel))
	require.False(t, h.conn(h.env.Conn.ID).Suspended)
}

func TestEnableRequiresPassingChecks(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx := t.Context()
	h.env.DropConn()
	conn, err := h.host.CreateConnection(ctx, h.env.Group, bridgetest.SourceName, "Fake",
		map[string]string{"token": "secret"}, map[string]string{"team": "t1"},
		bridge.ConnectionOptions{AccessMode: bridge.AccessModeAdmins})
	require.NoError(t, err)
	stored := h.conn(conn.ID)
	require.False(t, stored.Enabled)
	require.Equal(t, bridge.AccessModeAdmins, stored.AccessMode)
	require.NotContains(t, string(stored.CredentialsEnc), "secret")

	var creds map[string]string
	require.NoError(t,
		h.env.KitFor(stored, h.env.Fence).Credentials().Get(ctx, &creds))
	require.Equal(t, "secret", creds["token"])

	h.stub.checks = []bridge.Check{
		{Name: "token", OK: true},
		{Name: "scopes", OK: false, Detail: "missing channels:read", Remedy: "Reinstall"},
	}
	checks, err := h.host.Enable(ctx, conn.ID)
	require.NoError(t, err)
	require.Equal(t, h.stub.checks, checks)
	require.False(t, h.conn(conn.ID).Enabled)
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	for _, kind := range []string{"bridge_access", "bridge_crawl", "bridge_full", "bridge_prune"} {
		require.Empty(t, h.jobsFor(kind, conn.ID), kind)
	}

	h.stub.checks = []bridge.Check{{Name: "token", OK: true}, {Name: "scopes", OK: true}}
	checks, err = h.host.Enable(ctx, conn.ID)
	require.NoError(t, err)
	require.Len(t, checks, 2)
	require.True(t, h.conn(conn.ID).Enabled)
	require.Len(t, h.jobsFor(bridge.FullArgs{}.Kind(), conn.ID), 1)
}

func TestCreateConnectionRefusesUnknownSourceAndMode(t *testing.T) {
	h := newHarness(t, newAllStub)
	_, err := h.host.CreateConnection(t.Context(), h.env.Group, "nope", "", nil, nil,
		bridge.ConnectionOptions{})
	require.ErrorIs(t, err, bridge.ErrUnknownSource)
	_, err = h.host.CreateConnection(t.Context(), h.env.Group, bridgetest.SourceName, "", nil, nil,
		bridge.ConnectionOptions{AccessMode: "everyone"})
	require.ErrorIs(t, err, bridge.ErrInvalidAccessMode)
}

func TestValidateCannotWrite(t *testing.T) {
	h := newHarness(t, func(s *stub) bridge.Connector { return writingValidator{newAllStub(s)} })
	ctx := t.Context()
	h.env.DropConn()
	conn, err := h.host.CreateConnection(ctx, h.env.Group, bridgetest.SourceName, "", nil, nil,
		bridge.ConnectionOptions{})
	require.NoError(t, err)
	checks, err := h.host.Enable(ctx, conn.ID)
	require.NoError(t, err)
	require.Len(t, checks, 1)
	require.False(t, checks[0].OK)
	require.Contains(t, checks[0].Detail, bridge.ErrFenced.Error())
}

// writingValidator tries to write from Validate, and reports what it got.
type writingValidator struct{ bridge.Connector }

func (w writingValidator) Validate(ctx context.Context, k *bridge.Kit) []bridge.Check {
	err := k.State().Set(ctx, "x", 1)
	return []bridge.Check{{Name: "write", OK: err == nil, Detail: errString(err)}}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestCursorExpiredSchedulesFull(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onCrawl = func(context.Context, *bridge.Kit) error {
		return errors.Join(errors.New("page token too old"), bridge.ErrCursorExpired)
	}
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}), "completed, not retried")
	full := h.jobsFor(bridge.FullArgs{}.Kind(), id)
	require.Len(t, full, 1)
	require.Equal(t, bridge.QueueBackfill, full[0].Queue)
}

func TestMappingVersionBumpSchedulesFull(t *testing.T) {
	h := newHarness(t, newAllStub)
	id, now := h.env.Conn.ID, h.clock.Now()
	h.stub.setMapping(1)
	h.set(id, map[string]any{"last_full_at": now, "full_mapping_version": 1})
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Empty(t, h.jobsFor(bridge.FullArgs{}.Kind(), id))

	h.stub.setMapping(2)
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Len(t, h.jobsFor(bridge.FullArgs{}.Kind(), id), 1)
}

func TestFullOnlyConnectorIsCrawledOnFullCadence(t *testing.T) {
	h := newHarness(t, newFullOnlyStub)
	id := h.env.Conn.ID
	h.set(id, map[string]any{"last_full_at": h.clock.Now()})

	h.clock.Advance(23 * time.Hour)
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Empty(t, h.jobsFor(bridge.FullArgs{}.Kind(), id))
	require.Empty(t, h.jobsFor(bridge.CrawlArgs{}.Kind(), id))

	h.clock.Advance(2 * time.Hour)
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Len(t, h.jobsFor(bridge.FullArgs{}.Kind(), id), 1)
	require.Empty(t, h.jobsFor(bridge.CrawlArgs{}.Kind(), id))
}

func TestPartialFullCrawlIsNotRetriedEveryTick(t *testing.T) {
	h := newHarness(t, newFullOnlyStub)
	id := h.env.Conn.ID
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		for i := range 20 {
			if err := k.Items().Touch(ctx, string(rune('a'+i)), 1); err != nil {
				return err
			}
		}
		for i := range 3 {
			k.Fail(bridge.Failure{ExternalID: string(rune('a' + i)), Reason: "bad"})
		}
		return nil
	}
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.Nil(t, h.conn(id).LastFullAt)

	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Empty(t, h.jobsFor(bridge.FullArgs{}.Kind(), id))
	h.clock.Advance(time.Hour)
	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	require.Len(t, h.jobsFor(bridge.FullArgs{}.Kind(), id), 1)
}

func TestSnoozeErrorSnoozes(t *testing.T) {
	h := newHarness(t, newCrawlStub)
	id := h.env.Conn.ID
	until := time.Now().Add(time.Hour)
	h.stub.onCrawl = func(context.Context, *bridge.Kit) error {
		return &bridge.SnoozeError{Until: until, Err: errors.New("429")}
	}
	require.InDelta(t, time.Hour, snoozedFor(t, h.run(bridge.CrawlArgs{Connection: id})),
		float64(time.Minute))

	// Through River: the schedule's first tick inserts the crawl.
	events, cancel := h.queue.Client().Subscribe(river.EventKindJobSnoozed)
	defer cancel()
	h.runQueue()
	select {
	case ev := <-events:
		require.Equal(t, bridge.CrawlArgs{}.Kind(), ev.Job.Kind)
		require.Equal(t, bridge.QueueContent, ev.Job.Queue)
		job, err := h.queue.Client().JobGet(t.Context(), ev.Job.ID)
		require.NoError(t, err)
		require.Equal(t, rivertype.JobStateScheduled, job.State)
		require.Zero(t, job.Attempt, "a snooze spends no attempt")
		require.WithinDuration(t, until, job.ScheduledAt, time.Minute)
	case <-time.After(10 * time.Second):
		t.Fatal("crawl was not snoozed")
	}
}

func TestRiverRunsEnabledConnection(t *testing.T) {
	h := newHarness(t, newBackfillStub)
	ctx := t.Context()
	h.env.DropConn()
	conn, err := h.host.CreateConnection(ctx, h.env.Group, bridgetest.SourceName, "", nil, nil,
		bridge.ConnectionOptions{})
	require.NoError(t, err)

	events, cancel := h.queue.Client().Subscribe(river.EventKindJobCompleted)
	defer cancel()
	h.runQueue()
	_, err = h.host.Enable(ctx, conn.ID)
	require.NoError(t, err)
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-events:
			if ev.Job.Kind == (bridge.FullArgs{}).Kind() {
				require.Equal(t, bridge.QueueBackfill, ev.Job.Queue)
				done = true
			}
		case <-deadline:
			t.Fatal("full crawl was not worked")
		}
	}
	require.Equal(t, 1, h.stub.count("full"))
	require.NotNil(t, h.conn(conn.ID).LastFullAt)

	// A completed job does not block the next one of its key.
	res, err := h.queue.Insert(ctx, bridge.FullArgs{Connection: conn.ID}, nil)
	require.NoError(t, err)
	require.False(t, res.UniqueSkippedAsDuplicate)
}

func TestJobsAreUniquePerConnection(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx := t.Context()
	a, b := h.env.Conn.ID, h.env.NewConnection().ID
	insert := func(args bridge.JobArgs) bool {
		res, err := h.queue.Insert(ctx, args, nil)
		require.NoError(t, err)
		return !res.UniqueSkippedAsDuplicate
	}
	require.True(t, insert(bridge.AccessArgs{Connection: a}))
	require.False(t, insert(bridge.AccessArgs{Connection: a}))
	require.True(t, insert(bridge.AccessArgs{Connection: b}))
	require.True(t, insert(bridge.CrawlArgs{Connection: a}))

	ana := emailOf(h.env.Ana)
	bo := emailOf(h.env.Bo)
	require.True(t, insert(bridge.IdentityArgs{Connection: a, Principal: ana}))
	require.False(t, insert(bridge.IdentityArgs{Connection: a, Principal: ana}))
	require.True(t, insert(bridge.IdentityArgs{Connection: a, Principal: bo}))

	require.True(t, insert(bridge.ScheduleArgs{}))
	require.False(t, insert(bridge.ScheduleArgs{}))
	require.True(t, insert(bridge.WatchdogArgs{}))
	require.False(t, insert(bridge.WatchdogArgs{}))
}

func TestWatchdogSuspendsStale(t *testing.T) {
	h := newHarness(t, newAllStub)
	stale, fresh := h.env.Conn.ID, h.env.NewConnection().ID
	now := h.clock.Now()
	h.set(stale, map[string]any{"access_synced_at": now.Add(-25 * time.Hour)})
	h.set(fresh, map[string]any{"access_synced_at": now.Add(-23 * time.Hour)})

	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	conn := h.conn(stale)
	require.True(t, conn.Suspended)
	require.Equal(t, bridge.SuspendReasonStale, conn.SuspendReason)
	require.False(t, h.conn(fresh).Suspended)
}

func TestWatchdogRevokesFormerMembers(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	k := env.Kit()
	space := createSpace(t, k, "s", memberPolicy())
	members := []bridge.Member{resolve(t, k, env.Ana), resolve(t, k, env.Bo)}
	require.NoError(t, k.Members(space).Put(ctx, members))

	env.RemoveMember(env.Ana.DID)
	require.NoError(t, h.run(bridge.WatchdogArgs{}))

	grants, err := env.Store.GrantsForMember(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.Empty(t, grants)
	listed, err := k.Members(space).List(ctx)
	require.NoError(t, err)
	require.Equal(t, []syntax.DID{env.Bo.DID}, listed)

	// Rejoining grants nothing back.
	env.AddMember(env.Ana.DID)
	require.False(t, env.CanRead(env.Ana.DID, space))
	require.True(t, env.CanRead(env.Bo.DID, space))
}

func TestRemoveConnectionFencesRunningJob(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env, id := t.Context(), h.env, h.env.Conn.ID
	started, release := make(chan struct{}), make(chan struct{})
	var first habitat_syntax.SpaceURI
	var later error
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		var err error
		first, err = k.Spaces().Create(ctx, bridgetest.ChannelType, "a", memberPolicy(), info("a"))
		if err != nil {
			return err
		}
		role, err := k.Roles().Ensure(ctx, "members")
		if err != nil {
			return err
		}
		ana, _, err := k.Identity().Resolve(ctx,
			emailOf(env.Ana))
		if err != nil {
			return err
		}
		if err := k.Roles().Assign(ctx, ana, role); err != nil {
			return err
		}
		close(started)
		<-release
		_, later = k.Spaces().Create(ctx, bridgetest.ChannelType, "b", memberPolicy(), info("b"))
		return later
	}
	done := make(chan error, 1)
	go func() { done <- h.run(bridge.AccessArgs{Connection: id}) }()
	<-started

	require.NoError(t, h.host.RemoveConnection(ctx, id))
	require.Len(t, h.jobsFor(bridge.TeardownArgs{}.Kind(), id), 1)
	// Teardown waits for the running job.
	require.Equal(t, 30*time.Second, snoozedFor(t, h.run(bridge.TeardownArgs{Connection: id})))
	require.ErrorIs(t, h.host.Resume(ctx, id), bridge.ErrConnectionRemoved)
	_, err := h.host.Enable(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionRemoved)

	close(release)
	err = <-done
	requireCancelled(t, err)
	require.ErrorIs(t, later, bridge.ErrFenced)

	require.NoError(t, h.run(bridge.TeardownArgs{Connection: id}))
	exists, err := env.Spaces.CheckSpaceExists(ctx, first)
	require.NoError(t, err)
	require.False(t, exists)
	_, err = env.Store.GetConnection(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
	for _, model := range []any{
		&bridge.Space{}, &bridge.Grant{}, &bridge.Role{}, &bridge.Watch{},
		&bridge.Item{}, &bridge.State{}, &bridge.FailureRow{},
	} {
		var n int64
		require.NoError(t, env.DB.Model(model).Where("connection = ?", id).Count(&n).Error)
		require.Zero(t, n, "%T", model)
	}
	m, err := env.Groups.GetMembership(ctx, env.Group, env.Ana.DID)
	require.NoError(t, err)
	require.NotContains(t, m.Roles, bridge.RoleID(id, "members"))
}

func TestIdentityChangedEnqueuesForWatchers(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	c1, c2, c3 := env.Conn, env.NewConnection(), env.NewConnection()
	ana := emailOf(env.Ana)
	bo := emailOf(env.Bo)
	require.NoError(t, env.KitFor(c1, env.Fence).Identity().Watch(ctx, ana, "room-1"))
	require.NoError(t, env.KitFor(c1, env.Fence).Identity().Watch(ctx, ana, "room-2"))
	require.NoError(t, env.KitFor(c2, env.Fence).Identity().Watch(ctx, ana, "room-1"))
	require.NoError(t, env.KitFor(c3, env.Fence).Identity().Watch(ctx, bo, "room-1"))

	require.NoError(t, env.DB.Transaction(func(tx *gorm.DB) error {
		return h.host.IdentityChanged(ctx, tx, env.Group, ana)
	}))
	require.Len(t, h.jobsFor(bridge.IdentityArgs{}.Kind(), c1.ID), 1)
	require.Len(t, h.jobsFor(bridge.IdentityArgs{}.Kind(), c2.ID), 1)
	require.Empty(t, h.jobsFor(bridge.IdentityArgs{}.Kind(), c3.ID))

	var got bridge.IdentityChange
	h.stub.onIdentity = func(_ context.Context, _ *bridge.Kit, c bridge.IdentityChange) error {
		got = c
		return nil
	}
	require.NoError(t, h.run(bridge.IdentityArgs{Connection: c1.ID, Principal: ana}))
	require.Equal(t, bridge.IdentityChange{
		Principal: ana, Tags: []string{"room-1", "room-2"}, Member: env.Ana.DID, Resolved: true,
	}, got)
}

func TestFullCrawlCountsFailuresAcrossSlices(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
	slice := 0
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		slice++
		if slice == 1 {
			// 20 touches, 3 failures: this slice alone is partial. "keep"
			// is one of the failures, so it is never touched.
			for i := range 20 {
				if err := k.Items().Touch(ctx, "x"+string(rune('a'+i)), gen); err != nil {
					return err
				}
			}
			for _, f := range []string{"keep", "xa", "xb"} {
				k.Fail(bridge.Failure{ExternalID: f, Reason: "unreadable"})
			}
			if !k.SliceDone() {
				return errors.New("expected the slice to be over")
			}
			return nil
		}
		// The last slice is clean on its own.
		return k.Items().Touch(ctx, "y", gen)
	}
	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "keep"), "a crawl partial over its slices sweeps nothing")
	require.Nil(t, h.conn(id).LastFullAt)

	// The next crawl counts afresh: clean, it sweeps.
	slice = 1
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.False(t, hasItem(t, h.env, "keep"))
	require.NotNil(t, h.conn(id).LastFullAt)
}

func TestCredentialsErrorAfterRemovalKeepsTeardown(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env, id := t.Context(), h.env, h.env.Conn.ID
	started, release := make(chan struct{}), make(chan struct{})
	var space habitat_syntax.SpaceURI
	h.stub.onCrawl = func(ctx context.Context, k *bridge.Kit) error {
		var err error
		space, err = k.Spaces().Create(ctx, bridgetest.ChannelType, "a", memberPolicy(), info("a"))
		if err != nil {
			return err
		}
		close(started)
		<-release
		return &bridge.CredentialsError{Err: errors.New("401")}
	}
	done := make(chan error, 1)
	go func() { done <- h.run(bridge.CrawlArgs{Connection: id}) }()
	<-started
	require.NoError(t, h.host.RemoveConnection(ctx, id))
	close(release)
	requireCancelled(t, <-done)
	conn := h.conn(id)
	require.Equal(t, bridge.SuspendReasonRemoved, conn.SuspendReason)
	require.ErrorIs(t, h.host.Suspend(ctx, id, "maintenance"), bridge.ErrConnectionRemoved)

	require.NoError(t, h.run(bridge.TeardownArgs{Connection: id}))
	exists, err := env.Spaces.CheckSpaceExists(ctx, space)
	require.NoError(t, err)
	require.False(t, exists)
	_, err = env.Store.GetConnection(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

func TestScheduleReinsertsTeardown(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, h.host.RemoveConnection(ctx, id))
	teardown := h.jobsFor(bridge.TeardownArgs{}.Kind(), id)
	require.Len(t, teardown, 1)
	_, err := h.queue.Client().JobCancel(ctx, teardown[0].ID)
	require.NoError(t, err)

	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	var waiting int
	for _, j := range h.jobsFor(bridge.TeardownArgs{}.Kind(), id) {
		if j.State == rivertype.JobStateAvailable {
			waiting++
		}
	}
	require.Equal(t, 1, waiting)
	require.Empty(
		t,
		h.jobsFor(bridge.AccessArgs{}.Kind(), id),
		"a removed connection syncs nothing",
	)
}

func TestResumeInsertsAccess(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	h.set(id, map[string]any{"last_crawl_at": h.clock.Now()})
	require.NoError(t, h.host.Suspend(ctx, id, "maintenance"))
	require.NoError(t, h.host.Resume(ctx, id))
	require.Len(t, h.jobsFor(bridge.AccessArgs{}.Kind(), id), 1)
	conn := h.conn(id)
	require.True(t, conn.Suspended, "the gate stays shut until the access sync")
	require.Equal(t, bridge.SuspendReasonStale, conn.SuspendReason)
	require.Empty(
		t,
		h.jobsFor(bridge.FullArgs{}.Kind(), id),
		"a short suspension needs no full crawl",
	)
}

// TestResumeOpensOnlyAfterAccessSync pins that resuming keeps every reader
// out until the access sync it inserts completes, and that a sync that ends
// partial or fails keeps them out.
func TestResumeOpensOnlyAfterAccessSync(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env, id := t.Context(), h.env, h.env.Conn.ID
	k := env.Kit()
	uri := createSpace(t, k, "general", memberPolicy())
	require.NoError(t, k.Members(uri).Put(ctx, []bridge.Member{resolve(t, k, env.Ana)}))
	require.True(t, env.CanRead(env.Ana.DID, uri))
	require.NoError(t, h.host.Suspend(ctx, id, "maintenance"))
	require.NoError(t, h.host.Resume(ctx, id))
	require.False(t, env.CanRead(env.Ana.DID, uri), "resumed, before the access sync")

	h.stub.onAccess = func(context.Context, *bridge.Kit) error { return errors.New("source down") }
	require.Error(t, h.run(bridge.AccessArgs{Connection: id}))
	require.False(t, env.CanRead(env.Ana.DID, uri), "after a failed access sync")
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		k.MarkPartial()
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.False(t, env.CanRead(env.Ana.DID, uri), "after a partial access sync")

	h.stub.onAccess = nil
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.True(t, env.CanRead(env.Ana.DID, uri), "after the access sync")
	require.False(t, h.conn(id).Suspended)
}

// TestAccessSyncFromBeforeASuspensionDoesNotLiftIt pins finding 272: an
// access sync already running when the connection is suspended read who may
// read before the suspension. Resume's own access sync is skipped by River as
// a duplicate of it, so when it finishes it must not open the gate; a fresh
// run must follow, and open it with what changed meanwhile (a link moved from
// eve to bo).
func TestAccessSyncFromBeforeASuspensionDoesNotLiftIt(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env, id := t.Context(), h.env, h.env.Conn.ID
	h.set(id, map[string]any{"last_crawl_at": h.clock.Now()})
	uri := createSpace(t, env.Kit(), "general", memberPolicy())
	eve := emailPrincipal(string(env.Eve.Email))
	require.NoError(t, env.Links.Put(ctx, newLink(env, eve, env.Eve.DID)))

	// The access sync makes whoever eve's email resolves to the space's only
	// member. It resolves first, then (once) lets the test interleave.
	type start struct{ suspended bool }
	var (
		mu         sync.Mutex
		starts     []start
		interleave func(context.Context) error
	)
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		conn, err := env.Store.GetConnection(ctx, id)
		if err != nil {
			return err
		}
		mu.Lock()
		starts = append(starts, start{suspended: conn.Suspended})
		f := interleave
		interleave = nil
		mu.Unlock()
		m, ok, err := k.Identity().Resolve(ctx, eve)
		if err != nil || !ok {
			return fmt.Errorf("resolve eve: %v, %w", ok, err)
		}
		if f != nil {
			if err := f(ctx); err != nil {
				return err
			}
		}
		listed, err := k.Members(uri).List(ctx)
		if err != nil {
			return err
		}
		var others []syntax.DID
		for _, did := range listed {
			if did != m.DID() {
				others = append(others, did)
			}
		}
		if err := k.Members(uri).RemoveDIDs(ctx, others); err != nil {
			return err
		}
		return k.Members(uri).Put(ctx, []bridge.Member{m})
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.True(t, env.CanRead(env.Eve.DID, uri))

	// Mid-sync, with eve resolved: suspend, move the link, resume.
	interleave = func(ctx context.Context) error {
		if err := h.host.Suspend(ctx, id, "maintenance"); err != nil {
			return err
		}
		moved := newLink(env, eve, env.Bo.DID)
		moved.At = linkAt.Add(time.Minute)
		if err := env.Links.Put(ctx, moved); err != nil {
			return err
		}
		return h.host.Resume(ctx, id)
	}
	events, cancel := h.queue.Client().Subscribe(
		river.EventKindJobCompleted, river.EventKindJobSnoozed, river.EventKindJobFailed)
	defer cancel()
	_, err := h.queue.Insert(ctx, bridge.AccessArgs{Connection: id}, nil)
	require.NoError(t, err)
	h.runQueue()
	var snoozed int
	deadline := time.After(30 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-events:
			if ev.Job.Kind != (bridge.AccessArgs{}).Kind() {
				continue
			}
			switch ev.Kind {
			case river.EventKindJobSnoozed:
				snoozed++
			case river.EventKindJobFailed:
				t.Fatalf("access sync failed: %v", ev.Job.Errors)
			default:
				done = true
			}
		case <-deadline:
			t.Fatal("the access sync did not complete")
		}
	}

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []start{{false}, {false}, {true}}, starts,
		"the run in flight did not open the gate; a fresh run followed it")
	require.Equal(t, 1, snoozed, "the run in flight asked for a fresh one")
	require.False(t, h.conn(id).Suspended, "the fresh run opened the gate")
	require.True(t, env.CanRead(env.Bo.DID, uri), "with the moved link honoured")
	require.False(t, env.CanRead(env.Eve.DID, uri))
}

// TestAccessSyncSuspendedMidRunIsNotFresh pins that a run during which the
// connection was suspended, for any reason, read who may read from before
// the suspension: it stamps nothing (neither access_synced_at nor
// last_access_at, which would delay the schedule's next sync) and lifts
// nothing. Marked stale (Resume), it asks to run again at once, partial or
// not: the access sync inserted for the mark was skipped as its duplicate.
// Still suspended for another reason, it just ends.
func TestAccessSyncSuspendedMidRunIsNotFresh(t *testing.T) {
	for _, tc := range []struct {
		name            string
		resume, partial bool
		wantRunsAgain   bool
		wantStillReason string
	}{
		{"resumed", true, false, true, bridge.SuspendReasonStale},
		{"resumed, partial", true, true, true, bridge.SuspendReasonStale},
		{"still suspended", false, false, false, "maintenance"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newAllStub)
			id := h.env.Conn.ID
			h.set(id, map[string]any{"last_crawl_at": h.clock.Now()})
			h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
				if err := h.host.Suspend(ctx, id, "maintenance"); err != nil {
					return err
				}
				if tc.partial {
					k.MarkPartial()
				}
				if !tc.resume {
					return nil
				}
				return h.host.Resume(ctx, id)
			}
			err := h.run(bridge.AccessArgs{Connection: id})
			if tc.wantRunsAgain {
				require.Zero(t, snoozedFor(t, err))
			} else {
				require.NoError(t, err)
			}
			conn := h.conn(id)
			require.True(t, conn.Suspended)
			require.Equal(t, tc.wantStillReason, conn.SuspendReason)
			require.Nil(t, conn.AccessSyncedAt, "not a fresh view")
			require.Nil(t, conn.LastAccessAt, "the schedule must not wait on it")

			if tc.resume {
				h.stub.onAccess = nil
				require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
				require.False(t, h.conn(id).Suspended, "the run that began after the mark lifts it")
			}
		})
	}
}

// TestResumeAfterTheAccessStampStillSyncs pins that Resume gets its access
// sync even when an access job that already stamped is still running in
// River: Resume's insert is skipped as its duplicate, so the schedule must
// find the sync due at its next tick.
func TestResumeAfterTheAccessStampStillSyncs(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	h.set(id, map[string]any{"last_crawl_at": h.clock.Now()})
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.NotNil(t, h.conn(id).LastAccessAt)

	// The job whose run just stamped is still running: River's completer has
	// not marked it yet.
	res, err := h.queue.Insert(ctx, bridge.AccessArgs{Connection: id}, nil)
	require.NoError(t, err)
	setJobState := func(state rivertype.JobState, finalized *time.Time) {
		t.Helper()
		require.NoError(t, h.env.DB.Exec(
			"UPDATE river_job SET state = ?, finalized_at = ? WHERE id = ?",
			string(state), finalized, res.Job.ID).Error)
	}
	setJobState(rivertype.JobStateRunning, nil)

	require.NoError(t, h.host.Suspend(ctx, id, "maintenance"))
	require.NoError(t, h.host.Resume(ctx, id))
	require.Len(t, h.jobsFor(bridge.AccessArgs{}.Kind(), id), 1,
		"Resume's access sync was skipped as a duplicate of the running one")
	done := time.Now()
	setJobState(rivertype.JobStateCompleted, &done)

	require.NoError(t, h.run(bridge.ScheduleArgs{}))
	var waiting int
	for _, j := range h.jobsFor(bridge.AccessArgs{}.Kind(), id) {
		if j.State == rivertype.JobStateAvailable {
			waiting++
		}
	}
	require.Equal(t, 1, waiting, "the next tick inserts the access sync")
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.False(t, h.conn(id).Suspended)
}

func TestLockSurvivesTransientExtendError(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithLockTiming(time.Minute, 10*time.Millisecond))
	id := h.env.Conn.ID
	// Fails the next update of the lock column, once armed.
	var mu sync.Mutex
	failNext := false
	require.NoError(t, h.env.DB.Callback().Update().Before("gorm:update").
		Register("test:fail-lock-extend", func(db *gorm.DB) {
			mu.Lock()
			defer mu.Unlock()
			updates, ok := db.Statement.Dest.(map[string]any)
			if _, lock := updates["locked_until"]; failNext && ok && lock &&
				db.Statement.Table == "bridge_connections" {
				failNext = false
				_ = db.AddError(errors.New("transient"))
			}
		}))
	t.Cleanup(func() { _ = h.env.DB.Callback().Update().Remove("test:fail-lock-extend") })

	var before time.Time
	h.stub.onAccess = func(ctx context.Context, k *bridge.Kit) error {
		before = *h.conn(id).LockedUntil
		mu.Lock()
		failNext = true
		mu.Unlock()
		h.clock.Advance(time.Hour)
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return !failNext && h.conn(id).LockedUntil.After(before)
		}, 5*time.Second, 10*time.Millisecond, "the lock is extended after a failed extension")
		return k.State().Set(ctx, "x", 1)
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
}

func TestSuspendNeverOverwritesRemoval(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, id := t.Context(), h.env.Conn.ID
	// The removal commits after Suspend read the row, just before it writes.
	armed := true
	// It runs before the update's own transaction begins, as SQLite has one
	// writer at a time.
	require.NoError(t, h.env.DB.Callback().Update().Before("gorm:begin_transaction").
		Register("test:remove-first", func(db *gorm.DB) {
			updates, ok := db.Statement.Dest.(map[string]any)
			if _, suspend := updates["suspend_reason"]; armed && ok && suspend {
				armed = false
				_ = db.AddError(h.host.RemoveConnection(ctx, id))
			}
		}))
	t.Cleanup(func() { _ = h.env.DB.Callback().Update().Remove("test:remove-first") })

	require.ErrorIs(t, h.host.Suspend(ctx, id, bridge.SuspendReasonCredentials),
		bridge.ErrConnectionRemoved)
	require.Equal(t, bridge.SuspendReasonRemoved, h.conn(id).SuspendReason)
	require.NoError(t, h.run(bridge.TeardownArgs{Connection: id}))
	_, err := h.env.Store.GetConnection(ctx, id)
	require.ErrorIs(t, err, bridge.ErrConnectionNotFound)
}

// A full crawl that ends partial ends its generation without sweeping, and
// the next crawl begins a new one from the start: a generation sweeps only
// after one attempt covered it end to end, so an item a partial attempt
// skipped is never swept by an attempt that resumed past it.
func TestFullCrawlEndingPartialStartsTheNextFromTheBeginning(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
	source := []string{"a", "keep", "z"}
	unreadable := map[string]bool{"keep": true}
	var seen []string
	var partialAtEnd bool
	// One item a slice, its place kept in a checkpoint the connector never
	// clears itself: resuming past "keep" is the host's to prevent.
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		var after string
		if _, err := k.State().Checkpoint(ctx, bridge.FullCrawlPass, "", &after); err != nil {
			return err
		}
		for _, item := range source {
			if item <= after {
				continue
			}
			seen = append(seen, item)
			if unreadable[item] {
				k.MarkPartial()
			} else if err := k.Items().Touch(ctx, item, gen); err != nil {
				return err
			} else if !hasItem(t, h.env, item) {
				if err := writeItem(ctx, k, "s", item); err != nil {
					return err
				}
			}
			if err := k.State().SetCheckpoint(ctx, bridge.FullCrawlPass, "", item); err != nil {
				return err
			}
			if k.SliceDone() {
				return nil
			}
		}
		partialAtEnd = k.Partial()
		return nil
	}
	crawl := func() {
		t.Helper()
		seen = nil
		for range 10 {
			err := h.run(bridge.FullArgs{Connection: id})
			if err == nil {
				return
			}
			require.Zero(t, snoozedFor(t, err), "only a slice that ends snoozes")
		}
		t.Fatal("the crawl did not end")
	}

	// The first attempt skips "keep" and is partial to its last slice.
	crawl()
	require.Equal(t, []string{"a", "keep", "z"}, seen)
	require.True(t, partialAtEnd, "a slice after the mark is partial")
	require.True(t, hasItem(t, h.env, "keep"), "a partial crawl sweeps nothing")
	require.Nil(t, h.conn(id).LastFullAt)
	_, open, err := h.env.Kit().Items().Generation(ctx)
	require.NoError(t, err)
	require.False(t, open, "a partial end ends the generation")
	var after string
	found, err := h.env.Kit().State().Checkpoint(ctx, bridge.FullCrawlPass, "", &after)
	require.NoError(t, err)
	require.False(t, found, "and clears the crawl's place")

	// The next attempt lists from the start, reads "keep" now, and keeps it.
	unreadable = nil
	crawl()
	require.Equal(t, []string{"a", "keep", "z"}, seen)
	require.False(t, partialAtEnd)
	require.True(t, hasItem(t, h.env, "keep"), "an item the source still has is never swept")
	require.NotNil(t, h.conn(id).LastFullAt)

	// Only an item really gone is swept.
	source = []string{"a", "z"}
	crawl()
	require.False(t, hasItem(t, h.env, "keep"))
	require.True(t, hasItem(t, h.env, "a"))
}

func TestPartialAccessSyncIsNotStamped(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	stale := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h.set(id, map[string]any{
		"access_synced_at": stale,
		"suspended":        true, "suspend_reason": bridge.SuspendReasonStale,
	})
	partial := true
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		if partial {
			k.MarkPartial()
		}
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	conn := h.conn(id)
	require.True(t, conn.AccessSyncedAt.Equal(stale), "a partial sync is not a fresh one")
	require.True(t, conn.Suspended, "a partial sync lifts no staleness suspension")
	require.NotNil(t, conn.LastAccessAt, "it ran, so the schedule waits for the next")

	partial = false
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	conn = h.conn(id)
	require.True(t, conn.AccessSyncedAt.After(stale))
	require.False(t, conn.Suspended)
}

// TestAccessSyncWithAFailureIsPartial pins that an access sync touches no
// items, so the failure fraction can never judge it: one failure is enough
// to make it partial, and it is not counted as fresh. Other passes keep the
// fraction.
func TestAccessSyncWithAFailureIsPartial(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	stale := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h.set(id, map[string]any{"access_synced_at": stale})
	var accessPartial, crawlPartial bool
	h.stub.onAccess = func(_ context.Context, k *bridge.Kit) error {
		k.Fail(bridge.Failure{ExternalID: "scope:s", Reason: "permissions unreadable"})
		accessPartial = k.Partial()
		return nil
	}
	h.stub.onCrawl = func(_ context.Context, k *bridge.Kit) error {
		k.Fail(bridge.Failure{ExternalID: "i", Reason: "unreadable"})
		crawlPartial = k.Partial()
		return nil
	}
	require.NoError(t, h.run(bridge.AccessArgs{Connection: id}))
	require.True(t, accessPartial)
	conn := h.conn(id)
	require.True(t, conn.AccessSyncedAt.Equal(stale), "an access sync with a failure is not fresh")
	require.NotNil(t, conn.LastAccessAt)

	h.set(id, map[string]any{"last_full_at": h.clock.Now()})
	require.NoError(t, h.run(bridge.CrawlArgs{Connection: id}))
	require.False(t, crawlPartial, "a crawl judges failures by their fraction of 20 touches")
}

// TestStalenessCountsFromEnable pins that a connection enabled long after
// it was created is not stale before its first access sync could run.
func TestStalenessCountsFromEnable(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx := t.Context()
	enabledLate, neverEnabled := h.env.Conn.ID, h.env.NewConnection().ID
	created := h.clock.Now()
	for _, id := range []bridge.ConnectionID{enabledLate, neverEnabled} {
		h.set(id, map[string]any{"enabled": false, "created_at": created})
	}
	h.stub.checks = []bridge.Check{{Name: "ok", OK: true}}
	h.clock.Advance(23 * time.Hour)
	_, err := h.host.Enable(ctx, enabledLate)
	require.NoError(t, err)
	require.NotNil(t, h.conn(enabledLate).EnabledAt)
	// Enabled before this change: no enabled_at, so staleness counts from
	// creation.
	h.set(neverEnabled, map[string]any{"enabled": true})

	h.clock.Advance(2 * time.Hour)
	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.False(t, h.conn(enabledLate).Suspended, "enabled 2 hours ago")
	require.True(t, h.conn(neverEnabled).Suspended, "created 25 hours ago")

	// Enabling again an enabled connection does not restart its clock.
	h.clock.Advance(23 * time.Hour)
	_, err = h.host.Enable(ctx, enabledLate)
	require.NoError(t, err)
	h.clock.Advance(2 * time.Hour)
	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	conn := h.conn(enabledLate)
	require.True(t, conn.Suspended)
	require.Equal(t, bridge.SuspendReasonStale, conn.SuspendReason)

	// Once synced, staleness counts from the sync only: enabling again a
	// connection disabled since cannot push back a stale sync.
	h.clock.Advance(time.Hour)
	synced := h.clock.Now().Add(-25 * time.Hour)
	h.set(enabledLate, map[string]any{
		"suspended": false, "suspend_reason": "", "enabled": false, "access_synced_at": synced,
	})
	_, err = h.host.Enable(ctx, enabledLate)
	require.NoError(t, err)
	require.NoError(t, h.run(bridge.WatchdogArgs{}))
	require.True(t, h.conn(enabledLate).Suspended, "synced 25 hours ago, enabled just now")
}

// TestFailThatCannotBeSavedIsPartial pins that a failure the kit could not
// record makes the run partial: the item's records were not kept in the
// open generation, so the crawl must not sweep.
func TestFailThatCannotBeSavedIsPartial(t *testing.T) {
	h := newHarness(t, newFullOnlyStub)
	ctx, env, id := t.Context(), h.env, h.env.Conn.ID
	for _, item := range []string{"a", "keep"} {
		require.NoError(t, writeItem(ctx, env.Kit(), "s", item))
	}
	require.NoError(t, env.DB.Callback().Create().Before("gorm:create").
		Register("test:fail-failure-row", func(db *gorm.DB) {
			if db.Statement.Table == "bridge_failures" {
				_ = db.AddError(errors.New("database is busy"))
			}
		}))
	t.Cleanup(func() { _ = env.DB.Callback().Create().Remove("test:fail-failure-row") })
	var partial bool
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		if err := k.Items().Touch(ctx, "a", gen); err != nil {
			return err
		}
		k.Fail(bridge.Failure{ExternalID: "keep", Reason: "unreadable"})
		partial = k.Partial()
		return nil
	}
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, partial)
	require.True(t, hasItem(t, env, "keep"), "an unsaved failure sweeps nothing")
	require.Nil(t, h.conn(id).LastFullAt)
}

// A slice that marks the attempt partial and then stops with an error, or
// snoozes for a rate limit, keeps its mark: a later slice that finishes clean
// does not end the attempt as complete and sweep what the marked slice
// skipped.
func TestFullCrawlKeepsMarkOfSliceThatStops(t *testing.T) {
	for name, stop := range map[string]error{
		"snooze": &bridge.SnoozeError{Until: time.Now().Add(time.Minute)},
		"error":  errors.New("source unavailable"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
			ctx, id := t.Context(), h.env.Conn.ID
			require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
			h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
				gen, _, err := k.Items().BeginGeneration(ctx)
				if err != nil {
					return err
				}
				var after string
				if _, err := k.State().
					Checkpoint(ctx, bridge.FullCrawlPass, "", &after); err != nil {
					return err
				}
				for _, item := range []string{"a", "keep", "z"} {
					if item <= after {
						continue
					}
					if err := k.State().
						SetCheckpoint(ctx, bridge.FullCrawlPass, "", item); err != nil {
						return err
					}
					if item == "keep" {
						k.MarkPartial() // unreadable, then the source pushes back
						return stop
					}
					if err := k.Items().Touch(ctx, item, gen); err != nil {
						return err
					}
					if k.SliceDone() {
						return nil
					}
				}
				return nil
			}

			ended := false
			for range 10 {
				err := h.run(bridge.FullArgs{Connection: id})
				if err == nil {
					ended = true
					break
				}
			}
			require.True(t, ended, "the crawl did not end")
			require.True(t, hasItem(t, h.env, "keep"),
				"an attempt one of whose slices was partial sweeps nothing")
			require.Nil(t, h.conn(id).LastFullAt)
		})
	}
}

// A job whose lock another job has taken over, and whose source then
// rejects its credentials (the new holder rotated the token), does not
// suspend the connection: it is cancelled as fenced, and the new holder's
// run decides.
func TestCredentialsErrorOfFencedJobDoesNotSuspend(t *testing.T) {
	for name, fail := range map[string]error{
		"credentials": &bridge.CredentialsError{Err: errors.New("401")},
		"config":      &bridge.ConfigError{Reason: "app-uninstalled", Remedy: "Reinstall"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, newAllStub)
			id := h.env.Conn.ID
			h.stub.onCrawl = func(context.Context, *bridge.Kit) error {
				// Another job took the lock: the row holds its value now.
				h.set(id, map[string]any{"locked_until": time.Now().Add(time.Hour).UTC()})
				return fail
			}
			err := h.run(bridge.CrawlArgs{Connection: id})
			requireCancelled(t, err)
			require.ErrorIs(t, err, bridge.ErrFenced)
			conn := h.conn(id)
			require.False(t, conn.Suspended, "a fenced job changes nothing")
			require.Empty(t, conn.SuspendReason)
		})
	}
}

// A slice that stops short is retried from its last checkpoint and touches
// the same items again. Only a slice that ends counts its touches, so retries
// do not dilute the failures of the attempt's earlier slices: an attempt
// partial by failures stays partial however often a slice is retried.
func TestRetriedSliceDoesNotDiluteFailures(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Nanosecond))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
	const retries = 20
	slice := 0
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		slice++
		touch := func(prefix string, n int) error {
			for i := range n {
				if err := k.Items().Touch(ctx, fmt.Sprintf("%s%03d", prefix, i), gen); err != nil {
					return err
				}
			}
			return nil
		}
		switch {
		case slice == 1:
			// 100 touches, 15 failures ("keep" among them): partial.
			if err := touch("a", 100); err != nil {
				return err
			}
			k.Fail(bridge.Failure{ExternalID: "keep", Reason: "unreadable"})
			for i := range 14 {
				k.Fail(bridge.Failure{ExternalID: fmt.Sprintf("a%03d", i), Reason: "unreadable"})
			}
			if !k.SliceDone() {
				return errors.New("expected the slice to be over")
			}
			return nil
		case slice <= 1+retries:
			// The next slice touches the same 20 items on every try, then
			// the source fails before it saves a checkpoint.
			if err := touch("b", 20); err != nil {
				return err
			}
			return errors.New("source unavailable")
		default:
			return touch("b", 20)
		}
	}
	require.Zero(t, snoozedFor(t, h.run(bridge.FullArgs{Connection: id})))
	for range retries {
		require.Error(t, h.run(bridge.FullArgs{Connection: id}))
	}
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "keep"), "an attempt partial by failures sweeps nothing")
	require.Nil(t, h.conn(id).LastFullAt)
}

// failStateWrites makes every later write to bridge_state fail.
func failStateWrites(t *testing.T, db *gorm.DB) {
	t.Helper()
	stmts := []string{
		`CREATE TRIGGER fail_state_insert BEFORE INSERT ON bridge_state
			BEGIN SELECT RAISE(ABORT, 'state is read-only'); END`,
		`CREATE TRIGGER fail_state_update BEFORE UPDATE ON bridge_state
			BEGIN SELECT RAISE(ABORT, 'state is read-only'); END`,
	}
	if db.Name() == "postgres" {
		stmts = []string{
			`CREATE FUNCTION fail_state() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN RAISE EXCEPTION 'state is read-only'; END $$`,
			`CREATE TRIGGER fail_state BEFORE INSERT OR UPDATE ON bridge_state
				FOR EACH ROW EXECUTE FUNCTION fail_state()`,
		}
	}
	for _, stmt := range stmts {
		require.NoError(t, db.Exec(stmt).Error)
	}
}

// A slice whose source rejects the credentials suspends the connection even
// when its tally cannot be saved: the error the slice stopped with still
// reaches the host.
func TestFullSliceCredentialsErrorSurvivesFailedTallySave(t *testing.T) {
	h := newHarness(t, newAllStub)
	id := h.env.Conn.ID
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		if _, _, err := k.Items().BeginGeneration(ctx); err != nil {
			return err
		}
		failStateWrites(t, h.env.DB)
		return &bridge.CredentialsError{Err: errors.New("401")}
	}
	requireCancelled(t, h.run(bridge.FullArgs{Connection: id}))
	conn := h.conn(id)
	require.True(t, conn.Suspended)
	require.Equal(t, bridge.SuspendReasonCredentials, conn.SuspendReason)
}

// A slice that checkpoints and then stops is resumed past its checkpoint:
// the items it touched before it are never touched again, so their touches
// count, and the failures it met cannot be outweighed by a short last slice.
func TestStoppedSliceKeepsTouchesUpToItsCheckpoint(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Hour))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		var after string
		if _, err := k.State().Checkpoint(ctx, bridge.FullCrawlPass, "", &after); err != nil {
			return err
		}
		if after == "" {
			// The first room: 15 items, checkpointed; then the second room's
			// 15 items fail ("keep" among them) and the source rate-limits.
			for i := range 15 {
				if err := k.Items().Touch(ctx, fmt.Sprintf("a%02d", i), gen); err != nil {
					return err
				}
			}
			if err := k.State().SetCheckpoint(ctx, bridge.FullCrawlPass, "", "a"); err != nil {
				return err
			}
			k.Fail(bridge.Failure{ExternalID: "keep", Reason: "unreadable"})
			for i := range 14 {
				k.Fail(bridge.Failure{ExternalID: fmt.Sprintf("b%02d", i), Reason: "unreadable"})
			}
			return &bridge.SnoozeError{Until: time.Now()}
		}
		// Resumed past the first room: 5 more items, clean.
		for i := range 5 {
			if err := k.Items().Touch(ctx, fmt.Sprintf("c%02d", i), gen); err != nil {
				return err
			}
		}
		return nil
	}
	err := h.run(bridge.FullArgs{Connection: id})
	var snooze *river.JobSnoozeError
	require.ErrorAs(t, err, &snooze)
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "keep"), "20 touches and 15 failures is partial")
	require.Nil(t, h.conn(id).LastFullAt)
}

// A slice that checkpoints, then clears its checkpoints, is retried from
// the beginning: the touches before the clear are made again by the retry,
// so the slice that stops keeps none of them, and they cannot dilute its
// failures.
func TestStoppedSliceKeepsNoTouchesBeforeClearedCheckpoints(t *testing.T) {
	h := newHarness(t, newAllStub, bridge.WithSliceLength(time.Hour))
	ctx, id := t.Context(), h.env.Conn.ID
	require.NoError(t, writeItem(ctx, h.env.Kit(), "s", "keep"))
	touchAll := func(ctx context.Context, k *bridge.Kit, gen int64) error {
		for i := range 200 {
			if err := k.Items().Touch(ctx, fmt.Sprintf("a%03d", i), gen); err != nil {
				return err
			}
		}
		return nil
	}
	slice := 0
	h.stub.onFull = func(ctx context.Context, k *bridge.Kit) error {
		gen, _, err := k.Items().BeginGeneration(ctx)
		if err != nil {
			return err
		}
		slice++
		if slice > 1 {
			// Retried from the beginning: the same 200 items, clean.
			return touchAll(ctx, k, gen)
		}
		if err := touchAll(ctx, k, gen); err != nil {
			return err
		}
		if err := k.State().SetCheckpoint(ctx, bridge.FullCrawlPass, "", "a"); err != nil {
			return err
		}
		// The listing changed under the crawl: it starts over.
		if err := k.State().ClearCheckpoints(ctx, bridge.FullCrawlPass); err != nil {
			return err
		}
		for i := range 21 {
			k.Fail(bridge.Failure{ExternalID: fmt.Sprintf("b%02d", i), Reason: "unreadable"})
		}
		return &bridge.SnoozeError{Until: time.Now()}
	}
	err := h.run(bridge.FullArgs{Connection: id})
	var snooze *river.JobSnoozeError
	require.ErrorAs(t, err, &snooze)
	require.NoError(t, h.run(bridge.FullArgs{Connection: id}))
	require.True(t, hasItem(t, h.env, "keep"), "200 touches and 21 failures is partial")
	require.Nil(t, h.conn(id).LastFullAt)
}

func TestRevocationDelay(t *testing.T) {
	require.Equal(t, 25*time.Minute,
		bridge.RevocationDelay(bridge.Connection{AccessEvery: 15 * time.Minute}))
	// A connection with no cadence of its own is synced at the default.
	require.Equal(t, bridge.DefaultAccessEvery+utils.BridgeSpaceCredentialTTL,
		bridge.RevocationDelay(bridge.Connection{}))
}

// A source must be one an account principal can name: a source with a colon
// would be refused only at link confirmation, after the member's token was
// spent.
func TestRegistryRefusesSourceNoPrincipalCanName(t *testing.T) {
	factory := func(bridge.Connection) (bridge.Connector, error) { return nil, nil }
	for _, source := range []string{"", "fake:tenant", strings.Repeat("s", 65)} {
		require.Panics(t, func() { bridge.NewRegistry().Register(source, factory) }, "%q", source)
	}
	require.NotPanics(t, func() { bridge.NewRegistry().Register("fake", factory) })
}

// A group has one connection per source: a second is refused while the
// first exists, removed but not yet torn down included, and allowed once
// the teardown has deleted it.
func TestCreateConnectionRefusesSecondOfSource(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	create := func() error {
		_, err := h.host.CreateConnection(ctx, env.Group, bridgetest.SourceName, "Again",
			nil, nil, bridge.ConnectionOptions{})
		return err
	}
	require.ErrorIs(t, create(), bridge.ErrConnectionExists)
	require.NoError(t, h.host.RemoveConnection(ctx, env.Conn.ID))
	require.ErrorIs(t, create(), bridge.ErrConnectionExists, "removed, not torn down")
	require.NoError(t, h.run(bridge.TeardownArgs{Connection: env.Conn.ID}))
	require.NoError(t, create(), "torn down")
	require.ErrorIs(t, create(), bridge.ErrConnectionExists)
}

// A teardown that lost its lock deletes no account link. By the time the
// stalled run resumes, the run that took over has torn the connection down,
// a new connection to the source exists and the member has linked the same
// account again: the stale run's delete is fenced, so the new link stays.
func TestStaleTeardownKeepsNewConnectionsLinks(t *testing.T) {
	var h *harness
	fake := accountPrincipal(bridgetest.SourceName, "U1")
	var took bool
	var again bridge.Connection
	h = newHarness(t, newAllStub, bridge.WithLockTiming(time.Minute, time.Hour),
		bridge.WithTeardownListedHook(func() {
			if took {
				return
			}
			took = true
			ctx, env := t.Context(), h.env
			// The stalled run's lock runs out; another run takes over.
			h.clock.Advance(2 * time.Minute)
			require.NoError(t, h.run(bridge.TeardownArgs{Connection: env.Conn.ID}))
			var err error
			again, err = h.host.CreateConnection(ctx, env.Group, bridgetest.SourceName,
				"Again", nil, nil, bridge.ConnectionOptions{})
			require.NoError(t, err)
			require.NoError(t, env.Links.Put(ctx, newLink(env, fake, env.Ana.DID)))
		}))
	ctx, env := t.Context(), h.env
	require.NoError(t, env.Links.Put(ctx, newLink(env, fake, env.Ana.DID)))
	require.NoError(t, h.host.RemoveConnection(ctx, env.Conn.ID))

	err := h.run(bridge.TeardownArgs{Connection: env.Conn.ID})
	requireCancelled(t, err)
	require.ErrorIs(t, err, bridge.ErrFenced)
	require.NotEmpty(t, again.ID)
	row, found, err := env.Links.Lookup(ctx, env.Group, fake)
	require.NoError(t, err)
	require.True(t, found, "the new connection's link is kept")
	require.Equal(t, env.Ana.DID, row.DID)
}

// Tearing down a group's connection to a source deletes the group's links
// of that source's accounts, through the link store: no connection of the
// source remains to use them, and a later one starts with none.
func TestTeardownDeletesTheSourcesAccountLinks(t *testing.T) {
	h := newHarness(t, newAllStub)
	ctx, env := t.Context(), h.env
	fake := accountPrincipal(bridgetest.SourceName, "U1")
	other := accountPrincipal("slack", "U2")
	email := emailPrincipal(string(env.Cy.Email))
	for p, did := range map[bridge.Principal]syntax.DID{
		fake: env.Ana.DID, other: env.Bo.DID, email: env.Cy.DID,
	} {
		require.NoError(t, env.Links.Put(ctx, newLink(env, p, did)))
	}
	require.NoError(t, h.host.RemoveConnection(ctx, env.Conn.ID))
	require.NoError(t, h.run(bridge.TeardownArgs{Connection: env.Conn.ID}))

	_, found, err := env.Links.Lookup(ctx, env.Group, fake)
	require.NoError(t, err)
	require.False(t, found, "the source's account link is deleted")
	for _, p := range []bridge.Principal{other, email} {
		_, found, err := env.Links.Lookup(ctx, env.Group, p)
		require.NoError(t, err)
		require.True(t, found, "%s is kept", p)
	}
	_, err = env.Spaces.GetRecord(ctx, atgrp.IdentitySpace(env.Group), env.Group,
		habitat_syntax.IdentityLinkCollection, bridge.LinkKey(fake))
	require.ErrorIs(t, err, spaces.ErrRecordNotFound, "the record goes, not only its row")
}
