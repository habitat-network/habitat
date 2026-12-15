package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

// ErrCursorExpired is returned by [IncrementalCrawler.CrawlChanges] when the
// connector's cursor has aged out at the source: the host schedules a full
// crawl.
var ErrCursorExpired = errors.New("bridge: incremental cursor expired")

// ErrUnknownSource is returned for a connection whose source has no
// registered connector.
var ErrUnknownSource = errors.New("bridge: no connector registered for source")

// IdentityChange is what [IdentityWatcher.IdentityChanged] is told about a
// principal the connector watches.
type IdentityChange struct {
	// Principal is the watched principal in its normalized form
	// ([NormalizePrincipal]), which may differ in case from the spelling
	// the connector passed to [KitIdentity.Watch].
	Principal Principal
	// Tags are the tags the connector watches the principal under.
	Tags []string
	// Member is the member the principal resolves to now, when Resolved.
	Member   syntax.DID
	Resolved bool
}

// Check is one of [Connector.Validate]'s read-only checks.
type Check struct {
	Name string
	OK   bool
	// Detail says what was found; Remedy what an admin can do about it.
	Detail, Remedy string
}

// Connector is what every connector implements. Its passes are the optional
// interfaces below: a job whose pass the connector lacks completes as a
// no-op.
type Connector interface {
	// Source names the source, as connections store it: "slack".
	Source() string
	// SpaceTypes are the space types the connector may create.
	SpaceTypes() []syntax.NSID
	// MappingVersion changes when the connector changes how it shapes
	// records: a higher version than a connection's last full crawl used
	// schedules a full crawl.
	MappingVersion() int
	// Validate checks credentials, reach and settings, writing nothing. A
	// connection is enabled only if every check is OK.
	Validate(ctx context.Context, k *Kit) []Check
	// SettingsSchema is a JSON Schema (draft 2020-12) object for the
	// connection's settings, or nil for a connector with none. A property
	// with "writeOnly": true is a secret: it is given in the connection's
	// credentials, never its config, and any other property is config.
	// [Host.CreateConnection] validates both against it.
	SettingsSchema() json.RawMessage
}

// Content passes ([FullCrawler.CrawlAll], [IncrementalCrawler.CrawlChanges]
// and [Pruner.Prune]) run in slices, each one job run, so that access work
// of the same connection, which waits for the same lock, never waits more
// than one slice behind them. A content pass must:
//
//   - Save its place after each unit of work (an item, a page, a window
//     slice, a scope) with [KitState.SetCheckpoint], or [KitState.Set] for
//     a cursor, and start from the saved place.
//   - Ask [Kit.SliceDone] between units, after saving, and when it reports
//     true return nil at once, doing nothing more. The next slice resumes
//     from the saved place.
//   - Return an error for any other early end (a page cap, a slice cap, a
//     loop, a failed fetch): never nil.
//
// How the host tells the ends of a run apart: nil from a run in which
// SliceDone reported true (the kit records it, and it stays true for the
// rest of the run) means the slice ended; the host runs the next slice at
// once and stamps nothing. Nil from a run in which it never did means the
// pass finished: a full crawl sweeps what its attempt did not touch, an
// incremental crawl stamps last_crawl_at, and a prune clears its
// [PrunePass] checkpoints and stamps last_prune_at. So a pass that ignores a
// true SliceDone and finishes anyway is taken as stopped and runs again,
// and one that stops early without being told and returns nil is taken as
// finished: in a full crawl, everything it did not reach is swept.
//
// SliceDone reports true when the slice's time is up (ten minutes), or
// early, when an access sync or identity job of the connection waits, once
// the run has saved progress: a checkpoint in [FullCrawlPass] or [PrunePass],
// or any checkpoint or state value saved after its first call to SliceDone
// (a write before it may be setup that every slice repeats; an incremental
// crawl that asks after each saved cursor yields after its second unit at
// the earliest). Each slice keeps some progress, however often access work
// arrives. A content job also waits, before it takes the lock, while such
// work is due, but only once in a row: content always gets its slice.
//
// Checkpoint passes: a full crawl keeps its place in [FullCrawlPass], which
// the host clears when an attempt ends; a prune in [PrunePass], which the
// host clears when the prune ends; an incremental crawl in a pass of its own
// (or a state key), which the host never clears: it is the connector's
// cursor between crawls too.
//
// FullCrawler is the content pass that writes everything the connection can
// see. It keeps its place in [FullCrawlPass].
type FullCrawler interface {
	CrawlAll(ctx context.Context, k *Kit) error
}

// IncrementalCrawler writes what changed since the connector's own cursor.
// It is a content pass, run in slices (see [FullCrawler]): it saves its
// cursor as it goes, so a slice that ends resumes where it stopped.
type IncrementalCrawler interface {
	CrawlChanges(ctx context.Context, k *Kit) error
}

// AccessSyncer reads the source's permissions and updates the policies of
// the connection's spaces.
//
// A principal the source names that does not normalize ([NormalizePrincipal]
// fails: a malformed email, say) names nobody: [KitIdentity.Resolve] reports
// it as no member and [KitIdentity.Watch] refuses it. The connector must
// skip it, granting and watching nothing for it, not fail its sync: one bad
// entry at the source must not keep everyone else's access from syncing.
type AccessSyncer interface {
	SyncAccess(ctx context.Context, k *Kit) error
}

// Pruner deletes what is gone from the source and moves what moved. It is a
// content pass, run in slices (see [FullCrawler]): it keeps its place in
// [PrunePass], and deletes only what it observed gone, so a resumed prune
// never deletes what an earlier slice could not see. [Kit.Partial] answers
// for the whole prune, its earlier slices included.
type Pruner interface {
	Prune(ctx context.Context, k *Kit) error
}

// IdentityWatcher is told when a principal it watches changes.
type IdentityWatcher interface {
	IdentityChanged(ctx context.Context, k *Kit, c IdentityChange) error
}

// Factory builds the connector of a connection. It reads no credentials:
// the connector reads them through [Kit.Credentials] when it runs.
type Factory func(conn Connection) (Connector, error)

// Registry maps each source to the factory of its connector.
type Registry struct {
	mu        sync.RWMutex
	factories map[string]Factory
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{factories: map[string]Factory{}} }

// Register registers the factory of source's connector. Registering a source
// twice panics: it is a wiring mistake. So does a source no account
// principal can name (empty, too long, or with a ":"): linking an account
// at it would fail only once the member's sign-in was spent.
func (r *Registry) Register(source string, f Factory) {
	_, err := NormalizePrincipal(Principal{Kind: PrincipalAccount, Source: source, Value: "x"})
	if err != nil {
		panic(fmt.Sprintf("bridge: source %q names no account: %v", source, err))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.factories[source]; dup {
		panic("bridge: connector registered twice for source " + source)
	}
	r.factories[source] = f
}

// has reports whether source has a registered connector.
func (r *Registry) has(source string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.factories[source]
	return ok
}

// connector builds conn's connector.
func (r *Registry) connector(conn Connection) (Connector, error) {
	r.mu.RLock()
	f, ok := r.factories[conn.Source]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSource, conn.Source)
	}
	c, err := f(conn)
	if err != nil {
		return nil, fmt.Errorf("build %s connector: %w", conn.Source, err)
	}
	return c, nil
}

// SnoozeError is returned by a connector for a transient source error, a
// rate limit or an outage: the job runs again at Until, without spending an
// attempt.
type SnoozeError struct {
	Until time.Time
	Err   error
}

func (e *SnoozeError) Error() string {
	if e.Err == nil {
		return "bridge: snooze until " + e.Until.Format(time.RFC3339)
	}
	return fmt.Sprintf("bridge: snooze until %s: %v", e.Until.Format(time.RFC3339), e.Err)
}

func (e *SnoozeError) Unwrap() error { return e.Err }

// ConfigError is returned by a connector when someone must fix the
// connection: a scope was revoked, the app uninstalled. The host suspends the
// connection with Reason and Remedy and stops retrying.
type ConfigError struct {
	Reason, Remedy string
	Err            error
}

func (e *ConfigError) Error() string {
	if e.Err == nil {
		return "bridge: connection needs fixing: " + e.Reason
	}
	return fmt.Sprintf("bridge: connection needs fixing: %s: %v", e.Reason, e.Err)
}

func (e *ConfigError) Unwrap() error { return e.Err }

// CredentialsError is returned by a connector when the source rejects its
// credentials: a [ConfigError] with reason "credentials".
type CredentialsError struct{ Err error }

func (e *CredentialsError) Error() string {
	return fmt.Sprintf("bridge: source rejected credentials: %v", e.Err)
}

func (e *CredentialsError) Unwrap() error { return e.Err }

// SourceErrors maps the internal/bridge/source requester's verdicts onto the
// host's errors (it implements source.ErrorMapper): a transient failure is a
// [SnoozeError], a rejected credential a [CredentialsError], and anything
// else someone must fix a [ConfigError] whose reason is the classifier
// rule's name.
type SourceErrors struct{}

// Transient returns a [SnoozeError] until until.
func (SourceErrors) Transient(until time.Time, cause error) error {
	return &SnoozeError{Until: until, Err: cause}
}

// Config returns a [ConfigError] with reason.
func (SourceErrors) Config(reason string, cause error) error {
	return &ConfigError{Reason: reason, Err: cause}
}

// Credentials returns a [CredentialsError].
func (SourceErrors) Credentials(cause error) error { return &CredentialsError{Err: cause} }
