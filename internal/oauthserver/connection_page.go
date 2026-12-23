package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

// connectPagePath is the page an app links to so that a member connects an
// account. Its parameters are a public contract for apps.
const connectPagePath = "/ui/connections/connect"

// What the connection page says when a link fails a check.
const (
	msgConnectorUnavailable = "This connector isn't available."
	// msgNoSuchOrg is the same for an org that doesn't exist as for one the
	// person isn't in, so a link can't tell them which it is.
	msgNoSuchOrg        = "We couldn't find that organization, or you are not a member of it."
	msgAdminMustConnect = "An admin of this organization must connect this."
	msgBadOwner         = "This link doesn't say who the connection is for."
	msgNoSuchConnection = "We couldn't find that connection."
	msgNoClient         = "This connector isn't set up for this organization yet."
	msgBadForm          = "We couldn't read that form."
)

// How a visit with no app to return to ends. A connect that failed says
// msgCredentialConnect.
const (
	msgConnected     = "Done. You can close this tab."
	msgCancelled     = "Cancelled. You can close this tab."
	msgConnectDenied = "The connection was refused."
	msgSignInExpired = "This sign-in expired. Start again from the app."
)

// connectErrorKey is the session flash key of a connectError.
const connectErrorKey = "connectError"

// connectionOwner is whom a connection is for.
type connectionOwner string

const (
	ownerOrg    connectionOwner = "org"
	ownerMember connectionOwner = "member"
)

// connectTarget is a connection-page link once every check has passed.
type connectTarget struct {
	Person    syntax.DID
	Org       syntax.DID
	Owner     connectionOwner
	Provider  credentials.Provider
	Reconnect credentials.ConnectionID // "" for a new connection
	ReturnTo  string                   // validated, or ""
	Option    credentials.ConnectOption
}

// member is the member the connection belongs to, "" for the org's own.
func (t connectTarget) member() syntax.DID {
	if t.Owner == ownerMember {
		return t.Person
	}
	return ""
}

// checkConnect runs checks 1 to 8 of the spec, in order, on the link's
// parameters. A non-nil response means stop and send it.
func (o *OAuthServer) checkConnect(r *web.Request, q url.Values) (connectTarget, *web.Response) {
	ctx := r.Context()
	// Nothing about the link is judged, or shown, until a person is chosen.
	person, stop := o.pickAccount(r)
	if stop != nil {
		return connectTarget{}, stop
	}
	unavailable := web.Abortf(http.StatusNotFound, msgConnectorUnavailable)
	if o.credentials == nil {
		return connectTarget{}, unavailable
	}
	provider, ok := o.credentials.Provider(credentials.ProviderID(q.Get("provider")))
	if !ok || provider.Private {
		return connectTarget{}, unavailable
	}
	org, stop := o.memberOrg(ctx, q.Get("org"), person)
	if stop != nil {
		return connectTarget{}, stop
	}
	target := connectTarget{
		Person: person, Org: org, Provider: provider,
		Owner:     connectionOwner(q.Get("owner")),
		Reconnect: credentials.ConnectionID(q.Get("reconnect")),
	}
	if stop := o.requireOwner(ctx, target); stop != nil {
		return connectTarget{}, stop
	}
	if stop := o.requireReconnectable(ctx, target); stop != nil {
		return connectTarget{}, stop
	}
	target.ReturnTo = o.validReturn(ctx, org, q.Get("client_id"), q.Get("return_to"))
	option, err := o.credentials.ConnectOptionFor(ctx, org, provider.ID)
	switch {
	case errors.Is(err, credentials.ErrNoClient):
		return connectTarget{}, web.Abortf(http.StatusConflict, msgNoClient)
	case err != nil:
		return connectTarget{}, web.Abortf(
			http.StatusInternalServerError, "failed to get connect option: %w", err)
	}
	target.Option = option
	return target, nil
}

// memberOrg is raw as an org that person is a member of.
func (o *OAuthServer) memberOrg(
	ctx context.Context, raw string, person syntax.DID,
) (syntax.DID, *web.Response) {
	refuse := web.Abortf(http.StatusNotFound, msgNoSuchOrg)
	org, err := syntax.ParseDID(raw)
	if err != nil {
		return "", refuse
	}
	member, err := o.groups.IsMember(ctx, org, person)
	if err != nil {
		// An org pear has never heard of fails here, and must look like any
		// other org the person isn't in.
		slog.WarnContext(ctx, "check membership for connection page", "org", org, "err", err)
		return "", refuse
	}
	if !member {
		return "", refuse
	}
	return org, nil
}

// requireOwner refuses unless the person may connect for the owner the link
// names. Any member may connect their own account.
func (o *OAuthServer) requireOwner(ctx context.Context, t connectTarget) *web.Response {
	switch t.Owner {
	case ownerMember:
		return nil
	case ownerOrg:
		manage, err := o.groups.AllowsCredential(
			ctx, t.Org, t.Person, string(t.Provider.ID), "", scope.CredentialManage)
		if err != nil {
			return web.Abortf(http.StatusInternalServerError, "failed to check manage: %w", err)
		}
		if !manage {
			return web.Abortf(http.StatusForbidden, msgAdminMustConnect)
		}
		return nil
	}
	return web.Abortf(http.StatusBadRequest, msgBadOwner)
}

// requireReconnectable refuses a reconnect of anything but a connection of
// the link's provider and owner.
func (o *OAuthServer) requireReconnectable(ctx context.Context, t connectTarget) *web.Response {
	if t.Reconnect == "" {
		return nil
	}
	refuse := web.Abortf(http.StatusNotFound, msgNoSuchConnection)
	c, err := o.credentials.GetConnection(ctx, t.Org, t.Reconnect)
	switch {
	case errors.Is(err, credentials.ErrNotFound):
		return refuse
	case err != nil:
		return web.Abortf(http.StatusInternalServerError, "failed to get connection: %w", err)
	case c.Provider != t.Provider.ID || c.Member != t.member():
		return refuse
	}
	return nil
}

// The props of the connection page.
type connectPerson struct {
	DID    syntax.DID `json:"did"`
	Handle string     `json:"handle"`
}

type connectOrg struct {
	DID  syntax.DID `json:"did"`
	Name string     `json:"name"`
}

type connectProvider struct {
	ID   credentials.ProviderID `json:"id"`
	Name string                 `json:"name"`
}

// connectError is what the connection page shows of a submit that failed.
type connectError struct {
	Message string `json:"message"`
	// Values are the submitted fields that aren't secret.
	Values map[string]string `json:"values"`
}

// connectPageForm is the connect page's POST body; the link's parameters
// stay in the query string.
type connectPageForm struct {
	Name   string            `json:"name"`
	Cancel bool              `json:"cancel"`
	Values map[string]string `json:"values"` // secrets: never echoed
}

// connectPage shows what a link asks to connect, and as whom. It changes
// nothing.
func (o *OAuthServer) connectPage(r *web.Request) *web.Response {
	ctx := r.Context()
	q := r.URL.Query()
	t, stop := o.checkConnect(r, q)
	if stop != nil {
		return stop
	}

	// The form posts back this query, so the submit acts as the person shown.
	q.Set("login_hint", t.Person.String())
	query := q.Encode()
	// Without the hint, or signing out would ask for whoever just left.
	self := withLoginHint(connectPagePath+"?"+query, "")

	using := "habitat"
	if t.Provider.App != "" {
		_, own, err := o.credentials.OrgClientFor(ctx, t.Org, t.Provider.App)
		if err != nil {
			return web.Abortf(http.StatusInternalServerError, "failed to get client: %w", err)
		}
		if own {
			using = "org"
		}
	}
	name := ""
	if t.Reconnect == "" {
		names, err := o.freeNames(ctx, t.Org, t.member(), string(t.Provider.ID))
		if err != nil {
			return web.Abortf(
				http.StatusInternalServerError, "failed to list connections: %w", err)
		}
		if len(names) > 0 {
			name = names[0]
		}
	}
	providerName := t.Provider.Name
	if providerName == "" {
		providerName = string(t.Provider.ID)
	}
	fields := []credentialField{}
	for _, f := range t.Option.Fields {
		fields = append(fields, credentialField{
			Name: f.Name, Label: f.Label, Secret: f.Secret, Optional: f.Optional,
		})
	}
	returnHost := ""
	if u, err := url.Parse(t.ReturnTo); err == nil {
		returnHost = u.Host
	}
	props := inertia.Props{
		"person":     connectPerson{DID: t.Person, Handle: o.handleOf(ctx, t.Person)},
		"org":        connectOrg{DID: t.Org, Name: o.orgName(ctx, t.Org)},
		"provider":   connectProvider{ID: t.Provider.ID, Name: providerName},
		"owner":      t.Owner,
		"using":      using,
		"reconnect":  t.Reconnect != "",
		"name":       name,
		"kind":       t.Option.Kind,
		"fields":     fields,
		"returnHost": returnHost,
		"query":      query,
		"self":       self,
		"switchAccount": sessionChoosePath + "?" + url.Values{
			"return": {self},
		}.Encode(),
	}
	if failed, ok := r.Session().Value[connectError](connectErrorKey); ok {
		props["error"] = failed.Message
		props["values"] = failed.Values
	}
	return inertia.Render("connections/connect", props)
}

// connectPageSubmit connects what a link asks for, or cancels. It acts as the
// person in the URL, and runs every check of the page again.
func (o *OAuthServer) connectPageSubmit(r *web.Request) *web.Response {
	q := r.URL.Query()
	t, stop := o.checkConnect(r, q)
	if stop != nil {
		return stop
	}
	form, err := r.Bind[connectPageForm]()
	if err != nil {
		// Not web.Fail, which would flash the submitted secrets to the session.
		return web.Abortf(http.StatusBadRequest, msgBadForm)
	}
	if form.Cancel {
		return o.finish(t.ReturnTo, credentials.Connection{}, returnCancelled)
	}
	// Where a failed submit goes: the page again, for the same person.
	q.Set("login_hint", t.Person.String())
	page := connectPagePath + "?" + q.Encode()
	if t.Option.Kind != credentials.ConnectForm {
		return o.connectPageFailed(r, t, page, form.Values, credentials.ErrNotSupported)
	}
	in := credentials.ConnectInput{
		Org: t.Org, Member: t.member(), Provider: t.Provider.ID,
		Reconnect: t.Reconnect, Actor: t.Person,
	}
	if t.Reconnect == "" {
		in.Name = form.Name
	}
	conn, err := o.credentials.ConnectWithForm(r.Context(), in, form.Values)
	if err != nil {
		return o.connectPageFailed(r, t, page, form.Values, err)
	}
	return o.finish(t.ReturnTo, conn, "")
}

// connectPageFailed sends the member back to page with what went wrong and
// the values they submitted that aren't secret.
func (o *OAuthServer) connectPageFailed(
	r *web.Request,
	t connectTarget,
	page string,
	values map[string]string,
	err error,
) *web.Response {
	slog.WarnContext(r.Context(), "connect from connection page",
		"provider", t.Provider.ID, "error", redact(err.Error(), values))
	// Only the provider's fields say what is secret, so others are dropped.
	kept := map[string]string{}
	for _, f := range t.Option.Fields {
		if v, ok := values[f.Name]; ok && !f.Secret {
			kept[f.Name] = v
		}
	}
	r.Session().Flash(connectErrorKey, connectError{
		Message: connectFailure(err, values), Values: kept,
	})
	return seeOther(page)
}

// finish ends a connection-page visit: at returnTo if set, else on pear.
func (o *OAuthServer) finish(
	returnTo string, conn credentials.Connection, code returnCode,
) *web.Response {
	if returnTo != "" {
		// The app is another origin, which Inertia's XHR must not follow.
		return inertia.Location(finishURL(returnTo, conn.ID, conn.Provider, code))
	}
	done := func(message string) *web.Response {
		return inertia.Render("connections/done", inertia.Props{"message": message})
	}
	switch code {
	case "":
		return done(msgConnected)
	case returnCancelled:
		return done(msgCancelled)
	case returnDenied:
		return web.Abortf(http.StatusBadRequest, msgConnectDenied)
	case returnExpired:
		return web.Abortf(http.StatusBadRequest, msgSignInExpired)
	case returnFailed:
	}
	return web.Abortf(http.StatusBadRequest, msgCredentialConnect)
}

// orgName is how a page names org: its display name, else its handle.
func (o *OAuthServer) orgName(ctx context.Context, org syntax.DID) string {
	about, err := o.groups.About(ctx, org)
	if err != nil {
		slog.WarnContext(ctx, "get org profile for connection page", "org", org, "err", err)
	}
	if err != nil || about.DisplayName == "" {
		return o.handleOf(ctx, org)
	}
	return about.DisplayName
}
