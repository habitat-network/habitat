package authorize

import (
	"net/http"

	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/utils"
)

// mcpAuthorize validates the client's authorization request and binds it to this
// browser, as authorize does. It then always asks for the account.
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
	return s.askAccount(r, requestKey, req.GetRequestForm().Get("login_hint"))
}
