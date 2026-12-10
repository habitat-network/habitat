package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ipfs/go-cid"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

const (
	org     = syntax.DID("did:plc:org")
	creator = syntax.DID("did:plc:creator")
	memberB = syntax.DID("did:plc:bbb")
	memberC = syntax.DID("did:plc:ccc")
	outside = syntax.DID("did:plc:outsider")
)

var fixedNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

type spaceCall struct {
	authority syntax.DID
	spaceType syntax.NSID
	skey      habitat_syntax.SpaceKey
	policy    spaces.Policy
}

// fakeGroups answers membership for org from a set and records CreateSpace
// calls. createErr, when set, is what CreateSpace returns.
type fakeGroups struct {
	mu        sync.Mutex
	members   map[syntax.DID]bool
	calls     []spaceCall
	createErr error
}

func (g *fakeGroups) IsMember(_ context.Context, group, actor syntax.DID) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return group == org && g.members[actor], nil
}

func (g *fakeGroups) CreateSpace(
	_ context.Context,
	group syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, spaceCall{group, spaceType, skey, policy})
	if g.createErr != nil {
		return "", g.createErr
	}
	return habitat_syntax.ConstructSpaceURI(group, spaceType, skey), nil
}

func (g *fakeGroups) revoke(did syntax.DID) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.members, did)
}

func (g *fakeGroups) createCalls() []spaceCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]spaceCall(nil), g.calls...)
}

// fakeLifecycle records Create calls and, like the real lifecycle, refuses to
// create a space twice.
type fakeLifecycle struct {
	mu      sync.Mutex
	calls   []spaceCall
	created map[habitat_syntax.SpaceURI]bool
}

func (l *fakeLifecycle) Create(
	_ context.Context,
	authority syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, spaceCall{authority, spaceType, skey, policy})
	uri := habitat_syntax.ConstructSpaceURI(authority, spaceType, skey)
	if l.created[uri] {
		return "", fmt.Errorf("create space: %w", spacepolicy.ErrSpaceAlreadyExists)
	}
	l.created[uri] = true
	return uri, nil
}

func (l *fakeLifecycle) createCalls() []spaceCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]spaceCall(nil), l.calls...)
}

type relation struct {
	did   syntax.DID
	space habitat_syntax.SpaceURI
	role  habitat_syntax.SpaceRole
}

// fakeRelations keeps each space's direct user roles, as perms does: Set
// replaces a user's role and RevokeUser removes it. calls records every Set.
type fakeRelations struct {
	mu    sync.Mutex
	calls []relation
	roles map[habitat_syntax.SpaceURI]map[syntax.DID]habitat_syntax.SpaceRole
}

func (r *fakeRelations) SetUserRelation(
	_ context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (habitat_syntax.SpaceRecordURI, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, relation{did, space, role})
	if r.roles[space] == nil {
		r.roles[space] = map[syntax.DID]habitat_syntax.SpaceRole{}
	}
	r.roles[space][did] = role
	return habitat_syntax.ConstructSpaceRecordURI(
		space, did, "network.habitat.relationship.userRelation", "self"), nil
}

// ListUserSubjects answers for the reader role, which every role implies,
// including the space authority's ownership.
func (r *fakeRelations) ListUserSubjects(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) ([]syntax.DID, error) {
	if role != habitat_syntax.SpaceRoleReader {
		return nil, fmt.Errorf("fake lists only readers, not %s", role)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	dids := []syntax.DID{space.SpaceAuthority()}
	for did := range r.roles[space] {
		dids = append(dids, did)
	}
	return dids, nil
}

func (r *fakeRelations) RevokeUser(
	_ context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if did == space.SpaceAuthority() {
		return errors.New("fake: revoking the space authority")
	}
	delete(r.roles[space], did)
	return nil
}

func (r *fakeRelations) relations() []relation {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]relation(nil), r.calls...)
}

// users returns the direct roles held on space now.
func (r *fakeRelations) users(
	space habitat_syntax.SpaceURI,
) map[syntax.DID]habitat_syntax.SpaceRole {
	r.mu.Lock()
	defer r.mu.Unlock()
	users := map[syntax.DID]habitat_syntax.SpaceRole{}
	for did, role := range r.roles[space] {
		users[did] = role
	}
	return users
}

type putCall struct {
	space      habitat_syntax.SpaceString
	repo       syntax.DID
	collection syntax.NSID
	rkey       syntax.RecordKey
	value      spaces.MarshaledRecord
}

// fakeRecords records PutRecord calls and keeps the records written and not
// since deleted; failures counts down calls that fail. With gate set, each
// call first signals entered, then waits for gate.
type fakeRecords struct {
	mu       sync.Mutex
	calls    []putCall
	stored   map[habitat_syntax.SpaceRecordURI]bool
	failures int
	gate     chan struct{}
	entered  chan struct{}
}

var errPutFailed = errors.New("put failed")

func (r *fakeRecords) PutRecord(
	_ context.Context,
	space habitat_syntax.SpaceString,
	repo syntax.DID,
	collection syntax.NSID,
	rkey syntax.RecordKey,
	value spaces.MarshaledRecord,
) (habitat_syntax.SpaceRecordURI, *cid.Cid, error) {
	if r.gate != nil {
		r.entered <- struct{}{}
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failures > 0 {
		r.failures--
		return "", nil, errPutFailed
	}
	r.calls = append(r.calls, putCall{space, repo, collection, rkey, value})
	uri := habitat_syntax.ConstructSpaceRecordURI(space, repo, collection, rkey)
	if r.stored == nil {
		r.stored = map[habitat_syntax.SpaceRecordURI]bool{}
	}
	r.stored[uri] = true
	return uri, nil, nil
}

// DeleteRecord removes a record, and like the real store treats one that
// doesn't exist as deleted.
func (r *fakeRecords) DeleteRecord(
	_ context.Context,
	space habitat_syntax.SpaceURI,
	repo syntax.DID,
	collection syntax.NSID,
	rkey string,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.stored, habitat_syntax.ConstructSpaceRecordURI(
		space, repo, collection, syntax.RecordKey(rkey)))
	return nil
}

// records returns the records written and not since deleted.
func (r *fakeRecords) records() []habitat_syntax.SpaceRecordURI {
	r.mu.Lock()
	defer r.mu.Unlock()
	uris := make([]habitat_syntax.SpaceRecordURI, 0, len(r.stored))
	for uri := range r.stored {
		uris = append(uris, uri)
	}
	return uris
}

func (r *fakeRecords) puts() []putCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]putCall(nil), r.calls...)
}

type fixture struct {
	kv        keyval.Store
	groups    *fakeGroups
	lifecycle *fakeLifecycle
	relations *fakeRelations
	records   *fakeRecords
	svc       *Service
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		kv: keyval_testutil.New(t),
		groups: &fakeGroups{members: map[syntax.DID]bool{
			creator: true, memberB: true, memberC: true,
		}},
		lifecycle: &fakeLifecycle{created: map[habitat_syntax.SpaceURI]bool{}},
		relations: &fakeRelations{
			roles: map[habitat_syntax.SpaceURI]map[syntax.DID]habitat_syntax.SpaceRole{},
		},
		records: &fakeRecords{},
	}
	f.svc = New(f.kv, f.groups, f.lifecycle, f.relations, f.records,
		func() time.Time { return fixedNow })
	return f
}

func draft() Draft {
	return Draft{
		Org:     org,
		Creator: creator,
		Title:   "Standup",
		Content: "Standup moved to 10am.",
		Client:  "Claude",
	}
}

func (f *fixture) stage(t *testing.T) StageID {
	t.Helper()
	id, err := f.svc.Stage(t.Context(), draft())
	require.NoError(t, err)
	return id
}

// staged reads the stored stage, for asserting on the keys fixed at stage
// time.
func (f *fixture) staged(t *testing.T, id StageID) stageEntry {
	t.Helper()
	var e stageEntry
	require.NoError(t, f.kv.Get(t.Context(), stageKey(id), &e))
	return e
}

func TestStageRejectsNonMember(t *testing.T) {
	f := newFixture(t)
	d := draft()
	d.Creator = outside
	_, err := f.svc.Stage(t.Context(), d)
	require.ErrorIs(t, err, ErrNotMember)
}

func TestStageRejectsInvalidDraft(t *testing.T) {
	tests := []struct {
		name    string
		content string
		title   string
	}{
		{"empty content", "", ""},
		{"whitespace content", " \n\t ", ""},
		{"content too long", strings.Repeat("a", MaxContentBytes+1), ""},
		{"title too long", "fine", strings.Repeat("é", MaxTitleRunes+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			d := draft()
			d.Content, d.Title = tt.content, tt.title
			_, err := f.svc.Stage(t.Context(), d)
			require.ErrorIs(t, err, ErrInvalidDraft)
		})
	}
}

func TestStageAcceptsLimits(t *testing.T) {
	f := newFixture(t)
	d := draft()
	d.Content = strings.Repeat("a", MaxContentBytes)
	d.Title = strings.Repeat("é", MaxTitleRunes)
	_, err := f.svc.Stage(t.Context(), d)
	require.NoError(t, err)
}

func TestStageIDFormat(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	// 128 bits as unpadded base32 is 26 characters.
	require.Len(t, string(id), 26)
	require.Equal(t, strings.ToLower(string(id)), string(id))
	require.NotContains(t, string(id), "=")
	require.NotEqual(t, id, f.stage(t))
}

func TestCommitEveryone(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	stage := f.staged(t, id)

	uri, err := f.svc.Commit(t.Context(), id, creator, Everyone{})
	require.NoError(t, err)

	require.Equal(t, []spaceCall{{
		authority: org,
		spaceType: SpaceType,
		skey:      "self",
		policy: spaces.Policy{
			Type: spaces.PolicyAtgrp,
			Grants: []spaces.AtgrpGrant{
				{Role: atgrp.MemberRole, Read: true, Write: true},
			},
		},
	}}, f.groups.createCalls())
	require.Empty(t, f.lifecycle.createCalls())
	require.Empty(t, f.relations.relations())

	puts := f.records.puts()
	require.Len(t, puts, 1)
	require.Equal(t, SelfSpace(org), puts[0].space)
	require.Equal(t, creator, puts[0].repo)
	require.Equal(t, NoteCollection, puts[0].collection)
	require.Equal(t, stage.Rkey, puts[0].rkey)

	want, err := spaces.MarshalRecord(map[string]any{
		"$type":     string(NoteCollection),
		"content":   "Standup moved to 10am.",
		"title":     "Standup",
		"createdBy": string(creator),
		"createdAt": "2026-12-10T12:00:00Z",
		"client":    "Claude",
	})
	require.NoError(t, err)
	require.Equal(t, want.CBOR(), puts[0].value.CBOR())

	require.Equal(t, SelfSpace(org), uri.SpaceURI())
	require.Equal(t, creator, uri.Repo())
	require.Equal(t, stage.Rkey, uri.Rkey())
}

func TestCommitOmitsEmptyOptionalFields(t *testing.T) {
	f := newFixture(t)
	d := draft()
	d.Title, d.Client = "", ""
	id, err := f.svc.Stage(t.Context(), d)
	require.NoError(t, err)

	_, err = f.svc.Commit(t.Context(), id, creator, Private{})
	require.NoError(t, err)

	want, err := spaces.MarshalRecord(map[string]any{
		"$type":     string(NoteCollection),
		"content":   "Standup moved to 10am.",
		"createdBy": string(creator),
		"createdAt": "2026-12-10T12:00:00Z",
	})
	require.NoError(t, err)
	require.Equal(t, want.CBOR(), f.records.puts()[0].value.CBOR())
}

func TestCommitEveryoneSpaceExists(t *testing.T) {
	f := newFixture(t)
	f.groups.createErr = fmt.Errorf("create group space: %w", spaces.ErrSpaceAlreadyExists)
	id := f.stage(t)

	uri, err := f.svc.Commit(t.Context(), id, creator, Everyone{})
	require.NoError(t, err)
	require.Equal(t, SelfSpace(org), uri.SpaceURI())
	require.Len(t, f.records.puts(), 1)
}

func TestCommitPrivate(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	stage := f.staged(t, id)

	uri, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.NoError(t, err)

	space := habitat_syntax.ConstructSpaceURI(org, SpaceType, stage.SpaceKey)
	require.Equal(t, []spaceCall{{
		authority: org,
		spaceType: SpaceType,
		skey:      stage.SpaceKey,
		policy:    spaces.Policy{Type: spaces.PolicyRelationSpace},
	}}, f.lifecycle.createCalls())
	require.Empty(t, f.groups.createCalls())
	require.Equal(t, []relation{
		{creator, space, habitat_syntax.SpaceRoleManager},
	}, f.relations.relations())
	require.Equal(t, space, uri.SpaceURI())
	require.Equal(t, creator, uri.Repo())
}

func TestCommitMembers(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	stage := f.staged(t, id)

	_, err := f.svc.Commit(t.Context(), id, creator,
		Members{DIDs: []syntax.DID{memberB, creator, memberB, memberC}})
	require.NoError(t, err)

	space := habitat_syntax.ConstructSpaceURI(org, SpaceType, stage.SpaceKey)
	require.Equal(t, []relation{
		{creator, space, habitat_syntax.SpaceRoleManager},
		{memberB, space, habitat_syntax.SpaceRoleReader},
		{memberC, space, habitat_syntax.SpaceRoleReader},
	}, f.relations.relations())
}

func TestCommitMembersRejectsNonMember(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)

	_, err := f.svc.Commit(t.Context(), id, creator,
		Members{DIDs: []syntax.DID{memberB, outside}})
	require.ErrorIs(t, err, ErrNotMember)
	require.Empty(t, f.lifecycle.createCalls())
	require.Empty(t, f.relations.relations())
	require.Empty(t, f.records.puts())
}

func TestCommitMembersTooMany(t *testing.T) {
	f := newFixture(t)
	dids := make([]syntax.DID, 0, MaxMembers+1)
	for i := range MaxMembers + 1 {
		did := syntax.DID(fmt.Sprintf("did:plc:member%d", i))
		f.groups.members[did] = true
		dids = append(dids, did)
	}
	id := f.stage(t)

	_, err := f.svc.Commit(t.Context(), id, creator, Members{DIDs: dids})
	require.ErrorIs(t, err, ErrTooManyMembers)
	require.Empty(t, f.lifecycle.createCalls())
}

func TestCommitMembersEmpty(t *testing.T) {
	tests := []struct {
		name     string
		audience Members
	}{
		{"no members", Members{}},
		{"only the creator", Members{DIDs: []syntax.DID{creator}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			id := f.stage(t)
			_, err := f.svc.Commit(t.Context(), id, creator, tt.audience)
			require.ErrorIs(t, err, ErrNoMembers)
			require.Empty(t, f.lifecycle.createCalls())
		})
	}
}

func TestCommitNotCreator(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)

	_, err := f.svc.Commit(t.Context(), id, memberB, Private{})
	require.ErrorIs(t, err, ErrNotCreator)
	_, err = f.svc.Status(t.Context(), id, memberB)
	require.ErrorIs(t, err, ErrNotCreator)
	require.ErrorIs(t, f.svc.Discard(t.Context(), id, memberB), ErrNotCreator)

	// The stage is untouched.
	st, err := f.svc.Status(t.Context(), id, creator)
	require.NoError(t, err)
	require.Equal(t, StatePending, st.State)
}

func TestCommitUnknownStage(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.Commit(t.Context(), "nosuchstage", creator, Private{})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestCommitTwiceSameURI(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)

	first, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.NoError(t, err)
	second, err := f.svc.Commit(t.Context(), id, creator, Everyone{})
	require.NoError(t, err)

	require.Equal(t, first, second)
	require.Len(t, f.records.puts(), 1)
}

// blockPuts makes every PutRecord wait until the returned release is called,
// and returns a channel that receives when a PutRecord starts waiting.
func (f *fixture) blockPuts() (entered <-chan struct{}, release func()) {
	f.records.gate = make(chan struct{})
	f.records.entered = make(chan struct{}, 1)
	return f.records.entered, func() { close(f.records.gate) }
}

func TestCommitConcurrentOnce(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	entered, release := f.blockPuts()

	type result struct {
		uri habitat_syntax.SpaceRecordURI
		err error
	}
	const callers = 8
	start := make(chan struct{})
	results := make(chan result, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			<-start
			uri, err := f.svc.Commit(t.Context(), id, creator, Private{})
			results <- result{uri, err}
		})
	}
	close(start)

	// One caller holds the lock, stuck in PutRecord; every other caller
	// finds it held.
	<-entered
	for range callers - 1 {
		r := <-results
		require.ErrorIs(t, r.err, ErrCommitInProgress)
	}
	release()
	wg.Wait()
	winner := <-results
	require.NoError(t, winner.err)

	final, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.NoError(t, err)
	require.Equal(t, final, winner.uri)
	require.Len(t, f.records.puts(), 1)
	require.Len(t, f.lifecycle.createCalls(), 1)
}

func TestCommitRetryNarrowsAudience(t *testing.T) {
	tests := []struct {
		name    string
		retry   Audience
		readers map[syntax.DID]habitat_syntax.SpaceRole
	}{
		{
			name:  "private",
			retry: Private{},
			readers: map[syntax.DID]habitat_syntax.SpaceRole{
				creator: habitat_syntax.SpaceRoleManager,
			},
		},
		{
			name:  "fewer members",
			retry: Members{DIDs: []syntax.DID{memberB}},
			readers: map[syntax.DID]habitat_syntax.SpaceRole{
				creator: habitat_syntax.SpaceRoleManager,
				memberB: habitat_syntax.SpaceRoleReader,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.records.failures = 1
			id := f.stage(t)
			space := habitat_syntax.ConstructSpaceURI(org, SpaceType, f.staged(t, id).SpaceKey)

			_, err := f.svc.Commit(t.Context(), id, creator,
				Members{DIDs: []syntax.DID{memberB, memberC}})
			require.ErrorIs(t, err, errPutFailed)
			require.Len(t, f.relations.users(space), 3)

			uri, err := f.svc.Commit(t.Context(), id, creator, tt.retry)
			require.NoError(t, err)
			require.Equal(t, tt.readers, f.relations.users(space))
			require.Equal(t, space, uri.SpaceURI())
			require.Len(t, f.records.puts(), 1)
		})
	}
}

func TestDiscardDuringCommit(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	entered, release := f.blockPuts()

	committed := make(chan error, 1)
	go func() {
		_, err := f.svc.Commit(t.Context(), id, creator, Private{})
		committed <- err
	}()
	<-entered

	require.ErrorIs(t, f.svc.Discard(t.Context(), id, creator), ErrCommitInProgress)
	release()
	require.NoError(t, <-committed)

	// The saved memory's stage survives, and discarding it now is a no-op.
	require.NoError(t, f.svc.Discard(t.Context(), id, creator))
	st, err := f.svc.Status(t.Context(), id, creator)
	require.NoError(t, err)
	require.Equal(t, StateCommitted, st.State)
}

func TestCommitRetryAfterPartialFailure(t *testing.T) {
	f := newFixture(t)
	f.records.failures = 1
	id := f.stage(t)
	stage := f.staged(t, id)

	_, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.ErrorIs(t, err, errPutFailed)

	uri, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.NoError(t, err)

	calls := f.lifecycle.createCalls()
	require.Len(t, calls, 2)
	require.Equal(t, stage.SpaceKey, calls[0].skey)
	require.Equal(t, stage.SpaceKey, calls[1].skey)
	require.Equal(t, stage.Rkey, uri.Rkey())
	require.Equal(t,
		habitat_syntax.ConstructSpaceURI(org, SpaceType, stage.SpaceKey), uri.SpaceURI())
	require.Len(t, f.records.puts(), 1)
}

// markerFailingKV fails the first stage write made after a memory record has
// been written: the commit wrote its record but could not mark the stage
// committed.
type markerFailingKV struct {
	keyval.Store
	records *fakeRecords
	mu      sync.Mutex
	failed  bool
}

var errMarkFailed = errors.New("mark failed")

func (k *markerFailingKV) Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	k.mu.Lock()
	fail := !k.failed && len(k.records.puts()) > 0
	if fail {
		k.failed = true
	}
	k.mu.Unlock()
	if fail {
		return errMarkFailed
	}
	return k.Store.Put(ctx, key, value, ttl)
}

func TestCommitRetryAfterMarkFailure(t *testing.T) {
	tests := []struct {
		name  string
		first Audience
		retry Audience
	}{
		{"everyone then private", Everyone{}, Private{}},
		{"everyone then members", Everyone{}, Members{DIDs: []syntax.DID{memberB}}},
		{"private then everyone", Private{}, Everyone{}},
		{"members then private", Members{DIDs: []syntax.DID{memberB}}, Private{}},
		{"everyone then everyone", Everyone{}, Everyone{}},
		{"private then private", Private{}, Private{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.svc = New(&markerFailingKV{Store: f.kv, records: f.records},
				f.groups, f.lifecycle, f.relations, f.records,
				func() time.Time { return fixedNow })
			id := f.stage(t)

			_, err := f.svc.Commit(t.Context(), id, creator, tt.first)
			require.ErrorIs(t, err, errMarkFailed)
			require.Len(t, f.records.records(), 1)

			uri, err := f.svc.Commit(t.Context(), id, creator, tt.retry)
			require.NoError(t, err)
			// Only the retry's record is left: the first attempt's, in what
			// may be a space more people can read, is gone.
			require.Equal(t, []habitat_syntax.SpaceRecordURI{uri}, f.records.records())
		})
	}
}

func TestCommitAfterLeavingOrg(t *testing.T) {
	f := newFixture(t)
	id := f.stage(t)
	f.groups.revoke(creator)

	_, err := f.svc.Commit(t.Context(), id, creator, Private{})
	require.ErrorIs(t, err, ErrNotMember)
	require.Empty(t, f.lifecycle.createCalls())
	require.Empty(t, f.records.puts())
}

func TestStatusLifecycle(t *testing.T) {
	t.Run("pending then committed", func(t *testing.T) {
		f := newFixture(t)
		id := f.stage(t)

		st, err := f.svc.Status(t.Context(), id, creator)
		require.NoError(t, err)
		require.Equal(t, Status{State: StatePending, Draft: draft()}, st)

		uri, err := f.svc.Commit(t.Context(), id, creator, Private{})
		require.NoError(t, err)

		st, err = f.svc.Status(t.Context(), id, creator)
		require.NoError(t, err)
		require.Equal(t, StateCommitted, st.State)
		require.Equal(t, uri, st.URI)
		require.Empty(t, st.Draft.Content)

		// Discarding a committed stage is a no-op success.
		require.NoError(t, f.svc.Discard(t.Context(), id, creator))
		st, err = f.svc.Status(t.Context(), id, creator)
		require.NoError(t, err)
		require.Equal(t, StateCommitted, st.State)
	})

	t.Run("discarded", func(t *testing.T) {
		f := newFixture(t)
		id := f.stage(t)
		require.NoError(t, f.svc.Discard(t.Context(), id, creator))

		_, err := f.svc.Status(t.Context(), id, creator)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = f.svc.Commit(t.Context(), id, creator, Private{})
		require.ErrorIs(t, err, ErrNotFound)
		require.ErrorIs(t, f.svc.Discard(t.Context(), id, creator), ErrNotFound)
	})

	t.Run("expired", func(t *testing.T) {
		f := newFixture(t)
		id := f.stage(t)
		// Rewrite the stage already expired, as it would be StageTTL later.
		require.NoError(t, f.kv.Put(t.Context(), stageKey(id), f.staged(t, id), -time.Second))

		_, err := f.svc.Status(t.Context(), id, creator)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = f.svc.Commit(t.Context(), id, creator, Private{})
		require.ErrorIs(t, err, ErrNotFound)
	})
}

func TestSelfSpace(t *testing.T) {
	require.Equal(t,
		habitat_syntax.SpaceURI("at:space/did:plc:org/network.habitat.memory.space/self"),
		SelfSpace(org))
}
