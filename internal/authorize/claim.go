package authorize

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/habitat-network/habitat/internal/keyval"
)

// claims lets one load of a page at a time do something for a request, while
// the others wait for what comes of it. A claim runs out after ttl, in case the
// server that took it stopped.
type claims struct {
	kv  keyval.Store
	ttl time.Duration
}

// take claims id. It fails with keyval.ErrAlreadyExists if another load has it.
func (c claims) take(ctx context.Context, id string) error {
	return c.kv.PutIfAbsent(ctx, id, true, c.ttl)
}

// limit is ctx for the work a claim was just taken for. It ends well before the
// claim does, or another load could do the same work at the same time.
func (c claims) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, c.ttl*4/5)
}

// release gives id up, for another load to claim.
func (c claims) release(ctx context.Context, id string) {
	if err := c.kv.Delete(ctx, id); err != nil && !errors.Is(err, keyval.ErrNotFound) {
		slog.WarnContext(ctx, "release claim on a request", "error", err)
	}
}

// taken reports whether some load has id. It counts as taken if that can't be
// read, since whoever has it may not be done.
func (c claims) taken(ctx context.Context, id string) bool {
	var held bool
	err := c.kv.Get(ctx, id, &held)
	if err != nil && !errors.Is(err, keyval.ErrNotFound) {
		slog.WarnContext(ctx, "read claim on a request", "error", err)
	}
	return !errors.Is(err, keyval.ErrNotFound)
}
