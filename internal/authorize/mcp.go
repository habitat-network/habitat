package authorize

import (
	"net/http"

	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
)

const (
	// mcpPagePath is the pear-pages page an MCP client's user is redirected to
	// for the handle prompt; it POSTs the handle to mcpSubmitPath.
	mcpPagePath   = "/ui/login/mcp"
	mcpSubmitPath = "/mcp/oauth/authorize/submit"
)

// mcpAuthorize validates the client's authorization request and redirects the
// browser to the pear-pages handle prompt (mcpPagePath), binding the pending
// request to this browser as authorize does so resume can pick it up once the
// user signs in. That page POSTs the entered handle back to mcpAuthorizeSubmit.
func (s *Service) mcpAuthorize(r *web.Request) *web.Response {
	ctx := r.Context()
	req, err := s.server.OpenRequest(ctx, oauthserver.MCP, r.URL.Query())
	if err != nil {
		return s.refuseUnopened(ctx, req, err)
	}
	requestKey := utils.RandomNonce(24)
	if err := s.server.SaveRequest(ctx, requestKey, req); err != nil {
		return web.Abortf(http.StatusInternalServerError, "save request: %w", err)
	}
	if err := s.flows.bind(ctx, requestKey, signin.Browser(r)); err != nil {
		return web.Abortf(http.StatusInternalServerError, "bind request: %w", err)
	}
	// The stored request keeps no login_hint, so the page's prefill is saved
	// alongside it.
	hint := signInHint{Display: req.GetRequestForm().Get("login_hint")}
	if err := s.flows.saveHint(ctx, requestKey, signin.Browser(r), hint); err != nil {
		return web.Abortf(http.StatusInternalServerError, "save hint: %w", err)
	}
	return webui.SeeOther(pagePath(mcpPagePath, requestKey))
}

// mcpAuthorizeSubmit resolves the handle submitted from mcpPagePath to a DID and
// sends that person to sign in for the request the form names, as authorize
// does, so an MCP client signs a user in exactly the way the org they belong to
// requires (PDS, Google, or password).
func (s *Service) mcpAuthorizeSubmit(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	if _, stop := s.pageRequest(r, requestKey); stop != nil {
		return stop
	}
	page := pagePath(mcpPagePath, requestKey)
	did, message := s.signin.ReadHandle(ctx, form.Handle)
	if message != "" {
		return webui.FormError(page, "handle", message)
	}
	if err := s.server.SetRequestSubject(ctx, requestKey, did); err != nil {
		return web.Abortf(
			http.StatusInternalServerError,
			"failed to update request subject: %w",
			err,
		)
	}

	res, err := s.startSignIn(r, requestKey, signInStep{Subject: did})
	if err != nil {
		return signInNotStarted(ctx, page, "handle", err)
	}
	return res
}
