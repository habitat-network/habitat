package authorize

import (
	"context"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/webui"
)

// memberPage asks which member signs in for the group the request is for.
func (s *Service) memberPage(r *web.Request) *web.Response {
	ctx := r.Context()
	i, stop := s.groupInteraction(r, r.URL.Query().Get("request"))
	if stop != nil {
		return stop
	}
	req, stop := s.replay(ctx, i)
	if stop != nil {
		return stop
	}
	profile, err := s.groups.About(ctx, i.Account)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to get profile: %w", err)
	}
	c := req.Client()
	member := i.signer()
	return inertia.Render("authorize/member", inertia.Props{
		"request":     i.ID,
		"orgProfile":  profile,
		"clientName":  c.Name,
		"clientUri":   c.URI,
		"logoUri":     c.LogoURI,
		"member":      member.Display,
		"memberFixed": member.Fixed,
		// For every app, as on the account page.
		"redirectTarget": redirectTarget(req),
	})
}

// member takes the member page's form.
func (s *Service) member(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[handleForm]()
	if err != nil {
		return web.Fail(err)
	}
	i, stop := s.groupInteraction(r, form.Request)
	if stop != nil {
		return stop
	}
	// The page leaves the field optional in the browser so an empty submit lands
	// here and gets a message beside the field.
	member, message := s.readPerson(ctx, i.signer(), form.Handle)
	if message != "" {
		return webui.FormError(pagePath(memberPath, i.ID), "handle", message)
	}
	// Checked before it is kept, or a wrong answer would be the one every page
	// goes on with.
	if stop := s.requireGroupAuthorizer(ctx, i.Account, member); stop != nil {
		return stop
	}
	i.setActor(member)
	if stop := s.save(ctx, i, nil); stop != nil {
		return stop
	}
	return s.next(r, i)
}

// groupInteraction is interaction for the member page and its form. A request
// that isn't for a group goes on without them.
func (s *Service) groupInteraction(r *web.Request, id string) (interaction, *web.Response) {
	i, stop := s.interaction(r, id)
	if stop != nil {
		return interaction{}, stop
	}
	group, stop := s.isForGroup(r.Context(), i)
	if stop != nil {
		return interaction{}, stop
	}
	if !group {
		return interaction{}, s.next(r, i)
	}
	return i, nil
}

// readPerson returns who signs in: the one the client named, whatever the form
// says, if they are fixed, else who was typed. message is what to show beside
// the field if that is no one.
func (s *Service) readPerson(
	ctx context.Context, by named, typed string,
) (did syntax.DID, message string) {
	if by.Fixed {
		return by.DID, ""
	}
	return s.signin.ReadHandle(ctx, typed)
}

// requireGroupAuthorizer returns nil if actor may sign in for group, and the
// response to send if not.
func (s *Service) requireGroupAuthorizer(
	ctx context.Context, group, actor syntax.DID,
) *web.Response {
	member, err := s.groups.IsMember(ctx, group, actor)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check membership: %w", err)
	}
	if !member {
		return web.Abortf(http.StatusUnauthorized, "not a member of this group")
	}
	return nil
}
