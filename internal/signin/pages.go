package signin

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/webui"
)

// Routes registers the sign-in page, the account chooser, sign-out and the login
// providers' callback on rt, a router whose routes run with sessions, CSRF
// protection and Inertia (see webui.New).
func (s *Service) Routes(rt *routing.Router) {
	rt.Get(CallbackPath, s.callback)
	rt.Get(PagePath, s.sessionSignInPage)
	rt.Post(PagePath, s.sessionSignIn)
	rt.Get(ChoosePath, s.sessionChoosePage)
	rt.Post(SignOutPath, s.sessionSignOut)
}

// sessionSignInPage asks for the handle of the person signing in, prefilled
// from the login hint.
func (s *Service) sessionSignInPage(r *web.Request) *web.Response {
	query := r.URL.Query()
	return inertia.Render("session/sign-in", inertia.Props{
		"return":    SafeReturn(query.Get("return")),
		"loginHint": query.Get("login_hint"),
	})
}

// signInForm is the sign-in page's form.
type signInForm struct {
	Return string `json:"return"`
	Handle string `json:"handle"`
}

// sessionSignIn sends the person the form names to sign in with their login
// provider. They come back to where it was asked for, acting as who signed in.
func (s *Service) sessionSignIn(r *web.Request) *web.Response {
	ctx := r.Context()
	form, err := r.Bind[signInForm]()
	if err != nil {
		return web.Fail(err)
	}
	returnPath := SafeReturn(form.Return)
	// The form again, prefilled with what was typed.
	page := PageURL(returnPath, strings.TrimPrefix(strings.TrimSpace(form.Handle), "@"))
	did, message := s.ReadHandle(ctx, form.Handle)
	if message != "" {
		return webui.FormError(page, "handle", message)
	}
	isOrganization, err := s.isOrganization(ctx, did)
	if err != nil {
		return web.Abortf(
			http.StatusInternalServerError, "failed to check whose account it is: %w", err,
		)
	}
	if isOrganization {
		return webui.FormError(page, "handle", "Sign in as a person, not an organization.")
	}
	_, res, err := s.Start(r, did, WithLoginHint(returnPath, did))
	if err != nil {
		// Logged since it may be the store's rather than about the handle.
		slog.WarnContext(ctx, "start sign-in", "error", err)
		return webui.FormError(page, "handle", MsgCannotStart)
	}
	return res
}

// chooserAccount is one signed-in person on the account chooser.
type chooserAccount struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
	// Href is the page to return to, acting as this person.
	Href string `json:"href"`
}

// sessionChoosePage lists who is signed in, to pick who a page acts as.
func (s *Service) sessionChoosePage(r *web.Request) *web.Response {
	signedIn := s.Accounts(r)
	returnPath := SafeReturn(r.URL.Query().Get("return"))
	another := PageURL(returnPath, "")
	if len(signedIn) == 0 {
		return webui.SeeOther(another)
	}
	accounts := make([]chooserAccount, len(signedIn))
	// At once, since each handle may be looked up over the network.
	var lookups sync.WaitGroup
	for i, a := range signedIn {
		lookups.Go(func() {
			accounts[i] = chooserAccount{
				DID:    a.DID,
				Handle: s.handleOf(r.Context(), a.DID),
				Href:   WithLoginHint(returnPath, a.DID),
			}
		})
	}
	lookups.Wait()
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
func (s *Service) sessionSignOut(r *web.Request) *web.Response {
	form, err := r.Bind[signOutForm]()
	if err != nil {
		return web.Fail(err)
	}
	did := syntax.DID(form.DID)
	accounts := s.Accounts(r)
	signedIn := hasAccount(accounts, did)
	everyone := did == "" || (signedIn && len(accounts) == 1)
	res := webui.SeeOther(SafeReturn(form.Return))
	if !everyone && !signedIn {
		return res
	}
	if everyone {
		if len(accounts) > 0 {
			s.metrics.signOut(r.Context())
		}
		r.Session().Invalidate()
		return res
	}
	r.Session().Put(accountsKey, removeAccount(accounts, did))
	// The session ID that had did signed in is destroyed.
	r.Session().Regenerate()
	s.metrics.signOut(r.Context())
	return res
}
