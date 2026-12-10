package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/sessions"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/usersession"
)

// sessionFor returns the DID of r's user session when it may stand in for a
// provider login on requester: there is a session, the request does not ask
// for the account prompt or name another account, and the session's account
// is still signed in (see accountSignedIn, with stillSignedIn). A session
// whose account is no longer signed in is ended. ok is false in every other
// case, including when reading the session or checking its account fails:
// those are logged, the session is kept, and the request takes the provider
// login as it would without one. A request for another account never checks
// or ends the session.
func (o *OAuthServer) sessionFor(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (did syntax.DID, ok bool) {
	subject := syntax.DID(requester.GetSession().GetSubject())
	return o.usableSession(ctx, w, r, requester, subject, stillSignedIn, true)
}

// sessionAs reports whether r's user session may stand in for a provider
// login as account on requester: there is a session for account, the request
// does not ask for the account prompt, and account is still signed in (see
// accountSignedIn, with stillSignedIn). It never ends the session:
// stillSignedIn may ask a provider other than the one the session came from,
// so false only means the session can't stand in here. Failures reading the
// session or checking its account are logged, and sessionAs reports false so
// the request takes the provider login as it would without one.
func (o *OAuthServer) sessionAs(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	account syntax.DID,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) bool {
	if account == "" {
		return false
	}
	_, ok := o.usableSession(ctx, w, r, requester, account, stillSignedIn, false)
	return ok
}

// usableSession is sessionFor and sessionAs: it returns the DID of r's user
// session when the request does not ask for the account prompt, the session
// is for account (or account is empty), and the session's account is still
// signed in. When the account is found signed out, the session is ended if
// endIfSignedOut is set.
func (o *OAuthServer) usableSession(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	account syntax.DID,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
	endIfSignedOut bool,
) (syntax.DID, bool) {
	if asksForAccount(requester) {
		return "", false
	}
	session, ok := o.readUserSession(ctx, w, r)
	if !ok {
		return "", false
	}
	// A request for another account leaves the session's account alone.
	if account != "" && account != session.DID {
		return "", false
	}
	signedIn, checked := o.accountSignedIn(ctx, session.DID, stillSignedIn)
	if !checked {
		return "", false
	}
	if !signedIn {
		if endIfSignedOut {
			// The account is gone, or its provider let go of its
			// credentials: the session can't vouch for it anymore.
			if err := o.userSessions.End(ctx, w, r); err != nil {
				slog.WarnContext(ctx, "failed to end user session", "did", session.DID, "err", err)
			}
		}
		return "", false
	}
	return session.DID, true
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

// accountSignedIn reports whether did still resolves and stillSignedIn says
// it is signed in. A DID the directory reports as not found is signed out.
// checked is false when the lookup or the check failed for another reason;
// the failure is logged.
func (o *OAuthServer) accountSignedIn(
	ctx context.Context,
	did syntax.DID,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (signedIn, checked bool) {
	_, err := o.directory.LookupDID(ctx, did)
	switch {
	case errors.Is(err, identity.ErrDIDNotFound):
		return false, true
	case err != nil:
		slog.WarnContext(ctx, "failed to resolve session account", "did", did, "err", err)
		return false, false
	}
	signedIn, err = stillSignedIn(ctx, did)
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
	}, signedInWithSession)
	o.metrics.authorizeSuccess(ctx)
}
