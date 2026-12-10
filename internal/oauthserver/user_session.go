package oauthserver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/sessions"
	"github.com/ory/fosite"

	"github.com/habitat-network/habitat/internal/httpx"
)

// sessionFor returns the DID of r's user session when it may stand in for a
// provider login on requester: there is a session, the request does not ask
// for the account prompt, and stillSignedIn reports true for the DID. A
// session whose account is no longer signed in is ended. ok is false in
// every other case.
func (o *OAuthServer) sessionFor(
	ctx context.Context, w http.ResponseWriter, r *http.Request,
	requester fosite.AuthorizeRequester,
	stillSignedIn func(context.Context, syntax.DID) (bool, error),
) (did syntax.DID, ok bool, err error) {
	if asksForAccount(requester) {
		return "", false, nil
	}
	session, ok, err := o.userSessions.Read(ctx, w, r)
	if err != nil {
		return "", false, fmt.Errorf("read user session: %w", err)
	}
	if !ok {
		return "", false, nil
	}
	signedIn, err := stillSignedIn(ctx, session.DID)
	if err != nil {
		return "", false, fmt.Errorf("check sign-in of %s: %w", session.DID, err)
	}
	if !signedIn {
		// The provider let go of the account's credentials: the session can't
		// vouch for it anymore.
		if err := o.userSessions.End(ctx, w, r); err != nil {
			return "", false, fmt.Errorf("end user session: %w", err)
		}
		return "", false, nil
	}
	return session.DID, true, nil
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
		httpx.WriteInvalidRequest(ctx, w, "session no longer matches the authorization request", nil)
		return
	}
	o.continueToConsent(ctx, w, r, cookie, requestKey, requester, loginProof{
		RequestKey: requestKey,
		Subject:    did,
	})
	o.metrics.authorizeSuccess(ctx)
}
