// Package server serves pear over HTTP.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/gorilla/mux"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/pear/routes"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/webui"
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

	// Built here rather than in services.New so that migrate and the tasks,
	// which build services too, don't need the pear-pages build.
	ui, err := webui.New(webui.Options{
		DevServer:  s.Config.UIDevProxy,
		PublicDir:  s.Config.UIPublicDir,
		Sessions:   s.UISessions,
		Routes:     s.OAuthServer.BrowserRoutes,
		CSRFExcept: oauthserver.BrowserCSRFExcept,
		Proxies:    s.Config.TrustedProxies,
	})
	if err != nil {
		startupSpan.End()
		return fmt.Errorf("setup UI: %w", err)
	}

	m := mux.NewRouter()
	use(m, s)
	routes.Register(m, s, ui)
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
