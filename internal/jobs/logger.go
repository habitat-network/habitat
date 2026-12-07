package jobs

import (
	"context"
	"log/slog"
)

// DefaultLogger returns a logger that sends each record to whatever
// slog.Default is when the record is logged, not when the logger is made.
// pear builds its queue before it installs its OpenTelemetry slog handler as
// the default, so a logger captured at [New] would keep River's logs out of
// OpenTelemetry.
func DefaultLogger() *slog.Logger {
	return slog.New(lateHandler{wrap: func(h slog.Handler) slog.Handler { return h }})
}

// lateHandler resolves slog.Default's handler on every call, then applies
// the attrs and groups it was given with WithAttrs and WithGroup.
type lateHandler struct {
	wrap func(slog.Handler) slog.Handler
}

func (h lateHandler) handler() slog.Handler { return h.wrap(slog.Default().Handler()) }

func (h lateHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.handler().Enabled(ctx, level)
}

func (h lateHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handler().Handle(ctx, r)
}

func (h lateHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return lateHandler{wrap: func(base slog.Handler) slog.Handler {
		return h.wrap(base).WithAttrs(attrs)
	}}
}

func (h lateHandler) WithGroup(name string) slog.Handler {
	return lateHandler{wrap: func(base slog.Handler) slog.Handler {
		return h.wrap(base).WithGroup(name)
	}}
}
