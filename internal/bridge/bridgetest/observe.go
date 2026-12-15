package bridgetest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// EventKind is what an [Event] records.
type EventKind string

// Event kinds.
const (
	// EventRecordPut and EventRecordDelete are a record written or deleted in
	// any space, from the space's op log.
	EventRecordPut    EventKind = "record-put"
	EventRecordDelete EventKind = "record-delete"
	// EventMembersPut and EventMembersRemove are member list changes the kit
	// asked memberspace for.
	EventMembersPut    EventKind = "members-put"
	EventMembersRemove EventKind = "members-remove"
)

// Event is one effect of a kit call, observed below the kit: in the order
// the database saw it, not as the connector reported it.
type Event struct {
	Seq        int
	Kind       EventKind
	Space      habitat_syntax.SpaceURI
	Collection syntax.NSID
	Rkey       syntax.RecordKey
	// DIDs are the members put on or removed from a member list.
	DIDs []syntax.DID
	// Audience is, for a put of a bridge document or message, who could read
	// the space when the record was written: see [Recorder.Audience].
	Audience string
}

func (e Event) String() string {
	switch e.Kind {
	case EventMembersPut, EventMembersRemove:
		return fmt.Sprintf("#%d %s %s %v", e.Seq, e.Kind, e.Space, e.DIDs)
	default:
		return fmt.Sprintf("#%d %s %s %s/%s", e.Seq, e.Kind, e.Space, e.Collection, e.Rkey)
	}
}

// Recorder observes the effects of kit calls on an [Env]'s database, in
// order, without trusting the connector: record writes and deletes from the
// spaces' op log (a GORM callback on its inserts, which also sees role
// assignments, as they are membership records), and member list changes
// from a wrapping of [bridge.Deps.Members]. It is safe for concurrent use.
//
// Events are recorded when the statement runs, inside its transaction: an
// event of a transaction that later rolls back stays recorded.
type Recorder struct {
	env *Env

	mu     sync.Mutex
	events []Event
}

// NewRecorder starts recording env's op log. Call it once per Env.
func NewRecorder(t *testing.T, env *Env) *Recorder {
	t.Helper()
	r := &Recorder{env: env}
	require.NoError(t, env.DB.Callback().Create().After("gorm:create").
		Register("bridgetest:record_ops", r.afterCreate))
	return r
}

// Members wraps member lists so the recorder sees their changes: use it as
// [bridge.Deps.Members].
func (r *Recorder) Members(
	inner func(tx *gorm.DB) bridge.MemberLists,
) func(*gorm.DB) bridge.MemberLists {
	return func(tx *gorm.DB) bridge.MemberLists { return recordingLists{r: r, inner: inner(tx)} }
}

// Mark returns the position of the next event, for [Recorder.Since].
func (r *Recorder) Mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// Since returns the events from mark on.
func (r *Recorder) Since(mark int) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events[mark:])
}

func (r *Recorder) add(e Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.Seq = len(r.events)
	r.events = append(r.events, e)
}

// afterCreate records an insert into the op log.
func (r *Recorder) afterCreate(db *gorm.DB) {
	stmt := db.Statement
	if db.Error != nil || stmt.Schema == nil || stmt.Schema.Table != "space_ops" {
		return
	}
	ctx := stmt.Context
	field := func(name string) string {
		f := stmt.Schema.LookUpField(name)
		if f == nil {
			return ""
		}
		v, _ := f.ValueOf(ctx, stmt.ReflectValue)
		return fmt.Sprint(v)
	}
	space := habitat_syntax.ConstructSpaceURI(
		syntax.DID(field("space_owner")),
		syntax.NSID(field("space_type")),
		habitat_syntax.SpaceKey(field("space_skey")),
	)
	e := Event{
		Kind:       EventRecordPut,
		Space:      space,
		Collection: syntax.NSID(field("collection")),
		Rkey:       syntax.RecordKey(field("rkey")),
	}
	if field("cid") == "" {
		e.Kind = EventRecordDelete
	}
	if e.Kind == EventRecordPut && isContent(e.Collection) {
		// The audience is read in the writing transaction itself, on a
		// statement of its own: Scopes on a NewDB session starts one.
		e.Audience = r.audience(ctx, db.Session(&gorm.Session{NewDB: true}).Scopes(), space)
	}
	r.add(e)
}

// isContent reports whether collection holds a connector's content.
func isContent(collection syntax.NSID) bool {
	return collection == bridge.DocumentCollection || collection == bridge.MessageCollection
}

// Audience describes who can read space now: its policy, its member list,
// and for a group policy who holds each role it grants (among the group's
// admin and the environment's people). Two calls return the same string
// exactly when the space's readers are the same.
func (r *Recorder) Audience(ctx context.Context, space habitat_syntax.SpaceURI) string {
	return r.audience(ctx, r.env.DB, space)
}

func (r *Recorder) audience(
	ctx context.Context,
	db *gorm.DB,
	space habitat_syntax.SpaceURI,
) string {
	env := r.env
	policy, err := env.Spaces.WithTx(db).GetSpacePolicy(ctx, space)
	if errors.Is(err, spaces.ErrSpaceNotFound) {
		return "no space"
	} else if err != nil {
		return "error: " + err.Error()
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return "error: " + err.Error()
	}
	var b strings.Builder
	b.Write(raw)
	switch policy.Type {
	case spaces.PolicyMemberSpace:
		entries, err := env.MemberManager.WithTx(db).ListMembers(ctx, space)
		if err != nil {
			return "error: " + err.Error()
		}
		var listed []string
		for _, e := range entries {
			if e.Read {
				listed = append(listed, string(e.DID))
			}
		}
		slices.Sort(listed)
		fmt.Fprintf(&b, " listed=%v", listed)
	case spaces.PolicyAtgrp:
		for _, g := range policy.Grants {
			var holders []string
			for _, did := range []syntax.DID{env.Admin, env.Ana.DID, env.Bo.DID, env.Cy.DID, env.Dee.DID} {
				m, err := env.Groups.WithTx(db).GetMembership(ctx, env.Group, did)
				if errors.Is(err, spaces.ErrRecordNotFound) {
					continue
				} else if err != nil {
					return "error: " + err.Error()
				}
				if slices.Contains(m.Roles, g.Role) {
					holders = append(holders, string(did))
				}
			}
			fmt.Fprintf(&b, " %s=%v", g.Role, holders)
		}
	}
	return b.String()
}

// recordingLists records the member list changes the kit makes.
type recordingLists struct {
	r     *Recorder
	inner bridge.MemberLists
}

func (l recordingLists) RemoveMembers(
	ctx context.Context, uri habitat_syntax.SpaceURI, dids []syntax.DID,
) error {
	l.r.add(Event{Kind: EventMembersRemove, Space: uri, DIDs: slices.Clone(dids)})
	return l.inner.RemoveMembers(ctx, uri, dids)
}

func (l recordingLists) PutMembers(
	ctx context.Context, uri habitat_syntax.SpaceURI, entries []memberspace.Entry,
) error {
	e := Event{Kind: EventMembersPut, Space: uri}
	for _, entry := range entries {
		e.DIDs = append(e.DIDs, entry.DID)
	}
	l.r.add(e)
	return l.inner.PutMembers(ctx, uri, entries)
}

func (l recordingLists) ListMembers(
	ctx context.Context, uri habitat_syntax.SpaceURI,
) ([]memberspace.Entry, error) {
	return l.inner.ListMembers(ctx, uri)
}

// ErrCut is what every write fails with once a [Cutter] has cut the run. It
// wraps [bridge.ErrFenced]: the run has lost its claim, as a crashed one has.
var ErrCut = fmt.Errorf("bridgetest: run cut short: %w", bridge.ErrFenced)

// Cutter simulates a crash after a set number of writes: it is the database
// handle of a host's [bridge.Deps], and once armed it lets n transactions
// begin and fails every later one with [ErrCut] before it runs a statement.
// Every kit write is one transaction, as is each of the host's own updates
// (its lock, stamps and lock release), so the cut falls between two
// committed writes, as a crash does once the database has rolled back what
// was in flight.
type Cutter struct {
	*sql.DB

	mu      sync.Mutex
	armed   bool
	left    int
	begun   int
	refused int
	onBegin func()
}

// NewCutter returns a database handle for a host's Deps over env's database,
// and the cutter that controls it. It is disarmed.
func NewCutter(t *testing.T, env *Env) (*gorm.DB, *Cutter) {
	t.Helper()
	sqlDB, err := env.DB.DB()
	require.NoError(t, err)
	c := &Cutter{DB: sqlDB}
	db := env.DB.Session(&gorm.Session{NewDB: true, Context: context.Background()})
	db.Statement.ConnPool = c
	return db, c
}

// BeginTx implements gorm.TxBeginner.
func (c *Cutter) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	c.mu.Lock()
	if hook := c.onBegin; hook != nil {
		c.mu.Unlock()
		hook()
		c.mu.Lock()
	}
	c.begun++
	if c.armed {
		if c.left == 0 {
			c.refused++
			c.mu.Unlock()
			return nil, ErrCut
		}
		c.left--
	}
	c.mu.Unlock()
	return c.DB.BeginTx(ctx, opts)
}

// OnBegin sets what runs before each transaction begins, as when other
// work arrives while a run writes; nil sets nothing. It must not write
// through the cutter's handle.
func (c *Cutter) OnBegin(hook func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onBegin = hook
}

// Arm lets n more transactions begin, and fails every one after.
func (c *Cutter) Arm(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed, c.left = true, n
}

// Disarm lets every transaction begin again.
func (c *Cutter) Disarm() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = false
}

// Begun returns how many transactions have begun, or been refused.
func (c *Cutter) Begun() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.begun
}

// Refused returns how many transactions the cut has refused.
func (c *Cutter) Refused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}
