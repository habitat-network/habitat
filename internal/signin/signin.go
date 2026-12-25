// Package signin signs people in with their login provider and keeps who is
// signed in to a browser. It owns the sign-in page, the account chooser,
// sign-out and the provider's callback, and knows nothing about OAuth or
// groups.
//
// A sign-in starts with Start and ends at the callback, which goes back to the
// page Start was given. That page asks Completed how it went.
package signin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
)

// Service keeps who is signed in to each browser, and serves the pages about
// it.
type Service struct {
	metrics *metrics
	// logins sends people to their login provider and checks what comes back.
	logins    *login.Router
	directory identity.Directory // resolves handles to DIDs and back

	// emailResolver, if set, lets login hints be work emails.
	emailResolver EmailIdentityResolver

	// isOrganization reports whether a DID is an organization's account rather
	// than a person's. It is a function so this package needn't know of groups.
	isOrganization func(ctx context.Context, did syntax.DID) (bool, error)

	// attempts holds sign-ins in progress.
	attempts keyval.Store

	// now is the clock sign-ins are recorded and expire by.
	now func() time.Time
}

// New returns a Service.
//
//   - logins: the login providers people sign in with
//   - dir: resolves handles to DIDs and back
//   - emails: resolves work-email login hints; nil disables them
//   - isOrganization: reports whether a DID is an organization's account
//   - kv: keeps sign-ins in progress, under a namespace of this package's
//   - now: the clock sign-ins are recorded and expire by
func New(
	logins *login.Router, dir identity.Directory, emails EmailIdentityResolver,
	isOrganization func(ctx context.Context, did syntax.DID) (bool, error),
	kv keyval.Store, meter metric.Meter, now func() time.Time,
) (*Service, error) {
	metrics, err := newMetrics(meter)
	if err != nil {
		return nil, err
	}
	return &Service{
		metrics:        metrics,
		logins:         logins,
		directory:      dir,
		emailResolver:  emails,
		isOrganization: isOrganization,
		attempts:       kv.Namespace(attemptNamespace),
		now:            now,
	}, nil
}

// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string

// browserKey is the session key holding the browser's ID.
const browserKey = "browser"

// Browser returns the session's browser ID, creating it on first use.
func Browser(r *web.Request) BrowserID {
	if id, ok := r.Session().Value[BrowserID](browserKey); ok && id != "" {
		return id
	}
	id := BrowserID(utils.RandomNonce(32))
	r.Session().Put(browserKey, id)
	return id
}

// HasBrowser reports whether Browser would return an ID the browser came with. A
// new one is only of use once the browser has taken the cookie of the answer.
func HasBrowser(r *web.Request) bool {
	id, ok := r.Session().Value[BrowserID](browserKey)
	return ok && id != ""
}

// ErrOrganization is what Start fails with for an organization's account.
var ErrOrganization = errors.New("an organization can't sign in as a person")

// Start sends person to their login provider. They come back to returnPath, a
// path on pear. The attempt it returns is how the caller asks about it. On an
// error nothing was started, so the caller can ask again; StartMessage says
// what to show.
func (s *Service) Start(
	r *web.Request, person syntax.DID, returnPath string,
) (AttemptID, *web.Response, error) {
	ctx := r.Context()
	// Checked before the provider signs them in, which it would do for an
	// organization's account too.
	isOrganization, err := s.isOrganization(ctx, person)
	if err != nil {
		return "", nil, fmt.Errorf("check whose account it is: %w", err)
	}
	if isOrganization {
		return "", nil, ErrOrganization
	}
	redirect, state, providerKey, err := s.logins.Authorize(ctx, person)
	if err != nil {
		return "", nil, fmt.Errorf("begin login: %w", err)
	}
	if state == "" {
		return "", nil, errors.New("login provider returned no state")
	}
	id := AttemptID(utils.RandomNonce(24))
	if err := s.attempts.Put(ctx, attemptKey(id), attempt{
		Browser: Browser(r), Person: person, Return: SafeReturn(returnPath),
	}, attemptTTL); err != nil {
		return "", nil, fmt.Errorf("save sign-in attempt: %w", err)
	}
	if err := s.attempts.Put(ctx, stateKey(state), providerState{
		Attempt: id, ProviderKey: providerKey,
	}, attemptTTL); err != nil {
		return "", nil, fmt.Errorf("save provider state: %w", err)
	}
	// The provider's URL goes untouched: pdsoauth already has its own state
	// inside the request it pushed to the PDS.
	//
	// inertia.Location would answer a plain request 302, where the authorization
	// endpoint answers 303.
	if r.Header.Get("X-Inertia") != "" {
		return id, inertia.Location(redirect), nil
	}
	return id, webui.SeeOther(redirect), nil
}

// Completed reports whether attempt ended with person signed in, in this
// browser, and they still are.
func (s *Service) Completed(r *web.Request, id AttemptID, person syntax.DID) bool {
	var a attempt
	return s.read(r.Context(), attemptKey(id), &a) && a.Finished &&
		a.Browser == Browser(r) && a.Person == person && s.IsSignedIn(r, person)
}

// callback is where login providers send people back to.
func (s *Service) callback(r *web.Request) *web.Response {
	ctx := r.Context()
	unknown := func() *web.Response {
		return web.Abortf(http.StatusBadRequest, "unknown or expired login state")
	}
	key := stateKey(r.URL.Query().Get("state"))
	var state providerState
	var a attempt
	// The state is used up only once the browser is known to be the right one,
	// so that another browser which learned it can't burn the owner's sign-in.
	if !s.read(ctx, key, &state) || !s.read(ctx, attemptKey(state.Attempt), &a) ||
		a.Browser != Browser(r) {
		return unknown()
	}
	if err := s.attempts.Consume(ctx, key, &state); err != nil {
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "use provider state", "error", err)
		}
		return unknown()
	}

	err := s.logins.Exchange(ctx, a.Person, r.URL.Query(), state.ProviderKey)
	if errors.Is(err, login.ErrWrongAccount) {
		s.metrics.callbackErr(ctx, err, "complete_login")
		// The page only says which way it went wrong; the log keeps the
		// accounts involved.
		slog.WarnContext(
			ctx, "unauthorized", "msg", "signed in with a different account", "err", err,
		)
		return web.Abortf(http.StatusUnauthorized, "signed in with a different account")
	}
	if err != nil {
		s.metrics.callbackErr(ctx, err, "complete_login")
		return web.Abortf(http.StatusInternalServerError, "failed to complete login: %w", err)
	}

	a.Finished = true
	// PutIfPresent, so an attempt that expired meanwhile doesn't come back.
	err = s.attempts.PutIfPresent(ctx, attemptKey(state.Attempt), a, attemptTTL)
	if errors.Is(err, keyval.ErrNotFound) {
		return unknown()
	}
	if err != nil {
		s.metrics.callbackErr(ctx, err, "complete_login")
		return web.Abortf(http.StatusInternalServerError, "failed to save login: %w", err)
	}
	s.signIn(r, a.Person)
	s.metrics.callbackSuccess(ctx)
	return webui.SeeOther(a.Return)
}

// signIn records that person proved who they are in this browser and
// regenerates the session ID.
func (s *Service) signIn(r *web.Request, person syntax.DID) {
	r.Session().Put(accountsKey, addAccount(s.Accounts(r), person, s.now()))
	// Whoever held the session ID before the sign-in, such as someone who
	// planted it, doesn't get the sign-in.
	r.Session().Regenerate()
	s.metrics.signIn(r.Context())
}

// Accounts returns who is signed in to this browser, newest first.
func (s *Service) Accounts(r *web.Request) []Account {
	list, _ := r.Session().Value[[]Account](accountsKey)
	return unexpired(list, s.now())
}

// IsSignedIn reports whether person is signed in to this browser.
func (s *Service) IsSignedIn(r *web.Request, person syntax.DID) bool {
	return hasAccount(s.Accounts(r), person)
}

// Require says who the page at r acts as, per the spec's table in
// "Choosing who a page acts as". A non-nil response means stop and send
// it: a redirect to sign-in or to the chooser, returning to r's URL.
func (s *Service) Require(r *web.Request) (syntax.DID, *web.Response) {
	accounts := s.Accounts(r)
	hint := r.URL.Query().Get("login_hint")
	returnPath := SafeReturn(r.URL.RequestURI())
	if len(accounts) == 0 {
		return "", webui.SeeOther(PageURL(returnPath, hint))
	}
	if did := s.hintedDID(r.Context(), hint); did != "" {
		if hasAccount(accounts, did) {
			return did, nil
		}
		return "", webui.SeeOther(PageURL(returnPath, hint))
	}
	if len(accounts) == 1 {
		return accounts[0].DID, nil
	}
	return "", webui.SeeOther(ChoosePath + "?" + url.Values{"return": {returnPath}}.Encode())
}

// hintedDID is who loginHint names, or "" if it doesn't say.
func (s *Service) hintedDID(ctx context.Context, loginHint string) syntax.DID {
	// A DID needs no lookup. Looking it up would let a directory failure turn
	// a form posted as one person into a submit by whoever else is signed in.
	if did, err := syntax.ParseDID(loginHint); err == nil {
		return did
	}
	did, err := s.Resolve(ctx, loginHint)
	if err != nil {
		// An unresolvable hint is the same as none, not a failure of the page.
		return ""
	}
	return did
}

// handleOf is how a page names did: by handle, or by DID if it has none.
func (s *Service) handleOf(ctx context.Context, did syntax.DID) string {
	id, err := s.directory.LookupDID(ctx, did)
	if err != nil || id.Handle.IsInvalidHandle() {
		return did.String()
	}
	return id.Handle.String()
}
