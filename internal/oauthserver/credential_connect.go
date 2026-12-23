package oauthserver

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
	"github.com/ory/fosite"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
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

// msgCantConnectHere refuses a connect that consent doesn't offer the member.
const msgCantConnectHere = "this credential can't be connected here"

// msgNameTaken is what a connect says when its name is in use.
const msgNameTaken = "A connection with this name already exists."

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
	browser, err := browserOf(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)
	}
	form, err := r.Bind[connectForm]()
	if err != nil {
		// Not web.Fail, which would flash the submitted secrets to the session.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	ctx := r.Context()
	requester, stop := o.pageRequest(r, browser, form.Request)
	if stop != nil {
		return stop
	}
	proof, stop := o.consentProof(r, browser, form.Request, requester)
	if stop != nil {
		return stop
	}
	org, authorizer := proof.Subject, proof.Authorizer
	provider := credentials.ProviderID(form.Provider)
	if stop := o.requireConnectable(ctx, requester, org, authorizer, form.Provider); stop != nil {
		return stop
	}
	option, err := o.credentials.ConnectOptionFor(ctx, org, provider)
	if err != nil {
		return o.credentialFailed(r, form.Request, form.Provider, form.Values, err)
	}
	in := credentials.ConnectInput{Org: org, Provider: provider, Actor: authorizer}
	if option.Kind == credentials.ConnectRedirect {
		return o.startCredentialRedirect(r, browser, form, in)
	}
	names, err := o.freeNames(ctx, org, "", form.Provider)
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

// requireConnectable refuses unless the consent page offers to connect
// provider here, as it does to a member who manages it.
func (o *OAuthServer) requireConnectable(
	ctx context.Context,
	requester fosite.AuthorizeRequester,
	org, authorizer syntax.DID,
	provider string,
) *web.Response {
	refuse := web.Abortf(http.StatusForbidden, msgCantConnectHere)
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
		if e.Provider == provider && e.Connect != nil {
			return nil
		}
	}
	return refuse
}

// freeNames returns the names a new connection of provider may take, in
// order of preference: the provider ID, then "-2" to "-9" suffixes, leaving
// out those member's connections in org already use; member "" means the
// org's own.
func (o *OAuthServer) freeNames(
	ctx context.Context, org, member syntax.DID, provider string,
) ([]string, error) {
	conns, err := o.credentials.ListConnections(ctx, org, member)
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
func (o *OAuthServer) startCredentialRedirect(
	r *web.Request,
	browser BrowserID,
	form connectForm,
	in credentials.ConnectInput,
) *web.Response {
	ctx := r.Context()
	names, err := o.freeNames(ctx, in.Org, "", form.Provider)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
	}
	if len(names) == 0 {
		return o.credentialFailed(r, form.Request, form.Provider, nil, credentials.ErrNameTaken)
	}
	in.Name = names[0]
	// The callback is one route on the atproto issuer, whatever client asked.
	callback := o.issuer + credentialCallbackPath
	authURL, err := o.credentials.StartConnection(ctx, in, callback)
	if err != nil {
		return o.credentialFailed(r, form.Request, form.Provider, nil, err)
	}
	state := stateOf(authURL)
	if state == "" {
		return web.Abortf(http.StatusInternalServerError, "provider returned no state")
	}
	if err := o.flows.saveCredentialState(
		ctx, browser, form.Request, state, form.Provider,
	); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return leave(r, authURL, seeOther(authURL))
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
// in the browser that started it, and returns them to consent or to where the
// connection page sends them.
func (o *OAuthServer) credentialCallback(r *web.Request) *web.Response {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)
	}
	query := r.URL.Query()
	state := query.Get("state")
	flow, ok := o.flows.credentialState(ctx, browser, state)
	if !ok {
		return web.Abortf(http.StatusBadRequest, msgRequestExpired)
	}
	if flow.Page != nil {
		return o.connectPageCallback(r, browser, state, flow)
	}
	requestKey, provider := flow.RequestKey, flow.Provider
	if flow.Used {
		// A reload: the connection was already made, or failed, once.
		return seeOther(pagePath(consentPath, requestKey))
	}
	requester, stop := o.pageRequest(r, browser, requestKey)
	if stop != nil {
		// The request is gone but the member did connect: keep the
		// connection, which they will find on their next sign-in.
		if proof, ok := o.flows.proof(ctx, requestKey, browser); ok &&
			o.stillSignedIn(r, proof.person()) &&
			o.requireGroupAuthorizer(ctx, proof.Subject, proof.Authorizer) == nil &&
			o.requireManage(ctx, proof, provider) == nil {
			if _, err := o.credentials.CompleteConnection(
				ctx, proof.Authorizer, state, query,
			); err != nil {
				slog.WarnContext(ctx, "complete credential for expired request",
					"error", redact(err.Error(), callbackSecrets(query)))
			}
		}
		return stop
	}
	proof, stop := o.consentProof(r, browser, requestKey, requester)
	if stop != nil {
		return stop
	}
	// The member may have lost manage since they left for the provider.
	if stop := o.requireManage(ctx, proof, provider); stop != nil {
		return stop
	}
	if _, err := o.credentials.CompleteConnection(ctx, proof.Authorizer, state, query); err != nil {
		return o.credentialFailed(r, requestKey, provider, callbackSecrets(query), err)
	}
	return seeOther(pagePath(consentPath, requestKey))
}

// requireManage refuses unless the person who consents as proof says still
// manages provider for the org, whose own connection a consent makes.
func (o *OAuthServer) requireManage(
	ctx context.Context, proof loginProof, provider string,
) *web.Response {
	manage, err := o.mayManage(
		ctx, proof.Subject, proof.Authorizer, credentials.ProviderID(provider))
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to check manage: %w", err)
	}
	if !manage {
		return web.Abortf(http.StatusForbidden, msgCantConnectHere)
	}
	return nil
}

// callbackSecrets are what of a provider's callback query no log may repeat,
// for redact.
func callbackSecrets(query url.Values) map[string]string {
	return map[string]string{"code": query.Get("code")}
}

// credentialFailed sends the member back to consent with what went wrong.
// values are what they submitted, which neither the message nor the log may
// repeat.
func (o *OAuthServer) credentialFailed(
	r *web.Request, requestKey, provider string, values map[string]string, err error,
) *web.Response {
	msg := connectFailure(err, values)
	slog.WarnContext(r.Context(), "connect credential",
		"provider", provider, "error", redact(err.Error(), values))
	r.Session().Flash(credentialErrorKey, credentialError{Provider: provider, Message: msg})
	return seeOther(pagePath(consentPath, requestKey))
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
