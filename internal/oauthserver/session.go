package oauthserver

import (
	"crypto/rand"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

// pear's browser session: who the browser belongs to, and the key its flow
// records are owned by. Both live in the Kernel session's payload (see
// webui), so the cookie carries only the session ID.
const (
	// signedInKey holds a signedIn.
	signedInKey = "signedIn"
	// flowOwnerKey holds the random key flow records are owned by (see
	// flowStore). It is not the session ID, which changes at sign-in, so a
	// flow started before signing in finishes after it.
	flowOwnerKey = "flowOwner"
	// signedInLifetime bounds a sign-in whatever the activity. The session
	// itself also ends after webui's idle lifetime.
	signedInLifetime = 12 * time.Hour

	sessionSignInPath  = "/ui/session/sign-in"
	sessionSignOutPath = "/ui/session/sign-out"
)

// signedIn is who a browser session belongs to.
type signedIn struct {
	DID syntax.DID `json:"did"` // the person, never a group
	At  time.Time  `json:"at"`  // when they proved it
}

// flowOwner returns the key this browser's flow records are owned by,
// creating it on first use.
func flowOwner(r *web.Request) string {
	s := r.Session()
	if key, ok := s.Value[string](flowOwnerKey); ok && key != "" {
		return key
	}
	key := rand.Text()
	s.Put(flowOwnerKey, key)
	return key
}

// signIn makes the browser's session did's, who just proved who they are.
// The session gets a new ID, so one a sibling site planted before sign-in
// never becomes a signed-in one. Its payload, the flow owner key included,
// carries over.
func (o *OAuthServer) signIn(r *web.Request, did syntax.DID) {
	s := r.Session()
	s.Put(signedInKey, signedIn{DID: did, At: o.now().UTC()})
	s.Regenerate()
	o.metrics.sessionSignIn(r.Context())
}

// currentPerson returns who the browser's session belongs to, if anyone. A
// sign-in older than signedInLifetime is forgotten; the rest of the session
// stays.
func (o *OAuthServer) currentPerson(r *web.Request) (syntax.DID, bool) {
	s := r.Session()
	in, ok := s.Value[signedIn](signedInKey)
	if !ok || in.DID == "" {
		return "", false
	}
	if !o.now().Before(in.At.Add(signedInLifetime)) {
		s.Forget(signedInKey)
		return "", false
	}
	return in.DID, true
}

// safeReturn returns ret if it is a path on pear, else "/". A path starts
// with "/", its second character is neither "/" nor "\" (which browsers read
// as another host), and it parses with no scheme and no host.
func safeReturn(ret string) string {
	if !strings.HasPrefix(ret, "/") || strings.HasPrefix(ret, "//") ||
		strings.HasPrefix(ret, `/\`) {
		return "/"
	}
	u, err := url.Parse(ret)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	return ret
}

// signInPath is the standalone sign-in page that returns to ret, prefilled
// with hint.
func signInPath(ret, hint string) string {
	q := url.Values{"return": {ret}}
	if hint != "" {
		q.Set("login_hint", hint)
	}
	return sessionSignInPath + "?" + q.Encode()
}

// signInForm is the standalone sign-in page's form.
type signInForm struct {
	Return string `json:"return"`
	Handle string `json:"handle"`
}

// sessionSignInPage asks who to sign in as, outside any authorization
// request, prefilled from login_hint, else from the login-hint cookie.
func (o *OAuthServer) sessionSignInPage(r *web.Request) *web.Response {
	q := r.URL.Query()
	hint := q.Get("login_hint")
	if remembered, ok := o.loginHint.read(r.Request); hint == "" && ok {
		hint = remembered.Handle
		if hint == "" {
			hint = remembered.DID.String()
		}
	}
	props := inertia.Props{
		"return":    safeReturn(q.Get("return")),
		"loginHint": hint,
		// Who the session belongs to now, "" for no one.
		"signedInAs": "",
	}
	if did, ok := o.currentPerson(r); ok {
		props["signedInAs"] = o.displayName(r, did)
	}
	return inertia.Render("session/sign-in", props)
}

// sessionSignIn sends the person the form names to sign in at their login
// provider. The callback signs the session in and returns to the form's
// return path (see finishSessionSignIn).
func (o *OAuthServer) sessionSignIn(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[signInForm]()
	if err != nil {
		return web.Fail(err)
	}
	handle := strings.TrimPrefix(strings.TrimSpace(form.Handle), "@")
	if handle == "" {
		return web.Invalid("handle", "Enter your handle.")
	}
	did, err := o.resolveLoginHint(ctx, handle)
	if err != nil || did == "" {
		return web.Invalid("handle", msgHandleNotFound)
	}
	group, err := o.isGroupAccount(ctx, did)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if group {
		return web.Invalid("handle", "That's a group. Sign in with your own account.")
	}
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		return web.Invalid("handle", msgMCPHandleFailed)
	}
	if err := o.flows.saveHop(ctx, state, flowOwner(r), loginHop{
		Subject: did, ProviderStateKey: providerStateKey, Return: safeReturn(form.Return),
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	return inertia.Location(redirect)
}

// finishSessionSignIn completes a standalone sign-in at the login
// provider's callback: the session becomes the person's, and they go back
// to where they started.
func (o *OAuthServer) finishSessionSignIn(r *web.Request, hop loginHop) *web.Response {
	ctx := r.Context()
	group, err := o.isGroupAccount(ctx, hop.Subject)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if group {
		return web.Abortf(http.StatusBadRequest, "Sign in with your own account, not a group's.")
	}
	if stop := o.exchangeLogin(r, hop.Subject, hop.ProviderStateKey); stop != nil {
		return stop
	}
	o.signIn(r, hop.Subject)
	return seeOther(safeReturn(hop.Return)).
		WithCookie(o.loginHint.set(ctx, o.directory, hop.Subject))
}

// signOutForm is the sign-out form.
type signOutForm struct {
	Return string `json:"return"`
}

// sessionSignOut ends the browser's session, and with it any flow in
// progress in this browser, and forgets the login hint. Tokens already
// issued to apps are untouched.
func (o *OAuthServer) sessionSignOut(r *web.Request) *web.Response {
	form, err := r.Bind[signOutForm]()
	if err != nil {
		return web.Fail(err)
	}
	r.Session().Invalidate()
	o.metrics.sessionSignOut(r.Context())
	ret := safeReturn(form.Return)
	return leave(r, ret, seeOther(ret)).WithCookie(o.loginHint.clear())
}

// displayName is how a page names did: its handle where one resolves, else
// the DID.
func (o *OAuthServer) displayName(r *web.Request, did syntax.DID) string {
	if o.directory != nil {
		if id, err := o.directory.LookupDID(r.Context(), did); err == nil &&
			!id.Handle.IsInvalidHandle() {
			return id.Handle.String()
		}
	}
	return did.String()
}
