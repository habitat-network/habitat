package spaces

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var tracer = otel.Tracer("spaces/store")

// LocalIdentities answers whether an identity is hosted by this server, which
// is how the store tells a space it would host from one hosted elsewhere. Hive
// satisfies it: LookupDID returns [identity.ErrDIDNotFound] for an account
// that isn't one of its own.
type LocalIdentities interface {
	LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error)
}

var (
	ErrSpaceNotFound       = errors.New("space not found")
	ErrSpaceAlreadyExists  = errors.New("space already exists")
	ErrRecordNotFound      = errors.New("record not found")
	ErrRecordAlreadyExists = errors.New("record already exists")
	ErrRecordChanged       = errors.New("record does not match the expected CID")
	ErrUserAlreadyMember   = errors.New("user is already a member of the space")
	ErrNotAMember          = errors.New("user is not a member of the space")
	ErrCannotRemoveOrg     = errors.New("cannot remove the org from the space")
	ErrRepoNotFound        = errors.New("repo not found")
	ErrRevTooFar           = errors.New("since revision is ahead of the repo head")
	ErrRecordTooLarge      = errors.New("record too large")
	ErrInvalidRecord       = errors.New("record does not conform to atproto data model")
)

// Store persists spaces, their repos and records, and the event log over
// them. Consumers depend on the few methods they call through interfaces
// they declare themselves.
//
// The store announces each change it makes on a [spaceevents.Dispatcher],
// inside the transaction of the change, and knows nothing of who listens.
type Store struct {
	db    *gorm.DB
	clock *syntax.TIDClock
	local LocalIdentities
	// dispatch and events are shared by every WithTx copy of the store.
	dispatch *spaceevents.Dispatcher
	events   *EventLog
}

// NewStore creates a spaces store. local says which accounts this server
// hosts: a write to a space this store holds no row for is kept here only
// when the space's authority is hosted elsewhere. dispatch is where the store
// announces its changes; nil announces them to no one.
func NewStore(db *gorm.DB, local LocalIdentities, dispatch *spaceevents.Dispatcher) *Store {
	if dispatch == nil {
		dispatch = spaceevents.New(nil)
	}
	s := &Store{
		db:       db,
		clock:    syntax.NewTIDClock(0),
		local:    local,
		dispatch: dispatch,
	}
	// Sequencing runs on the store's own database, never a transaction a
	// WithTx copy is scoped to.
	s.events = NewEventLog(s)
	return s
}

// Events returns the store's [EventLog], which wakes readers of the event
// log after each change the store commits and shares their sequencing runs.
// A caller that commits a transaction of its own around store calls wakes it
// after that commit: the store's own wake came before the events were
// visible, and readers would otherwise wait for their next poll.
func (s *Store) Events() *EventLog { return s.events }

// WithTx returns a copy of the store scoped to the given transaction, so its
// DB writes participate in a caller-managed transaction.
func (s *Store) WithTx(tx *gorm.DB) *Store {
	return &Store{
		db:       tx,
		clock:    s.clock,
		local:    s.local,
		dispatch: s.dispatch,
		events:   s.events,
	}
}

// lockRepo acquires the per-repo advisory lock applyWrites holds for a whole
// write, so a read inside the same transaction cannot race a
// concurrent writer: it blocks until an in-flight write finishes and holds the
// lock until the read commits. It is a no-op outside Postgres, where SQLite
// serializes whole transactions already.
func lockRepo(tx *gorm.DB, space habitat_syntax.SpaceString, repo syntax.DID) error {
	if tx.Name() != "postgres" {
		return nil
	}
	if err := tx.Exec(
		`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
		// The legacy form keeps the key stable across server versions that
		// overlap during a deploy: older ones hash the at:// URI.
		habitat_syntax.ConstructSpaceURI(
			space.SpaceAuthority(), space.SpaceType(), space.SpaceKey()).Legacy(),
		repo,
	).Error; err != nil {
		return fmt.Errorf("failed to acquire lock: %w", err)
	}
	return nil
}

// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{
		&space{},
		&spaceRecord{},
		&spaceRepo{},
		&spaceRepoHead{},
		&spaceOp{},
		&blobRef{},
		&deletedSpace{},
		&spaceEventSeq{},
		&spaceEvent{},
		&spaceRemoteRecord{},
		&spaceRemoteSync{},
	}
}
