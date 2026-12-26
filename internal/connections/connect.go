package connections

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/signin"
	"github.com/habitat-network/habitat/internal/webui"
)

const (
	// credentialCallbackPath is where a provider sends the browser back after
	// the member connects a credential there.
	credentialCallbackPath = "/oauth/credential-callback"
	// connectionNameTries bounds the "-2", "-3", ... suffixes tried when a
	// connection's name is taken; the name without a suffix is the first try.
	connectionNameTries = 9
	// credentialErrorKey is the session flash key of a Failure.
	credentialErrorKey = "credentialError"
)

// submitFormPrefix starts the error ConnectWithForm wraps a provider's form
// validation failure in. Only these carry words fit for the member to read.
const submitFormPrefix = "credentials: submit form: "

// msgCredentialConnect is what a connection that could not be made says when
// the cause is not one the member can act on.
const msgCredentialConnect = "We couldn't connect this account. Try again."

// msgNameTaken is what a connect says when its name is in use.
const msgNameTaken = "A connection with this name already exists."

// msgBadForm is shown for a form of secrets that can't be read.
const msgBadForm = "We couldn't read that form."

// msgRequestExpired is what the callback shows when the connection's record is
// gone, or belongs to another browser.
const msgRequestExpired = "This sign-in request expired. Go back to the app you came from and try again."

// MsgCannotConnect refuses someone who may not connect the provider.
const MsgCannotConnect = "this credential can't be connected here"

// Failure is what a page shows of a connect that failed.
type Failure struct {
	Provider string `json:"provider"`
	Message  string `json:"message"`
}

// TakeFailure returns the failed connect that sent the browser to the page at
// r, if one did.
func TakeFailure(r *web.Request) (Failure, bool) {
	return r.Session().Value[Failure](credentialErrorKey)
}

// Connect connects provider for t, by the form values or by sending the member
// to the provider. Only a member who manages the provider's credentials may.
//
// The caller has checked that t.Member is who the page acts as. values are
// secrets: they are never sent back to the browser.
func (s *Service) Connect(
	r *web.Request, t Target, provider string, values map[string]string,
) *web.Response {
	ctx := r.Context()
	t.Return = signin.SafeReturn(t.Return)
	if stop := s.requireManager(ctx, t.Org, t.Member, provider); stop != nil {
		return stop
	}
	in := credentials.ConnectInput{
		Org: t.Org, Provider: credentials.ProviderID(provider), Actor: t.Member,
	}
	option, err := s.store.ConnectOptionFor(ctx, in.Org, in.Provider)
	if err != nil {
		return s.credentialFailed(r, t.Return, provider, values, err)
	}
	if option.Kind == credentials.ConnectRedirect {
		return s.startCredentialRedirect(r, t.Return, in)
	}
	names, err := s.freeNames(ctx, t.Org, "", provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	lastErr := credentials.ErrNameTaken
	for _, name := range names {
		in.Name = name
		_, lastErr = s.store.ConnectWithForm(ctx, in, values)
		// A name taken since freeNames looked is raced; try the next.
		if !errors.Is(lastErr, credentials.ErrNameTaken) {
			break
		}
	}
	if lastErr != nil {
		return s.credentialFailed(r, t.Return, provider, values, lastErr)
	}
	return webui.SeeOther(t.Return)
}

// requireManager refuses unless member manages org's credentials for provider,
// which someone who has left org doesn't.
func (s *Service) requireManager(
	ctx context.Context, org, member syntax.DID, provider string,
) *web.Response {
	if s.store == nil {
		return web.Abortf(http.StatusForbidden, MsgCannotConnect)
	}
	manages, err := s.mayManage(ctx, org, member, credentials.ProviderID(provider))
	if err != nil {
		return web.Abortf(http.StatusInternalServerError,
			"failed to check manage on %s: %w", provider, err)
	}
	if !manages {
		return web.Abortf(http.StatusForbidden, MsgCannotConnect)
	}
	return nil
}

// freeNames returns the names a new connection of provider may take, in
// order of preference: the provider ID, then "-2" to "-9" suffixes, leaving
// out those member's connections in org already use; member "" means the
// org's own.
func (s *Service) freeNames(
	ctx context.Context, org, member syntax.DID, provider string,
) ([]string, error) {
	conns, err := s.store.ListConnections(ctx, org, member)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, c := range conns {
		taken[c.Name] = true
	}
	var names []string
	for n := 1; n <= connectionNameTries; n++ {
		name := provider
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		if !taken[name] {
			names = append(names, name)
		}
	}
	return names, nil
}

// startCredentialRedirect sends the member to the provider to connect, and
// after to returnPath. The store picks the client: the org's for the provider's
// app, else Habitat's.
func (s *Service) startCredentialRedirect(
	r *web.Request, returnPath string, in credentials.ConnectInput,
) *web.Response {
	ctx := r.Context()
	provider := string(in.Provider)
	names, err := s.freeNames(ctx, in.Org, "", provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	if len(names) == 0 {
		return s.credentialFailed(r, returnPath, provider, nil, credentials.ErrNameTaken)
	}
	in.Name = names[0]
	// The callback is one route on the atproto issuer, whatever client asked.
	callback := s.issuer + credentialCallbackPath
	authURL, err := s.store.StartConnection(ctx, in, callback)
	if err != nil {
		return s.credentialFailed(r, returnPath, provider, nil, err)
	}
	state := stateOf(authURL)
	if state == "" {
		return web.Abortf(http.StatusInternalServerError, "provider returned no state")
	}
	if err := s.saveCredentialState(ctx, signin.Browser(r), state, credentialFlow{
		Org: in.Org, Member: in.Actor, Owner: ownerOrg, Provider: provider, Return: returnPath,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return inertia.Location(authURL)
}

// stateOf is the state parameter of a provider's authorization URL, or "" if it
// has none.
func stateOf(authURL string) string {
	u, err := url.Parse(authURL)
	if err != nil {
		return ""
	}
	return u.Query().Get("state")
}

// credentialCallback finishes a connection the member started at a provider,
// in the browser that started it, and returns them to where they started it.
func (s *Service) credentialCallback(r *web.Request) *web.Response {
	ctx := r.Context()
	query := r.URL.Query()
	state := query.Get("state")
	flow, ok := s.credentialState(ctx, signin.Browser(r), state)
	if !ok {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	if flow.Used {
		// A reload: the connection was already made, or failed, once.
		return webui.SeeOther(flow.returnPath(state))
	}
	if flow.Reports {
		return s.reportCallback(r, state, flow)
	}
	err := s.mayComplete(ctx, r, flow)
	switch {
	case errors.Is(err, errSignedOut), errors.Is(err, errMayNotConnect):
		return web.Abortf(http.StatusForbidden, MsgCannotConnect)
	case err != nil:
		return web.Abortf(http.StatusInternalServerError,
			"failed to check who may connect %s: %w", flow.Provider, err)
	}
	if _, err := s.store.CompleteConnection(ctx, flow.Member, state, query); err != nil {
		return s.credentialFailed(r, flow.Return, flow.Provider, callbackSecrets(query), err)
	}
	return webui.SeeOther(flow.returnPath(state))
}

// Why a connection may no longer be completed.
var (
	errSignedOut     = errors.New("the member signed out")
	errMayNotConnect = errors.New("the member may not connect this")
)

// mayComplete checks again that flow's member is signed in and may make the
// connection. They may have signed out, or lost the role, while at the provider.
func (s *Service) mayComplete(
	ctx context.Context, r *web.Request, flow credentialFlow,
) error {
	if !s.people.IsSignedIn(r, flow.Member) {
		return errSignedOut
	}
	var allowed bool
	var err error
	if flow.Owner == ownerMember {
		allowed, err = s.roles.IsMember(ctx, flow.Org, flow.Member)
	} else {
		// Someone who has left the org manages nothing in it.
		allowed, err = s.mayManage(
			ctx, flow.Org, flow.Member, credentials.ProviderID(flow.Provider))
	}
	if err != nil {
		return err
	}
	if !allowed {
		return errMayNotConnect
	}
	return nil
}

// callbackSecrets are what of a provider's callback query no log may repeat,
// for redact.
func callbackSecrets(query url.Values) map[string]string {
	return map[string]string{"code": query.Get("code")}
}

// credentialFailed sends the member back to returnPath with what went wrong.
// values are what they submitted, which neither the message nor the
// log may repeat.
func (s *Service) credentialFailed(
	r *web.Request, returnPath, provider string, values map[string]string, err error,
) *web.Response {
	msg := connectFailure(err, values)
	slog.WarnContext(r.Context(), "connect credential",
		"provider", provider, "error", redact(err.Error(), values))
	r.Session().Flash(credentialErrorKey, Failure{Provider: provider, Message: msg})
	return webui.SeeOther(returnPath)
}

// connectFailure is what a member is told of the connect that failed with err.
// values are what they submitted, which it never repeats.
func connectFailure(err error, values map[string]string) string {
	if errors.Is(err, credentials.ErrNameTaken) {
		return msgNameTaken
	}
	if _, words, ok := strings.Cut(err.Error(), submitFormPrefix); ok {
		// A provider's own words about the form, such as "api key is required".
		return redact(words, values)
	}
	return msgCredentialConnect
}

// redact removes every secret in values from msg.
func redact(msg string, values map[string]string) string {
	// Longest first: replacing a value found inside a secret would leave the
	// rest of the secret behind.
	longest := slices.SortedFunc(maps.Values(values), func(a, b string) int {
		return len(b) - len(a)
	})
	for _, v := range longest {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "…")
		}
	}
	return msg
}
