package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/ory/fosite"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	// credentialCallbackPath is where a provider sends the browser back after
	// the member connects a credential in place during consent.
	credentialCallbackPath = "/oauth/credential-callback"
	// connectionNameTries bounds the "-2", "-3", ... suffixes tried when a
	// connection's name is taken; the name without a suffix is the first try.
	connectionNameTries = 9
	// credentialErrorKey is the session flash key of a credentialError.
	credentialErrorKey = "credentialError"
)

// submitFormPrefix starts the error ConnectWithForm wraps a provider's form
// validation failure in. Only these carry words fit for the member to read.
const submitFormPrefix = "credentials: submit form: "

// msgCredentialConnect is what a connection that could not be made says when
// the cause is not one the member can act on.
const msgCredentialConnect = "We couldn't connect this account. Try again."

// credentialError is what the consent page shows of a connect that failed.
type credentialError struct {
	Provider string `json:"provider"`
	Message  string `json:"message"`
}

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
func (o *OAuthServer) connectCredential(r *web.Request) *web.Response {
	form, err := r.Bind[connectForm]()
	if err != nil {
		return web.Fail(err)
	}
	ctx := r.Context()
	requester, stop := o.pageRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	proof, stop := o.consentProof(r, form.Request, requester)
	if stop != nil {
		return stop
	}
	org, authorizer := proof.Subject, proof.Authorizer
	provider := credentials.ProviderID(form.Provider)
	if stop := o.requireConnectable(ctx, requester, org, authorizer, form.Provider); stop != nil {
		return stop
	}
	option, err := o.credentials.ConnectOption(ctx, org, provider)
	if err != nil {
		return o.credentialFailed(r, form.Request, form.Provider, form.Values, err)
	}
	in := credentials.ConnectInput{Org: org, Provider: provider, Actor: authorizer}
	if option.Kind == credentials.ConnectRedirect {
		return o.startCredentialRedirect(r, form, option, in)
	}
	names, err := o.freeNames(ctx, org, form.Provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	lastErr := credentials.ErrNameTaken
	for _, name := range names {
		in.Name = name
		_, lastErr = o.credentials.ConnectWithForm(ctx, in, form.Values)
		// A name taken since freeNames looked is raced; try the next.
		if !errors.Is(lastErr, credentials.ErrNameTaken) {
			break
		}
	}
	if lastErr != nil {
		return o.credentialFailed(r, form.Request, form.Provider, form.Values, lastErr)
	}
	return seeOther(pagePath(consentPath, form.Request))
}

// requireConnectable refuses unless the consent page lists provider as one
// the authorizer can connect here: not yet set up, or ready and the
// authorizer manages it (to add another connection).
func (o *OAuthServer) requireConnectable(
	ctx context.Context,
	requester fosite.AuthorizeRequester,
	org, authorizer syntax.DID,
	provider string,
) *web.Response {
	refuse := web.Abortf(http.StatusForbidden, "this credential can't be connected here")
	if o.credentials == nil {
		return refuse
	}
	grantable, stop := o.grantableScopes(ctx, org, authorizer, requester.GetRequestedScopes())
	if stop != nil {
		return stop
	}
	entries, err := o.credentialEntries(ctx, org, authorizer, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	for _, e := range entries {
		if e.Provider != provider {
			continue
		}
		switch e.State {
		case entryNeedsSetup:
			return nil
		case entryReady:
			manage, err := o.groups.AllowsCredential(
				ctx, org, authorizer, provider, "", scope.CredentialManage)
			if err != nil {
				return web.Abortf(http.StatusInternalServerError, "failed to check manage: %w", err)
			}
			if manage {
				return nil
			}
		}
	}
	return refuse
}

// freeNames returns the names a new connection of provider may take, in
// order of preference: the provider ID, then "-2" to "-9" suffixes, leaving
// out those org's connections already use.
func (o *OAuthServer) freeNames(
	ctx context.Context, org syntax.DID, provider string,
) ([]string, error) {
	conns, err := o.credentials.ListConnections(ctx, org, "")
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

// startCredentialRedirect sends the member to the provider to connect. A
// preset serves with no integration, which StartConnection reads as "use the
// provider's preset".
func (o *OAuthServer) startCredentialRedirect(
	r *web.Request,
	form connectForm,
	option credentials.ConnectOption,
	in credentials.ConnectInput,
) *web.Response {
	ctx := r.Context()
	names, err := o.freeNames(ctx, in.Org, form.Provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	if len(names) == 0 {
		return o.credentialFailed(r, form.Request, form.Provider, nil, credentials.ErrNameTaken)
	}
	in.Name = names[0]
	if option.Preset == "" {
		in.Integration = option.Integration
	}
	// The callback is one route on the atproto issuer, whatever client asked.
	callback := o.issuer + credentialCallbackPath
	authURL, err := o.credentials.StartConnection(ctx, in, callback)
	if err != nil {
		return o.credentialFailed(r, form.Request, form.Provider, nil, err)
	}
	u, err := url.Parse(authURL)
	state := ""
	if err == nil {
		state = u.Query().Get("state")
	}
	if state == "" {
		return web.Abortf(http.StatusInternalServerError, "provider returned no state")
	}
	if err := o.flows.saveCredentialState(
		ctx, r.Session().ID(), form.Request, state, form.Provider,
	); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return leave(r, authURL, seeOther(authURL))
}

// credentialCallback finishes a connection the member started at a provider,
// in the browser that started it, and returns them to consent.
func (o *OAuthServer) credentialCallback(r *web.Request) *web.Response {
	ctx := r.Context()
	query := r.URL.Query()
	state := query.Get("state")
	browser := r.Session().ID()
	flow, ok := o.flows.credentialState(ctx, browser, state)
	if !ok {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	requestKey, provider := flow.RequestKey, flow.Provider
	if flow.Used {
		// A reload: the connection was already made, or failed, once.
		return seeOther(pagePath(consentPath, requestKey))
	}
	requester, stop := o.pageRequest(r, requestKey)
	if stop != nil {
		// The request is gone but the member did connect: keep the
		// connection, which they will find on their next sign-in.
		if proof, ok := o.flows.proof(ctx, requestKey, browser); ok &&
			o.requireGroupAuthorizer(ctx, proof.Subject, proof.Authorizer) == nil {
			if _, err := o.credentials.CompleteConnection(
				ctx, proof.Authorizer, state, query,
			); err != nil {
				slog.WarnContext(ctx, "complete credential for expired request", "error", err)
			}
		}
		return stop
	}
	proof, stop := o.consentProof(r, requestKey, requester)
	if stop != nil {
		return stop
	}
	if _, err := o.credentials.CompleteConnection(ctx, proof.Authorizer, state, query); err != nil {
		return o.credentialFailed(r, requestKey, provider, nil, err)
	}
	return seeOther(pagePath(consentPath, requestKey))
}

// credentialFailed sends the member back to consent with what went wrong.
// values are what they submitted, which neither the message nor the log may
// repeat.
func (o *OAuthServer) credentialFailed(
	r *web.Request, requestKey, provider string, values map[string]string, err error,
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
	r.Session().Flash(credentialErrorKey, credentialError{Provider: provider, Message: msg})
	return seeOther(pagePath(consentPath, requestKey))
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
