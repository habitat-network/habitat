package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/fxamacker/cbor/v2"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	// ErrFenced is returned by a kit write from a job that no longer owns its
	// run: its connection was removed, or its job was rescued. The write
	// changes nothing.
	ErrFenced = errors.New("bridge job no longer owns this run")
	// ErrNotOwned is returned for a space, role or grant the kit's connection
	// did not create.
	ErrNotOwned = errors.New("not owned by this connection")
	// ErrSpaceTypeNotDeclared is returned for creating a space of a type the
	// connector did not declare, or that is not a bridge space type.
	ErrSpaceTypeNotDeclared = errors.New("space type not declared by the connector")
	// ErrUnsupportedPolicyKind is returned for a policy of a kind the kit
	// keeps no ledger for: a bridged space is org.atgrp.policy, memberspace
	// or personalspace. Relation-based and managed policies wait for phase 6.
	ErrUnsupportedPolicyKind = errors.New("policy kind not supported for bridged spaces")
	// ErrUnsupportedKindChange is returned for moving a space away from a
	// kind whose grants the kit cannot revoke: a relationspace, made before
	// the kit refused that kind.
	ErrUnsupportedKindChange = errors.New("cannot move a bridged space away from its policy kind")
	// ErrWriteGrant is returned for a policy that would let anyone but the
	// group write: the kit grants read only.
	ErrWriteGrant = errors.New("bridged spaces grant read only")
	// ErrNoCredentials is returned by [KitCredentials.Get] for a connection
	// with no stored credentials.
	ErrNoCredentials = errors.New("connection has no credentials")
)

// Fence is a job's claim on its run. Every kit write checks it first, inside
// the write's own transaction.
type Fence interface {
	// Check returns ErrFenced when the job no longer owns the run.
	Check(ctx context.Context, tx *gorm.DB) error
}

// Deps is what a kit is built over: the host's own stores.
type Deps struct {
	DB        *gorm.DB
	Store     *Store
	Spaces    *spaces.Store
	Lifecycle *spacepolicy.Lifecycle
	Groups    *atgrp.Store
	// Members returns memberspace's member lists with their writes joined to
	// tx: in pear, manager.Manager.WithTx. It is a function, not the manager,
	// because this package cannot import the manager: cmd/pear/migrations
	// imports this package for its models, and perms' own tests import
	// cmd/pear/migrations, so bridge -> manager -> perms would be a cycle.
	Members  func(tx *gorm.DB) MemberLists
	Resolver Resolver
	// Links reads the group's identity links: the host tells the connectors
	// watching a member's linked principals when the member joins or leaves.
	// Nil tells them nothing on a membership change; a leave still revokes.
	Links *LinkStore
	Blobs spaces.BlobStore
	// SecretKey encrypts connection credentials at rest with
	// [encrypt.EncryptCBOR]: 32 bytes, pear's credential key.
	SecretKey []byte
	// ReadersChanged, when set, is told of every bridged space whose readers
	// the host or a kit call narrowed with no relationship record written:
	// suspending or resuming a connection, revoking a former member's
	// grants, and the kit's Members.Remove, Roles.Unassign and Delete, and
	// a policy change by Spaces.SetPolicy or Create. pear's search indexer
	// keeps its own copy of each space's readers and recomputes it only when
	// told. Nil tells nobody.
	ReadersChanged ReadersNotifier
	// Relations lists the relationship tuples of a space, so the watchdog can
	// find tuples no grant in the ledger accounts for. perms.Store
	// implements it. Nil skips that reconciliation.
	Relations Relations
}

// Relations lists who holds a relationship role on a space, as OpenFGA has
// it. perms.Store implements it.
type Relations interface {
	ListUserSubjects(
		ctx context.Context, space habitat_syntax.SpaceURI, role habitat_syntax.SpaceRole,
	) ([]syntax.DID, error)
}

// ReadersNotifier is told that who may read space changed.
// search.Indexer implements it.
type ReadersNotifier interface {
	NotifyReadersChanged(ctx context.Context, space habitat_syntax.SpaceURI)
}

// readersChanged tells d.ReadersChanged that the readers of every space of
// connection id changed. It runs after the change committed, so a failure to
// list the spaces is logged rather than returned: the change stands.
func (d Deps) readersChanged(ctx context.Context, id ConnectionID) {
	if d.ReadersChanged == nil {
		return
	}
	var uris []habitat_syntax.SpaceURI
	err := d.DB.WithContext(ctx).Model(&Space{}).Where("connection = ?", id).
		Order("space").Pluck("space", &uris).Error
	if err != nil {
		slog.WarnContext(ctx, "bridge: listing spaces whose readers changed",
			"connection", id, "err", err)
		return
	}
	for _, uri := range uris {
		d.ReadersChanged.NotifyReadersChanged(ctx, uri)
	}
}

// MemberLists is the part of memberspace's manager the kit uses.
// The memberspace manager (spacepolicy/memberspace/manager) implements it.
type MemberLists interface {
	// RemoveMembers takes each DID out of the space's member list, with the
	// relationship roles the list keeps.
	RemoveMembers(ctx context.Context, uri habitat_syntax.SpaceURI, dids []syntax.DID) error
	// PutMembers adds each entry to the space's member list, or changes the
	// access of one already listed.
	PutMembers(ctx context.Context, uri habitat_syntax.SpaceURI, entries []memberspace.Entry) error
	// ListMembers lists the space's members with their access.
	ListMembers(ctx context.Context, uri habitat_syntax.SpaceURI) ([]memberspace.Entry, error)
}

// Kit is the toolkit a connector is handed for one job run, bound to one
// connection and its group. Every call that writes runs in one transaction
// whose first statement is the fence check; calls that only read are not
// fenced. The exception is [KitIdentity.Resolve], which may mint an identity
// and write a group link through stores that own their transactions: it
// checks the fence in a transaction of its own first, so the check and the
// write are not atomic. Among its calls:
//
//   - [Kit.MarkPartial] declares the run partial for a reason the kit cannot
//     see. A full crawl stays partial for the rest of the attempt; one that
//     ends partial sweeps nothing and ends its generation, and the next
//     crawl starts from the beginning ([FullCrawlPass]).
//   - [Kit.Fail] records an item that could not be synced, by its external
//     id; with an item generation open it also keeps the item's records in
//     it, so the sweep spares them. In an access sync, which touches no
//     items, one failure makes the run partial; a scope whose permissions
//     could not be read is reported with [Kit.MarkPartial], not Fail.
//   - [KitItems.Generation] reads the open item generation without writing.
//   - [KitItems.TouchScope] keeps every item of a scope that could not be
//     read this crawl, in one statement, so the sweep spares them.
//   - [KitRoles.Holders] lists who holds one of the connection's roles.
type Kit struct {
	deps       Deps
	conn       Connection
	spaceTypes []syntax.NSID
	fence      Fence
	deadline   time.Time
	// sliceDeadline is when a full crawl's slice ends; zero when unset.
	sliceDeadline time.Time
	// run is what the run has seen so far, shared by copies of the kit.
	run *runState
	// limiter is the connection's request budget in this process; nil for
	// a kit no host made.
	limiter *Limiter
	// access is set for an access sync's kit: it touches no items, so the
	// failure fraction cannot judge it, and any failure makes it partial.
	access bool
}

// NewKit returns the kit for one run of a job of conn. spaceTypes are the
// space types the connector declared; fence is the job's claim on the run,
// and deadline when the run must end.
func NewKit(
	deps Deps, conn Connection, spaceTypes []syntax.NSID, fence Fence, deadline time.Time,
) *Kit {
	return &Kit{
		deps: deps, conn: conn, spaceTypes: spaceTypes, fence: fence, deadline: deadline,
		run: &runState{},
	}
}

// Deadline is when the run must end.
func (k *Kit) Deadline() time.Time { return k.deadline }

// Limiter is the connection's request budget, shared by every job of the
// connection in this process: pass it as the source requester's Budget. A
// kit no host made (NewKit) gets a fresh unlimited limiter each call.
func (k *Kit) Limiter() *Limiter {
	if k.limiter == nil {
		return NewLimiter(nil)
	}
	return k.limiter
}

// Group is the group the kit's connection belongs to: the authority of every
// space the kit creates.
func (k *Kit) Group() syntax.DID { return k.conn.Group }

// checkFence checks the fence in a transaction of its own, for a call whose
// writes the kit cannot put in its transaction.
func (k *Kit) checkFence(ctx context.Context) error {
	return k.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return k.fence.Check(ctx, tx)
	})
}

// write runs fn in one transaction whose first statement is the fence check.
// What the space stores would announce of fn's writes (through any store
// bound to tx) is announced only once the transaction commits, so a write
// that is fenced or rolls back announces nothing.
func (k *Kit) write(ctx context.Context, fn func(tx *gorm.DB) error) error {
	return k.writeReaders(ctx, func(tx *gorm.DB, _ *readerChanges) error { return fn(tx) })
}

// writeReaders is [Kit.write] for a call that may narrow who may read: fn
// notes in changed the spaces whose readers it changed, and once the
// transaction commits, alongside the space stores' held notifications,
// deps.ReadersChanged is told of each. Search recomputes a space's readers
// only when told, so a removed reader would otherwise stay searchable.
func (k *Kit) writeReaders(
	ctx context.Context, fn func(tx *gorm.DB, changed *readerChanges) error,
) error {
	changed := &readerChanges{}
	err := k.deps.transact(ctx, func(tx *gorm.DB) error {
		if err := k.fence.Check(ctx, tx); err != nil {
			return err
		}
		return fn(tx, changed)
	})
	if err == nil {
		changed.tell(ctx, k.deps, k.conn.ID)
	}
	return err
}

// transact runs fn in a transaction whose space store notifications are held
// back until it commits, and dropped if it does not: on an error and on a
// panic alike, so the deferral never outlives the transaction.
func (d Deps) transact(ctx context.Context, fn func(tx *gorm.DB) error) error {
	var end func(context.Context, bool)
	committed := false
	defer func() {
		if end != nil {
			end(ctx, committed)
		}
	}()
	err := d.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		end = d.Spaces.DeferNotifications(tx)
		return fn(tx)
	})
	committed = err == nil
	return err
}

// readerChanges are the spaces a kit write changed the readers of.
type readerChanges struct {
	spaces []habitat_syntax.SpaceURI
	// all: every space of the connection, as for a role, which any of them
	// may grant.
	all bool
}

func (c *readerChanges) space(uri habitat_syntax.SpaceURI) {
	if !slices.Contains(c.spaces, uri) {
		c.spaces = append(c.spaces, uri)
	}
}

func (c *readerChanges) everySpace() { c.all = true }

// tell tells deps.ReadersChanged of the changed spaces.
func (c *readerChanges) tell(ctx context.Context, deps Deps, conn ConnectionID) {
	switch {
	case deps.ReadersChanged == nil:
	case c.all:
		deps.readersChanged(ctx, conn)
	default:
		for _, uri := range c.spaces {
			deps.ReadersChanged.NotifyReadersChanged(ctx, uri)
		}
	}
}

// Settings are a connection's settings.
type Settings struct {
	AccessMode   string
	MirrorPublic bool
	// Raw is the connector's own settings, as the admin entered them.
	Raw json.RawMessage
}

// Config returns the connection's settings.
func (k *Kit) Config() Settings { return settingsOf(k.conn) }

// settingsOf returns conn's settings.
func settingsOf(conn Connection) Settings {
	return Settings{
		AccessMode:   conn.AccessMode,
		MirrorPublic: conn.MirrorPublic,
		Raw:          json.RawMessage(conn.Config),
	}
}

// KitCredentials reads and refreshes the connection's credentials.
type KitCredentials struct{ k *Kit }

// Credentials returns the connection's credentials.
func (k *Kit) Credentials() *KitCredentials { return &KitCredentials{k: k} }

// Get decrypts the connection's current credentials into out. It reads them
// afresh, so it sees a refresh another job stored.
func (c *KitCredentials) Get(ctx context.Context, out any) error {
	conn, err := c.k.deps.Store.GetConnection(ctx, c.k.conn.ID)
	if err != nil {
		return err
	}
	if len(conn.CredentialsEnc) == 0 {
		return ErrNoCredentials
	}
	if err := encrypt.DecryptCBOR(
		string(conn.CredentialsEnc),
		c.k.deps.SecretKey,
		out,
	); err != nil {
		return fmt.Errorf("decrypt credentials: %w", err)
	}
	return nil
}

// Set encrypts value and stores it as the connection's credentials, as a
// token refresh does. It takes no lock of its own on the connection's row
// (the fence already holds a share lock on it, and upgrading that lock
// deadlocks), and Sets of one run, which share that lock's holders, take
// turns. Fenced: a kit whose writes are refused (Validate's) uses
// [KitCredentials.Refresh] to persist a rotated token.
func (c *KitCredentials) Set(ctx context.Context, value any) error {
	enc, err := encrypt.EncryptCBOR(value, c.k.deps.SecretKey)
	if err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}
	c.k.run.credMu.Lock()
	defer c.k.run.credMu.Unlock()
	return c.k.write(ctx, func(tx *gorm.DB) error {
		res := tx.Model(&Connection{}).Where("id = ?", c.k.conn.ID).
			Update("credentials_enc", []byte(enc))
		if res.Error != nil {
			return fmt.Errorf("store credentials: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrConnectionNotFound
		}
		return nil
	})
}

// Refresh renews the connection's credentials, for a token that rotates. It
// reads and decrypts the stored credentials into out, calls refresh with them
// (current is their CBOR encoding) outside any transaction and holding no
// lock, and stores what refresh returns with a compare-and-swap on the
// ciphertext it read. If another job stored a refresh first, it keeps that
// winner, decrypts it into out and returns nil: the caller's own result is
// dropped, and out always holds what is stored.
//
// Unlike [KitCredentials.Set] it is not fenced, so a read-only kit
// ([Connector.Validate]) and a stream can persist a rotated token: a refreshed
// token is valid whichever job stores it. It never stores into a connection
// that was removed (ErrConnectionRemoved) or whose row is gone
// (ErrConnectionNotFound); a connection not yet enabled is refreshed as usual,
// as Validate runs before Enable. A failure of refresh is returned wrapped.
// Neither refresh's error nor Refresh's own carries credential bytes, provided
// refresh's does not.
func (c *KitCredentials) Refresh(
	ctx context.Context, out any,
	refresh func(ctx context.Context, current []byte) (next any, err error),
) error {
	conn, err := c.k.deps.Store.GetConnection(ctx, c.k.conn.ID)
	if err != nil {
		return err
	}
	if removed(conn) {
		return ErrConnectionRemoved
	}
	if len(conn.CredentialsEnc) == 0 {
		return ErrNoCredentials
	}
	var current cbor.RawMessage
	if err := c.decrypt(conn.CredentialsEnc, &current); err != nil {
		return err
	}
	if err := c.decrypt(conn.CredentialsEnc, out); err != nil {
		return err
	}
	next, err := refresh(ctx, current)
	if err != nil {
		return fmt.Errorf("refresh credentials: %w", err)
	}
	enc, err := encrypt.EncryptCBOR(next, c.k.deps.SecretKey)
	if err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}
	res := c.k.deps.DB.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND credentials_enc = ? AND NOT (suspended AND suspend_reason = ?)",
			conn.ID, conn.CredentialsEnc, SuspendReasonRemoved).
		Update("credentials_enc", []byte(enc))
	if res.Error != nil {
		return fmt.Errorf("store credentials: %w", res.Error)
	}
	if res.RowsAffected == 1 {
		return c.decrypt([]byte(enc), out)
	}
	// Nothing changed: another job refreshed first, or the connection went.
	latest, err := c.k.deps.Store.GetConnection(ctx, conn.ID)
	if err != nil {
		return err
	}
	if removed(latest) {
		return ErrConnectionRemoved
	}
	if len(latest.CredentialsEnc) == 0 || bytes.Equal(latest.CredentialsEnc, conn.CredentialsEnc) {
		return fmt.Errorf("store credentials: %w", ErrNoCredentials)
	}
	return c.decrypt(latest.CredentialsEnc, out)
}

func (c *KitCredentials) decrypt(enc []byte, out any) error {
	if err := encrypt.DecryptCBOR(string(enc), c.k.deps.SecretKey, out); err != nil {
		return fmt.Errorf("decrypt credentials: %w", err)
	}
	return nil
}
