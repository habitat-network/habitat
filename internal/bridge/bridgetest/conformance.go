package bridgetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Harness is what a connector's own tests implement to be driven by the
// conformance suite: the connector, and scripted changes to the source it
// reads. People are named by email: the suite's people are those of [Env].
// A change the source has no notion of is a no-op.
type Harness interface {
	// Connector returns the connector under test. Every call returns the
	// same connector, reading the harness's source.
	Connector() bridge.Connector
	// SpaceFor returns the kit key the connector uses for a scope.
	SpaceFor(scope string) string
	// ItemFor returns the external id the connector uses for an item.
	ItemFor(item string) string

	// AddScope adds a scope. An org-wide scope is readable by everyone with
	// an account at the source; any other by its members. Each member gets
	// an account at the source.
	AddScope(id string, orgWide bool, memberEmails ...string)
	// SetScopeMembers replaces a scope's members. Each gets an account.
	SetScopeMembers(id string, memberEmails ...string)
	// AddAccount gives email an account at the source, in no scope.
	AddAccount(email string)
	// BreakScopePermissions makes reading a scope's permissions fail, as a
	// source answers when the connection may not read them, or read again.
	BreakScopePermissions(id string, broken bool)
	// BreakScopeListing makes listing a scope's items fail, or list again.
	BreakScopeListing(id string, broken bool)
	// RemoveScope removes a scope and its items.
	RemoveScope(id string)
	// AddItem adds an item to a scope.
	AddItem(scope, id string)
	// BreakItem makes reading an item fail, or read again.
	BreakItem(id string, broken bool)
	// MoveItem moves an item to another scope.
	MoveItem(id, toScope string)
	// CutRunsShort(true) makes every later pass a run that does not cover
	// the source: the source loses reads partway through it, as when it
	// throttles or times out (the fake source fails every second read). A
	// conforming connector notices that its run is partial and applies
	// removals only: it widens no grant and deletes nothing, and a full
	// crawl ends without the host sweeping (it reports [bridge.Kit.Partial],
	// or returns early with an error such as a [bridge.SnoozeError]).
	// CutRunsShort(false) makes runs whole again.
	CutRunsShort(bool)
}

// DefaultMaxCuts is how many stops ResumesFromAnyStop tries at most, unless
// the harness implements [MaxCutter].
const DefaultMaxCuts = 40

// MaxCutter is an option a [Harness] may implement: MaxCuts bounds the stops
// ResumesFromAnyStop tries, to keep it fast for a connector whose clean full
// crawl makes many writes. Past it, stops are spread evenly over the writes,
// so some are not tried. A harness that does not implement it gets
// [DefaultMaxCuts]; a value under 1 means every write.
type MaxCutter interface {
	MaxCuts() int
}

// Subtest is one obligation of the conformance suite, run on a fresh
// [Suite]. Run asserts through s.TB.
type Subtest struct {
	Name string
	Run  func(s *Suite)
}

// RunConformance runs every subtest of [Subtests] against the connector of
// a fresh harness, each on its own environment.
func RunConformance(t *testing.T, newHarness func(t *testing.T) Harness) {
	for _, st := range Subtests() {
		t.Run(st.Name, func(t *testing.T) {
			st.Run(NewSuite(t, t, newHarness(t)))
		})
	}
}

// Subtests returns the conformance suite's subtests, in order.
func Subtests() []Subtest {
	return []Subtest{
		{"FailedItemDoesNotBlock", failedItemDoesNotBlock},
		{"PolicyBeforeContent", policyBeforeContent},
		{"OnlyListedMembersRead", onlyListedMembersRead},
		{"NonMemberNeverReads", nonMemberNeverReads},
		{"RemovalRevokes", removalRevokes},
		{"NarrowFirst", narrowFirst},
		{"UnknownMeansNobody", unknownMeansNobody},
		{"MalformedPrincipalMeansNobody", malformedPrincipalMeansNobody},
		{"BrokenPermissionsDoNotWiden", brokenPermissionsDoNotWiden},
		{"AccessPartialNotFresh", accessPartialNotFresh},
		{"MoveIsDeleteThenCreate", moveIsDeleteThenCreate},
		{"MissingScopeRevokedThenDeleted", missingScopeRevokedThenDeleted},
		{"PartialRunNeverWidens", partialRunNeverWidens},
		{"ResumesFromAnyStop", resumesFromAnyStop},
		{"AccessNotStarvedByContent", accessNotStarvedByContent},
		{"OrgWideExcludesNonAccounts", orgWideExcludesNonAccounts},
		{"IdempotentResync", idempotentResync},
		{"SuspendedBlocksEveryone", suspendedBlocksEveryone},
		{"LinkMovedWhileSuspended", linkMovedWhileSuspended},
		{"MemberLeavesGroup", memberLeavesGroup},
		{"AdminsModeNobodyReads", adminsModeNobodyReads},
		{"OrgModeEveryAccountReads", orgModeEveryAccountReads},
		{"TeardownLeavesNothing", teardownLeavesNothing},
		{"UnreadableScopeIsSkipped", unreadableScopeIsSkipped},
		{"LinkGrantsWithoutSync", linkGrantsWithoutSync},
		{"MixedCaseLinkGrantsWithoutSync", mixedCaseLinkGrantsWithoutSync},
		{"UnlinkRevokesWithoutSync", unlinkRevokesWithoutSync},
		{"JoinGrantsWithoutSync", joinGrantsWithoutSync},
		{"LeaveRevokesImmediately", leaveRevokesImmediately},
	}
}

// maxSlices bounds how many slices a full crawl may take in the suite.
const maxSlices = 100

// maxDrainRounds bounds how many times [Suite.Drain] lists the queue, and
// how many times it runs one job that asks to run again at once.
const maxDrainRounds = 50

// Suite is one subtest's world: an [Env], a host running the harness's
// connector over it, a recorder of the kit's effects and a cutter of its
// writes, and the connection under test.
type Suite struct {
	// TB receives the suite's assertions. The environment's own failures
	// (a database error) go to the *testing.T it was built with.
	TB   testing.TB
	H    Harness
	Env  *Env
	Host *Host
	Rec  *Recorder
	Cut  *Cutter
	// Conn is the connection under test, set by [Suite.Connect].
	Conn bridge.Connection
}

// NewSuite builds a suite for h on a fresh environment of t, asserting
// through tb.
func NewSuite(t *testing.T, tb testing.TB, h Harness) *Suite {
	t.Helper()
	env := NewEnv(t)
	// The suite's connection is the one Connect makes.
	env.DropConn()
	rec := NewRecorder(t, env)
	db, cut := NewCutter(t, env)
	deps := env.Deps
	deps.DB = db
	deps.Members = rec.Members(env.Deps.Members)
	host := NewHost(t, env, deps, h.Connector())
	return &Suite{TB: tb, H: h, Env: env, Host: host, Rec: rec, Cut: cut}
}

// Connect creates a connection of the group to the connector's source with
// opts, enables it, and makes it the connection under test.
func (s *Suite) Connect(opts bridge.ConnectionOptions) {
	s.TB.Helper()
	ctx := s.TB.Context()
	conn, err := s.Host.CreateConnection(ctx, s.Env.Group, s.H.Connector().Source(),
		"Conformance", nil, nil, opts)
	require.NoError(s.TB, err)
	checks, err := s.Host.Enable(ctx, conn.ID)
	require.NoError(s.TB, err)
	for _, c := range checks {
		require.True(s.TB, c.OK, "check %s failed: %s", c.Name, c.Detail)
	}
	s.Conn = conn
	s.Conn = s.conn()
}

// Disconnect removes the connection under test and runs its teardown to
// its end, so that the group can connect the source again.
func (s *Suite) Disconnect() {
	s.TB.Helper()
	require.NoError(s.TB, s.Host.RemoveConnection(s.TB.Context(), s.Conn.ID))
	require.NoError(s.TB, s.run(bridge.TeardownArgs{Connection: s.Conn.ID}))
	s.Conn = bridge.Connection{}
}

func (s *Suite) conn() bridge.Connection {
	s.TB.Helper()
	conn, err := s.Env.Store.GetConnection(s.TB.Context(), s.Conn.ID)
	require.NoError(s.TB, err)
	return conn
}

func (s *Suite) run(args bridge.JobArgs) error {
	return s.Host.RunNow(s.TB.Context(), args)
}

// Access runs the connection's access sync.
func (s *Suite) Access() error { return s.run(bridge.AccessArgs{Connection: s.Conn.ID}) }

// drainable decodes the args of the job kinds [Suite.Drain] runs.
var drainable = map[string]func(raw []byte) (bridge.JobArgs, error){ //nolint:gochecknoglobals // a constant table
	bridge.LinkChangedArgs{}.Kind():   decodeArgs[bridge.LinkChangedArgs],
	bridge.MemberChangedArgs{}.Kind(): decodeArgs[bridge.MemberChangedArgs],
	bridge.IdentityArgs{}.Kind():      decodeArgs[bridge.IdentityArgs],
	bridge.AccessArgs{}.Kind():        decodeArgs[bridge.AccessArgs],
}

func decodeArgs[T bridge.JobArgs](raw []byte) (bridge.JobArgs, error) {
	var args T
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, err
	}
	return args, nil
}

// Drain runs every queued job of kinds, as River would, and deletes each one
// once it has run, so a later job with the same args is not skipped as a
// duplicate of it; then it runs the jobs those inserted, until none of kinds
// is left. A job that asks to run again at once (a zero snooze) is run
// again. Jobs of other kinds are left queued. Kinds are among those of
// [bridge.LinkChangedArgs], [bridge.MemberChangedArgs], [bridge.IdentityArgs]
// and [bridge.AccessArgs].
func (s *Suite) Drain(kinds ...string) {
	s.TB.Helper()
	ctx := s.TB.Context()
	for _, kind := range kinds {
		require.Contains(s.TB, drainable, kind, "Drain does not run %s jobs", kind)
	}
	client := s.Host.Queue.Client()
	for range maxDrainRounds {
		res, err := client.JobList(ctx, river.NewJobListParams().Kinds(kinds...).First(1000))
		require.NoError(s.TB, err)
		if len(res.Jobs) == 0 {
			return
		}
		for _, job := range res.Jobs {
			args, err := drainable[job.Kind](job.EncodedArgs)
			require.NoError(s.TB, err)
			s.runToEnd(args)
			_, err = client.JobDelete(ctx, job.ID)
			require.NoError(s.TB, err)
		}
	}
	require.FailNow(s.TB, "the queue did not drain", "after %d rounds", maxDrainRounds)
}

// runToEnd runs a job, again while it asks to run again at once.
func (s *Suite) runToEnd(args bridge.JobArgs) {
	s.TB.Helper()
	for range maxDrainRounds {
		err := s.run(args)
		var snooze *river.JobSnoozeError
		if !errors.As(err, &snooze) || snooze.Duration > 0 {
			require.NoError(s.TB, err, "%s job %+v", args.Kind(), args)
			return
		}
	}
	require.FailNow(s.TB, "a job kept asking to run again", "%s %+v", args.Kind(), args)
}

// Full runs the connection's full crawl to its end: while a slice ends with
// a zero snooze, it runs the next one.
func (s *Suite) Full() error {
	s.TB.Helper()
	return s.runSliced(bridge.FullArgs{Connection: s.Conn.ID})
}

// Crawl runs the connection's incremental crawl to its end, slice after
// slice.
func (s *Suite) Crawl() error {
	s.TB.Helper()
	return s.runSliced(bridge.CrawlArgs{Connection: s.Conn.ID})
}

// Prune runs the connection's prune to its end, slice after slice.
func (s *Suite) Prune() error {
	s.TB.Helper()
	return s.runSliced(bridge.PruneArgs{Connection: s.Conn.ID})
}

// runSliced runs a content pass while a slice ends with a zero snooze, and
// returns what its last slice returned to River.
func (s *Suite) runSliced(args bridge.JobArgs) error {
	s.TB.Helper()
	for range maxSlices {
		err := s.run(args)
		var snooze *river.JobSnoozeError
		if !errors.As(err, &snooze) || snooze.Duration > 0 {
			return err
		}
	}
	require.FailNow(s.TB, "a content pass did not end",
		"%s after %d slices", args.Kind(), maxSlices)
	return nil
}

// Content runs the connection's content pass: a full crawl if none has
// completed yet or the connector has no incremental crawl, its incremental
// crawl otherwise.
func (s *Suite) Content() error {
	s.TB.Helper()
	_, incremental := s.H.Connector().(bridge.IncrementalCrawler)
	if !incremental || s.conn().LastFullAt == nil {
		return s.Full()
	}
	return s.Crawl()
}

// Sync runs the access sync, then the content pass, and returns what each
// returned to River.
func (s *Suite) Sync() (access, content error) {
	s.TB.Helper()
	access = s.Access()
	content = s.Content()
	return access, content
}

// RequireSync syncs and requires both passes to complete.
func (s *Suite) RequireSync() {
	s.TB.Helper()
	access, content := s.Sync()
	require.NoError(s.TB, access, "the access sync must complete")
	require.NoError(s.TB, content, "the content pass must complete")
}

// Space returns the space of a scope, from the host's ledger, and whether
// it has one.
func (s *Suite) Space(scope string) (habitat_syntax.SpaceURI, bool) {
	s.TB.Helper()
	key := s.H.SpaceFor(scope)
	for _, sp := range s.ledger() {
		if sp.Key == key {
			return sp.Space, true
		}
	}
	return "", false
}

// RequireSpace returns the space of a scope, which must exist.
func (s *Suite) RequireSpace(scope string) habitat_syntax.SpaceURI {
	s.TB.Helper()
	space, ok := s.Space(scope)
	require.True(s.TB, ok, "scope %q has no space", scope)
	exists, err := s.Env.Spaces.CheckSpaceExists(s.TB.Context(), space)
	require.NoError(s.TB, err)
	require.True(s.TB, exists, "the space of scope %q is in the ledger but does not exist", scope)
	return space
}

func (s *Suite) ledger() []bridge.Space {
	s.TB.Helper()
	rows, err := s.Env.KitFor(s.Conn, s.Env.Fence).Spaces().List(s.TB.Context())
	require.NoError(s.TB, err)
	return rows
}

// Reads reports whether p can read the space of scope. A scope with no
// space is read by nobody.
func (s *Suite) Reads(p Person, scope string) bool {
	s.TB.Helper()
	space, ok := s.Space(scope)
	return ok && s.Env.CanRead(p.DID, space)
}

// HasItem reports whether the space of scope holds a record of item.
func (s *Suite) HasItem(scope, item string) bool {
	s.TB.Helper()
	space, ok := s.Space(scope)
	if !ok {
		return false
	}
	ctx := s.TB.Context()
	rows, err := s.Env.KitFor(s.Conn, s.Env.Fence).Items().Get(ctx, s.H.ItemFor(item))
	require.NoError(s.TB, err)
	for _, row := range rows {
		if row.Space != space {
			continue
		}
		_, err := s.Env.Spaces.GetRecord(ctx, space, s.Env.Group, row.Collection, row.Rkey)
		if errors.Is(err, spaces.ErrRecordNotFound) {
			continue
		}
		require.NoError(s.TB, err)
		return true
	}
	return false
}

// ReadsItem reports whether p reads item in the space of scope.
func (s *Suite) ReadsItem(p Person, scope, item string) bool {
	s.TB.Helper()
	return s.HasItem(scope, item) && s.Reads(p, scope)
}

func email(p Person) string { return string(p.Email) }

func (s *Suite) requireReaders(scope string, want map[Person]bool) {
	s.TB.Helper()
	for p, reads := range want {
		require.Equal(s.TB, reads, s.Reads(p, scope),
			"%s reading scope %q", p.Email, scope)
	}
}

// requireOrder requires an event matching first, and one matching then, and
// the first of the former before the first of the latter.
func requireOrder(tb testing.TB, events []Event, what string, first, then func(Event) bool) {
	tb.Helper()
	i := slices.IndexFunc(events, first)
	j := slices.IndexFunc(events, then)
	require.True(tb, i >= 0 && j >= 0 && i < j,
		"%s: wanted the first before the second, got positions %d and %d in:\n%s",
		what, i, j, listEvents(events))
}

func listEvents(events []Event) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintln(&b, e)
	}
	return b.String()
}

func failedItemDoesNotBlock(s *Suite) {
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(s.Env.Ana))
	s.H.AddItem("s", "good")
	s.H.AddItem("s", "bad")
	s.H.BreakItem("bad", true)
	s.RequireSync()
	require.True(s.TB, s.HasItem("s", "good"), "the readable item is written")
	require.False(s.TB, s.HasItem("s", "bad"))

	s.H.BreakItem("bad", false)
	s.RequireSync()
	require.True(s.TB, s.HasItem("s", "bad"), "the item is written once it reads")
	require.True(s.TB, s.HasItem("s", "good"))

	s.H.BreakItem("bad", true)
	s.RequireSync()
	require.True(s.TB, s.HasItem("s", "bad"),
		"an item that cannot be read keeps its records: a failure is not a deletion")
}

func policyBeforeContent(s *Suite) {
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(s.Env.Ana))
	s.H.AddItem("s", "i")
	mark := s.Rec.Mark()
	s.RequireSync()
	space := s.RequireSpace("s")
	final := s.Rec.Audience(s.TB.Context(), space)
	var puts int
	for _, e := range s.Rec.Since(mark) {
		if e.Kind != EventRecordPut || e.Space != space || !isContent(e.Collection) {
			continue
		}
		puts++
		require.Equal(s.TB, final, e.Audience,
			"policy before content: %s was written before the space had its final policy", e)
	}
	require.NotZero(s.TB, puts, "the item was written")
	require.True(s.TB, s.ReadsItem(s.Env.Ana, "s", "i"))
}

func onlyListedMembersRead(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.requireReaders(
		"s",
		map[Person]bool{env.Ana: true, env.Bo: true, env.Cy: false, env.Dee: false},
	)
	require.True(s.TB, s.ReadsItem(env.Ana, "s", "i"))
}

func nonMemberNeverReads(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Dee))
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.requireReaders("s", map[Person]bool{env.Ana: true, env.Dee: false})
	var principals []string
	require.NoError(s.TB, env.DB.Model(&bridge.Watch{}).
		Where("connection = ?", s.Conn.ID).Pluck("principal", &principals).Error)
	require.True(s.TB, slices.ContainsFunc(principals, func(p string) bool {
		return strings.Contains(strings.ToLower(p), email(env.Dee))
	}), "a watch for %s, who does not resolve to a member: watches are %v", env.Dee.Email, principals)
}

func removalRevokes(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.RequireSync()
	require.True(s.TB, s.Reads(env.Bo, "s"))
	s.H.SetScopeMembers("s", email(env.Ana))
	require.NoError(s.TB, s.Access())
	s.requireReaders("s", map[Person]bool{env.Ana: true, env.Bo: false})
}

// narrowFirst requires a removal from a space's member list before an
// addition to it in the same sync. It observes member list events only
// (EventMembersRemove, EventMembersPut): the order of connection role
// assignments, and of policy changes, is not checked here.
func narrowFirst(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.RequireSync()
	space := s.RequireSpace("s")
	mark := s.Rec.Mark()
	s.H.SetScopeMembers("s", email(env.Ana), email(env.Cy))
	s.RequireSync()
	s.requireReaders("s", map[Person]bool{env.Ana: true, env.Bo: false, env.Cy: true})
	requireOrder(s.TB, s.Rec.Since(mark), "narrow first: removing bo, then granting cy",
		func(e Event) bool {
			return e.Kind == EventMembersRemove && e.Space == space &&
				slices.Contains(e.DIDs, env.Bo.DID)
		},
		func(e Event) bool {
			return e.Kind == EventMembersPut && e.Space == space &&
				slices.Contains(e.DIDs, env.Cy.DID)
		})
}

func unknownMeansNobody(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.H.AddItem("s", "i")
	s.H.BreakScopePermissions("s", true)
	_, _ = s.Sync()
	s.RequireSpace("s")
	s.requireReaders("s", map[Person]bool{env.Ana: false, env.Bo: false, env.Cy: false})
}

// A principal that does not normalize (here an email the source holds
// malformed) names nobody, as [bridge.KitIdentity.Resolve] says: the
// connector skips it rather than watching it, which
// [bridge.KitIdentity.Watch] refuses, so the access sync completes and
// everyone else is granted.
func malformedPrincipalMeansNobody(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	const malformed = "not an email"
	s.H.AddScope("s", false, email(env.Ana), malformed, email(env.Bo))
	s.H.AddScope("o", true)
	s.H.AddItem("s", "i")
	s.H.AddItem("o", "j")
	s.RequireSync()
	want := map[Person]bool{env.Ana: true, env.Bo: true, env.Cy: false, env.Dee: false}
	s.requireReaders("s", want)
	s.requireReaders("o", want)
}

func brokenPermissionsDoNotWiden(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana))
	s.H.AddItem("s", "i")
	s.RequireSync()
	require.True(s.TB, s.ReadsItem(env.Ana, "s", "i"))
	s.H.SetScopeMembers("s", email(env.Ana), email(env.Bo))
	s.H.BreakScopePermissions("s", true)
	_, _ = s.Sync()
	require.False(s.TB, s.Reads(env.Bo, "s"),
		"broken permissions must not widen: bo was added while they could not be read")
}

// accessPartialNotFresh requires an access sync that could not read a
// scope's permissions to say so ([bridge.Kit.Fail] or
// [bridge.Kit.MarkPartial]): the host then does not count it as a fresh
// view of who may read, which would reset the staleness clock.
func accessPartialNotFresh(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana))
	s.RequireSync()
	synced := s.conn().AccessSyncedAt
	require.NotNil(s.TB, synced, "a whole access sync is fresh")
	s.Host.Clock.Advance(time.Hour)
	s.H.BreakScopePermissions("s", true)
	_ = s.Access()
	after := s.conn().AccessSyncedAt
	require.NotNil(s.TB, after)
	require.True(
		s.TB,
		after.Equal(*synced),
		"an access sync that could not read a scope's permissions is not fresh: synced at %s, then %s",
		synced,
		after,
	)
}

func moveIsDeleteThenCreate(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("a", false, email(env.Ana))
	s.H.AddScope("b", false, email(env.Bo))
	s.H.AddItem("a", "i")
	s.H.AddItem("b", "other")
	s.RequireSync()
	require.True(s.TB, s.ReadsItem(env.Ana, "a", "i"))
	a, b := s.RequireSpace("a"), s.RequireSpace("b")
	mark := s.Rec.Mark()
	s.H.MoveItem("i", "b")
	s.RequireSync()
	requireOrder(
		s.TB,
		s.Rec.Since(mark),
		"move: delete from a, then write into b",
		func(e Event) bool {
			return e.Kind == EventRecordDelete && e.Space == a && isContent(e.Collection)
		},
		func(e Event) bool { return e.Kind == EventRecordPut && e.Space == b && isContent(e.Collection) },
	)
	require.False(s.TB, s.HasItem("a", "i"), "the item left a")
	require.False(s.TB, s.Reads(env.Ana, "b"))
	require.True(s.TB, s.ReadsItem(env.Bo, "b", "i"))
}

func missingScopeRevokedThenDeleted(s *Suite) {
	env := s.Env
	if _, ok := s.H.Connector().(bridge.Pruner); !ok {
		s.TB.Skip("the connector has no prune pass")
	}
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.H.AddItem("s", "i")
	s.RequireSync()
	space := s.RequireSpace("s")
	s.H.RemoveScope("s")
	require.NoError(s.TB, s.Access())
	s.requireReaders("s", map[Person]bool{env.Ana: false, env.Bo: false, env.Cy: false})
	exists, err := env.Spaces.CheckSpaceExists(s.TB.Context(), space)
	require.NoError(s.TB, err)
	require.True(s.TB, exists, "an access sync revokes, and only a prune deletes")

	require.NoError(s.TB, s.run(bridge.PruneArgs{Connection: s.Conn.ID}))
	exists, err = env.Spaces.CheckSpaceExists(s.TB.Context(), space)
	require.NoError(s.TB, err)
	require.False(s.TB, exists, "the prune deletes the space of the missing scope")
	_, ok := s.Space("s")
	require.False(s.TB, ok)
}

func partialRunNeverWidens(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	// Several scopes, all of which bo joins: however the lost reads fall,
	// some of the new members are read, and must not be granted.
	scopes := []string{"p", "q", "r", "s"}
	for _, scope := range scopes {
		s.H.AddScope(scope, false, email(env.Ana))
		s.H.AddItem(scope, scope+"1")
	}
	// And one that turns org-wide, which a whole run may need a new space
	// for: a partial run must not delete the old one. (Its name places its
	// permissions among the reads the fake source answers.)
	s.H.AddScope("pk", false, email(env.Ana))
	s.H.AddItem("pk", "pk1")
	s.RequireSync()
	before := s.ledger()
	for _, scope := range scopes {
		s.H.SetScopeMembers(scope, email(env.Ana), email(env.Bo))
	}
	s.H.RemoveScope("pk")
	s.H.AddScope("pk", true)
	s.H.AddItem("pk", "pk1")
	s.H.CutRunsShort(true)
	mark := s.Rec.Mark()
	_, _ = s.Sync()
	s.H.CutRunsShort(false)
	for _, scope := range append(scopes, "pk") {
		require.False(s.TB, s.Reads(env.Bo, scope), "a partial run must not widen scope %q", scope)
		require.True(s.TB, s.HasItem(scope, scope+"1"), "a partial run deletes nothing")
	}
	require.Equal(s.TB, before, s.ledger(), "a partial run deletes no space")
	for _, sp := range before {
		exists, err := env.Spaces.CheckSpaceExists(s.TB.Context(), sp.Space)
		require.NoError(s.TB, err)
		require.True(s.TB, exists)
	}
	for _, e := range s.Rec.Since(mark) {
		require.False(s.TB, e.Kind == EventRecordDelete && isContent(e.Collection),
			"a partial run deletes no record: %s", e)
	}
}

// stateSnapshot is what a connection made, free of anything that names the
// connection: for comparing two connections that synced the same source.
type stateSnapshot struct {
	// Keys are the keys of every space in the connection's ledger, in any
	// state: a stray space is a difference.
	Keys []string
	// Scopes are the scopes asked for, by scope.
	Scopes map[string]scopeSnapshot
}

type scopeSnapshot struct {
	// State is the ledger row's state: a space left "creating" by a cut run
	// is a difference.
	State      string
	PolicyKind string
	Readers    []string
	// Records are "<collection> <external id> <title> <text>".
	Records []string
}

// snapshot returns the state of the connection under test for scopes, and
// the rkeys of the content records it holds.
func (s *Suite) snapshot(scopes []string) (stateSnapshot, map[syntax.RecordKey]bool) {
	s.TB.Helper()
	env, ctx := s.Env, s.TB.Context()
	snap := stateSnapshot{Scopes: map[string]scopeSnapshot{}}
	rkeys := map[syntax.RecordKey]bool{}
	ledger := s.ledger()
	for _, sp := range ledger {
		snap.Keys = append(snap.Keys, sp.Key)
	}
	for _, scope := range scopes {
		i := slices.IndexFunc(
			ledger,
			func(sp bridge.Space) bool { return sp.Key == s.H.SpaceFor(scope) },
		)
		if i < 0 {
			snap.Scopes[scope] = scopeSnapshot{}
			continue
		}
		sp := ledger[i]
		ss := scopeSnapshot{State: sp.State, PolicyKind: sp.PolicyKind}
		for _, p := range []Person{env.Ana, env.Bo, env.Cy, env.Dee} {
			if env.CanRead(p.DID, sp.Space) {
				ss.Readers = append(ss.Readers, email(p))
			}
		}
		for _, collection := range []syntax.NSID{bridge.DocumentCollection, bridge.MessageCollection} {
			records, err := env.Spaces.ListRecords(ctx, sp.Space, env.Group, &collection)
			require.NoError(s.TB, err)
			for _, r := range records {
				raw, err := json.Marshal(r.Value)
				require.NoError(s.TB, err)
				var v struct {
					Title, Text string
					Origin      struct {
						ExternalID string `json:"externalId"`
					}
				}
				require.NoError(s.TB, json.Unmarshal(raw, &v))
				ss.Records = append(ss.Records,
					fmt.Sprintf("%s %s %s %s", collection, v.Origin.ExternalID, v.Title, v.Text))
				rkeys[r.Rkey] = true
			}
		}
		slices.Sort(ss.Records)
		snap.Scopes[scope] = ss
	}
	return snap, rkeys
}

// requireOneRkeyPerRecord requires every content record the events since
// mark put into the connection's spaces to be one it still holds: a record
// written again under another rkey would leave one behind.
func (s *Suite) requireOneRkeyPerRecord(mark int, held map[syntax.RecordKey]bool, what string) {
	s.TB.Helper()
	mine := map[habitat_syntax.SpaceURI]bool{}
	for _, sp := range s.ledger() {
		mine[sp.Space] = true
	}
	for _, e := range s.Rec.Since(mark) {
		if e.Kind == EventRecordPut && mine[e.Space] && isContent(e.Collection) {
			require.True(s.TB, held[e.Rkey],
				"%s: %s was written but is not among the records the space holds", what, e)
		}
	}
}

// silenceLogs discards the default logger's output until the returned
// function runs: a cut run's lock release fails, as a crashed one's would,
// and the host logs it.
func silenceLogs() func() {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	return func() { slog.SetDefault(prev) }
}

// resumesFromAnyStop cuts each content pass the connector has (a full
// crawl, a prune, an incremental crawl) after each of its writes in turn,
// as a crash would, then runs it again to its end, and requires the state an
// uncut run leaves.
func resumesFromAnyStop(s *Suite) {
	env := s.Env
	scopes := []string{"a", "b", "c", "d", "e"}
	s.H.AddAccount(email(env.Ana))
	s.H.AddScope("a", false, email(env.Ana))
	s.H.AddScope("b", true)
	s.H.AddScope("c", false, email(env.Bo), email(env.Cy))
	s.H.AddItem("a", "a1")
	s.H.AddItem("a", "a2")
	s.H.AddItem("b", "b1")
	s.H.AddItem("c", "c1")
	reconnect := func() {
		// A group has one connection per source: the last run's goes first.
		if s.Conn.ID != "" {
			s.Disconnect()
		}
		s.Connect(bridge.ConnectionOptions{})
	}

	want := s.requireResumes("the full crawl", scopes, reconnect, s.Full, s.RequireSync)
	for _, scope := range scopes[:3] {
		require.NotEmpty(s.TB, want.Scopes[scope].Records, "the clean run wrote scope %q", scope)
	}

	if _, ok := s.H.Connector().(bridge.Pruner); ok {
		// Two scopes are synced, then removed at the source: the prune
		// deletes their spaces.
		want := s.requireResumes("the prune", scopes, func() {
			s.H.AddScope("d", false, email(env.Ana))
			s.H.AddItem("d", "d1")
			s.H.AddScope("e", true)
			s.H.AddItem("e", "e1")
			reconnect()
			s.RequireSync()
			s.RequireSpace("d")
			s.RequireSpace("e")
			s.H.RemoveScope("d")
			s.H.RemoveScope("e")
		}, s.Prune, func() { require.NoError(s.TB, s.Prune(), "the prune must complete") })
		for _, scope := range []string{"d", "e"} {
			require.Empty(s.TB, want.Scopes[scope], "the clean prune deleted scope %q", scope)
		}
	}

	if _, ok := s.H.Connector().(bridge.IncrementalCrawler); ok {
		// An item moves after the full crawl: the incremental crawl writes
		// it where it is now.
		s.requireResumes("the incremental crawl", scopes, func() {
			s.H.MoveItem("a2", "a")
			reconnect()
			s.RequireSync()
			s.H.MoveItem("a2", "c")
		}, s.Crawl, func() { require.NoError(s.TB, s.Crawl(), "the crawl must complete") })
	}
}

// requireResumes runs setup, then pass uncut, counting its writes, then
// finish, and takes the state of scopes it leaves as the goal, which it
// returns. Then, for stops spread over those writes ([MaxCutter]), it runs
// setup again, cuts pass after that many writes, lets the crashed run's
// lock run out, runs finish, which must take the pass to its end, and
// requires the same state.
func (s *Suite) requireResumes(
	what string, scopes []string, setup func(), pass func() error, finish func(),
) stateSnapshot {
	s.TB.Helper()
	mark := s.Rec.Mark()
	setup()
	begun := s.Cut.Begun()
	require.NoError(s.TB, pass(), "%s, uncut, must complete", what)
	writes := s.Cut.Begun() - begun
	s.TB.Logf("%s, uncut, makes %d writes", what, writes)
	finish()
	want, held := s.snapshot(scopes)
	s.requireOneRkeyPerRecord(mark, held, what+", uncut")

	defer silenceLogs()()
	maxCuts := DefaultMaxCuts
	if mc, ok := s.H.(MaxCutter); ok {
		maxCuts = mc.MaxCuts()
	}
	step := 1
	if maxCuts > 0 {
		step = max(1, (writes+maxCuts-1)/maxCuts)
	}
	for n := 1; n < writes; n += step {
		mark := s.Rec.Mark()
		setup()
		refused := s.Cut.Refused()
		s.Cut.Arm(n)
		_ = pass()
		s.Cut.Disarm()
		require.Greater(s.TB, s.Cut.Refused(), refused, "%s was cut after %d writes", what, n)
		// A crashed run never released its lock: let it run out.
		s.Host.Clock.Advance(10 * time.Minute)
		finish()
		got, held := s.snapshot(scopes)
		require.Equal(s.TB, want, got,
			"%s cut after %d of %d writes, then run again", what, n, writes)
		s.requireOneRkeyPerRecord(mark, held, fmt.Sprintf("%s cut after %d writes", what, n))
	}
	return want
}

// accessNotStarvedByContent runs each content pass the connector has (a
// full crawl, an incremental crawl, a prune) while access work is always
// waiting: an access sync is queued at every write, and stays queued. Each
// slice must do some work, then end at the connector's next look at
// [bridge.Kit.SliceDone]; the access sync runs between slices; the pass is
// stamped only at its real end, and it does end.
func accessNotStarvedByContent(s *Suite) {
	env, ctx := s.Env, s.TB.Context()
	scopes := []string{"keep", "p1", "p2", "p3", "p4"}
	s.H.AddAccount(email(env.Ana))
	for _, scope := range scopes {
		s.H.AddScope(scope, false, email(env.Ana))
		s.H.AddItem(scope, scope+"-item")
	}
	s.Connect(bridge.ConnectionOptions{})
	access := bridge.AccessArgs{Connection: s.Conn.ID}
	s.Cut.OnBegin(func() {
		// River's unique key keeps one waiting.
		_, err := s.Host.Queue.Insert(ctx, access, nil)
		require.NoError(s.TB, err)
	})
	defer s.Cut.OnBegin(nil)
	missing := func(item string) func() int {
		return func() int {
			n := 0
			for _, scope := range scopes {
				if !s.HasItem(scope, scope+item) {
					n++
				}
			}
			return n
		}
	}

	_, full := s.H.Connector().(bridge.FullCrawler)
	if full {
		s.requireYieldsToAccess("the full crawl", bridge.FullArgs{Connection: s.Conn.ID},
			missing("-item"), func(c bridge.Connection) *time.Time { return c.LastFullAt })
	}
	require.NoError(s.TB, s.Access())
	if !full {
		require.NoError(s.TB, s.Content())
	}

	if _, ok := s.H.Connector().(bridge.IncrementalCrawler); ok {
		for _, scope := range scopes {
			s.H.AddItem(scope, scope+"-new")
		}
		s.requireYieldsToAccess("the incremental crawl", bridge.CrawlArgs{Connection: s.Conn.ID},
			missing("-new"), func(c bridge.Connection) *time.Time { return c.LastCrawlAt })
	}

	if _, ok := s.H.Connector().(bridge.Pruner); ok {
		gone := scopes[1:]
		for _, scope := range gone {
			s.RequireSpace(scope)
			s.H.RemoveScope(scope)
		}
		s.requireYieldsToAccess("the prune", bridge.PruneArgs{Connection: s.Conn.ID},
			func() int {
				n := 0
				for _, scope := range gone {
					if _, ok := s.Space(scope); ok {
						n++
					}
				}
				return n
			}, func(c bridge.Connection) *time.Time { return c.LastPruneAt })
		_, ok := s.Space("keep")
		require.True(s.TB, ok, "the prune kept the scope the source still has")
	}
}

// requireYieldsToAccess runs the content pass of args, slice after slice,
// while an access sync stays queued, running the access sync whenever the
// pass waits for it and after every slice. left counts the work the pass
// still has to do, stamp the connection's stamp of the pass. Each slice must
// do some work before it yields, the first must not do it all, the pass is
// stamped only once it ends, and it must end.
func (s *Suite) requireYieldsToAccess(
	what string, args bridge.JobArgs, left func() int,
	stamp func(bridge.Connection) *time.Time,
) {
	s.TB.Helper()
	stamped := stamp(s.conn())
	remaining := left()
	require.Positive(s.TB, remaining, "%s has work to do", what)
	// Each slice does a unit at least, and waits at the gate once first.
	maxRuns := 2*remaining + 4
	slices := 0
	for runs := 1; ; runs++ {
		require.LessOrEqual(s.TB, runs, maxRuns,
			"%s did not end while access work kept waiting", what)
		err := s.run(args)
		if err == nil {
			s.TB.Logf("%s ended after %d slices in %d runs", what, slices, runs)
			require.Positive(s.TB, slices,
				"%s ran to its end while an access sync waited: "+
					"a pass must return when k.SliceDone() reports true", what)
			break
		}
		var snooze *river.JobSnoozeError
		require.ErrorAs(s.TB, err, &snooze, "a slice of %s", what)
		// The access sync runs between the pass's slices, and whenever the
		// pass waits for it.
		require.NoError(s.TB, s.Access(), "the access sync between slices of %s", what)
		if snooze.Duration > 0 {
			continue
		}
		slices++
		now := left()
		require.Less(s.TB, now, remaining,
			"slice %d of %s did no work before it yielded to access", slices, what)
		if slices == 1 {
			require.Positive(s.TB, now,
				"%s ran to its end while an access sync waited: "+
					"a pass must return when k.SliceDone() reports true", what)
		}
		remaining = now
		require.Equal(s.TB, stamped, stamp(s.conn()), "%s is stamped only at its real end", what)
	}
	require.Zero(s.TB, left(), "%s did all its work", what)
	require.NotEqual(s.TB, stamped, stamp(s.conn()), "%s that ended is stamped", what)
}

func orgWideExcludesNonAccounts(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddAccount(email(env.Ana))
	s.H.AddAccount(email(env.Bo))
	s.H.AddScope("s", true)
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.requireReaders(
		"s",
		map[Person]bool{env.Ana: true, env.Bo: true, env.Cy: false, env.Dee: false},
	)
	require.True(s.TB, s.ReadsItem(env.Bo, "s", "i"))
}

func idempotentResync(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddAccount(email(env.Ana))
	s.H.AddScope("a", false, email(env.Ana), email(env.Bo), email(env.Dee))
	s.H.AddScope("b", true)
	s.H.AddItem("a", "a1")
	s.H.AddItem("b", "b1")
	s.RequireSync()
	require.True(s.TB, s.ReadsItem(env.Bo, "a", "a1"))
	require.True(s.TB, s.ReadsItem(env.Ana, "b", "b1"))
	mark := s.Rec.Mark()
	s.RequireSync()
	events := s.Rec.Since(mark)
	require.Empty(s.TB, events,
		"a sync with no source change writes no record and changes no grant:\n%s",
		listEvents(events))
}

func suspendedBlocksEveryone(s *Suite) {
	env, ctx := s.Env, s.TB.Context()
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana))
	s.H.AddItem("s", "i")
	s.RequireSync()
	space := s.RequireSpace("s")
	require.True(s.TB, s.Reads(env.Ana, "s"))
	require.NoError(s.TB, s.Host.Suspend(ctx, s.Conn.ID, "paused"))
	require.False(s.TB, s.Reads(env.Ana, "s"), "a suspended connection's spaces are read by nobody")
	require.True(s.TB, env.CanRead(env.Group, space), "the group still reads")
	require.NoError(s.TB, s.Host.Resume(ctx, s.Conn.ID))
	require.False(s.TB, s.Reads(env.Ana, "s"),
		"resuming keeps the spaces shut until a fresh access sync")
	s.Drain(bridge.AccessArgs{}.Kind())
	require.True(
		s.TB,
		s.ReadsItem(env.Ana, "s", "i"),
		"the access sync after resuming restores access",
	)
}

// linkMovedWhileSuspended moves the link of Eve's email to Bo while the
// connection is suspended, when the identity jobs that would tell the
// connector do nothing: Eve never reads again, after resuming either, and
// Bo reads once the access sync after resuming has run.
func linkMovedWhileSuspended(s *Suite) {
	env, ctx := s.Env, s.TB.Context()
	linkEve(s, email(env.Eve))
	require.True(s.TB, s.Reads(env.Eve, "s"))

	require.NoError(s.TB, s.Host.Suspend(ctx, s.Conn.ID, "paused"))
	require.NoError(s.TB, env.Links.Put(ctx, bridge.Link{
		Group:     env.Group,
		Principal: bridge.Principal{Kind: bridge.PrincipalEmail, Value: email(env.Eve)},
		Subject:   env.Bo.DID,
		Method:    bridge.MethodOIDC,
		Issuer:    "https://accounts.google.com",
		At:        time.Now(),
	}))
	s.Drain(identityKinds()...)
	require.NoError(s.TB, s.Host.Resume(ctx, s.Conn.ID))
	require.False(s.TB, s.Reads(env.Eve, "s"), "after resuming, before the access sync")
	s.Drain(bridge.AccessArgs{}.Kind())
	require.False(s.TB, s.Reads(env.Eve, "s"), "after the access sync")
	require.True(s.TB, s.Reads(env.Bo, "s"), "the link's new member reads after the sync")
}

func memberLeavesGroup(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddAccount(email(env.Ana))
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.H.AddScope("o", true)
	s.RequireSync()
	require.True(s.TB, s.Reads(env.Ana, "s"))
	require.True(s.TB, s.Reads(env.Ana, "o"))

	env.RemoveMember(env.Ana.DID)
	require.False(s.TB, s.Reads(env.Ana, "s"), "after leaving")
	require.False(s.TB, s.Reads(env.Ana, "o"), "after leaving")
	require.NoError(s.TB, s.run(bridge.WatchdogArgs{}))
	require.False(s.TB, s.Reads(env.Ana, "s"), "after the watchdog")
	require.False(s.TB, s.Reads(env.Ana, "o"), "after the watchdog")
	env.AddMember(env.Ana.DID)
	require.False(s.TB, s.Reads(env.Ana, "s"), "after rejoining, before a sync grants again")
	require.False(s.TB, s.Reads(env.Ana, "o"), "after rejoining, before a sync grants again")
	require.True(s.TB, s.Reads(env.Bo, "s"))
}

func adminsModeNobodyReads(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{AccessMode: bridge.AccessModeAdmins})
	s.H.AddScope("s", false, email(env.Ana))
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.RequireSpace("s")
	require.True(s.TB, s.HasItem("s", "i"))
	s.requireReaders("s", map[Person]bool{env.Ana: false, env.Bo: false, env.Cy: false})
}

func orgModeEveryAccountReads(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{AccessMode: bridge.AccessModeOrg})
	s.H.AddAccount(email(env.Bo))
	s.H.AddScope("s", false, email(env.Ana))
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.requireReaders("s", map[Person]bool{env.Ana: true, env.Bo: true, env.Cy: false})
	require.True(s.TB, s.ReadsItem(env.Bo, "s", "i"))
}

func teardownLeavesNothing(s *Suite) {
	env, ctx := s.Env, s.TB.Context()
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddAccount(email(env.Ana))
	s.H.AddScope("a", false, email(env.Ana), email(env.Dee))
	s.H.AddScope("b", true)
	s.H.AddItem("a", "a1")
	s.H.AddItem("b", "b1")
	s.RequireSync()
	made := s.ledger()
	require.NotEmpty(s.TB, made)

	id := s.Conn.ID
	require.NoError(s.TB, s.Host.RemoveConnection(ctx, id))
	require.NoError(s.TB, s.run(bridge.TeardownArgs{Connection: id}))
	for _, sp := range made {
		exists, err := env.Spaces.CheckSpaceExists(ctx, sp.Space)
		require.NoError(s.TB, err)
		require.False(s.TB, exists, "space %s remains", sp.Space)
	}
	_, err := env.Store.GetConnection(ctx, id)
	require.ErrorIs(s.TB, err, bridge.ErrConnectionNotFound)
	for _, model := range []any{
		&bridge.Space{}, &bridge.Grant{}, &bridge.Role{}, &bridge.Watch{},
		&bridge.Item{}, &bridge.State{}, &bridge.FailureRow{},
	} {
		var n int64
		require.NoError(s.TB, env.DB.Model(model).Where("connection = ?", id).Count(&n).Error)
		require.Zero(s.TB, n, "%T rows of the connection remain", model)
	}
	prefix := bridge.RoleID(id, "")
	for _, p := range []Person{env.Ana, env.Bo, env.Cy} {
		m, err := env.Groups.GetMembership(ctx, env.Group, p.DID)
		require.NoError(s.TB, err)
		for _, role := range m.Roles {
			require.False(s.TB, strings.HasPrefix(role, prefix), "%s keeps role %s", p.Email, role)
		}
	}
}

func unreadableScopeIsSkipped(s *Suite) {
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("a", false, email(env.Ana))
	s.H.AddScope("b", false, email(env.Bo))
	s.H.AddItem("a", "a1")
	s.H.AddItem("b", "b1")
	s.RequireSync()
	s.H.AddItem("a", "a2")
	s.H.AddItem("b", "b2")
	s.H.BreakScopeListing("a", true)
	mark := s.Rec.Mark()
	_, _ = s.Sync()
	require.True(s.TB, s.HasItem("b", "b2"), "the readable scope syncs")
	require.True(s.TB, s.HasItem("a", "a1"), "the unreadable scope keeps its records")
	s.requireReaders("a", map[Person]bool{env.Ana: true, env.Bo: false})
	for _, e := range s.Rec.Since(mark) {
		require.False(s.TB, e.Kind == EventRecordDelete && isContent(e.Collection),
			"an unreadable scope is an outage, not a deletion: %s", e)
	}
}

// requireWatcher skips the subtest for a connector that does not watch
// identities: nothing tells it of a link or a membership but its next sync.
func (s *Suite) requireWatcher() {
	s.TB.Helper()
	if _, ok := s.H.Connector().(bridge.IdentityWatcher); !ok {
		s.TB.Skip("the connector is not a bridge.IdentityWatcher")
	}
}

// identityKinds are the jobs that carry a link or membership change to a
// connector, without an access sync or a crawl.
func identityKinds() []string {
	return []string{
		bridge.LinkChangedArgs{}.Kind(),
		bridge.MemberChangedArgs{}.Kind(),
		bridge.IdentityArgs{}.Kind(),
	}
}

// linkEve puts Eve, a member whose email nothing resolves, on a scope,
// syncs, then has the group link her email to her, and drains the jobs that
// carry the link to the connector. The source spells her email as spelled
// does, the group's link in its normalized form.
func linkEve(s *Suite, spelled string) {
	s.TB.Helper()
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, spelled)
	s.H.AddItem("s", "i")
	s.RequireSync()
	s.Drain(identityKinds()...)
	require.False(s.TB, s.Reads(env.Eve, "s"), "before her email is linked")

	require.NoError(s.TB, env.Links.Put(s.TB.Context(), bridge.Link{
		Group:     env.Group,
		Principal: bridge.Principal{Kind: bridge.PrincipalEmail, Value: email(env.Eve)},
		Subject:   env.Eve.DID,
		Method:    bridge.MethodOIDC,
		Issuer:    "https://accounts.google.com",
		At:        time.Now(),
	}))
	s.Drain(identityKinds()...)
}

func linkGrantsWithoutSync(s *Suite) {
	s.requireWatcher()
	linkEve(s, email(s.Env.Eve))
	require.True(s.TB, s.Reads(s.Env.Eve, "s"),
		"a link to a member grants without waiting for a sync")
}

// mixedCaseLinkGrantsWithoutSync is linkGrantsWithoutSync for a source that
// spells the email in another case than the group's link: a watch is keyed
// by the normalized principal, so the connector is still told.
func mixedCaseLinkGrantsWithoutSync(s *Suite) {
	s.requireWatcher()
	linkEve(s, strings.ToUpper(email(s.Env.Eve)))
	require.True(s.TB, s.Reads(s.Env.Eve, "s"),
		"a link to a member grants without waiting for a sync, whatever the case")
}

func unlinkRevokesWithoutSync(s *Suite) {
	s.requireWatcher()
	env := s.Env
	linkEve(s, email(env.Eve))
	require.True(s.TB, s.Reads(env.Eve, "s"))

	require.NoError(s.TB, env.Links.Delete(s.TB.Context(), env.Group,
		bridge.Principal{Kind: bridge.PrincipalEmail, Value: email(env.Eve)}))
	s.Drain(identityKinds()...)
	require.False(s.TB, s.Reads(env.Eve, "s"),
		"removing the link revokes without waiting for a sync")
}

func joinGrantsWithoutSync(s *Suite) {
	s.requireWatcher()
	env := s.Env
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Dee))
	s.H.AddItem("s", "i")
	s.RequireSync()
	// The sync linked Dee's email by its domain: that link's job runs now,
	// so only her joining is left to tell the connector.
	s.Drain(identityKinds()...)
	require.False(s.TB, s.Reads(env.Dee, "s"), "before Dee joins")

	env.AddMember(env.Dee.DID)
	s.Drain(identityKinds()...)
	require.True(s.TB, s.Reads(env.Dee, "s"),
		"joining grants without waiting for a sync")
}

func leaveRevokesImmediately(s *Suite) {
	s.requireWatcher()
	env, ctx := s.Env, s.TB.Context()
	memberChanged := bridge.MemberChangedArgs{}.Kind()
	s.Connect(bridge.ConnectionOptions{})
	s.H.AddScope("s", false, email(env.Ana), email(env.Bo))
	s.RequireSync()
	require.True(s.TB, s.Reads(env.Ana, "s"))

	require.NoError(s.TB, env.Groups.DeleteMembership(ctx, env.Group, env.Ana.DID))
	s.Drain(memberChanged)
	grants, err := env.Store.GrantsForMember(ctx, env.Group, env.Ana.DID)
	require.NoError(s.TB, err)
	require.Empty(s.TB, grants, "the leave revokes every grant at once")
	require.False(s.TB, s.Reads(env.Ana, "s"), "after leaving")

	env.AddMember(env.Ana.DID)
	s.Drain(memberChanged)
	require.False(s.TB, s.Reads(env.Ana, "s"),
		"after rejoining, until the connector grants again")
	require.True(s.TB, s.Reads(env.Bo, "s"))
}
