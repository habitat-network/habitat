package oauthserver

import (
	"net/http"
	"strings"

	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

// signInForm is the sign-in page's form.
type signInForm struct {
	Return string `json:"return"`
	Handle string `json:"handle"`
}

// sessionSignIn sends the person the form names to sign in with their login
// provider, outside any authorization request.
func (o *OAuthServer) sessionSignIn(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[signInForm]()
	if err != nil {
		return web.Fail(err)
	}
	handle := strings.TrimPrefix(strings.TrimSpace(form.Handle), "@")
	returnPath := signin.SafeReturn(form.Return)
	// The form again, prefilled with what was typed.
	page := signin.PageURL(returnPath, handle)
	did, err := o.signin.Resolve(ctx, handle)
	if err != nil || did == "" {
		return webui.FormError(page, "handle", "We couldn't find that account.")
	}
	isGroup, err := o.isGroupAccount(ctx, did)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check group account: %w", err)
	}
	if isGroup {
		return webui.FormError(page, "handle", "Sign in as a person, not an organization.")
	}
	return o.startLogin(r, loginHop{Return: returnPath, Subject: did})
}

// completeSignIn finishes a sign-in started from the sign-in page, going back
// to where it was asked for as the person who signed in.
func (o *OAuthServer) completeSignIn(r *web.Request, hop loginHop) *web.Response {
	if stop := o.completeLogin(r, hop); stop != nil {
		return stop
	}
	o.metrics.callbackSuccess()
	return webui.SeeOther(signin.WithLoginHint(hop.Return, hop.Subject)).
		WithCookie(o.signin.Remember(r.Context(), hop.Subject))
}

// HandleForgetLogin clears the login-hint cookie, for "sign out" / "not you?"
// flows that go through pear. Apps on the cookie's domain can also clear it
// themselves from JavaScript, since it isn't HttpOnly.
func (o *OAuthServer) HandleForgetLogin(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, o.signin.Forget())
	w.WriteHeader(http.StatusNoContent)
}
