package oauthserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/gorilla/sessions"
	"github.com/ory/fosite"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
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

// createGroupForm is what the create-group page last submitted and, when
// pear sent the page back instead of on to sign in, why. The page shows it
// so the person can fix the form and try again rather than land on an
// error.
type createGroupForm struct {
	Group   pendingGroup `json:"g"`
	Creator string       `json:"c,omitempty"`
	Error   *formError   `json:"e,omitempty"`
}

// formError is a problem with one field of a form, worded for the person
// filling it in.
type formError struct {
	// Field is the form field's name, or empty for the form as a whole.
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

var (
	errHandleTaken = &formError{
		Field: "handle", Message: "That handle is taken. Try another one.",
	}
	errHandleInvalid = &formError{
		Field:   "handle",
		Message: "Use letters, digits and dashes only, starting with a letter or digit.",
	}
)

func loadCreateGroupForm(session *sessions.Session) (createGroupForm, bool) {
	raw, ok := session.Values[createGroupFormCookie].(string)
	if !ok {
		return createGroupForm{}, false
	}
	var form createGroupForm
	if err := json.Unmarshal([]byte(raw), &form); err != nil {
		return createGroupForm{}, false
	}
	return form, true
}

// sendBackToCreateGroup returns the person to the create-group page with
// form, whose Error says what to fix.
func sendBackToCreateGroup(
	w http.ResponseWriter, r *http.Request, session *sessions.Session, form createGroupForm,
) {
	ctx := r.Context()
	b, err := json.Marshal(form)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	session.Values[createGroupFormCookie] = string(b)
	if err := session.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	http.Redirect(w, r, createGroupPath, http.StatusSeeOther)
}

// asksToCreate reports whether the client asked to create a group: the
// account the session is for doesn't exist yet.
func asksToCreate(requester fosite.AuthorizeRequester) bool {
	for p := range strings.FieldsSeq(requester.GetRequestForm().Get("prompt")) {
		if p == "create" {
			return true
		}
	}
	return false
}

// HandleCreateGroup backs the create-group page that prompt=create sends the
// user to. GET describes the client asking. POST takes the creator's handle
// and the new group's handle and name, and sends the creator to sign in;
// the callback then creates the group with them as its admin (see
// completeGroupCreate) and the client gets a session for the group, made
// through the creator.
func (o *OAuthServer) HandleCreateGroup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if o.groupCreator == nil {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		if o.refuseCrossOrigin(w, r) {
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to get cookie", err)
		return
	}
	requestKey := pendingRequestKey(session)
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil || !asksToCreate(requester) {
		httpx.WriteInvalidRequest(ctx, w, "unknown or expired authorization request", nil)
		return
	}
	if r.Method == http.MethodGet {
		c, _ := requester.GetClient().(clientDisplay)
		hint := loadSignInHint(session)
		out := map[string]any{
			"clientName":   c.displayName(),
			"clientUri":    c.displayURI(),
			"logoUri":      c.logoURI(),
			"creator":      hint.Display,
			"creatorFixed": hint.Fixed,
		}
		if form, ok := loadCreateGroupForm(session); ok {
			out["form"] = map[string]string{
				"displayName": form.Group.DisplayName,
				"handle":      form.Group.Handle,
				"description": form.Group.Description,
				"creator":     form.Creator,
			}
			if form.Error != nil {
				out["error"] = form.Error
			}
		}
		httpx.WriteJSON(ctx, w, http.StatusOK, out)
		return
	}
	form := createGroupForm{
		Group: pendingGroup{
			Handle:      strings.ToLower(strings.TrimSpace(r.FormValue("handle"))),
			DisplayName: strings.TrimSpace(r.FormValue("displayName")),
			Description: strings.TrimSpace(r.FormValue("description")),
		},
		Creator: strings.TrimSpace(r.FormValue("creator")),
	}
	hint := loadSignInHint(session)
	if hint.Fixed {
		// The client named who is creating the group: that's who signs in.
		form.Creator = hint.Display
	}
	if !validGroupHandle(form.Group.Handle) {
		form.Error = errHandleInvalid
		sendBackToCreateGroup(w, r, session, form)
		return
	}
	if form.Group.DisplayName == "" {
		form.Error = &formError{Field: "displayName", Message: "The group needs a name."}
		sendBackToCreateGroup(w, r, session, form)
		return
	}
	// Check the handle now so a taken one is caught before the creator goes
	// off to sign in. Nothing is held: the group is only made once they have
	// signed in, and a handle taken in between sends them back here too.
	available, err := o.groupCreator.GroupHandleAvailable(ctx, form.Group.Handle)
	switch {
	case errors.Is(err, identity.ErrInvalidHandle):
		form.Error = errHandleInvalid
		sendBackToCreateGroup(w, r, session, form)
		return
	case err != nil:
		httpx.WriteServerError(ctx, w, err)
		return
	case !available:
		form.Error = errHandleTaken
		sendBackToCreateGroup(w, r, session, form)
		return
	}
	creator := hint.DID
	if !hint.Fixed {
		creator, err = o.resolveLoginHint(ctx, form.Creator)
		if err != nil || creator == "" {
			form.Error = &formError{
				Field:   "creator",
				Message: "We couldn't find that account. Check your handle and try again.",
			}
			sendBackToCreateGroup(w, r, session, form)
			return
		}
	}
	// Until the group exists the request is the creator's, which also binds
	// the creator's sign-in to it.
	if err := o.storage.UpdatePARSessionSubject(ctx, requestKey, creator); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update PAR subject: %w", err))
		return
	}
	redirectURL, state, providerStateKey, err := o.loginRouter.Authorize(ctx, creator)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to begin login: %w", err))
		return
	}
	if err := saveLoginHop(session, state, loginHop{
		RequestKey:       requestKey,
		Subject:          creator,
		GroupAuthorizer:  creator,
		ProviderStateKey: providerStateKey,
		Create:           &form.Group,
	}); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	// Keep what was entered, for if the creator comes back to the form, but
	// not the error it no longer has.
	form.Error = nil
	if b, err := json.Marshal(form); err == nil {
		session.Values[createGroupFormCookie] = string(b)
	}
	if err := session.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusSeeOther)
}

// signInHint is who a sign-in page prefills as the person signing in: the
// creator on the create-group page, or the member who signs in for a group
// on the group sign-in page.
type signInHint struct {
	// Display is what the page shows: a handle where one resolves, else a
	// DID. Empty for no one.
	Display string `json:"v,omitempty"`
	// DID is set when Fixed.
	DID syntax.DID `json:"d,omitempty"`
	// Fixed is set when the client named the person: the page doesn't let
	// them change it, and pear signs in that account whatever the form says.
	// A hint pear only remembered from an earlier sign-in can be changed.
	Fixed bool `json:"f,omitempty"`
}

func loadSignInHint(session *sessions.Session) signInHint {
	var hint signInHint
	if raw, ok := session.Values[signInHintCookie].(string); ok {
		_ = json.Unmarshal([]byte(raw), &hint)
	}
	return hint
}

func saveSignInHint(session *sessions.Session, hint signInHint) error {
	if hint == (signInHint{}) {
		delete(session.Values, signInHintCookie)
		return nil
	}
	b, err := json.Marshal(hint)
	if err != nil {
		return err
	}
	session.Values[signInHintCookie] = string(b)
	return nil
}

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
				return signInHint{Display: did.String(), DID: did, Fixed: true}
			}
		case err != nil:
		case id.DID == group:
		case id.Handle.IsInvalidHandle():
			return signInHint{Display: id.DID.String(), DID: id.DID, Fixed: true}
		default:
			return signInHint{Display: id.Handle.String(), DID: id.DID, Fixed: true}
		}
	}
	if remembered, ok := o.loginHint.read(r); ok && !asksForAccount(requester) &&
		remembered.DID != group {
		if remembered.Handle != "" {
			return signInHint{Display: remembered.Handle}
		}
		return signInHint{Display: remembered.DID.String()}
	}
	return signInHint{}
}

// validGroupHandle is the group handle CreateGroup takes: one lowercase
// label, which hive puts under its domain.
func validGroupHandle(handle string) bool {
	if handle == "" || strings.Contains(handle, ".") {
		return false
	}
	_, err := syntax.ParseHandle(handle + ".example")
	return err == nil
}

// completeGroupCreate finishes the creator's sign-in for a prompt=create
// login, creates the group with them as its admin, and points the
// authorization request at the new group. It returns the updated request,
// or false once it has written a response: an error, or, when the handle
// was taken while the creator was signing in, the create-group page again.
func (o *OAuthServer) completeGroupCreate(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	cookie *sessions.Session,
	hop loginHop,
) (fosite.AuthorizeRequester, bool) {
	creator := hop.GroupAuthorizer
	err := o.loginRouter.Exchange(ctx, creator, r.URL.Query(), hop.ProviderStateKey)
	if err != nil {
		o.metrics.callbackErr(ctx, err, "complete_login")
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to complete login: %w", err))
		return nil, false
	}
	o.loginHint.set(ctx, w, o.directory, creator)
	group, err := o.groupCreator.CreateGroup(ctx, atgrp.CreateGroupInput{
		Handle:  hop.Create.Handle,
		Creator: creator,
		About: atgrp_api.OrgAtgrpAbout{
			DisplayName: hop.Create.DisplayName,
			Description: hop.Create.Description,
		},
	})
	sendBack := func(e *formError) {
		form, _ := loadCreateGroupForm(cookie)
		form.Group = *hop.Create
		form.Error = e
		sendBackToCreateGroup(w, r, cookie, form)
	}
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		sendBack(errHandleTaken)
		return nil, false
	case errors.Is(err, identity.ErrInvalidHandle):
		sendBack(errHandleInvalid)
		return nil, false
	case errors.Is(err, atgrp.ErrInvalidRecord):
		sendBack(&formError{Message: "pear couldn't create the group: " + err.Error()})
		return nil, false
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("create group: %w", err))
		return nil, false
	}
	delete(cookie.Values, createGroupFormCookie)
	if err := o.storage.UpdatePARSessionSubject(ctx, hop.RequestKey, group); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to update PAR subject: %w", err))
		return nil, false
	}
	requester, err := o.storage.GetPARSession(ctx, hop.RequestKey)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get request: %w", err))
		return nil, false
	}
	return requester, true
}
