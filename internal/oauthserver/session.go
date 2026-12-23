package oauthserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
)

const (
	sessionSignInPath  = "/ui/session/sign-in"
	sessionChoosePath  = "/ui/session/choose"
	sessionSignOutPath = "/ui/session/sign-out"
)

// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string

// browserKey is the session key holding the browser's ID.
const browserKey = "browser"

// browserOf returns the session's browser ID, creating it on first use.
func browserOf(r *web.Request) (BrowserID, error) {
	if id, ok := r.Session().Value[BrowserID](browserKey); ok && id != "" {
		return id, nil
	}
	token, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate browser id: %w", err)
	}
	id := BrowserID(token)
	r.Session().Put(browserKey, id)
	return id, nil
}

// signIn records that did proved who they are in this browser and
// regenerates the session ID.
func (o *OAuthServer) signIn(r *web.Request, did syntax.DID) error {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return err
	}
	if err := o.storage.putAccount(ctx, browser, did, o.now()); err != nil {
		return err
	}
	// Whoever held the session ID before the sign-in, such as someone who
	// planted it, doesn't get the sign-in.
	r.Session().Regenerate()
	o.metrics.sessionSignIn(ctx)
	return nil
}

// accounts returns who is signed in to this browser, newest first.
func (o *OAuthServer) accounts(r *web.Request) ([]browserAccount, error) {
	browser, err := browserOf(r)
	if err != nil {
		return nil, err
	}
	return o.storage.listAccounts(r.Context(), browser, o.now())
}

// isSignedIn reports whether did is one of accounts.
func (o *OAuthServer) isSignedIn(r *web.Request, did syntax.DID) (bool, error) {
	accounts, err := o.accounts(r)
	if err != nil {
		return false, err
	}
	return hasAccount(accounts, did), nil
}

// stillSignedIn is isSignedIn for a step that refuses anyone it can't
// vouch for.
func (o *OAuthServer) stillSignedIn(r *web.Request, did syntax.DID) bool {
	signedIn, err := o.isSignedIn(r, did)
	if err != nil {
		slog.WarnContext(r.Context(), "check sign-in", "error", err)
		return false
	}
	return signedIn
}

// hasAccount reports whether did is one of accounts.
func hasAccount(accounts []browserAccount, did syntax.DID) bool {
	return slices.ContainsFunc(accounts, func(a browserAccount) bool { return a.DID == did })
}

// safeReturn is raw, re-serialized, if it is a path on pear, else "/". Its
// result stays a path on pear however often it is parsed and written again.
func safeReturn(raw string) string {
	u, ok := parseLocalPath(raw)
	if !ok {
		return "/"
	}
	// Writing u again can re-escape its path, turning a "%2F" into a slash, so
	// what will be sent is judged too.
	written := u.String()
	if _, ok := parseLocalPath(written); !ok {
		return "/"
	}
	return written
}

// parseLocalPath parses raw, reporting whether it names a path on this site.
func parseLocalPath(raw string) (*url.URL, bool) {
	// A browser reads "//host" and "/\host" as another site.
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") ||
		strings.HasPrefix(raw, `/\`) {
		return nil, false
	}
	// Parse also refuses control characters, which a browser would strip,
	// turning "/\t/host" into "//host".
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return nil, false
	}
	return u, true
}

// signInURL is the sign-in page that comes back to returnPath.
func signInURL(returnPath, loginHint string) string {
	query := url.Values{"return": {returnPath}}
	if loginHint != "" {
		query.Set("login_hint", loginHint)
	}
	return sessionSignInPath + "?" + query.Encode()
}

// withLoginHint is path with its login_hint query value set to did, or
// removed when did is "". Like safeReturn, it is "/" for anything that would
// not be a path on pear.
func withLoginHint(path string, did syntax.DID) string {
	u, err := url.Parse(path)
	if err != nil {
		// Callers pass what safeReturn returned, which always parses.
		return "/"
	}
	query := u.Query()
	if did == "" {
		query.Del("login_hint")
	} else {
		query.Set("login_hint", did.String())
	}
	u.RawQuery = query.Encode()
	return safeReturn(u.String())
}

// pickAccount says who the page at r acts as, per the spec's table in
// "Choosing who a page acts as". A non-nil response means stop and send
// it: a redirect to sign-in or to the chooser, returning to r's URL.
func (o *OAuthServer) pickAccount(r *web.Request) (syntax.DID, *web.Response) {
	accounts, err := o.accounts(r)
	if err != nil {
		return "", web.Abortf(http.StatusInternalServerError, "failed to read sign-ins: %w", err)
	}
	hint := r.URL.Query().Get("login_hint")
	returnPath := safeReturn(r.URL.RequestURI())
	if len(accounts) == 0 {
		return "", seeOther(signInURL(returnPath, hint))
	}
	if did := o.hintedDID(r.Context(), hint); did != "" {
		if hasAccount(accounts, did) {
			return did, nil
		}
		return "", seeOther(signInURL(returnPath, hint))
	}
	if len(accounts) == 1 {
		return accounts[0].DID, nil
	}
	return "", seeOther(sessionChoosePath + "?" + url.Values{"return": {returnPath}}.Encode())
}

// hintedDID is who loginHint names, or "" if it doesn't say.
func (o *OAuthServer) hintedDID(ctx context.Context, loginHint string) syntax.DID {
	// A DID needs no lookup. Looking it up would let a directory failure turn
	// a form posted as one person into a submit by whoever else is signed in.
	if did, err := syntax.ParseDID(loginHint); err == nil {
		return did
	}
	did, err := o.resolveLoginHint(ctx, loginHint)
	if err != nil {
		// An unresolvable hint is the same as none, not a failure of the page.
		return ""
	}
	return did
}

// handleOf is how a page names did: by handle, or by DID if it has none.
func (o *OAuthServer) handleOf(ctx context.Context, did syntax.DID) string {
	id, err := o.directory.LookupDID(ctx, did)
	if err != nil || id.Handle.IsInvalidHandle() {
		return did.String()
	}
	return id.Handle.String()
}

// sessionSignInPage asks for the handle of the person signing in, prefilled
// from the login hint, else with whoever last signed in through pear.
func (o *OAuthServer) sessionSignInPage(r *web.Request) *web.Response {
	query := r.URL.Query()
	hint := query.Get("login_hint")
	if hint == "" {
		if remembered, ok := o.loginHint.read(r.Request); ok {
			hint = remembered.Handle
		}
	}
	return inertia.Render("session/sign-in", inertia.Props{
		"return":    safeReturn(query.Get("return")),
		"loginHint": hint,
	})
}

// signInForm is the sign-in page's form.
type signInForm struct {
	Return string `json:"return"`
	Handle string `json:"handle"`
}

// sessionSignIn sends the person the form names to sign in with their login
// provider, outside any authorization request.
func (o *OAuthServer) sessionSignIn(r *web.Request) *web.Response {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)
	}
	form, err := r.Bind[signInForm]()
	if err != nil {
		return web.Fail(err)
	}
	handle := strings.TrimPrefix(strings.TrimSpace(form.Handle), "@")
	// refuse goes back to the form, prefilled with what was typed. web.Invalid
	// would go to the Referer, which a browser may strip.
	refuse := func(message string) *web.Response {
		return web.Redirect(signInURL(safeReturn(form.Return), handle)).
			WithError("handle", message)
	}
	did, err := o.resolveLoginHint(ctx, handle)
	if err != nil || did == "" {
		return refuse("We couldn't find that account.")
	}
	isGroup, err := o.isGroupAccount(ctx, did)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if isGroup {
		return refuse("Sign in as a person, not an organization.")
	}
	redirect, state, providerStateKey, err := o.loginRouter.Authorize(ctx, did)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to begin login: %w", err)
	}
	if err := o.flows.saveHop(ctx, state, browser, loginHop{
		Return: safeReturn(form.Return), Subject: did, ProviderStateKey: providerStateKey,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	return inertia.Location(redirect)
}

// completeSignIn finishes a sign-in started from the sign-in page, going back
// to where it was asked for as the person who signed in.
func (o *OAuthServer) completeSignIn(r *web.Request, hop loginHop) *web.Response {
	if stop := o.completeLogin(r, hop.Subject, hop.ProviderStateKey); stop != nil {
		return stop
	}
	o.metrics.callbackSuccess()
	return seeOther(withLoginHint(hop.Return, hop.Subject)).
		WithCookie(o.loginHint.set(r.Context(), o.directory, hop.Subject))
}

// chooserAccount is one signed-in person on the account chooser.
type chooserAccount struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
	// Href is the page to return to, acting as this person.
	Href string `json:"href"`
}

// sessionChoosePage lists who is signed in, to pick who a page acts as.
func (o *OAuthServer) sessionChoosePage(r *web.Request) *web.Response {
	signedIn, err := o.accounts(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to read sign-ins: %w", err)
	}
	returnPath := safeReturn(r.URL.Query().Get("return"))
	another := signInURL(returnPath, "")
	if len(signedIn) == 0 {
		return seeOther(another)
	}
	accounts := make([]chooserAccount, len(signedIn))
	for i, a := range signedIn {
		accounts[i] = chooserAccount{
			DID:    a.DID,
			Handle: o.handleOf(r.Context(), a.DID),
			Href:   withLoginHint(returnPath, a.DID),
		}
	}
	return inertia.Render("session/choose", inertia.Props{
		"accounts": accounts,
		"another":  another,
	})
}

// signOutForm is the sign-out form. An empty DID signs everyone out.
type signOutForm struct {
	Return string `json:"return"`
	// DID is a string because binding an empty syntax.DID fails.
	DID string `json:"did"`
}

// sessionSignOut ends one person's sign-in to this browser, or everyone's.
// Ending the last one ends the session.
func (o *OAuthServer) sessionSignOut(r *web.Request) *web.Response {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)
	}
	form, err := r.Bind[signOutForm]()
	if err != nil {
		return web.Fail(err)
	}
	did := syntax.DID(form.DID)
	accounts, err := o.accounts(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to read sign-ins: %w", err)
	}
	signedIn := hasAccount(accounts, did)
	everyone := did == "" || (signedIn && len(accounts) == 1)
	res := seeOther(safeReturn(form.Return))
	if !everyone && !signedIn {
		return res
	}
	target := did
	if everyone {
		target = ""
	}
	removed, err := o.storage.deleteAccount(ctx, browser, target)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to sign out: %w", err)
	}
	if removed > 0 {
		o.metrics.sessionSignOut(ctx)
	}
	if everyone {
		r.Session().Invalidate()
		return res.WithCookie(o.loginHint.clear())
	}
	if remembered, ok := o.loginHint.read(r.Request); ok && remembered.DID == did {
		return res.WithCookie(o.loginHint.clear())
	}
	return res
}
