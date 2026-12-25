package authorize

import (
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// askAccount sends the person to the account page, whose field starts with hint,
// what the client said about them. The stored request keeps no login_hint, so it
// is saved alongside.
func (s *Service) askAccount(r *web.Request, requestKey, hint string) *web.Response {
	ctx := r.Context()
	if err := s.flows.saveHint(
		ctx, requestKey, signin.Browser(r), signInHint{Display: hint},
	); err != nil {
		s.metrics.authorizeErr(ctx, err, "save_hint")
		return web.Abortf(http.StatusInternalServerError, "failed to save hint: %w", err)
	}
	return webui.SeeOther(pagePath(accountPath, requestKey))
}

// accountPage asks which account the request is for, whichever kind of app
// asks.
func (s *Service) accountPage(r *web.Request) *web.Response {
	requestKey, requester, stop := s.pageRequestOf(r)
	if stop != nil {
		return stop
	}
	target := ""
	if requester.Door == oauthserver.MCP {
		// Consent shows the host of any other client's ID.
		target = redirectTarget(requester)
	}
	return inertia.Render("authorize/account", inertia.Props{
		"request":        requestKey,
		"clientName":     requester.Client().Name,
		"loginHint":      s.flows.hint(r.Context(), requestKey, signin.Browser(r)).Display,
		"redirectTarget": target,
	})
}

// account takes the account page's form, and goes on as authorize does for a
// request that names its account. The form can also be sent once someone has
// signed in for the request: consentProof then refuses the request until the
// new account signs in too.
func (s *Service) account(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	requester, stop := s.pageRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	page := pagePath(accountPath, requestKey)
	did, message := s.signin.ReadHandle(ctx, form.Handle)
	if message != "" {
		return webui.FormError(page, "handle", message)
	}
	if err := s.server.SetRequestSubject(ctx, requestKey, did); err != nil {
		return web.Abortf(
			http.StatusInternalServerError, "failed to update request subject: %w", err,
		)
	}
	res, err := s.continueAs(r, requestKey, requester, did)
	if err != nil {
		return signInNotStarted(ctx, page, "handle", err)
	}
	return res
}

// continueAs sends the browser on for a request whose account, did, is known: to
// sign in, or for a group to the page that asks which member does. On an error
// no one was sent anywhere.
func (s *Service) continueAs(
	r *web.Request, requestKey string, requester *oauthserver.Request, did syntax.DID,
) (*web.Response, error) {
	ctx := r.Context()
	isGroup, err := s.isGroupAccount(ctx, did)
	if err != nil {
		s.metrics.authorizeErr(ctx, err, "check_group_account")
		return nil, fmt.Errorf("check group account: %w", err)
	}
	if isGroup {
		// Saved also when it is empty, to replace the account page's: that one is
		// about the account, not the member.
		hint := s.signInHintFor(r.Request, requester, did)
		if err := s.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
			s.metrics.authorizeErr(ctx, err, "save_hint")
			return nil, fmt.Errorf("save hint: %w", err)
		}
		return webui.SeeOther(pagePath(memberPath, requestKey)), nil
	}
	res, err := s.startSignIn(r, requestKey, signInStep{Subject: did})
	if err != nil {
		s.metrics.authorizeErr(ctx, err, "begin_login")
		return nil, err
	}
	s.metrics.authorizeSuccess(ctx)
	return res, nil
}
