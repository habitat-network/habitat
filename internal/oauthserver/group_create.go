package oauthserver

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/web"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/signin"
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

// pendingGroup is the group a prompt=create login creates once its creator
// has signed in.
type pendingGroup struct {
	Handle      string `json:"h"`
	DisplayName string `json:"n"`
	Description string `json:"d,omitempty"`
}

// The create-group page shows these field errors as they are.
const (
	errHandleTaken   = "That handle is taken. Try another one."
	errHandleInvalid = "Use up to 32 letters and digits only."
)

// asksToCreate reports whether the client asked to create a group: the
// account the session is for doesn't exist yet.
func asksToCreate(requester fosite.AuthorizeRequester) bool {
	return slices.Contains(prompts(requester), "create")
}

// createGroup takes the create-group page's form, which prompt=create sends
// the user to: the creator's handle and the new group's handle and name. It
// sends the creator to sign in; the callback then creates the group with them
// as its admin (see completeGroupCreate) and the client gets a session for
// the group, made through the creator.
func (o *OAuthServer) createGroup(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[groupForm]()
	if err != nil {
		return web.Fail(err)
	}
	requestKey := form.Request
	requester, stop := o.pageRequest(r, requestKey)
	if stop != nil {
		return stop
	}
	if !asksToCreate(requester) {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	group := pendingGroup{
		Handle:      strings.ToLower(strings.TrimSpace(form.Handle)),
		DisplayName: strings.TrimSpace(form.DisplayName),
		Description: strings.TrimSpace(form.Description),
	}
	page := pagePath(createGroupPath, requestKey)
	hint := o.flows.hint(ctx, requestKey, signin.Browser(r))
	if !validGroupHandle(group.Handle) {
		return webui.FormError(page, "handle", errHandleInvalid)
	}
	if group.DisplayName == "" {
		return webui.FormError(page, "displayName", "The group needs a name.")
	}
	// Check the handle now so a taken one is caught before the creator goes
	// off to sign in. Nothing is held: the group is only made once they have
	// signed in, and a handle taken in between sends them back here too.
	available, err := o.groupCreator.GroupHandleAvailable(ctx, group.Handle)
	switch {
	case errors.Is(err, identity.ErrInvalidHandle):
		return webui.FormError(page, "handle", errHandleInvalid)
	case err != nil:
		return web.Abortf(http.StatusInternalServerError, "failed to check handle: %w", err)
	case !available:
		return webui.FormError(page, "handle", errHandleTaken)
	}
	// The client named who is creating the group: that's who signs in.
	creator := hint.DID
	if !hint.fixed() {
		creator, err = o.signin.Resolve(ctx, strings.TrimSpace(form.Creator))
		if err != nil || creator == "" {
			return webui.FormError(
				page, "creator", "We couldn't find that account. Check your handle and try again.",
			)
		}
	}
	// Until the group exists the request is the creator's, which also binds
	// the creator's sign-in to it.
	if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, creator); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to update PAR subject: %w", err)
	}
	return o.startLogin(r, loginHop{
		RequestKey: requestKey, Subject: creator, GroupAuthorizer: creator, Create: &group,
	})
}

// signInHint is who a sign-in page prefills as the person signing in: the
// creator on the create-group page, or the member who signs in for a group
// on the group sign-in page.
type signInHint struct {
	// Display is what the page shows: a handle where one resolves, else a
	// DID. Empty for no one.
	Display string `json:"v,omitempty"`
	// DID is set when the client named the person, not for a hint pear only
	// remembered from an earlier sign-in.
	DID syntax.DID `json:"d,omitempty"`
}

// fixed reports whether the client named the person: the page doesn't let
// them change it, and pear signs in that account whatever the form says.
func (h signInHint) fixed() bool { return h.DID != "" }

// signInHintFor works out the signInHint for requester. group is the group
// being signed into, or empty for a prompt=create request.
//
// The client names the person with login_hint on the authorize URL. For a
// group create that's the only place it can (the account doesn't exist yet,
// so it can't push one), though one it pushed counts too. For a group
// sign-in the pushed hint is the group itself, so only a login_hint on the
// URL that names someone else is the member's. Without one, it is whoever
// last signed in through pear, which they can change. Only a handle or DID
// is taken, never a work email, which would provision an identity. It is a
// prefill and nothing more: the person still signs in as themselves.
func (o *OAuthServer) signInHintFor(
	r *http.Request, requester fosite.AuthorizeRequester, group syntax.DID,
) signInHint {
	ctx := r.Context()
	hint := r.URL.Query().Get("login_hint")
	if hint == "" && group == "" {
		hint = requester.GetSession().GetSubject()
	}
	if atid, err := syntax.ParseAtIdentifier(hint); err == nil {
		id, err := o.directory.Lookup(ctx, atid)
		switch {
		case err != nil && atid.IsDID():
			// Unresolved now, but a DID still names one account.
			did, _ := atid.AsDID()
			if did != group {
				return signInHint{Display: did.String(), DID: did}
			}
		case err != nil:
		case id.DID == group:
		case id.Handle.IsInvalidHandle():
			return signInHint{Display: id.DID.String(), DID: id.DID}
		default:
			return signInHint{Display: id.Handle.String(), DID: id.DID}
		}
	}
	if remembered, ok := o.signin.Remembered(r); ok && !asksForAccount(requester) &&
		remembered.DID != group {
		return signInHint{Display: remembered.Display()}
	}
	return signInHint{}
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

// completeGroupCreate finishes the creator's sign-in for a prompt=create
// login, creates the group with them as its admin, and points the
// authorization request at the new group. It returns the updated request,
// or nil and the response to send instead: an error, or, when the handle
// was taken while the creator was signing in, the create-group page again.
func (o *OAuthServer) completeGroupCreate(
	r *web.Request, hop loginHop,
) (fosite.AuthorizeRequester, *web.Response) {
	ctx := r.Context()
	creator := hop.GroupAuthorizer
	if stop := o.completeLogin(r, hop); stop != nil {
		return nil, stop
	}
	group, err := o.groupCreator.CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  hop.Create.Handle,
		Creator: creator,
		About: atgrp_api.OrgAtgrpAbout{
			DisplayName: hop.Create.DisplayName,
			Description: hop.Create.Description,
		},
	})
	// sendBack returns the creator to the create-group page with what to
	// fix. The creator has signed in, so they are remembered either way.
	sendBack := func(field, message string) *web.Response {
		return webui.FormError(pagePath(createGroupPath, hop.RequestKey), field, message).
			WithCookie(o.signin.Remember(ctx, creator))
	}
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		return nil, sendBack("handle", errHandleTaken)
	case errors.Is(err, identity.ErrInvalidHandle):
		return nil, sendBack("handle", errHandleInvalid)
	case errors.Is(err, atgrp.ErrInvalidRecord):
		// Not about one field, so under "form", which the page shows for
		// the form as a whole.
		return nil, sendBack("form", "pear couldn't create the group: "+err.Error())
	case err != nil:
		return nil, web.Abortf(http.StatusInternalServerError, "create group: %w", err)
	}
	if err := o.storage.UpdatePARSessionSubject(ctx, hop.RequestKey, group); err != nil {
		return nil, web.Abortf(
			http.StatusInternalServerError,
			"failed to update PAR subject: %w",
			err,
		)
	}
	requester, err := o.storage.GetPARSession(ctx, hop.RequestKey)
	if err != nil {
		return nil, web.Abortf(http.StatusInternalServerError, "failed to get request: %w", err)
	}
	return requester, nil
}
