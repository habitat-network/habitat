package server

import (
	"net/http"
	"os"

	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gorilla/mux/otelmux"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/habitat-network/habitat/internal/forwarding"
	"github.com/habitat-network/habitat/internal/pear/services"
)

// use adds pear's middleware to m. It runs for every request that matches a
// route, which routes.Register makes every XRPC request do.
func use(m *mux.Router, s *services.Services) {
	m.Use(otelmux.Middleware("habitat-server", otelmux.WithPublicEndpoint()))
	m.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			span := trace.SpanFromContext(r.Context())
			span.SetAttributes(attribute.String("http.request.header.referer", r.Referer()))
			next.ServeHTTP(w, r)
		})
	})
	m.Use(handlers.CORS(
		handlers.AllowedOrigins([]string{"*"}),
		handlers.AllowedMethods([]string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}),
		handlers.AllowedHeaders([]string{
			"Content-Type",
			"Authorization",
			"habitat-auth-method",
			"User-Agent",
			"atproto-accept-labelers",
			"atproto-proxy",
			"DPoP",
			"Signature",
			"Signature-Input",
			"atproto-space-audience",
			"atproto-space-want-mac",
			// Browser readers ask for a commit or record MAC with this (see
			// acceptCommitMacHeaders in typescript/internal).
			"Accept-Signature",
		}),
		handlers.MaxAge(86400),
		// Browser syncers can only verify a commit or record MAC they can read.
		handlers.ExposedHeaders([]string{"DPoP-Nonce", "Atproto-Space-Mac"}),
	))
	if s.Config.Debug {
		m.Use(func(next http.Handler) http.Handler {
			return handlers.LoggingHandler(os.Stdout, next)
		})
	}
	// Implement service proxying https://atproto.com/specs/xrpc#service-proxying
	m.Use(forwarding.NewServiceProxy(
		s.Authenticator, s.Hive, s.HiveDir, s.ForwardClient,
	))
}
