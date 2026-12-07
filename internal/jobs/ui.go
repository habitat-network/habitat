package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"riverqueue.com/riverui"
)

// UI serves River UI (https://riverqueue.com/docs/river-ui), River's web
// dashboard for inspecting, retrying and cancelling jobs, for a [Queue].
//
// It has no authentication of its own. Cross-origin unsafe requests are
// refused, so a page elsewhere can't post to its API from a visitor's browser.
type UI struct {
	handler *riverui.Handler
	served  http.Handler
}

// NewUI returns River UI for q, served under prefix (such as "/riverui"). It
// is mounted with [UI.ServeHTTP] and needs [UI.Run].
func NewUI(q *Queue, prefix string, logger *slog.Logger) (*UI, error) {
	handler, err := riverui.NewHandler(&riverui.HandlerOpts{
		Endpoints: riverui.NewEndpoints(q.client, nil),
		Logger:    logger,
		Prefix:    prefix,
	})
	if err != nil {
		return nil, fmt.Errorf("create river ui: %w", err)
	}
	return &UI{
		handler: handler,
		served:  http.NewCrossOriginProtection().Handler(handler),
	}, nil
}

// Run starts the UI's background queries and keeps them until ctx ends.
func (u *UI) Run(ctx context.Context) error {
	if err := u.handler.Start(ctx); err != nil {
		return fmt.Errorf("start river ui: %w", err)
	}
	<-ctx.Done()
	return context.Cause(ctx)
}

// ServeHTTP serves the UI and its API.
func (u *UI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.served.ServeHTTP(w, r)
}
