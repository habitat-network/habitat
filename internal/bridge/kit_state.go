package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// retryAttempts is how many attempts a failed item gets before it waits
	// retryAfter for another.
	retryAttempts = 5
	retryAfter    = 24 * time.Hour
	// partialMinTouches says when failures make a run
	// partial: more than a tenth of the items touched, of at least 20.
	partialMinTouches = 20
	failPersistWait   = 10 * time.Second
	// waitCheckWait bounds how long [Kit.SliceDone] waits for the job queue
	// to say whether access work is waiting.
	waitCheckWait = 5 * time.Second

	checkpointPrefix = "cp/"
	// FullCrawlPass is the checkpoint pass in which a full crawl keeps its
	// place between slices. The host clears it whenever a crawl ends, whole
	// or partial, so the next crawl begins from the start.
	FullCrawlPass = "full"
	// PrunePass is the checkpoint pass in which a prune keeps its place
	// between slices. The host clears it when a prune ends, so the next
	// prune begins from the start.
	PrunePass = "prune"
	// kitStatePrefix is for the kit's own keys in bridge_state.
	kitStatePrefix = "kit/"
)

// ErrReservedStateKey is returned for a state key the kit keeps for itself.
var ErrReservedStateKey = errors.New("state key is reserved")

// ErrInvalidPass is returned for a checkpoint pass name that contains "/".
var ErrInvalidPass = errors.New("checkpoint pass must not contain /")

// Failure is an external object that could not be synced.
type Failure struct {
	ExternalID, Reason string
}

// runState is what one run has seen: the items it touched and those that
// failed. Copies of a kit share it.
type runState struct {
	mu sync.Mutex
	// credMu serializes [KitCredentials.Set]: each Set holds the fence's share
	// lock on the connection's row while it updates it, so two at once would
	// each wait for the other's share lock to go.
	credMu   sync.Mutex
	touches  int
	failures []Failure
	// tallyPass is the checkpoint pass of a sliced pass that keeps a tally
	// across slices ([FullCrawlPass] in a full crawl, [PrunePass] in a
	// prune), and checkpointTouches is touches when the run last saved a
	// checkpoint of it: a retry resumes past them.
	tallyPass         string
	checkpointTouches int
	// sliceEnded is set once SliceDone has reported true: the connector was
	// told its slice is over, so a nil return means "stopped", not "done".
	sliceEnded bool
	// saved is set once the run has stored resumable progress: a checkpoint
	// of its tally pass, or any state value or checkpoint after it first
	// asked SliceDone (see [Kit.SliceDone]). asked is set by that first ask.
	saved, asked bool
	// waiting, when set, reports whether access work of the connection is
	// waiting for its lock; SliceDone asks it in waitCtx, the run's context,
	// at most every waitCheckEvery, the last time at waitCheckedAt.
	waiting        func(ctx context.Context) (bool, error)
	waitCtx        context.Context //nolint:containedctx // the run's, for SliceDone, which has none
	waitCheckEvery time.Duration
	waitCheckedAt  time.Time
	// marked is set by MarkPartial.
	marked bool
	// carried is what the earlier slices of a sliced pass counted: the
	// worker sets it from the tally it keeps in bridge_state.
	carried sliceTally
	// coveragePass and coverageID say who the run's [Kit.Unreachable] entries
	// are reported by; see [runState.coverageRun].
	coveragePass, coverageID string
}

// KitState is the connector's own key/value state, and its checkpoints.
type KitState struct{ k *Kit }

// State returns the kit's state part.
func (k *Kit) State() *KitState { return &KitState{k: k} }

func checkReserved(key string) error {
	if strings.HasPrefix(key, checkpointPrefix) || strings.HasPrefix(key, kitStatePrefix) {
		return fmt.Errorf("%w: %q", ErrReservedStateKey, key)
	}
	return nil
}

// Get decodes the value stored under key into out, and reports whether there
// was one.
func (s *KitState) Get(ctx context.Context, key string, out any) (bool, error) {
	if err := checkReserved(key); err != nil {
		return false, err
	}
	return s.get(ctx, key, out)
}

// Set stores value, as JSON, under key.
func (s *KitState) Set(ctx context.Context, key string, value any) error {
	if err := checkReserved(key); err != nil {
		return err
	}
	return s.set(ctx, key, value)
}

// Checkpoint decodes the checkpoint of scope in pass into out, and reports
// whether there was one.
func (s *KitState) Checkpoint(ctx context.Context, pass, scope string, out any) (bool, error) {
	key, err := checkpointKey(pass, scope)
	if err != nil {
		return false, err
	}
	return s.get(ctx, key, out)
}

// SetCheckpoint stores value as the checkpoint of scope in pass.
func (s *KitState) SetCheckpoint(ctx context.Context, pass, scope string, value any) error {
	key, err := checkpointKey(pass, scope)
	if err != nil {
		return err
	}
	if err := s.set(ctx, key, value); err != nil {
		return err
	}
	k := s.k
	k.run.mu.Lock()
	if pass == k.run.tallyPass {
		k.run.checkpointTouches = k.run.touches
		k.run.saved = k.run.saved || pass != ""
	}
	k.run.mu.Unlock()
	return nil
}

// ClearCheckpoints deletes every checkpoint of pass, in one statement however
// many scopes there are. For [FullCrawlPass] in a full crawl, and
// [PrunePass] in a prune, the run then has no checkpoint to resume past: a
// retry starts over and touches again what this run touched, so none of
// those touches is kept if the slice stops.
func (s *KitState) ClearCheckpoints(ctx context.Context, pass string) error {
	key, err := checkpointKey(pass, "")
	if err != nil {
		return err
	}
	err = s.k.write(ctx, func(tx *gorm.DB) error {
		return deleteCheckpoints(tx, s.k.conn.ID, key)
	})
	if err != nil {
		return err
	}
	k := s.k
	k.run.mu.Lock()
	if pass == k.run.tallyPass {
		k.run.checkpointTouches = 0
	}
	k.run.mu.Unlock()
	return nil
}

// deleteCheckpoints deletes the connection's state rows whose key starts with
// prefix. substr compares exactly, on both dialects: LIKE would be
// case-blind on SQLite and would need its wildcards escaped.
func deleteCheckpoints(tx *gorm.DB, conn ConnectionID, prefix string) error {
	return tx.Where("connection = ? AND substr(key, 1, ?) = ?",
		conn, utf8.RuneCountInString(prefix), prefix).Delete(&State{}).Error
}

func checkpointKey(pass, scope string) (string, error) {
	if strings.Contains(pass, "/") {
		return "", fmt.Errorf("%w: %q", ErrInvalidPass, pass)
	}
	return checkpointPrefix + pass + "/" + scope, nil
}

func (s *KitState) get(ctx context.Context, key string, out any) (bool, error) {
	var row State
	err := s.k.deps.DB.WithContext(ctx).
		Where("connection = ? AND key = ?", s.k.conn.ID, key).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get state %q: %w", key, err)
	}
	if err := json.Unmarshal(row.Value, out); err != nil {
		return false, fmt.Errorf("decode state %q: %w", key, err)
	}
	return true, nil
}

func (s *KitState) set(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode state %q: %w", key, err)
	}
	err = s.k.write(ctx, func(tx *gorm.DB) error { return putState(tx, s.k.conn.ID, key, raw) })
	if err != nil {
		return err
	}
	// A write before the run first asked SliceDone may be per-slice setup,
	// which every slice repeats: only one after it is progress.
	s.k.run.mu.Lock()
	s.k.run.saved = s.k.run.saved || s.k.run.asked
	s.k.run.mu.Unlock()
	return nil
}

func putState(tx *gorm.DB, conn ConnectionID, key string, raw []byte) error {
	err := tx.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "connection"}, {Name: "key"}},
		DoUpdates: clause.AssignmentColumns([]string{"value"}),
	}).Create(&State{Connection: conn, Key: key, Value: raw}).Error
	if err != nil {
		return fmt.Errorf("set state %q: %w", key, err)
	}
	return nil
}

// Fail records that the item could not be synced: in memory, for this run's
// [Kit.Failures] and [Kit.Partial], and in bridge_failures, with one more
// attempt, so a later run retries it. f.ExternalID is an item's external
// id, as [Kit.Retries] hands it back; a scope that could not be read (an
// access sync's permissions) is reported with [Kit.MarkPartial] instead.
// While an item generation is open, the same write marks the item's records
// as seen in it: the sweep keeps what could not be read, without the
// connector touching it. A failure is not a touch: it does not dilute the
// failure fraction. A fenced run records nothing in the database; a write
// that fails otherwise marks the run partial, so nothing is swept.
func (k *Kit) Fail(f Failure) {
	k.run.mu.Lock()
	replaced := false
	for i := range k.run.failures {
		if k.run.failures[i].ExternalID == f.ExternalID {
			k.run.failures[i], replaced = f, true
		}
	}
	if !replaced {
		k.run.failures = append(k.run.failures, f)
	}
	k.run.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), failPersistWait)
	defer cancel()
	err := k.write(ctx, func(tx *gorm.DB) error {
		err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "connection"}, {Name: "external_id"}},
			DoUpdates: clause.Assignments(map[string]any{
				"reason":        f.Reason,
				"attempts":      gorm.Expr("bridge_failures.attempts + 1"),
				"last_tried_at": time.Now(),
			}),
		}).Create(&FailureRow{
			Connection: k.conn.ID, ExternalID: f.ExternalID, Reason: f.Reason,
			Attempts: 1, LastTriedAt: time.Now(),
		}).Error
		if err != nil {
			return err
		}
		gen, open, err := readGeneration(ctx, tx, k.conn.ID, genOpenKey)
		if err != nil || !open {
			return err
		}
		return tx.Model(&Item{}).
			Where("connection = ? AND external_id = ?", k.conn.ID, f.ExternalID).
			Update("generation", gen).Error
	})
	if err != nil && !errors.Is(err, ErrFenced) {
		// The item's records were not kept in the open generation, nor its
		// retry recorded: the run must not count as whole, or its sweep
		// would delete them.
		k.MarkPartial()
		slog.WarnContext(ctx, "bridge: recording failure", "connection", k.conn.ID,
			"externalID", f.ExternalID, "err", err)
	}
}

// Retries returns the recorded failures due a retry: those with under 5
// attempts, and those last tried over 24 hours ago.
func (k *Kit) Retries(ctx context.Context) ([]Failure, error) {
	var rows []FailureRow
	err := k.deps.DB.WithContext(ctx).
		Where("connection = ? AND (attempts < ? OR last_tried_at < ?)",
			k.conn.ID, retryAttempts, time.Now().Add(-retryAfter)).
		Order("last_tried_at, external_id").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list retries: %w", err)
	}
	out := make([]Failure, len(rows))
	for i, r := range rows {
		out[i] = Failure{ExternalID: r.ExternalID, Reason: r.Reason}
	}
	return out, nil
}

// Resolved clears the recorded failure of an item that no longer exists. A
// successful Put clears its own.
func (k *Kit) Resolved(ctx context.Context, externalID string) error {
	return k.write(ctx, func(tx *gorm.DB) error {
		return tx.Where("connection = ? AND external_id = ?", k.conn.ID, externalID).
			Delete(&FailureRow{}).Error
	})
}

// Failures returns the items that failed in this run, oldest first.
func (k *Kit) Failures() []Failure {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	return append([]Failure(nil), k.run.failures...)
}

// MarkPartial declares that the run did not cover everything, for a reason
// the kit cannot see (a listing cut short, permissions that could not be
// read). [Kit.Partial] then reports true for the rest of the run and, in a
// full crawl, for every later slice of the same attempt: the host does not
// count an access sync as fresh, and a full crawl that ends partial sweeps
// nothing. Such a crawl also ends its item generation and clears its
// [FullCrawlPass] checkpoints, so the next crawl lists the source again from
// the start in a new generation: a generation sweeps only after one attempt
// covered it end to end, and resuming happens only between the slices of
// one attempt. In a prune it holds for the prune's later slices too.
// MarkPartial writes nothing itself; the worker of a full crawl or a prune
// keeps the mark with the pass's tally when the slice stops, whether it
// ends, fails or snoozes.
func (k *Kit) MarkPartial() {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	k.run.marked = true
}

// Partial reports whether the run did not cover everything: its deadline has
// passed, the connector called [Kit.MarkPartial], or more than a tenth of the
// items it touched failed, once it has touched 20. An access sync touches no
// items, so in one any failure makes it partial. In a full crawl the marks,
// touches and failures of the attempt's earlier slices count too, and in a
// prune those of the prune's earlier slices.
func (k *Kit) Partial() bool {
	if k.deadlinePassed() {
		return true
	}
	t := k.tally()
	if k.access && t.Failures > 0 {
		return true
	}
	return t.Partial || failedTooMany(t.Touches, t.Failures)
}

// deadlinePassed reports whether the run's deadline has passed.
func (k *Kit) deadlinePassed() bool {
	return !k.deadline.IsZero() && !time.Now().Before(k.deadline)
}

// tally returns what this run counted, added to what it carried over from
// the earlier slices of its pass.
func (k *Kit) tally() sliceTally {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	t := k.run.carried
	t.Touches += k.run.touches
	t.Failures += len(k.run.failures)
	t.Partial = t.Partial || k.run.marked
	return t
}

// stoppedTally returns what a sliced pass's slice that stopped short keeps:
// its touches up to the last checkpoint of the run's tally pass it saved
// ([FullCrawlPass] or [PrunePass]), which no retry touches again, and not
// those after it, which the retry, resuming from that checkpoint, touches
// again: counted on every try they would dilute the failures. It keeps every
// failure and its mark. A failure after the checkpoint is met again by the
// retry and counted twice, which only makes the pass more partial, never
// less.
func (k *Kit) stoppedTally() sliceTally {
	t := k.tally()
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	t.Touches = k.run.carried.Touches + k.run.checkpointTouches
	return t
}

// carry sets what the earlier slices of a sliced pass counted, and the
// checkpoint pass whose saves say how far the run's touches count if its
// slice stops short.
func (k *Kit) carry(tallyPass string, t sliceTally) {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	k.run.tallyPass = tallyPass
	k.run.carried = t
}

// failedTooMany reports whether failures make a run of touches partial.
func failedTooMany(touches, failures int) bool {
	return touches >= partialMinTouches && failures*10 > touches
}

// WithSliceDeadline returns a kit for the same run whose [Kit.SliceDone] turns
// true at t: content passes run in slices over several jobs.
func (k *Kit) WithSliceDeadline(t time.Time) *Kit {
	c := *k
	c.sliceDeadline = t
	return &c
}

// preemptWhen makes the run's [Kit.SliceDone] ask waiting, in the run's
// context ctx, at most every every, whether access work of the connection
// waits for its lock.
func (k *Kit) preemptWhen(
	ctx context.Context, waiting func(ctx context.Context) (bool, error), every time.Duration,
) {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	k.run.waiting = waiting
	k.run.waitCtx = ctx
	k.run.waitCheckEvery = every
}

// SliceDone reports that the slice of a content pass (a full crawl, an
// incremental crawl or a prune) is over: the connector saves its checkpoint
// or cursor and returns nil, and the host runs the next slice, which resumes
// from there. A slice that ends is not a partial run. A kit with no slice
// deadline (an access sync's, an identity job's) never reports it.
//
// It turns true when the slice's time is up ([WithSliceLength], ten minutes
// by default), or early, when an access sync or identity job of the same
// connection waits for the lock the pass holds, so access never waits more
// than one slice, or one item, behind content. It turns true early only once
// the run has saved resumable progress: a checkpoint of the pass's own
// ([FullCrawlPass] in a full crawl, [PrunePass] in a prune), or any
// checkpoint or state value saved after the run first asked SliceDone (a
// write before that may be setup every slice repeats). A slice that yields
// keeps some progress, so content still moves while access work keeps
// arriving.
// The host asks the job queue at most every 30 seconds of a run; a failed
// question counts as nobody waiting. Once true, it stays true for the run.
func (k *Kit) SliceDone() bool {
	if k.sliceDeadline.IsZero() {
		return false
	}
	run := k.run
	run.mu.Lock()
	run.asked = true
	if run.sliceEnded || !time.Now().Before(k.sliceDeadline) {
		run.sliceEnded = true
		run.mu.Unlock()
		return true
	}
	now := time.Now()
	ask := run.waiting != nil && run.saved &&
		(run.waitCheckedAt.IsZero() || now.Sub(run.waitCheckedAt) >= run.waitCheckEvery)
	if !ask {
		run.mu.Unlock()
		return false
	}
	run.waitCheckedAt = now
	waiting, runCtx := run.waiting, run.waitCtx
	run.mu.Unlock()

	ctx, cancel := context.WithTimeout(runCtx, waitCheckWait)
	defer cancel()
	yes, err := waiting(ctx)
	if err != nil {
		if runCtx.Err() == nil {
			slog.WarnContext(ctx, "bridge: checking for waiting access jobs", "connection",
				k.conn.ID, "err", err)
		}
		return false
	}
	if !yes {
		return false
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	run.sliceEnded = true
	return true
}

// sliceEnded reports whether SliceDone has told the connector its slice is
// over during this run.
func (k *Kit) sliceEnded() bool {
	k.run.mu.Lock()
	defer k.run.mu.Unlock()
	return k.run.sliceEnded
}
