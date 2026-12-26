package oauthserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// resumePath is where people come back to an authorization request after
// signing in for it.
const resumePath = "/ui/authorize"

// signInStep is what an authorization request does once the person it sent to
// sign in is back.
type signInStep struct {
	Attempt signin.AttemptID `json:"i"`
	// Subject is who the request was for when they were sent. A request that is
	// for someone else by now needs another sign-in.
	Subject syntax.DID `json:"s"`
	// Authorizer is the member who signs in for a group, or creates one.
	Authorizer syntax.DID `json:"a,omitempty"`
	// Create is the group a prompt=create request creates.
	Create *pendingGroup `json:"c,omitempty"`
}

// person is who signs in: a group's authorizer, else the subject.
func (s signInStep) person() syntax.DID { return cmp.Or(s.Authorizer, s.Subject) }

// startSignIn sends the person step names to sign in for the request, and saves
// step for when they come back (see resume). It replaces the step of an earlier
// sign-in for the request, so only the latest one counts. On an error no one
// was sent, so the caller can ask again.
func (o *OAuthServer) startSignIn(
	r *web.Request, requestKey string, step signInStep,
) (*web.Response, error) {
	attempt, res, err := o.signin.Start(r, step.person(), pagePath(resumePath, requestKey))
	if err != nil {
		return nil, err
	}
	step.Attempt = attempt
	if err := o.flows.saveStep(r.Context(), requestKey, signin.Browser(r), step); err != nil {
		return nil, fmt.Errorf("save sign-in step: %w", err)
	}
	return res, nil
}

// signInNotStarted shows the form at page again, with why startSignIn failed
// beside field.
func signInNotStarted(ctx context.Context, page, field string, err error) *web.Response {
	if !errors.Is(err, signin.ErrOrganization) {
		// Logged since it may be the store's rather than about the handle.
		slog.WarnContext(ctx, "start sign-in", "error", err)
	}
	return webui.FormError(page, field, signin.StartMessage(err))
}

// resume continues an authorization request once the person it sent to sign in
// is back, creating the group first if it asked for one. People can load this
// page again, so a request that is already past it goes on to consent.
func (o *OAuthServer) resume(r *web.Request) *web.Response {
	ctx := r.Context()
	requestKey, requester, stop := o.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	toConsent := webui.SeeOther(pagePath(consentPath, requestKey))
	step, ok := o.flows.step(ctx, requestKey, signin.Browser(r))
	if !ok {
		// Consent refuses the request if no one signed in for it.
		return toConsent
	}
	if !o.signin.Completed(r, step.Attempt, step.person()) ||
		subjectOf(requester) != step.Subject {
		return web.Abortf(http.StatusBadRequest, msgLoginMismatch)
	}
	if step.Create == nil {
		isGroupAccount, err := o.isGroupAccount(ctx, step.Subject)
		if err != nil {
			o.metrics.callbackErr(ctx, err, "check_group_account")
			return web.Abortf(
				http.StatusInternalServerError, "failed to check group account: %w", err,
			)
		}
		if isGroupAccount != (step.Authorizer != "") {
			return web.Abortf(
				http.StatusBadRequest, "login type no longer matches the authorization request",
			)
		}
		if isGroupAccount {
			if stop := o.requireGroupAuthorizer(ctx, step.Subject, step.Authorizer); stop != nil {
				return stop
			}
		}
	}
	// Finished even if the browser gives up on this load, as it does when
	// someone reloads the page: no other load gets the step, so the request
	// would be stuck, or a group created that no request points at.
	ctx = context.WithoutCancel(ctx)
	// Taken only now, so that a load that failed above can be tried again. Of
	// two loads at once, one gets it, so a group is created once.
	taken, ok := o.flows.takeStep(ctx, requestKey, signin.Browser(r))
	if !ok {
		return toConsent
	}
	if taken.Attempt != step.Attempt {
		// A newer sign-in replaced the one checked above. It is still to be
		// resumed.
		if err := o.flows.putBackStep(ctx, requestKey, signin.Browser(r), taken); err != nil {
			slog.WarnContext(ctx, "put back sign-in step", "error", err)
		}
		return web.Abortf(http.StatusBadRequest, msgLoginMismatch)
	}
	if step.Create != nil {
		if requester, stop = o.completeGroupCreate(ctx, requestKey, step); stop != nil {
			return stop
		}
	}
	return o.continueToConsent(ctx, signin.Browser(r), requestKey, requester, step.Authorizer)
}

// continueToConsent sends the user on to approve or deny requester, the request
// they signed in for: as themselves, or as authorizer for a group. It does so
// also when the request asks for no scopes: anyone can register a client under
// any name, and send someone a link that signs them in to it, so they must see
// who is asking before it gets a code.
func (o *OAuthServer) continueToConsent(
	ctx context.Context, browser signin.BrowserID,
	requestKey string, requester fosite.AuthorizeRequester, authorizer syntax.DID,
) *web.Response {
	// Consent must use this request and the account just authenticated, not an
	// account provided in the consent URL or a later parallel sign-in.
	if err := o.flows.saveProof(ctx, browser, loginProof{
		RequestKey: requestKey,
		// For a group just created, the group rather than its creator.
		Subject:    subjectOf(requester),
		Authorizer: authorizer,
	}); err != nil {
		o.metrics.callbackErr(ctx, err, "save_proof")
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	return webui.SeeOther(pagePath(consentPath, requestKey))
}
