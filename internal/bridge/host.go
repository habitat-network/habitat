package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/jobs"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/utils"
)

// Default cadences of a new connection.
const (
	DefaultAccessEvery = 10 * time.Minute
	DefaultCrawlEvery  = 15 * time.Minute
	DefaultPruneEvery  = 24 * time.Hour
	// DefaultFullEvery is the full-crawl cadence of a connector with no
	// incremental pass.
	DefaultFullEvery = 24 * time.Hour
	// MaxAccessStaleness is how old a connection's last access sync may be
	// before the watchdog suspends it.
	MaxAccessStaleness = 24 * time.Hour
	// longSuspension is how long a connection may be suspended before
	// resuming it schedules a full crawl: a connector's cursor may have aged
	// out meanwhile.
	longSuspension = 7 * 24 * time.Hour
)

// RevocationDelay is about how long a reader the source revoked may still
// read one of c's bridged spaces: until the next access sync removes the
// grant, plus the life of a credential minted just before it (a credential
// for a bridge space type lives at most utils.BridgeSpaceCredentialTTL). It
// is a lower bound on the worst case: it leaves out job queue latency, how
// long the access sync itself runs and the 10 s leeway credential
// verification allows. For the admin UI.
func RevocationDelay(c Connection) time.Duration {
	return cmpOr(c.AccessEvery, DefaultAccessEvery) + utils.BridgeSpaceCredentialTTL
}

// Suspend reasons the host sets itself.
const (
	// SuspendReasonStale: the access sync is older than MaxAccessStaleness. A
	// successful access sync lifts it.
	SuspendReasonStale = "stale"
	// SuspendReasonCredentials: the source rejected the credentials.
	SuspendReasonCredentials = "credentials"
	// SuspendReasonRemoved: the connection is being torn down. It is never
	// lifted.
	SuspendReasonRemoved = "removed"
)

var (
	// ErrConnectionRemoved is returned for enabling or resuming a connection
	// that is being torn down.
	ErrConnectionRemoved = errors.New("bridge connection is being removed")
	// ErrInvalidAccessMode is returned for an access mode that is not one of
	// the AccessMode* constants.
	ErrInvalidAccessMode = errors.New("invalid bridge access mode")
	// ErrConnectionExists is returned for creating a connection of a group
	// to a source it already has a connection to, one being removed
	// included: a group has one connection per source.
	ErrConnectionExists = errors.New("the group already has a connection to this source")
)

// Host runs connectors: it creates, enables, suspends and removes
// connections, and its job workers run each connection's passes.
type Host struct {
	deps     Deps
	registry *Registry
	queue    *jobs.Queue

	now         func() time.Time
	sliceLength time.Duration
	// accessCheckEvery is how often, at most, a content pass's run asks
	// whether access work waits for its lock (see [Kit.SliceDone]).
	accessCheckEvery time.Duration
	lockFor          time.Duration
	extendEvery      time.Duration
	// reconcileSpaces and reconcileRemovals bound one watchdog tick's tuple
	// reconciliation per connection: see [Host.reconcileTuples].
	reconcileSpaces, reconcileRemovals int
	// reconcileBudget bounds one watchdog tick's reconciliation across all
	// connections. reconcileFrom is the connection the last tick started
	// with; the next starts with the one after it, so a connection whose
	// reconciliation hangs never keeps the others from their turn.
	reconcileBudget time.Duration
	reconcileMu     sync.Mutex
	reconcileFrom   ConnectionID

	// linking is how members link their source accounts: see
	// [Host.WithAccountLinking]. linkStates holds flows by OAuth state,
	// linkPending finished sign-ins by confirmation token; both are nil
	// until then.
	linking                 LinkFlowOptions
	linkStates, linkPending keyval.EncryptedStore

	// limiters holds each connection's request budget in this process;
	// limiterSleep is how its limiters wait.
	limiters     *limiterRegistry
	settings     settingsCache
	limiterSleep func(ctx context.Context, d time.Duration) error

	// Test hooks, nil outside tests (see export_test.go). confirmChecked
	// runs between [Host.ConfirmAccountLink]'s checks and its write;
	// confirmHeld in the write's transaction, once the connection's row is
	// held; teardownListed between the teardown's listing of account links
	// and their deletion.
	confirmChecked, confirmHeld, teardownListed func()
}

// HostOption configures a [Host].
type HostOption func(*Host)

// WithClock sets the clock the host stamps and schedules by. The default is
// time.Now. The kit keeps its own clock: deadlines are wall-clock time.
func WithClock(now func() time.Time) HostOption {
	return func(h *Host) { h.now = now }
}

// WithSliceLength sets how long one slice of a content pass (a full crawl, an
// incremental crawl, a prune) runs. The default is ten minutes.
func WithSliceLength(d time.Duration) HostOption {
	return func(h *Host) { h.sliceLength = d }
}

// NewHost returns a host running the connectors of registry, with its jobs
// on queue. Call [Host.RegisterWorkers] before the queue runs, and build the
// queue with [QueueOptions].
func NewHost(deps Deps, registry *Registry, queue *jobs.Queue, opts ...HostOption) *Host {
	h := &Host{
		deps:             deps,
		registry:         registry,
		queue:            queue,
		now:              time.Now,
		sliceLength:      sliceLength,
		accessCheckEvery: accessCheckEvery,
		lockFor:          lockFor,
		extendEvery:      lockExtendEvery,

		reconcileSpaces:   reconcileSpaces,
		reconcileRemovals: reconcileRemovals,
		reconcileBudget:   reconcileBudget,
		limiterSleep:      sleepCtx,
	}
	for _, opt := range opts {
		opt(h)
	}
	h.limiters = newLimiterRegistry(deps.DB, h.now, h.limiterSleep)
	return h
}

// newKit is [NewKit] with the connection's limiter, for a run of connector
// (nil for a teardown, which calls no source).
func (h *Host) newKit(
	conn Connection, connector Connector, spaceTypes []syntax.NSID, fence Fence,
	deadline time.Time,
) *Kit {
	k := NewKit(h.deps, conn, spaceTypes, fence, deadline)
	if connector != nil {
		k.limiter = h.limiters.get(conn, connector)
	}
	return k
}

// ConnectionOptions are a new connection's access settings. The zero value
// mirrors the source's permissions and does not mirror public scopes.
type ConnectionOptions struct {
	// AccessMode is one of the AccessMode* constants; empty means mirror.
	AccessMode   string
	MirrorPublic bool
}

// CreateConnection creates a disabled connection of group to source, with
// creds encrypted at rest and config stored as JSON. [Host.Enable] enables
// it once its checks pass. A group has one connection per source: its
// account links are the group's, by source, not the connection's. While an
// earlier connection of group to source exists, one being removed until
// its teardown has run included, it returns [ErrConnectionExists]. The
// check and the insert are one transaction holding a lock on (group,
// source). No unique index backs it: [Store.CreateConnection] is not bound
// by it.
func (h *Host) CreateConnection(
	ctx context.Context,
	group syntax.DID,
	source, name string,
	creds any,
	config any,
	opts ConnectionOptions,
) (Connection, error) {
	if !h.registry.has(source) {
		return Connection{}, fmt.Errorf("%w: %q", ErrUnknownSource, source)
	}
	mode := opts.AccessMode
	if mode == "" {
		mode = AccessModeMirror
	}
	switch mode {
	case AccessModeMirror, AccessModeDeclared, AccessModeOrg, AccessModeAdmins:
	default:
		return Connection{}, fmt.Errorf("%w: %q", ErrInvalidAccessMode, mode)
	}
	conn := Connection{
		ID:           NewConnectionID(),
		Group:        group,
		Source:       source,
		Name:         name,
		AccessMode:   mode,
		MirrorPublic: opts.MirrorPublic,
		AccessEvery:  DefaultAccessEvery,
		CrawlEvery:   DefaultCrawlEvery,
		PruneEvery:   DefaultPruneEvery,
		FullEvery:    DefaultFullEvery,
		CreatedAt:    h.now().UTC(),
	}
	if err := h.validateSettings(conn, creds, config); err != nil {
		return Connection{}, err
	}
	if creds != nil {
		enc, err := encrypt.EncryptCBOR(creds, h.deps.SecretKey)
		if err != nil {
			return Connection{}, fmt.Errorf("encrypt credentials: %w", err)
		}
		conn.CredentialsEnc = []byte(enc)
	}
	if config != nil {
		raw, err := json.Marshal(config)
		if err != nil {
			return Connection{}, fmt.Errorf("encode config: %w", err)
		}
		conn.Config = datatypes.JSON(raw)
	}
	err := h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockGroupSource(tx, group, source); err != nil {
			return err
		}
		var ids []ConnectionID
		err := tx.Model(&Connection{}).Where(`"group" = ? AND source = ?`, group, source).
			Limit(1).Pluck("id", &ids).Error
		if err != nil {
			return fmt.Errorf("check connections: %w", err)
		}
		if len(ids) > 0 {
			return fmt.Errorf("%w: %s", ErrConnectionExists, ids[0])
		}
		return h.deps.Store.WithTx(tx).CreateConnection(ctx, conn)
	})
	if err != nil {
		return Connection{}, err
	}
	return conn, nil
}

// lockGroupSource serializes, until tx ends, the creation of group's
// connections to source, so that two at once cannot both find none: an
// advisory lock on Postgres; on SQLite, a write that reserves the one
// writer before the check reads.
func lockGroupSource(tx *gorm.DB, group syntax.DID, source string) error {
	var err error
	if tx.Name() == "postgres" {
		err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
			"habitat:bridge:connection", group.String()+" "+source).Error
	} else {
		err = tx.Exec(`UPDATE bridge_connections SET source = source
			WHERE "group" = ? AND source = ?`, group, source).Error
	}
	if err != nil {
		return fmt.Errorf("lock connections of %s to %s: %w", group, source, err)
	}
	return nil
}

// Enable runs the connector's checks and enables the connection only if
// every one is OK, inserting its first full crawl. It returns the checks
// either way. The checks run with a kit whose every write is fenced. A
// connection it turns from disabled to enabled gets EnabledAt, from which
// its staleness counts until its first access sync.
func (h *Host) Enable(ctx context.Context, id ConnectionID) ([]Check, error) {
	conn, err := h.deps.Store.GetConnection(ctx, id)
	if err != nil {
		return nil, err
	}
	if removed(conn) {
		return nil, ErrConnectionRemoved
	}
	connector, err := h.registry.connector(conn)
	if err != nil {
		return nil, err
	}
	k := h.newKit(conn, connector, connector.SpaceTypes(), readOnlyFence{},
		time.Now().Add(accessDeadline))
	checks := connector.Validate(ctx, k)
	for _, c := range checks {
		if !c.OK {
			return checks, nil
		}
	}
	// enabled_at changes only when the connection turns enabled: enabling
	// again does not restart its staleness clock.
	now := h.now().UTC()
	err = h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&Connection{}).
			Where("id = ? AND NOT (suspended AND suspend_reason = ?)", id, SuspendReasonRemoved).
			Updates(map[string]any{
				"enabled":    true,
				"enabled_at": gorm.Expr("CASE WHEN enabled THEN enabled_at ELSE ? END", now),
			})
		if res.Error != nil {
			return fmt.Errorf("enable connection: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrConnectionRemoved
		}
		_, err := h.queue.InsertTx(ctx, tx, FullArgs{Connection: id}, nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	return checks, nil
}

// Suspend suspends the connection: nobody but the group reads its spaces,
// and its jobs stop until [Host.Resume]. A connection suspended for
// staleness still runs its access sync, which resumes it.
func (h *Host) Suspend(ctx context.Context, id ConnectionID, reason string) error {
	return h.suspend(ctx, id, reason, "")
}

func (h *Host) suspend(ctx context.Context, id ConnectionID, reason, remedy string) error {
	if err := h.setSuspended(ctx, h.deps.DB, id, true, reason, remedy); err != nil {
		return err
	}
	h.deps.readersChanged(ctx, id)
	return nil
}

// setSuspended suspends or resumes the connection, unless it is being torn
// down: the update is conditional, so a removal that commits after the
// caller read the row is never overwritten. Suspending moves the suspend
// epoch on, so no access sync already running lifts what it marks.
func (h *Host) setSuspended(
	ctx context.Context, db *gorm.DB, id ConnectionID, suspended bool, reason, remedy string,
) error {
	updates := map[string]any{
		"suspended": suspended, "suspend_reason": reason, "suspend_remedy": remedy,
	}
	if suspended {
		updates["suspend_epoch"] = gorm.Expr("suspend_epoch + 1")
	}
	res := db.WithContext(ctx).Model(&Connection{}).
		Where("id = ? AND NOT (suspended AND suspend_reason = ?)", id, SuspendReasonRemoved).
		Updates(updates)
	if res.Error != nil {
		return fmt.Errorf("set suspended: %w", res.Error)
	}
	if res.RowsAffected > 0 {
		return nil
	}
	if _, err := h.deps.Store.WithTx(db).GetConnection(ctx, id); err != nil {
		return err
	}
	return ErrConnectionRemoved
}

// Resume ends a suspension, opening the gate only once a fresh view of who
// may read is in: it marks an enabled, suspended connection suspended for
// staleness and inserts an access sync, which runs because a stale
// connection's jobs run, picks up what changed meanwhile (identity jobs
// during the suspension did nothing) and lifts the suspension when it
// completes. Until then, and for as long as that sync fails or ends
// partial, nobody but the group reads the connection's spaces; the
// watchdog's schedule keeps retrying it. An access sync already running
// skips the inserted one as a duplicate. If it began before the stale mark
// (whose new suspend epoch it did not read), it does not lift it: it asks
// River to run it again, and that fresh run does. If it is past its stamp,
// Resume has cleared last_access_at, so the schedule's next tick inserts
// the sync. A connection whose last content
// pass is older than a week also gets a full crawl: its cursor may have aged
// out. A disabled connection runs no access sync: its suspension is simply
// cleared, as before. Search is told only when the gate opens: here for a
// disabled connection, by the access sync otherwise.
func (h *Host) Resume(ctx context.Context, id ConnectionID) error {
	conn, err := h.deps.Store.GetConnection(ctx, id)
	if err != nil {
		return err
	}
	if !conn.Enabled || !conn.Suspended {
		if err := h.setSuspended(ctx, h.deps.DB, id, false, "", ""); err != nil {
			return err
		}
		if conn.Suspended {
			h.deps.readersChanged(ctx, id)
		}
		return nil
	}
	return h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := h.setSuspended(ctx, tx, id, true, SuspendReasonStale, ""); err != nil {
			return err
		}
		// The schedule's backstop: an access job still running (in River,
		// past its stamp) skips the insert below as a duplicate, and its
		// stamp would make the schedule wait a whole interval.
		err := tx.Model(&Connection{}).Where("id = ?", id).Update("last_access_at", nil).Error
		if err != nil {
			return fmt.Errorf("clear last access: %w", err)
		}
		if _, err := h.queue.InsertTx(ctx, tx, AccessArgs{Connection: id}, nil); err != nil {
			return err
		}
		last := latest(conn.LastCrawlAt, conn.LastFullAt)
		if last != nil && h.now().Sub(*last) < longSuspension {
			return nil
		}
		_, err = h.queue.InsertTx(ctx, tx, FullArgs{Connection: id}, nil)
		return err
	})
}

// RemoveConnection disables the connection and marks it removed, so every
// running job's next kit write is fenced, and inserts its teardown, which
// deletes everything the connection made once no job of it runs.
func (h *Host) RemoveConnection(ctx context.Context, id ConnectionID) error {
	err := h.deps.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&Connection{}).Where("id = ?", id).Updates(map[string]any{
			"enabled":        false,
			"suspended":      true,
			"suspend_reason": SuspendReasonRemoved,
			"suspend_remedy": "",
		})
		if res.Error != nil {
			return fmt.Errorf("disable connection: %w", res.Error)
		}
		if res.RowsAffected == 0 {
			return ErrConnectionNotFound
		}
		_, err := h.queue.InsertTx(ctx, tx, TeardownArgs{Connection: id}, nil)
		return err
	})
	if err != nil {
		return err
	}
	// Removed is suspended: nobody but the group reads the connection's
	// spaces from now on, long before the teardown deletes them.
	h.deps.readersChanged(ctx, id)
	return nil
}

// IdentityChanged inserts, in tx, a bridge_identity job for every enabled
// connection of group that watches p, normalized as watches are. A principal
// that does not normalize is watched by nobody.
func (h *Host) IdentityChanged(
	ctx context.Context, tx *gorm.DB, group syntax.DID, p Principal,
) error {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return nil //nolint:nilerr // no watch can name it
	}
	var ids []ConnectionID
	err = tx.WithContext(ctx).Model(&Watch{}).
		Distinct("bridge_watches.connection").
		Joins("JOIN bridge_connections ON bridge_connections.id = bridge_watches.connection").
		Where(`bridge_watches.principal = ? AND bridge_connections."group" = ?
			AND bridge_connections.enabled`, p.String(), group).
		Order("bridge_watches.connection").
		Pluck("bridge_watches.connection", &ids).Error
	if err != nil {
		return fmt.Errorf("list watching connections: %w", err)
	}
	for _, id := range ids {
		args := IdentityArgs{Connection: id, Principal: p}
		if _, err := h.queue.InsertTx(ctx, tx, args, nil); err != nil {
			return fmt.Errorf("insert identity job: %w", err)
		}
	}
	return nil
}

// removed reports whether conn is being torn down.
func removed(conn Connection) bool {
	return conn.Suspended && conn.SuspendReason == SuspendReasonRemoved
}

// latest returns the later of a and b, or nil when both are.
func latest(a, b *time.Time) *time.Time {
	switch {
	case a == nil:
		return b
	case b == nil || a.After(*b):
		return a
	default:
		return b
	}
}

// readOnlyFence fences every write: [Connector.Validate] reads only.
type readOnlyFence struct{}

func (readOnlyFence) Check(context.Context, *gorm.DB) error { return ErrFenced }

// SettingsSchema returns source's connector's settings schema for the admin
// UI: a JSON Schema (draft 2020-12) object, or nil when the connector
// declares none. A property marked "writeOnly" is a secret: it belongs in the
// connection's credentials, never its config.
func (h *Host) SettingsSchema(source string) (json.RawMessage, error) {
	c, err := h.registry.connector(Connection{Source: source})
	if err != nil {
		return nil, err
	}
	return c.SettingsSchema(), nil
}

// validateSettings checks creds and config, as [Host.CreateConnection] will
// store them, against the connector's settings schema. Credentials rotated
// later through [KitCredentials.Set] are not checked, and config is never
// changed after creation, so this is the one place settings are validated.
func (h *Host) validateSettings(conn Connection, creds, config any) error {
	c, err := h.registry.connector(conn)
	if err != nil {
		return err
	}
	raw := c.SettingsSchema()
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	compiled, err := h.settings.get(conn.Source, raw)
	if err != nil {
		return fmt.Errorf("%s connector: %w", conn.Source, err)
	}
	secrets, err := json.Marshal(creds)
	if err != nil {
		return fmt.Errorf("encode credentials: %w", err)
	}
	cfg, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return compiled.validate(cfg, secrets)
}
