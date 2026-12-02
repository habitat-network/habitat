package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
)

// GroupCreator creates Atmosphere Groups, for prompt=create.
type GroupCreator interface {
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
	session, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to get cookie", err)
		return
	}
	requestKey, _ := session.Values[requestKeyCookie].(string)
	requester, err := o.storage.GetPARSession(ctx, requestKey)
	if err != nil || !asksToCreate(requester) {
		httpx.WriteInvalidRequest(ctx, w, "unknown or expired authorization request", nil)
		return
	}
	if r.Method == http.MethodGet {
		c, _ := requester.GetClient().(clientDisplay)
		hint, _ := session.Values[creatorHintCookie].(string)
		httpx.WriteJSON(ctx, w, map[string]any{
			"clientName": c.displayName(),
			"clientUri":  c.displayURI(),
			"logoUri":    c.logoURI(),
			"creator":    hint,
		})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	group := pendingGroup{
		Handle:      strings.ToLower(strings.TrimSpace(r.FormValue("handle"))),
		DisplayName: strings.TrimSpace(r.FormValue("displayName")),
		Description: strings.TrimSpace(r.FormValue("description")),
	}
	if !validGroupHandle(group.Handle) {
		httpx.WriteInvalidRequest(ctx, w, "invalid group handle", identity.ErrInvalidHandle)
		return
	}
	if group.DisplayName == "" {
		httpx.WriteInvalidRequest(ctx, w, "the group needs a name", nil)
		return
	}
	creator, err := o.resolveLoginHint(ctx, strings.TrimSpace(r.FormValue("creator")))
	if err != nil || creator == "" {
		httpx.WriteInvalidRequest(ctx, w, "failed to resolve your handle", err)
		return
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
		Create:           &group,
	}); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	if err := session.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	http.Redirect(w, r, redirectURL, http.StatusSeeOther)
}

// creatorHint is who the create-group page prefills as the group's creator,
// as a handle where one resolves, else a DID, or empty for no one. It is the
// login_hint on the authorize URL (an app that started the request from
// pear's URL can't put one in its pushed request, since the account doesn't
// exist yet), else the one the request was pushed with, else whoever last
// signed in through pear. Only a handle or DID is taken, never a work email,
// which would provision an identity. It is a prefill and nothing more: the
// creator still signs in as themselves before the group is made.
func (o *OAuthServer) creatorHint(r *http.Request, requester fosite.AuthorizeRequester) string {
	ctx := r.Context()
	hint := r.URL.Query().Get("login_hint")
	if hint == "" {
		hint = requester.GetSession().GetSubject()
	}
	if hint == "" {
		if remembered, ok := o.loginHint.read(r); ok && !asksForAccount(requester) {
			if remembered.Handle != "" {
				return remembered.Handle
			}
			return remembered.DID.String()
		}
		return ""
	}
	atid, err := syntax.ParseAtIdentifier(hint)
	if err != nil {
		return ""
	}
	id, err := o.directory.Lookup(ctx, atid)
	if err != nil {
		// Unresolved: still prefill what the client named, and let the form
		// say so if it doesn't resolve on submit either.
		return atid.String()
	}
	if id.Handle.IsInvalidHandle() {
		return id.DID.String()
	}
	return id.Handle.String()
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
// or false once it has written an error.
func (o *OAuthServer) completeGroupCreate(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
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
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		httpx.WriteError(ctx, w, "HandleTaken", "that group handle is taken", http.StatusConflict)
		return nil, false
	case errors.Is(err, identity.ErrInvalidHandle), errors.Is(err, atgrp.ErrInvalidRecord):
		httpx.WriteInvalidRequest(ctx, w, "invalid group", err)
		return nil, false
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("create group: %w", err))
		return nil, false
	}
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
