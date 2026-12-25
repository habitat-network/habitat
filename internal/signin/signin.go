// Package signin keeps who is signed in to a browser. It owns the sign-in
// page, the account chooser and sign-out, and knows nothing about OAuth or
// groups.
//
// For now the sign-in page's POST and the login provider's callback are in
// oauthserver, which calls SignIn once someone has proved who they are.
package signin

import (
	"context"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"

	"github.com/habitat-network/habitat/internal/utils"
	"github.com/habitat-network/habitat/internal/webui"
)

// Service keeps who is signed in to each browser, and serves the pages about
// it.
type Service struct {
	metrics   *metrics
	directory identity.Directory // resolves handles to DIDs and back

	// emailResolver, if set, lets login hints be work emails.
	emailResolver EmailIdentityResolver

	// now is the clock sign-ins are recorded and expire by.
	now func() time.Time
}

// New returns a Service.
//
//   - dir: resolves handles to DIDs and back
//   - emails: resolves work-email login hints; nil disables them
//   - now: the clock sign-ins are recorded and expire by
func New(
	dir identity.Directory, emails EmailIdentityResolver, meter metric.Meter,
	now func() time.Time,
) (*Service, error) {
	metrics, err := newMetrics(meter)
	if err != nil {
		return nil, err
	}
	return &Service{
		metrics:       metrics,
		directory:     dir,
		emailResolver: emails,
		now:           now,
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

// SignIn records that person proved who they are in this browser and
// regenerates the session ID.
func (s *Service) SignIn(r *web.Request, person syntax.DID) {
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
