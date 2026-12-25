package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/mcpgateway"
)

// clientPagePath is the page where an org's own client for a provider's app is
// entered. Its parameters are a public contract for apps.
const clientPagePath = "/ui/connections/client"

// What the client page says when it refuses a link or a submit.
const (
	msgAdminMustSetUp       = "An admin of this organization must set this up."
	msgNoClientForm         = "This connector doesn't take an organization's own app."
	msgClientSecretRequired = "Client secret is required."
	msgClientInUse          = "Disconnect these connections before changing the client ID."
	msgClientSave           = "We couldn't save this app. Try again."
)

// clientErrorKey is the session flash key of a clientError.
const clientErrorKey = "clientError"

// The props of the client page that the connect page doesn't have.
type currentClient struct {
	ClientID string `json:"clientId"`
}

type clientField struct {
	credentialField
	// Set says a secret is stored for the field. Its value is never sent.
	Set bool `json:"set"`
}

// clientError is what the client page shows of a submit that failed.
type clientError struct {
	// The link that failed. Another link's page doesn't show the failure.
	Provider credentials.ProviderID `json:"provider"`
	Org      syntax.DID             `json:"org"`
	Person   syntax.DID             `json:"person"`

	Message string `json:"message"`
	// Values are the submitted fields that aren't secret.
	Values map[string]string `json:"values"`
	// InUse names the connections that stand in the way.
	InUse []string `json:"inUse"`
}

// clientPageForm is the client page's POST body; the link's parameters stay
// in the query string. Without Cancel it saves Values.
type clientPageForm struct {
	Cancel bool              `json:"cancel"`
	Values map[string]string `json:"values"` // secrets: never echoed
}

// mayManageClient reports whether person may manage org's client for app. One
// client serves every provider of the app, so it takes manage on all of them.
func (o *OAuthServer) mayManageClient(
	ctx context.Context, org, person syntax.DID, app credentials.AppID,
) (bool, error) {
	providers := o.credentials.AppProviders(app)
	for _, p := range providers {
		manage, err := o.mayManage(ctx, org, person, p.ID)
		if err != nil || !manage {
			return false, err
		}
	}
	return len(providers) > 0, nil
}

// checkClient runs the client page's checks on the link's parameters. A
// non-nil response means stop and send it.
func (o *OAuthServer) checkClient(r *web.Request, q url.Values) (linkTarget, *web.Response) {
	t, stop := o.checkLink(r, q)
	if stop != nil {
		return linkTarget{}, stop
	}
	if t.Provider.ClientForm == nil {
		return linkTarget{}, web.Abortf(http.StatusNotFound, msgNoClientForm)
	}
	manage, err := o.mayManageClient(r.Context(), t.Org, t.Person, t.Provider.App)
	if err != nil {
		return linkTarget{}, web.Abortf(
			http.StatusInternalServerError, "failed to check manage: %w", err)
	}
	if !manage {
		return linkTarget{}, web.Abortf(http.StatusForbidden, msgAdminMustSetUp)
	}
	return t, nil
}

// clientPage shows whether the org has its own client for the provider's app,
// and the fields to enter one. It changes nothing.
func (o *OAuthServer) clientPage(r *web.Request) *web.Response {
	ctx := r.Context()
	q := r.URL.Query()
	t, stop := o.checkClient(r, q)
	if stop != nil {
		return stop
	}
	current, own, err := o.credentials.OrgClientFor(ctx, t.Org, t.Provider.App)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to get client: %w", err)
	}
	set := map[string]bool{}
	if own {
		names, err := o.storedSecrets(ctx, t.Org, current.ID)
		if err != nil {
			return web.Abortf(
				http.StatusInternalServerError, "failed to read client secrets: %w", err)
		}
		for _, name := range names {
			set[name] = true
		}
	}
	fields := []clientField{}
	for _, f := range credentialFields(t.Provider.ClientForm.Fields()) {
		fields = append(fields, clientField{credentialField: f, Set: f.Secret && set[f.Name]})
	}
	props := o.linkProps(ctx, clientPagePath, q, t)
	props["app"] = t.Provider.App
	props["fields"] = fields
	// Where the vendor's app must send people back to.
	props["redirectUris"] = []string{
		o.issuer + credentialCallbackPath, o.issuer + mcpgateway.OAuthCallbackPath,
	}
	if own {
		props["current"] = currentClient{ClientID: current.ClientID}
	}
	failed, ok := r.Session().Value[clientError](clientErrorKey)
	if ok && failed.Provider == t.Provider.ID && failed.Org == t.Org && failed.Person == t.Person {
		props["error"] = failed.Message
		props["values"] = failed.Values
		props["inUse"] = failed.InUse
	}
	return inertia.Render("connections/client", props)
}

// clientPageSubmit saves the org's client, or cancels. It acts as the person
// in the URL, and runs every check of the page again.
func (o *OAuthServer) clientPageSubmit(r *web.Request) *web.Response {
	ctx := r.Context()
	q := r.URL.Query()
	t, stop := o.checkClient(r, q)
	if stop != nil {
		return stop
	}
	form, err := r.Bind[clientPageForm]()
	if err != nil {
		// Not web.Fail: its errors are named after the form's fields, which this
		// page doesn't show.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	if form.Cancel {
		return o.finish(t.ReturnTo, credentials.Connection{}, returnCancelled)
	}
	// Where a failed submit goes: the page again, for the same person.
	q.Set("login_hint", t.Person.String())
	page := clientPagePath + "?" + q.Encode()
	// Only the client form's fields are read from the body.
	values := map[string]string{}
	for _, f := range t.Provider.ClientForm.Fields() {
		if v, ok := form.Values[f.Name]; ok {
			values[f.Name] = v
		}
	}
	failed := clientError{Values: publicValues(t.Provider.ClientForm.Fields(), values)}
	client, err := t.Provider.ClientForm.Client(values)
	if err != nil {
		failed.Message = redact(err.Error(), values)
		return o.clientPageFailed(r, t, page, failed)
	}
	if client.Secrets[helpers.ClientSecretKey] == "" {
		kept, err := o.keepsClientSecret(ctx, t, client.ID)
		if err != nil {
			return web.Abortf(
				http.StatusInternalServerError, "failed to read client: %w", err)
		}
		if !kept {
			failed.Message = msgClientSecretRequired
			return o.clientPageFailed(r, t, page, failed)
		}
	}
	_, err = o.credentials.PutClient(ctx, t.Org, credentials.NewClient{
		App: t.Provider.App, ClientID: client.ID, Secrets: client.Secrets,
		Config: client.Config, Actor: t.Person,
	})
	switch {
	case errors.Is(err, credentials.ErrClientInUse):
		names, err := o.clientUsers(ctx, t)
		if err != nil {
			return web.Abortf(
				http.StatusInternalServerError, "failed to list connections: %w", err)
		}
		failed.Message, failed.InUse = msgClientInUse, names
		return o.clientPageFailed(r, t, page, failed)
	case err != nil:
		slog.WarnContext(ctx, "save client from client page",
			"provider", t.Provider.ID, "error", redact(err.Error(), values))
		failed.Message = msgClientSave
		return o.clientPageFailed(r, t, page, failed)
	}
	// With no connection to name, the provider tells the app this was a save.
	return o.finish(t.ReturnTo, credentials.Connection{Provider: t.Provider.ID}, "")
}

// keepsClientSecret reports whether saving clientID with no client secret
// keeps one: the org's client has that ID, and its client secret can be read.
func (o *OAuthServer) keepsClientSecret(
	ctx context.Context, t linkTarget, clientID string,
) (bool, error) {
	current, own, err := o.credentials.OrgClientFor(ctx, t.Org, t.Provider.App)
	if err != nil || !own || current.ClientID != clientID {
		return false, err
	}
	names, err := o.storedSecrets(ctx, t.Org, current.ID)
	return slices.Contains(names, helpers.ClientSecretKey), err
}

// storedSecrets names the secrets stored with the org's client id. There are
// none when they can't be opened: entering them again repairs the client.
func (o *OAuthServer) storedSecrets(
	ctx context.Context, org syntax.DID, id credentials.ClientID,
) ([]string, error) {
	names, err := o.credentials.OrgClientSecretNames(ctx, org, id)
	if errors.Is(err, credentials.ErrSecretUnreadable) {
		slog.ErrorContext(ctx, "org client secrets are unreadable",
			"org", org, "client", id, "error", err)
		return nil, nil
	}
	return names, err
}

// clientUsers names the connections that use the org's client for t's app.
func (o *OAuthServer) clientUsers(
	ctx context.Context, t linkTarget,
) ([]string, error) {
	current, own, err := o.credentials.OrgClientFor(ctx, t.Org, t.Provider.App)
	if err != nil || !own {
		return nil, err
	}
	conns, err := o.credentials.ListClientConnections(ctx, t.Org, current.ID)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(conns))
	for i, c := range conns {
		names[i] = c.Name
	}
	return names, nil
}

// clientPageFailed sends the member back to page with what went wrong.
func (o *OAuthServer) clientPageFailed(
	r *web.Request, t linkTarget, page string, failed clientError,
) *web.Response {
	failed.Provider, failed.Org, failed.Person = t.Provider.ID, t.Org, t.Person
	r.Session().Flash(clientErrorKey, failed)
	return seeOther(page)
}
