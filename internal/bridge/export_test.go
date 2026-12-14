package bridge

import "time"

// WithLockTiming sets how far ahead the per-connection lock runs out and how
// often a running job extends it, so tests need not wait minutes.
func WithLockTiming(lockFor, extendEvery time.Duration) HostOption {
	return func(h *Host) {
		h.lockFor = lockFor
		h.extendEvery = extendEvery
	}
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
