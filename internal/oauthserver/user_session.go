package oauthserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/sessions"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/usersession"
)

// sessionFor returns the DID of r's user session when it may stand in for a
// provider login on requester: there is a session, the request does not ask
// for the account prompt or name another account, and stillSignedIn reports
// true for the DID. A session whose account is no longer signed in is ended.
// ok is false in every other case, including when reading the session or
// checking its account fails: those are logged, the session is kept, and the
// request takes the provider login as it would without one. A request for
// another account never checks or ends the session.
func (o *OAuthServer) sessionFor(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (did syntax.DID, ok bool) {
	if asksForAccount(requester) {
		return "", false
	}
	session, ok := o.readUserSession(ctx, w, r)
	if !ok {
		return "", false
	}
	// A request for another account leaves the session's account alone.
	subject := requester.GetSession().GetSubject()
	if subject != "" && subject != session.DID.String() {
		return "", false
	}
	signedIn, checked := checkSignedIn(ctx, session.DID, stillSignedIn)
	if !checked {
		return "", false
	}
	if !signedIn {
		// The provider let go of the account's credentials: the session can't
		// vouch for it anymore.
		if err := o.userSessions.End(ctx, w, r); err != nil {
			slog.WarnContext(ctx, "failed to end user session", "did", session.DID, "err", err)
		}
		return "", false
	}
	return session.DID, true
}

// sessionAs reports whether r's user session may stand in for a provider
// login as account on requester: there is a session for account, the request
// does not ask for the account prompt, and stillSignedIn reports true for
// account. It never ends the session: stillSignedIn may ask a provider other
// than the one the session came from, so false only means the session can't
// stand in here. Failures reading the session or checking its account are
// logged, and sessionAs reports false so the request takes the provider login
// as it would without one.
func (o *OAuthServer) sessionAs(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	account syntax.DID,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) bool {
	if asksForAccount(requester) || account == "" {
		return false
	}
	session, ok := o.readUserSession(ctx, w, r)
	if !ok || session.DID != account {
		return false
	}
	signedIn, checked := checkSignedIn(ctx, account, stillSignedIn)
	return checked && signedIn
}

// readUserSession returns r's user session, if it has one. A failure to read
// it is logged and treated as no session.
func (o *OAuthServer) readUserSession(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
) (usersession.Session, bool) {
	session, ok, err := o.userSessions.Read(ctx, w, r)
	if err != nil {
		slog.WarnContext(ctx, "failed to read user session", "err", err)
		return usersession.Session{}, false
	}
	return session, ok
}

// checkSignedIn reports what stillSignedIn says of did. checked is false
// when the check failed; the failure is logged.
func checkSignedIn(
	ctx context.Context,
	did syntax.DID,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (signedIn, checked bool) {
	signedIn, err := stillSignedIn(ctx, did)
	if err != nil {
		slog.WarnContext(ctx, "failed to check session sign-in", "did", did, "err", err)
		return false, false
	}
	return signedIn, true
}

// continueWithSession continues the authorization request requestKey names as
// did, the account of the browser's user session, without a provider login.
// The request is read back from storage, since its subject may have just been
// set to did.
func (o *OAuthServer) continueWithSession(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	cookie *sessions.Session,
	requestKey string,
	did syntax.DID,
) {
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil {
		o.metrics.authorizeErr(ctx, err, "get_request")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get request: %w", err))
		return
	}
	if requester.GetSession().GetSubject() != did.String() {
		httpx.WriteInvalidRequest(
			ctx,
			w,
			"session no longer matches the authorization request",
			nil,
		)
		return
	}
	o.continueToConsent(ctx, w, r, cookie, requestKey, requester, loginProof{
		RequestKey: requestKey,
		Subject:    did,
	})
	o.metrics.authorizeSuccess(ctx)
}
