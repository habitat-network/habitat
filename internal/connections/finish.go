package connections

import (
	"errors"
	"log/slog"
	"net/http"

	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// finishPath is where a connection the connection page started at a provider
// ends. Apps don't link to it.
const finishPath = "/ui/connections/finish"

// reportCallback completes flow, or doesn't, and sends the browser to flow's
// page to say which.
func (s *Service) reportCallback(
	r *web.Request, state string, flow credentialFlow,
) *web.Response {
	conn, code := s.completeReported(r, state, flow)
	if err := s.setOutcome(r.Context(), signin.Browser(r), state, outcome{
		Org: flow.Org, Code: code, Connection: conn.ID, Provider: conn.Provider,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect outcome: %w", err)
	}
	return webui.SeeOther(flow.returnPath(state))
}

// completeReported completes the connection that the provider's redirect r is
// for, as the person who started flow. A non-empty code says why there is none.
func (s *Service) completeReported(
	r *web.Request, state string, flow credentialFlow,
) (credentials.Connection, returnCode) {
	ctx := r.Context()
	err := s.mayComplete(r, flow)
	switch {
	case errors.Is(err, errSignedOut):
		return credentials.Connection{}, returnExpired
	case errors.Is(err, errMayNotConnect):
		return credentials.Connection{}, returnDenied
	case err != nil:
		slog.WarnContext(ctx, "recheck permission for connect callback",
			"org", flow.Org, "error", err)
		return credentials.Connection{}, returnFailed
	}
	query := r.URL.Query()
	if query.Has("error") {
		// The provider's own words go nowhere: only the code does.
		if query.Get("error") == "access_denied" {
			return credentials.Connection{}, returnDenied
		}
		return credentials.Connection{}, returnFailed
	}
	conn, err := s.store.CompleteConnection(ctx, flow.Member, state, query)
	if err != nil {
		// The error may quote the callback, whose code is a secret.
		slog.WarnContext(ctx, "complete connection from connection page",
			"error", redact(err.Error(), callbackSecrets(query)))
		return credentials.Connection{}, returnFailed
	}
	return conn, ""
}

// finishStep ends a visit to the connection page that went to a provider: at
// the app its URL names, if that may be returned to, else on pear. It changes
// nothing, so it can be loaded again. It asks for nobody signed in, since a
// visit may have ended because they no longer are.
func (s *Service) finishStep(r *web.Request) *web.Response {
	ctx := r.Context()
	q := r.URL.Query()
	end, ok := s.ended(ctx, signin.Browser(r), q.Get("state"))
	if !ok {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	return s.finish(
		s.validReturn(ctx, end.Org, q.Get("client_id"), q.Get("return_to")),
		credentials.Connection{ID: end.Connection, Provider: end.Provider}, end.Code,
	)
}

// finish ends a connection-page visit: at returnTo if set, else on pear.
func (s *Service) finish(
	returnTo string, conn credentials.Connection, code returnCode,
) *web.Response {
	if returnTo != "" {
		// The app is another origin, which Inertia's XHR must not follow.
		return inertia.Location(finishURL(returnTo, conn.ID, conn.Provider, code))
	}
	switch code {
	case "":
		return donePage("Done", msgConnected)
	case returnCancelled:
		return donePage("Cancelled", msgCancelled)
	case returnDenied:
		return web.Abortf(http.StatusBadRequest, msgConnectDenied)
	case returnExpired:
		return web.Abortf(http.StatusBadRequest, msgSignInExpired)
	case returnFailed:
	}
	return web.Abortf(http.StatusBadRequest, msgCredentialConnect)
}

// donePage says how a visit with no app to return to ended.
func donePage(heading, message string) *web.Response {
	return inertia.Render("connections/done", inertia.Props{
		"heading": heading, "message": message,
	})
}
