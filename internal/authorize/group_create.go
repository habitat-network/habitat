package authorize

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/oauthserver"
	"github.com/habitat-network/habitat/internal/webui"
)

// GroupCreator creates Atmosphere Groups, for prompt=create.
type GroupCreator interface {
	// GroupHandleAvailable reports whether CreateGroup could still take
	// handle, without reserving it.
	GroupHandleAvailable(ctx context.Context, handle string) (bool, error)
	CreateGroup(ctx context.Context, in atgrp.CreateGroupInput) (syntax.DID, error)
}

var _ GroupCreator = (*atgrp.Provisioner)(nil)

// The create-group page shows these field errors as they are.
const (
	errHandleTaken   = "That handle is taken. Try another one."
	errHandleInvalid = "Use up to 32 letters and digits only."
)

// asksToCreate reports whether the client asked to create a group, with OIDC's
// prompt parameter: the account the session is for doesn't exist yet. At the MCP
// endpoint the parameter means nothing.
func (s *Service) asksToCreate(i interaction) bool {
	return s.groupCreator != nil && i.Door != oauthserver.MCP &&
		slices.Contains(strings.Fields(i.Form.Get("prompt")), "create")
}

// createGroupPage asks for the group a prompt=create request creates, and
// who creates it.
func (s *Service) createGroupPage(r *web.Request) *web.Response {
	i, stop := s.newGroupInteraction(r, r.URL.Query().Get("request"))
	if stop != nil {
		return stop
	}
	req, stop := s.replay(r.Context(), i)
	if stop != nil {
		return stop
	}
	c := req.Client()
	creator := i.signer()
	return inertia.Render("authorize/create-group", inertia.Props{
		"request":      i.ID,
		"clientName":   c.Name,
		"clientUri":    c.URI,
		"logoUri":      c.LogoURI,
		"creator":      creator.Display,
		"creatorFixed": creator.Fixed,
		// For every app, as on the account page.
		"redirectTarget": redirectTarget(req),
	})
}

// createGroup takes the create-group page's form: the creator's handle and the
// new group's handle and name. The creator then signs in, and makeGroup creates
// the group with them as its admin. The client gets a session for the group,
// made through the creator.
func (s *Service) createGroup(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[groupForm]()
	if err != nil {
		return web.Fail(err)
	}
	i, stop := s.newGroupInteraction(r, form.Request)
	if stop != nil {
		return stop
	}
	group := newGroup{
		Handle:      strings.ToLower(strings.TrimSpace(form.Handle)),
		DisplayName: strings.TrimSpace(form.DisplayName),
		Description: strings.TrimSpace(form.Description),
	}
	page := pagePath(createGroupPath, i.ID)
	if !validGroupHandle(group.Handle) {
		return webui.FormError(page, "handle", errHandleInvalid)
	}
	if group.DisplayName == "" {
		return webui.FormError(page, "displayName", "The group needs a name.")
	}
	// Check the handle now so a taken one is caught before the creator goes
	// off to sign in. Nothing is held: the group is only made once they have
	// signed in, and a handle taken in between sends them back here too.
	available, err := s.groupCreator.GroupHandleAvailable(ctx, group.Handle)
	switch {
	case errors.Is(err, identity.ErrInvalidHandle):
		return webui.FormError(page, "handle", errHandleInvalid)
	case err != nil:
		return web.Abortf(http.StatusInternalServerError, "failed to check handle: %w", err)
	case !available:
		return webui.FormError(page, "handle", errHandleTaken)
	}
	creator, message := s.readPerson(ctx, i.signer(), form.Creator)
	if message != "" {
		return webui.FormError(page, "creator", message)
	}
	i.NewGroup = &group
	i.setActor(creator)
	if stop := s.save(ctx, i, nil); stop != nil {
		return stop
	}
	return s.next(r, i)
}

// newGroupInteraction is interaction for the create-group page and its form. A
// request whose group was made goes on with that one.
func (s *Service) newGroupInteraction(r *web.Request, id string) (interaction, *web.Response) {
	i, stop := s.interaction(r, id)
	switch {
	case stop != nil:
		return interaction{}, stop
	case !s.asksToCreate(i):
		return interaction{}, expired()
	case i.Account != "":
		return interaction{}, s.next(r, i)
	}
	return i, nil
}

// validGroupHandle is the group handle CreateGroup takes: one lowercase
// label, which hive puts under its domain. It has no hyphen, which is what
// joins a member's name to its group's in the member's handle.
func validGroupHandle(handle string) bool {
	if handle == "" || strings.ContainsAny(handle, ".-") {
		return false
	}
	_, err := syntax.ParseHandle(handle + ".example")
	return err == nil
}

// groupWait is how long a page waits for another load of it to create the group.
const groupWait = 10 * time.Second

// makeGroup creates the group i asks for, once its creator has signed in, with
// them as its admin. People can load the page that leads here more than once,
// so one load creates the group and the others wait for it.
func (s *Service) makeGroup(r *web.Request, i interaction) *web.Response {
	// Finished even if the browser gives up on this load, or there would be a
	// group that no request points at.
	ctx := context.WithoutCancel(r.Context())
	claim, err := s.interactions.creations.take(ctx, i.ID)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return s.awaitGroup(r, i)
	}
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "claim group: %w", err)
	}
	// The claim is only given up if there is no group.
	made, err := s.interactions.group(ctx, i.ID)
	if err == nil {
		return s.useGroup(r, i, made)
	}
	if !errors.Is(err, keyval.ErrNotFound) {
		claim.release(ctx)
		return web.Abortf(http.StatusInternalServerError, "read created group: %w", err)
	}
	creating, cancel := claim.limit(ctx)
	defer cancel()
	group, err := s.groupCreator.CreateGroup(creating, atgrp.CreateGroupInput{
		Handle:  i.NewGroup.Handle,
		Creator: i.Actor,
		About: atgrp_api.OrgAtgrpAbout{
			DisplayName: i.NewGroup.DisplayName,
			Description: i.NewGroup.Description,
		},
	})
	if err != nil {
		defer claim.release(ctx)
		return s.groupNotMade(ctx, i, err)
	}
	made = madeGroup{Group: group, Creator: i.Actor}
	if err := s.interactions.saveGroup(ctx, i.ID, made); err != nil {
		// The interaction still gets the group. This only guards against another
		// tab undoing that.
		slog.WarnContext(ctx, "save group made for an interaction", "error", err)
	}
	return s.useGroup(r, i, made)
}

// awaitGroup goes on with the group another load of the page creates, or
// decides again if none comes of it.
func (s *Service) awaitGroup(r *web.Request, i interaction) *web.Response {
	ctx := r.Context()
	var made madeGroup
	poll(ctx, groupWait, func() bool {
		// The claim is read first, so that once it is gone, so is any chance of
		// a group this doesn't find.
		taken := s.interactions.creations.taken(ctx, i.ID)
		var err error
		made, err = s.interactions.group(ctx, i.ID)
		if err != nil && !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "read created group", "error", err)
			return false
		}
		return err == nil || !taken
	})
	if made.Group == "" {
		return webui.SeeOther(pagePath(resumePath, i.ID))
	}
	return s.useGroup(r, i, made)
}

// useGroup makes i a request for the group made for it.
func (s *Service) useGroup(r *web.Request, i interaction, made madeGroup) *web.Response {
	ctx := context.WithoutCancel(r.Context())
	i.Account, i.NewGroup = made.Group, nil
	// Another tab may have named another creator since.
	i.setActor(made.Creator)
	if stop := s.save(ctx, i, func(err error) {
		s.metrics.callbackErr(ctx, err, "save_proof")
	}); stop != nil {
		return stop
	}
	return s.next(r, i)
}

// groupNotMade says why the group i asks for couldn't be created: on the
// create-group page if another one could be.
func (s *Service) groupNotMade(ctx context.Context, i interaction, err error) *web.Response {
	var field, message string
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		field, message = "handle", errHandleTaken
	case errors.Is(err, identity.ErrInvalidHandle):
		field, message = "handle", errHandleInvalid
	case errors.Is(err, atgrp.ErrInvalidRecord):
		// Not about one field, so under "form", which the page shows for
		// the form as a whole.
		field, message = "form", "pear couldn't create the group: "+err.Error()
	default:
		// Loading the page again tries again.
		return web.Abortf(http.StatusInternalServerError, "create group: %w", err)
	}
	i.NewGroup = nil
	if stop := s.save(ctx, i, nil); stop != nil {
		return stop
	}
	return webui.FormError(pagePath(createGroupPath, i.ID), field, message)
}
