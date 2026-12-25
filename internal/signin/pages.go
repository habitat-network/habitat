package signin

import (
	"sync"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/webui"
)

// Routes registers the sign-in page, the account chooser and sign-out on rt, a
// router whose routes run with sessions, CSRF protection and Inertia (see
// webui.New). The caller registers the sign-in page's POST, at PagePath, since
// it starts a sign-in with a login provider.
func (s *Service) Routes(rt *routing.Router) {
	rt.Get(PagePath, s.sessionSignInPage)
	rt.Get(ChoosePath, s.sessionChoosePage)
	rt.Post(SignOutPath, s.sessionSignOut)
}

// sessionSignInPage asks for the handle of the person signing in, prefilled
// from the login hint, else with whoever last signed in through pear.
func (s *Service) sessionSignInPage(r *web.Request) *web.Response {
	query := r.URL.Query()
	hint := query.Get("login_hint")
	if hint == "" {
		if remembered, ok := s.loginHint.read(r.Request); ok {
			hint = remembered.Handle
		}
	}
	return inertia.Render("session/sign-in", inertia.Props{
		"return":    SafeReturn(query.Get("return")),
		"loginHint": hint,
	})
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
				Handle: s.HandleOf(r.Context(), a.DID),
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
		return res.WithCookie(s.loginHint.clear())
	}
	r.Session().Put(accountsKey, removeAccount(accounts, did))
	// The session ID that had did signed in is destroyed.
	r.Session().Regenerate()
	s.metrics.signOut(r.Context())
	if remembered, ok := s.loginHint.read(r.Request); ok && remembered.DID == did {
		return res.WithCookie(s.loginHint.clear())
	}
	return res
}
