package connections

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// finishPath is where a connection the connection page started at a provider
// ends. Apps don't link to it.
const finishPath = "/ui/connections/finish"

// completeTimeout bounds completing a connection for a browser that may be gone.
const completeTimeout = time.Minute

// msgStillConnecting is what the finish step says while the callback is still
// at the provider, which a reload of it can find.
const msgStillConnecting = "We're still connecting this account. Reload this page in a moment, or start again from the app if this keeps showing."

// reportCallback completes flow, or doesn't, and sends the browser to flow's
// page to say which.
func (s *Service) reportCallback(
	r *web.Request, state string, flow credentialFlow,
) *web.Response {
	// The provider answers a callback once, and only this visit keeps what came
	// of it. So it carries on if the browser reloads or leaves.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), completeTimeout)
	defer cancel()
	conn, code := s.completeReported(ctx, r, state, flow)
	if err := s.setOutcome(ctx, signin.Browser(r), state, outcome{
		Org: flow.Org, Code: code, Connection: conn.ID, Provider: conn.Provider,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect outcome: %w", err)
	}
	return webui.SeeOther(flow.returnPath(state))
}

// completeReported completes the connection that the provider's redirect r is
// for, as the person who started flow. A non-empty code says why there is none.
func (s *Service) completeReported(
	ctx context.Context, r *web.Request, state string, flow credentialFlow,
) (credentials.Connection, returnCode) {
	err := s.mayComplete(ctx, r, flow)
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
	browser, state := signin.Browser(r), q.Get("state")
	end, ok := s.ended(ctx, browser, state)
	if !ok {
		if s.completing(ctx, browser, state) {
			return web.Abortf(http.StatusConflict, msgStillConnecting)
		}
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
