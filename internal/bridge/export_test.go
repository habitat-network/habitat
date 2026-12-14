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
