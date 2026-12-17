// Package server serves pear over HTTP.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/habitat-network/habitat/internal/pear/routes"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// Run serves pear on s.Config.Port, with s.Background() running beside it,
// until ctx is done.
func Run(ctx context.Context, s *services.Services) error {
	startupCtx, startupSpan := otel.Tracer("pear/server").Start(ctx, "startup")
	gauge, err := otel.Meter("habitat-meter").Int64Gauge("habitat.running", metric.WithUnit("item"))
	if err != nil {
		slog.ErrorContext(startupCtx, "failed to create gauge", "err", err)
	} else {
		gauge.Record(startupCtx, 1)
		defer gauge.Record(context.Background(), 0)
	}

	m := mux.NewRouter()
	use(m, s)
	routes.Register(m, s)
	startupSpan.End()

	srv := &http.Server{Handler: m, Addr: ":" + s.Config.Port}
	eg, egCtx := errgroup.WithContext(ctx)
	for _, loop := range s.Background() {
		eg.Go(func() error { return loop(egCtx) })
	}
	eg.Go(func() error {
		slog.InfoContext(egCtx, "starting server", "port", s.Config.Port)
		return srv.ListenAndServe()
	})
	eg.Go(func() error {
		<-egCtx.Done()
		slog.InfoContext(egCtx, "shutting down server")
		if err := srv.Shutdown(context.Background()); err != nil {
			slog.ErrorContext(egCtx, "error shutting down http server", "err", err)
		}
		return nil
	})
	err = eg.Wait()
	if !errors.Is(err, context.Canceled) {
		slog.ErrorContext(ctx, "server shut down returned an error", "err", err)
	}
	return err
}
