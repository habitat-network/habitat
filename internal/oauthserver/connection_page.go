package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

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

// errNameRequired is a new connection with no name. Its words aren't the
// member's to read, as the store's aren't.
var errNameRequired = errors.New("connection name is required")

// connectionOwner is whom a connection is for.
type connectionOwner string

const (
	ownerOrg    connectionOwner = "org"
	ownerMember connectionOwner = "member"
)

// linkTarget is what every page an app links to takes from its link, once
// checked.
type linkTarget struct {
	Person   syntax.DID
	Org      syntax.DID
	Provider credentials.Provider
	ReturnTo string // validated, or ""
}

// connectTarget is a connection-page link once every check has passed.
type connectTarget struct {
	linkTarget
	Owner     connectionOwner
	Reconnect credentials.ConnectionID // "" for a new connection
	Option    credentials.ConnectOption
}

// member is the member the connection belongs to, "" for the org's own.
func (t connectTarget) member() syntax.DID {
	if t.Owner == ownerMember {
		return t.Person
	}
	return ""
}

// checkLink runs checks 1 to 4 and 7 of the spec on the link's parameters: a
// person signed in, the provider, their membership of the org, and where to
// send them back. A non-nil response means stop and send it.
func (o *OAuthServer) checkLink(r *web.Request, q url.Values) (linkTarget, *web.Response) {
	ctx := r.Context()
	// Nothing about the link is judged, or shown, until a person is chosen.
	person, stop := o.pickAccount(r)
	if stop != nil {
		return linkTarget{}, stop
	}
	unavailable := web.Abortf(http.StatusNotFound, msgConnectorUnavailable)
	if o.credentials == nil {
		return linkTarget{}, unavailable
	}
	provider, ok := o.credentials.Provider(credentials.ProviderID(q.Get("provider")))
	if !ok || provider.Private {
		return linkTarget{}, unavailable
	}
	org, stop := o.memberOrg(ctx, q.Get("org"), person)
	if stop != nil {
		return linkTarget{}, stop
	}
	return linkTarget{
		Person: person, Org: org, Provider: provider,
		ReturnTo: o.validReturn(ctx, org, q.Get("client_id"), q.Get("return_to")),
	}, nil
}

// checkConnect runs checks 1 to 8 of the spec on the link's parameters. A
// non-nil response means stop and send it.
func (o *OAuthServer) checkConnect(r *web.Request, q url.Values) (connectTarget, *web.Response) {
	ctx := r.Context()
	link, stop := o.checkLink(r, q)
	if stop != nil {
		return connectTarget{}, stop
	}
	target := connectTarget{
		linkTarget: link,
		Owner:      connectionOwner(q.Get("owner")),
		Reconnect:  credentials.ConnectionID(q.Get("reconnect")),
	}
	if stop := o.requireOwner(ctx, target); stop != nil {
		return connectTarget{}, stop
	}
	if stop := o.requireReconnectable(ctx, target); stop != nil {
		return connectTarget{}, stop
	}
	option, err := o.credentials.ConnectOptionFor(ctx, link.Org, link.Provider.ID)
	switch {
	case errors.Is(err, credentials.ErrNoClient):
		return connectTarget{}, o.notSetUp(ctx, q, link)
	case err != nil:
		return connectTarget{}, web.Abortf(
			http.StatusInternalServerError, "failed to get connect option: %w", err)
	}
	target.Option = option
	return target, nil
}

// notSetUp refuses a link to connect a provider the org has no client for,
// with a link to the client page for whoever may use it.
func (o *OAuthServer) notSetUp(ctx context.Context, q url.Values, t linkTarget) *web.Response {
	refuse := web.Abortf(http.StatusConflict, msgNoClient)
	if t.Provider.ClientForm == nil {
		return refuse
	}
	manage, err := o.mayManageClient(ctx, t.Org, t.Person, t.Provider.App)
	if err != nil {
		slog.WarnContext(ctx, "check manage for client page link", "org", t.Org, "err", err)
	}
	if !manage {
		return refuse
	}
	query := url.Values{"provider": {string(t.Provider.ID)}, "org": {t.Org.String()}}
	if t.ReturnTo != "" {
		query.Set("client_id", q.Get("client_id"))
		query.Set("return_to", t.ReturnTo)
	}
	// web.Abortf's error page has no room for a link.
	return inertia.Render("Error", inertia.Props{
		"error":      map[string]any{"status": http.StatusConflict, "message": msgNoClient},
		"clientPage": withLoginHint(clientPagePath+"?"+query.Encode(), t.Person),
	}).WithStatus(http.StatusConflict)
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

// mayManage reports whether person may manage org's own connections of
// provider.
func (o *OAuthServer) mayManage(
	ctx context.Context, org, person syntax.DID, provider credentials.ProviderID,
) (bool, error) {
	return o.groups.AllowsCredential(
		ctx, org, person, string(provider), "", scope.CredentialManage)
}

// requireOwner refuses unless the person may connect for the owner the link
// names. Any member may connect their own account.
func (o *OAuthServer) requireOwner(ctx context.Context, t connectTarget) *web.Response {
	switch t.Owner {
	case ownerMember:
		return nil
	case ownerOrg:
		manage, err := o.mayManage(ctx, t.Org, t.Person, t.Provider.ID)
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
	// The link that failed. Another link's page doesn't show the failure.
	Provider credentials.ProviderID `json:"provider"`
	Org      syntax.DID             `json:"org"`
	Person   syntax.DID             `json:"person"`
	Owner    connectionOwner        `json:"owner"`

	Message string `json:"message"`
	// Name is the connection name the member typed.
	Name string `json:"name"`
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
	failed, ok := r.Session().Value[connectError](connectErrorKey)
	showFailure := ok && failed.Provider == t.Provider.ID &&
		failed.Org == t.Org && failed.Person == t.Person && failed.Owner == t.Owner
	if showFailure && t.Reconnect == "" && failed.Name != "" {
		name = failed.Name
	}
	props := o.linkProps(ctx, connectPagePath, q, t.linkTarget)
	props["owner"] = t.Owner
	props["using"] = using
	props["reconnect"] = t.Reconnect != ""
	props["name"] = name
	props["kind"] = t.Option.Kind
	props["fields"] = credentialFields(t.Option.Fields)
	if showFailure {
		props["error"] = failed.Message
		props["values"] = failed.Values
	}
	return inertia.Render("connections/connect", props)
}

// linkProps are the props of every page an app links to: who is acting, for
// which org and provider, and where they go next. It pins q to that person.
func (o *OAuthServer) linkProps(
	ctx context.Context, path string, q url.Values, t linkTarget,
) inertia.Props {
	// The form posts back this query, so the submit acts as the person shown.
	q.Set("login_hint", t.Person.String())
	query := q.Encode()
	// Without the hint, or signing out would ask for whoever just left.
	self := withLoginHint(path+"?"+query, "")
	providerName := t.Provider.Name
	if providerName == "" {
		providerName = string(t.Provider.ID)
	}
	returnHost := ""
	if u, err := url.Parse(t.ReturnTo); err == nil {
		returnHost = u.Host
	}
	return inertia.Props{
		"person":     connectPerson{DID: t.Person, Handle: o.handleOf(ctx, t.Person)},
		"org":        connectOrg{DID: t.Org, Name: o.orgName(ctx, t.Org)},
		"provider":   connectProvider{ID: t.Provider.ID, Name: providerName},
		"returnHost": returnHost,
		"query":      query,
		"self":       self,
		"switchAccount": sessionChoosePath + "?" + url.Values{
			"return": {self},
		}.Encode(),
	}
}

// credentialFields is fields as a page's props.
func credentialFields(fields []credentials.Field) []credentialField {
	out := []credentialField{}
	for _, f := range fields {
		out = append(out, credentialField{
			Name: f.Name, Label: f.Label, Secret: f.Secret, Optional: f.Optional,
		})
	}
	return out
}

// publicValues are the values of the fields that aren't secret. Only a field
// says what is secret, so values of no field are dropped.
func publicValues(fields []credentials.Field, values map[string]string) map[string]string {
	kept := map[string]string{}
	for _, f := range fields {
		if v, ok := values[f.Name]; ok && !f.Secret {
			kept[f.Name] = v
		}
	}
	return kept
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
	in := credentials.ConnectInput{
		Org: t.Org, Member: t.member(), Provider: t.Provider.ID,
		Reconnect: t.Reconnect, Actor: t.Person,
	}
	if t.Reconnect == "" {
		in.Name = form.Name
	}
	switch t.Option.Kind {
	case credentials.ConnectRedirect:
		// The store finds a taken name only when the vendor returns, too late
		// to pick another, so it is looked for first.
		if t.Reconnect == "" {
			// The store refuses an empty name only once the vendor returns, and
			// takes a blank one.
			if strings.TrimSpace(in.Name) == "" {
				return o.connectPageFailed(r, t, page, form, errNameRequired)
			}
			taken, err := o.nameTaken(r.Context(), t.Org, t.member(), in.Name)
			if err != nil {
				return web.Abortf(
					http.StatusInternalServerError, "failed to list connections: %w", err)
			}
			if taken {
				return o.connectPageFailed(r, t, page, form, credentials.ErrNameTaken)
			}
		}
		return o.startPageRedirect(r, t, in, form.Values)
	case credentials.ConnectForm:
	default:
		return o.connectPageFailed(r, t, page, form, credentials.ErrNotSupported)
	}
	conn, err := o.credentials.ConnectWithForm(r.Context(), in, form.Values)
	if err != nil {
		return o.connectPageFailed(r, t, page, form, err)
	}
	return o.finish(t.ReturnTo, conn, "")
}

// nameTaken reports whether one of member's connections in org is called
// name; member "" means the org's own.
func (o *OAuthServer) nameTaken(
	ctx context.Context, org, member syntax.DID, name string,
) (bool, error) {
	conns, err := o.credentials.ListConnections(ctx, org, member)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(conns, func(c credentials.Connection) bool {
		return c.Name == name
	}), nil
}

// startPageRedirect sends the member to the provider to connect what t asks
// for, remembering where they go afterwards. values are what they submitted,
// which the log may not repeat.
func (o *OAuthServer) startPageRedirect(
	r *web.Request,
	t connectTarget,
	in credentials.ConnectInput,
	values map[string]string,
) *web.Response {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to start session: %w", err)
	}
	authURL, err := o.credentials.StartConnection(ctx, in, o.issuer+credentialCallbackPath)
	if err != nil {
		slog.WarnContext(ctx, "start connection from connection page",
			"provider", t.Provider.ID, "error", redact(err.Error(), values))
		return o.finish(t.ReturnTo, credentials.Connection{}, returnFailed)
	}
	if err := o.flows.saveCredentialFlow(ctx, browser, stateOf(authURL), credentialFlow{
		Provider: string(t.Provider.ID),
		Page: &pageFlow{
			Person: t.Person, Org: t.Org, Owner: t.Owner, ReturnTo: t.ReturnTo,
		},
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return leave(r, authURL, seeOther(authURL))
}

// connectPageCallback finishes a connection started from the connection page,
// as the person who started it, whoever else is signed in.
func (o *OAuthServer) connectPageCallback(
	r *web.Request, browser BrowserID, state string, flow credentialFlow,
) *web.Response {
	page := flow.Page
	if flow.Used {
		// A reload, or a second hit: connect nothing, and answer as the first
		// visit did.
		if page.Outcome == nil {
			// The first visit hasn't ended, so there is nothing to report yet.
			return web.Abortf(http.StatusBadRequest, msgRequestExpired)
		}
		return o.finish(page.ReturnTo, credentials.Connection{
			ID: page.Outcome.Connection, Provider: page.Outcome.Provider,
		}, page.Outcome.Code)
	}
	conn, code := o.completePageConnection(r, credentials.ProviderID(flow.Provider), *page, state)
	if err := o.flows.setCredentialResult(r.Context(), browser, state, pageOutcome{
		Code: code, Connection: conn.ID, Provider: conn.Provider,
	}); err != nil {
		// Only a reload is the worse for it.
		slog.WarnContext(r.Context(), "keep connect result", "error", err)
	}
	return o.finish(page.ReturnTo, conn, code)
}

// completePageConnection completes the connection of provider that the
// provider's redirect r is for, as the person who started page. A non-empty
// code says why there is none.
func (o *OAuthServer) completePageConnection(
	r *web.Request, provider credentials.ProviderID, page pageFlow, state string,
) (credentials.Connection, returnCode) {
	ctx := r.Context()
	person := page.Person
	if !o.stillSignedIn(r, person) {
		return credentials.Connection{}, returnExpired
	}
	query := r.URL.Query()
	if query.Has("error") {
		// The provider's own words go nowhere: only the code does.
		if query.Get("error") == "access_denied" {
			return credentials.Connection{}, returnDenied
		}
		return credentials.Connection{}, returnFailed
	}
	// The person may have lost the right since they left for the provider.
	if code := o.stillMayConnect(ctx, provider, page); code != "" {
		return credentials.Connection{}, code
	}
	conn, err := o.credentials.CompleteConnection(ctx, person, state, query)
	if err != nil {
		// The error may quote the callback, whose code is a secret.
		slog.WarnContext(ctx, "complete connection from connection page",
			"error", redact(err.Error(), callbackSecrets(query)))
		return credentials.Connection{}, returnFailed
	}
	return conn, ""
}

// stillMayConnect runs the page's membership and role checks again for a
// connection of provider started as page says. A non-empty code refuses.
func (o *OAuthServer) stillMayConnect(
	ctx context.Context, provider credentials.ProviderID, page pageFlow,
) returnCode {
	allowed, err := o.groups.IsMember(ctx, page.Org, page.Person)
	if err == nil && allowed && page.Owner == ownerOrg {
		allowed, err = o.mayManage(ctx, page.Org, page.Person, provider)
	}
	switch {
	case err != nil:
		slog.WarnContext(ctx, "recheck permission for connect callback",
			"org", page.Org, "error", err)
		return returnFailed
	case !allowed:
		return returnDenied
	}
	return ""
}

// connectPageFailed sends the member back to page with what went wrong and
// what they typed that isn't secret.
func (o *OAuthServer) connectPageFailed(
	r *web.Request,
	t connectTarget,
	page string,
	form connectPageForm,
	err error,
) *web.Response {
	values := form.Values
	slog.WarnContext(r.Context(), "connect from connection page",
		"provider", t.Provider.ID, "error", redact(err.Error(), values))
	r.Session().Flash(connectErrorKey, connectError{
		Provider: t.Provider.ID, Org: t.Org, Person: t.Person, Owner: t.Owner,
		Message: connectFailure(err, values), Name: form.Name,
		Values: publicValues(t.Option.Fields, values),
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
	switch code {
	case "":
		return donePage("Done", msgConnected)
	case returnCancelled:
		return donePage("Cancelled", msgCancelled)
	case returnDenied:
		return web.Abortf(http.StatusBadRequest, msgConnectDenied)
	case returnExpired:
		return web.Abortf(http.StatusBadRequest, msgSignInExpired)
	case returnFailed:
	}
	return web.Abortf(http.StatusBadRequest, msgCredentialConnect)
}

// donePage says how a visit with no app to return to ended.
func donePage(heading, message string) *web.Response {
	return inertia.Render("connections/done", inertia.Props{
		"heading": heading, "message": message,
	})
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
