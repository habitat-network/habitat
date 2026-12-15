package bridge

import (
	"context"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/riverqueue/river/rivertype"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// WithLockTiming sets how far ahead the per-connection lock runs out and how
// often a running job extends it, so tests need not wait minutes.
func WithLockTiming(lockFor, extendEvery time.Duration) HostOption {
	return func(h *Host) {
		h.lockFor = lockFor
		h.extendEvery = extendEvery
	}
}

// WithAccessCheckEvery sets how often, at most, a content pass's run asks
// whether access work of its connection waits for its lock.
func WithAccessCheckEvery(d time.Duration) HostOption {
	return func(h *Host) { h.accessCheckEvery = d }
}

// WithLimiterSleep sets how the host's limiters wait, so tests can wait on
// the host's clock.
func WithLimiterSleep(sleep func(ctx context.Context, d time.Duration) error) HostOption {
	return func(h *Host) { h.limiterSleep = sleep }
}

// WithReconcileBatch sets how many spaces of a connection one watchdog tick
// reconciles, and how many orphaned grants it removes at most.
func WithReconcileBatch(spaces, removals int) HostOption {
	return func(h *Host) {
		h.reconcileSpaces = spaces
		h.reconcileRemovals = removals
	}
}

// WithReconcileBudget sets how long one watchdog tick spends reconciling
// tuples, across all connections.
func WithReconcileBudget(d time.Duration) HostOption {
	return func(h *Host) { h.reconcileBudget = d }
}

// CandidateBranches returns the sub-selects [Store.ReadableCandidates] would
// run, each with its arguments, so tests can ask the database for their plans.
func (s *Store) CandidateBranches(
	ctx context.Context,
	group, member syntax.DID,
	roles []string,
	f ListFilter,
	after habitat_syntax.SpaceURI,
	limit int,
) ([]string, [][]any, error) {
	branches, _, err := s.candidateBranches(ctx, group, member, roles, f, after, limit)
	if err != nil {
		return nil, nil, err
	}
	sqls := make([]string, len(branches))
	args := make([][]any, len(branches))
	for i, b := range branches {
		sqls[i], args[i] = b.sql, b.args
	}
	return sqls, args, nil
}

// EncodeCursor returns the cursor of the page after after.
func EncodeCursor(after habitat_syntax.SpaceURI) string { return encodeCursor(after) }

// ForceMessageClock makes every message key use the given clock id, so two
// messages in the same microsecond collide; the returned func undoes it. Tests
// using it must not be parallel: it is a package global.
func ForceMessageClock(clock uint) (restore func()) {
	old := messageKeyAt
	messageKeyAt = func(_ ConnectionID, _ string, at time.Time) syntax.RecordKey {
		return syntax.RecordKey(syntax.NewTIDFromTime(at, clock).String())
	}
	return func() { messageKeyAt = old }
}

// ForceMessageKeyTries sets how many keys a message may try; the returned
// func undoes it. Tests using it or ForceMessageClock must not be parallel.
func ForceMessageKeyTries(n int) (restore func()) {
	old := messageKeyTries
	messageKeyTries = n
	return func() { messageKeyTries = old }
}

// WithConfirmHooks sets what [Host.ConfirmAccountLink] calls between its
// checks and its write's transaction (checked), and in that transaction
// once the connection's row is held (held). Either may be nil.
func WithConfirmHooks(checked, held func()) HostOption {
	return func(h *Host) {
		h.confirmChecked = checked
		h.confirmHeld = held
	}
}

// WithTeardownListedHook sets what a teardown calls between listing the
// group's account links of its source and deleting them.
func WithTeardownListedHook(listed func()) HostOption {
	return func(h *Host) { h.teardownListed = listed }
}

// PreemptWhen makes the run's SliceDone ask waiting, in ctx, at most every
// every, whether access work waits, as the host does for a content pass.
func (k *Kit) PreemptWhen(
	ctx context.Context, waiting func(ctx context.Context) (bool, error), every time.Duration,
) {
	k.preemptWhen(ctx, waiting, every)
}

// SetTallyPass sets the checkpoint pass of a sliced pass's tally, as the
// worker of a full crawl or a prune does.
func (k *Kit) SetTallyPass(pass string) { k.carry(pass, sliceTally{}) }

// FirstWaiting is what jobWaiting decides of the rows it read, at now.
func FirstWaiting(jobs []*rivertype.JobRow, now time.Time) bool { return firstWaiting(jobs, now) }
