package authorize

import (
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/webui"
)

// accountPage asks which account the request is for, whichever kind of app
// asks.
func (s *Service) accountPage(r *web.Request) *web.Response {
	i, stop := s.accountInteraction(r, r.URL.Query().Get("request"))
	if stop != nil {
		return stop
	}
	req, stop := s.replay(r.Context(), i)
	if stop != nil {
		return stop
	}
	return inertia.Render("authorize/account", inertia.Props{
		"request":    i.ID,
		"clientName": req.Client().Name,
		"loginHint":  i.Hint,
		// For every app, since anyone can choose the name above.
		"redirectTarget": redirectTarget(req),
	})
}

// account takes the account page's form. It can also be sent once someone has
// signed in for the request, which then waits for the new account to.
func (s *Service) account(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	i, stop := s.accountInteraction(r, form.Request)
	if stop != nil {
		return stop
	}
	did, message := s.signin.ReadHandle(ctx, form.Handle)
	if message != "" {
		return webui.FormError(pagePath(accountPath, i.ID), "handle", message)
	}
	i.setAccount(did)
	if stop := s.save(ctx, i, func(err error) {
		s.metrics.authorizeErr(ctx, err, "save_hint")
	}); stop != nil {
		return stop
	}
	return s.next(r, i)
}

// accountInteraction is interaction for the account page and its form. The
// account of a request to create a group is the new group, so it has neither.
func (s *Service) accountInteraction(r *web.Request, id string) (interaction, *web.Response) {
	i, stop := s.interaction(r, id)
	if stop != nil {
		return interaction{}, stop
	}
	if s.asksToCreate(i) {
		return interaction{}, expired()
	}
	return i, nil
}
