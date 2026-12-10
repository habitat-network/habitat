package oauthserver

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/habitat-network/habitat/internal/httpx"
)

const (
	// UserSessionPath answers who the browser's pear session is for (GET).
	UserSessionPath = "/ui-api/session"
	// UserSessionSignInPath starts a pear session for pear's own pages (POST).
	UserSessionSignInPath = "/ui-api/sign-in"

	// signInFailedMessage is shown when a handle can't be signed in, whatever
	// the reason, as at the MCP handle prompt.
	signInFailedMessage = "Couldn't sign in with that handle. Check it and try again."
)

// userSessionResponse is HandleUserSession's body.
type userSessionResponse struct {
	DID    string `json:"did"`
	Handle string `json:"handle,omitempty"`
}

// signInRequest is HandleUserSessionSignIn's body.
type signInRequest struct {
	Handle   string `json:"handle"`
	ReturnTo string `json:"return_to"`
}

// signInResponse is HandleUserSessionSignIn's body on success.
type signInResponse struct {
	Redirect string `json:"redirect"`
}

// HandleUserSession answers 200 {"did": "...", "handle": "..."} for the
// request's session (handle omitted when it does not resolve), else 401.
func (o *OAuthServer) HandleUserSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !o.sameOrigin(r) {
		httpx.WriteError(ctx, w, "Forbidden", "cross-origin request", http.StatusForbidden)
		return
	}
	session, ok, err := o.userSessions.Read(ctx, w, r)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to read session: %w", err))
		return
	}
	if !ok {
		httpx.WriteUnauthorized(ctx, w, "not signed in", nil)
		return
	}
	resp := userSessionResponse{DID: session.DID.String()}
	if id, err := o.directory.LookupDID(ctx, session.DID); err == nil &&
		!id.Handle.IsInvalidHandle() {
		resp.Handle = id.Handle.String()
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, resp)
}

// HandleUserSessionSignIn takes POST {"handle": "...", "return_to": "/ui/..."}
// from pear's own pages and answers {"redirect": ...}:
//   - return_to itself when the browser already has a session for the
//     handle's account;
//   - otherwise the provider login it starts for that account, whose
//     callback starts the session and sends the browser to return_to.
//
// It answers 403 for a cross-origin request, 415 for a body that is not
// JSON, and 400 when return_to is not acceptable (see validReturnTo) or the
// handle does not resolve to a personal account. It never mints OAuth codes
// or tokens.
func (o *OAuthServer) HandleUserSessionSignIn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if !o.sameOrigin(r) {
		httpx.WriteError(ctx, w, "Forbidden", "cross-origin request", http.StatusForbidden)
		return
	}
	if mediaType, _, err := mime.ParseMediaType(
		r.Header.Get("Content-Type"),
	); err != nil || mediaType != "application/json" {
		httpx.WriteError(
			ctx, w, "InvalidRequest", "expected application/json",
			http.StatusUnsupportedMediaType,
		)
		return
	}
	var req signInRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "invalid request body", err)
		return
	}
	if !validReturnTo(req.ReturnTo) {
		httpx.WriteInvalidRequest(ctx, w, "invalid return_to", nil)
		return
	}
	handle := strings.TrimPrefix(strings.TrimSpace(req.Handle), "@")
	if handle == "" {
		httpx.WriteError(ctx, w, "InvalidRequest", "Enter your handle.", http.StatusBadRequest)
		return
	}
	did, err := o.resolveLoginHint(ctx, handle)
	if err != nil || did == "" {
		httpx.WriteError(ctx, w, "InvalidRequest", signInFailedMessage, http.StatusBadRequest)
		return
	}
	// Sessions belong to people, never groups.
	isGroup, err := o.isGroupAccount(ctx, did)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to check group account: %w", err))
		return
	}
	if isGroup {
		httpx.WriteError(
			ctx, w, "InvalidRequest", "Sign in with your own handle, not a group's.",
			http.StatusBadRequest,
		)
		return
	}
	// Nothing is minted here, so a session for this very account is enough.
	if session, ok := o.readUserSession(ctx, w, r); ok && session.DID == did {
		httpx.WriteJSON(ctx, w, http.StatusOK, signInResponse{Redirect: req.ReturnTo})
		return
	}

	cookie, err := o.sessionStore.Get(r, sessionName)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to get cookie: %w", err))
		return
	}
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		httpx.WriteError(ctx, w, "InvalidRequest", signInFailedMessage, http.StatusBadRequest)
		return
	}
	if err := saveLoginHop(cookie, state, loginHop{
		Subject: did, ProviderStateKey: providerStateKey, ReturnTo: req.ReturnTo,
	}); err != nil {
		httpx.WriteServerError(ctx, w, err)
		return
	}
	if err := cookie.Save(r, w); err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to save cookie: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, signInResponse{Redirect: redirect})
}

// sameOrigin reports whether r's Origin header, when it has one, is this
// server's issuer origin.
func (o *OAuthServer) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	issuer, err := url.Parse(o.issuer)
	if err != nil {
		return false
	}
	return origin == issuer.Scheme+"://"+issuer.Host
}

// validReturnTo reports whether p is a same-origin path under /ui/. The path
// must already be clean, both as written and once decoded (a trailing slash
// is allowed), and p may not carry a fragment: browsers and http.Redirect
// resolve dot segments, so p must mean the same path to every reader.
func validReturnTo(p string) bool {
	if !strings.HasPrefix(p, "/ui/") || strings.ContainsAny(p, `\#`) {
		return false
	}
	rawPath, _, _ := strings.Cut(p, "?")
	if !isCleanPath(rawPath) {
		return false
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" {
		return false
	}
	return isCleanPath(u.Path) && strings.HasPrefix(u.Path, "/ui/")
}

// isCleanPath reports whether path.Clean leaves p as it is, but for a
// trailing slash.
func isCleanPath(p string) bool {
	cleaned := path.Clean(p)
	return p == cleaned || p == cleaned+"/"
}
