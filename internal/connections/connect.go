package connections

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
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
	// the member connects a credential in place during consent.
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

// msgRequestExpired is what the callback shows when the connection's record is
// gone, or belongs to another browser.
const msgRequestExpired = "This sign-in request expired. Go back to the app you came from and try again."

// Failure is what the consent page shows of a connect that failed.
type Failure struct {
	Provider string `json:"provider"`
	Message  string `json:"message"`
}

// TakeFailure returns the failed connect that sent the browser to the page at
// r, if one did.
func TakeFailure(r *web.Request) (Failure, bool) {
	return r.Session().Value[Failure](credentialErrorKey)
}

// msgBadForm is shown for a form of secrets that can't be read.
const msgBadForm = "We couldn't read that form."

// connectForm is the form that connects a missing credential during consent.
type connectForm struct {
	Request  string `json:"request"`
	Provider string `json:"provider"`
	// Values are the provider's form fields. They are secrets: they are never
	// sent back to the browser.
	Values map[string]string `json:"values"`
}

// connectCredential connects an org credential for a provider the consent
// page lists, by its form or by sending the member to the provider. Only a
// member who holds manage for the provider may.
func (s *Service) connectCredential(r *web.Request) *web.Response {
	form, err := r.Bind[connectForm]()
	if err != nil {
		// Not web.Fail: its errors are named after the form's fields, which the
		// consent page doesn't show.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	ctx := r.Context()
	consent, stop := s.consents.Consent(r, form.Request)
	if stop != nil {
		return stop
	}
	org := consent.Org
	provider := credentials.ProviderID(form.Provider)
	if stop := s.requireConnectable(ctx, consent, form.Provider); stop != nil {
		return stop
	}
	option, err := s.store.ConnectOptionFor(ctx, org, provider)
	if err != nil {
		return s.credentialFailed(r, consent.Return, form.Provider, form.Values, err)
	}
	in := credentials.ConnectInput{Org: org, Provider: provider, Actor: consent.Member}
	if option.Kind == credentials.ConnectRedirect {
		return s.startCredentialRedirect(r, consent, form, in)
	}
	names, err := s.freeNames(ctx, org, form.Provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	lastErr := credentials.ErrNameTaken
	for _, name := range names {
		in.Name = name
		_, lastErr = s.store.ConnectWithForm(ctx, in, form.Values)
		// A name taken since freeNames looked is raced; try the next.
		if !errors.Is(lastErr, credentials.ErrNameTaken) {
			break
		}
	}
	if lastErr != nil {
		return s.credentialFailed(r, consent.Return, form.Provider, form.Values, lastErr)
	}
	return webui.SeeOther(consent.Return)
}

// requireConnectable refuses unless the consent page offers to connect
// provider here, as it does to a member who manages it.
func (s *Service) requireConnectable(
	ctx context.Context, consent Consent, provider string,
) *web.Response {
	refuse := web.Abortf(http.StatusForbidden, "this credential can't be connected here")
	if s.store == nil {
		return refuse
	}
	grantable, stop := s.consents.Grantable(ctx, consent)
	if stop != nil {
		return stop
	}
	entries, err := s.Entries(ctx, consent.Org, consent.Member, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	for _, e := range entries {
		if e.Provider == provider && e.Connect != nil {
			return nil
		}
	}
	return refuse
}

// freeNames returns the names a new connection of provider may take, in
// order of preference: the provider ID, then "-2" to "-9" suffixes, leaving
// out those org's connections already use.
func (s *Service) freeNames(
	ctx context.Context, org syntax.DID, provider string,
) ([]string, error) {
	conns, err := s.store.ListConnections(ctx, org, "")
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

// startCredentialRedirect sends the member to the provider to connect. The
// store picks the client: the org's for the provider's app, else Habitat's.
func (s *Service) startCredentialRedirect(
	r *web.Request, consent Consent, form connectForm, in credentials.ConnectInput,
) *web.Response {
	ctx := r.Context()
	names, err := s.freeNames(ctx, in.Org, form.Provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	if len(names) == 0 {
		return s.credentialFailed(r, consent.Return, form.Provider, nil, credentials.ErrNameTaken)
	}
	in.Name = names[0]
	// The callback is one route on the atproto issuer, whatever client asked.
	callback := s.issuer + credentialCallbackPath
	authURL, err := s.store.StartConnection(ctx, in, callback)
	if err != nil {
		return s.credentialFailed(r, consent.Return, form.Provider, nil, err)
	}
	u, err := url.Parse(authURL)
	state := ""
	if err == nil {
		state = u.Query().Get("state")
	}
	if state == "" {
		return web.Abortf(http.StatusInternalServerError, "provider returned no state")
	}
	if err := s.saveCredentialState(ctx, signin.Browser(r), state, credentialFlow{
		RequestKey: form.Request, Provider: form.Provider, Return: consent.Return,
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return inertia.Location(authURL)
}

// credentialCallback finishes a connection the member started at a provider,
// in the browser that started it, and returns them to consent.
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
		return webui.SeeOther(flow.returnPath())
	}
	consent, stop := s.consents.Consent(r, flow.RequestKey)
	if stop != nil {
		// The request is gone but the member did connect: keep the
		// connection, which they will find on their next sign-in.
		if consent.Member != "" {
			if _, err := s.store.CompleteConnection(
				ctx, consent.Member, state, query,
			); err != nil {
				slog.WarnContext(ctx, "complete credential for expired request", "error", err)
			}
		}
		return stop
	}
	if _, err := s.store.CompleteConnection(ctx, consent.Member, state, query); err != nil {
		return s.credentialFailed(r, consent.Return, flow.Provider, nil, err)
	}
	return webui.SeeOther(consent.Return)
}

// credentialFailed sends the member back to consent, at returnPath, with what
// went wrong. values are what they submitted, which neither the message nor the
// log may repeat.
func (s *Service) credentialFailed(
	r *web.Request, returnPath, provider string, values map[string]string, err error,
) *web.Response {
	msg := msgCredentialConnect
	if errors.Is(err, credentials.ErrNameTaken) {
		msg = "A connection with this name already exists."
	} else if _, words, ok := strings.Cut(err.Error(), submitFormPrefix); ok {
		// A provider's own words about the form, such as "api key is required".
		msg = redact(words, values)
	}
	slog.WarnContext(r.Context(), "connect credential",
		"provider", provider, "error", redact(err.Error(), values))
	r.Session().Flash(credentialErrorKey, Failure{Provider: provider, Message: msg})
	return webui.SeeOther(returnPath)
}

// redact removes every secret in values from msg.
func redact(msg string, values map[string]string) string {
	for _, v := range values {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "…")
		}
	}
	return msg
}
