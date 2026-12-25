package authorize

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/utils"
)

// claims lets one load of a page at a time do something for a request, while
// the others wait for what comes of it. A claim runs out after ttl, in case the
// server that took it stopped.
type claims struct {
	kv  keyval.Store
	ttl time.Duration
}

// claim is one load's claim on the request id names.
type claim struct {
	claims
	id string
	// mark tells it from a later claim on the same request.
	mark string
	// until is when the work it is for has to end. That is well before the claim
	// does, or another load could do the same work at the same time.
	until time.Time
}

// take claims id. It fails with keyval.ErrAlreadyExists if another load has it.
func (c claims) take(ctx context.Context, id string) (claim, error) {
	taken := claim{
		claims: c, id: id, mark: utils.RandomNonce(16), until: time.Now().Add(c.ttl * 4 / 5),
	}
	if err := c.kv.PutIfAbsent(ctx, id, taken.mark, c.ttl); err != nil {
		return claim{}, err
	}
	return taken, nil
}

// taken reports whether some load has id. It counts as taken if that can't be
// read, since whoever has it may not be done.
func (c claims) taken(ctx context.Context, id string) bool {
	var mark string
	err := c.kv.Get(ctx, id, &mark)
	if err != nil && !errors.Is(err, keyval.ErrNotFound) {
		slog.WarnContext(ctx, "read claim on a request", "error", err)
	}
	return !errors.Is(err, keyval.ErrNotFound)
}

// wait is how long to wait for whoever has a claim: a little longer than one
// lasts, so that the last look comes after it ran out.
func (c claims) wait() time.Duration { return c.ttl + 5*pollInterval }

// limit is ctx for the work the claim is for.
func (c claim) limit(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithDeadline(ctx, c.until)
}

// release gives the claim up, for another load to take. It leaves alone the
// claim another load took once this one had run out. The store can't compare and
// delete at once, so that is not so if this one runs out in between.
func (c claim) release(ctx context.Context) {
	var mark string
	err := c.kv.Get(ctx, c.id, &mark)
	if err == nil && mark == c.mark {
		err = c.kv.Delete(ctx, c.id)
	}
	if err != nil && !errors.Is(err, keyval.ErrNotFound) {
		slog.WarnContext(ctx, "release claim on a request", "error", err)
	}
}
