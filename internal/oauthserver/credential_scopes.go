package oauthserver

import (
	"net/http"
	"slices"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/ory/fosite"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/httpx"
)

// Option configures an [OAuthServer] beyond its required dependencies.
type Option func(*OAuthServer)

// WithCredentialProviders sets the providers an app may request credential
// scopes for. Without it every credential scope is invalid.
func WithCredentialProviders(providers connections.Providers) Option {
	return func(o *OAuthServer) { o.credentialProviders = providers }
}

// WithCredentials sets the store consent lists an org's connections from.
// Without it consent builds no credential entries, so no credential scope is
// granted.
func WithCredentials(c connections.Store) Option {
	return func(o *OAuthServer) { o.credentials = c }
}

// WithOutboundClient sets the client that apps' metadata and keys are fetched
// with. Apps choose those URLs, so c should only reach public addresses (see
// [httpx.NewPublicClient]). Without it any address can be reached.
func WithOutboundClient(c *http.Client) Option {
	return func(o *OAuthServer) {
		o.storage.clientMeta = clientmetadata.NewResolver(clientmetadata.WithClient(c))

		rc := retryablehttp.NewClient()
		rc.HTTPClient = httpx.NewDocumentClient(c)
		rc.RetryMax = 1
		rc.Logger = nil
		o.config.JWKSFetcherStrategy = fosite.NewDefaultJWKSFetcherStrategy(
			fosite.JWKSFetcherWithHTTPClient(rc),
		)
	}
}

// checkCredentialScopes is [connections.Service.CheckRequested] for an
// authorization request, as the OAuth error to answer it with.
func (o *OAuthServer) checkCredentialScopes(requested []string) error {
	if err := o.connections.CheckRequested(requested); err != nil {
		return fosite.ErrInvalidScope.WithHint(err.Error())
	}
	return nil
}

// msgBadForm is shown for a form of secrets that can't be read.
const msgBadForm = "We couldn't read that form."

// connectForm is the consent page's form that connects a missing credential.
type connectForm struct {
	Request  string `json:"request"`
	Provider string `json:"provider"`
	// Values are the provider's form fields. They are secrets: they are never
	// sent back to the browser.
	Values map[string]string `json:"values"`
}

// connectCredential connects a provider the consent page offers to connect, and
// returns there.
func (o *OAuthServer) connectCredential(r *web.Request) *web.Response {
	form, err := r.Bind[connectForm]()
	if err != nil {
		// Not web.Fail: its errors are named after the form's fields, which the
		// consent page doesn't show.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	ctx := r.Context()
	requester, proof, stop := o.consentRequest(r, form.Request)
	if stop != nil {
		return stop
	}
	grantable, stop := o.grantableScopes(
		ctx, proof.Subject, proof.Authorizer, requester.GetRequestedScopes(),
	)
	if stop != nil {
		return stop
	}
	entries, err := o.connections.Entries(ctx, proof.Subject, proof.Authorizer, grantable)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list credentials: %w", err)
	}
	if !slices.ContainsFunc(entries, func(e connections.Entry) bool {
		return e.Provider == form.Provider && e.Connect != nil
	}) {
		return web.Abortf(http.StatusForbidden, "this credential can't be connected here")
	}
	return o.connections.Connect(r, connections.Target{
		Org: proof.Subject, Member: proof.Authorizer,
		Return: pagePath(consentPath, form.Request),
	}, form.Provider, form.Values)
}
