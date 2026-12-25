package authorize

import (
	"net/http"
	"slices"

	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/connections"
)

// msgBadForm is shown for a form of secrets that can't be read.
const msgBadForm = "We couldn't read that form."

// connectForm is the consent page's form that connects a missing credential.
type connectForm struct {
	Request string `json:"request"`
	// Account and Member are who the page was shown for.
	Account  string `json:"account"`
	Member   string `json:"member"`
	Provider string `json:"provider"`
	// Values are the provider's form fields. They are secrets: they are never
	// sent back to the browser.
	Values map[string]string `json:"values"`
}

// connectCredential connects a provider the consent page offers to connect, and
// returns there.
func (s *Service) connectCredential(r *web.Request) *web.Response {
	form, err := r.Bind[connectForm]()
	if err != nil {
		// Not web.Fail: its errors are named after the form's fields, which the
		// consent page doesn't show.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	ctx := r.Context()
	i, req, stop := s.submitted(r, form.Request, form.Account, form.Member)
	if stop != nil {
		return stop
	}
	grantable, stop := s.grantableScopes(ctx, i.Account, i.Actor, req.GetRequestedScopes())
	if stop != nil {
		return stop
	}
	entries, err := s.connections.Entries(ctx, i.Account, i.Actor, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	if !slices.ContainsFunc(entries, func(e connections.Entry) bool {
		return e.Provider == form.Provider && e.Connect != nil
	}) {
		return web.Abortf(http.StatusForbidden, connections.MsgCannotConnect)
	}
	return s.connections.Connect(r, connections.Target{
		Org: i.Account, Member: i.Actor, Return: pagePath(consentPath, i.ID),
	}, form.Provider, form.Values)
}
