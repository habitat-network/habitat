package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/inertia"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

const (
	// connectionPagePath is the page an app links to so a member can connect
	// an account. Its query is a public contract for apps (see connectLink).
	connectionPagePath = "/ui/connections/connect"
	// connectionDonePath is where the page ends when the link named no
	// return address pear could check.
	connectionDonePath = "/ui/connections/done"
	// connectionErrorKey is the session flash key of a connectionError.
	connectionErrorKey = "connectionError"
)

// msgConnectionLink is the error page of a link that names a provider, org
// or connection the person can't use. It says the same whichever it was, so
// the page does not tell whether an org or connection exists.
const msgConnectionLink = "This link can't be used to connect an account. " +
	"Go back to the app you came from and try again."

// connectionOwner is who a connection is for.
type connectionOwner string

const (
	ownerOrg    connectionOwner = "org"
	ownerMember connectionOwner = "member"
)

// connectCode is the error a connection page returns to the app with.
type connectCode string

const (
	codeCancelled connectCode = "cancelled"
	codeDenied    connectCode = "denied" // the vendor refused
	codeExpired   connectCode = "expired"
	codeFailed    connectCode = "failed"
)

// connectOutcome is how a connection page ended.
type connectOutcome struct {
	Connection credentials.ConnectionID `json:"c,omitempty"`
	Provider   credentials.ProviderID   `json:"p"`
	Error      connectCode              `json:"e,omitempty"`
}

// connectLink is the connection page's link. Every field is a hint: pear
// checks each against the signed-in person (see checkConnectLink).
type connectLink struct {
	Provider  string `json:"provider"`
	Org       string `json:"org"`
	Owner     string `json:"owner"`
	Reconnect string `json:"reconnect"`
	ClientID  string `json:"client_id"`
	ReturnTo  string `json:"return_to"`
	LoginHint string `json:"login_hint"`
	// Share "1" ticks the share box by default.
	Share string `json:"share"`
	// LoginHost is where to sign in instead of the provider's usual host (a
	// Salesforce sandbox's), for a provider that allows a choice.
	LoginHost string `json:"login_host"`
}

func linkFromQuery(q url.Values) connectLink {
	return connectLink{
		Provider:  q.Get("provider"),
		Org:       q.Get("org"),
		Owner:     q.Get("owner"),
		Reconnect: q.Get("reconnect"),
		ClientID:  q.Get("client_id"),
		ReturnTo:  q.Get("return_to"),
		LoginHint: q.Get("login_hint"),
		Share:     q.Get("share"),
		LoginHost: q.Get("login_host"),
	}
}

// path is the page's URL for the link.
func (l connectLink) path() string {
	q := url.Values{}
	for k, v := range map[string]string{
		"provider": l.Provider, "org": l.Org, "owner": l.Owner,
		"reconnect": l.Reconnect, "client_id": l.ClientID, "return_to": l.ReturnTo,
		"login_hint": l.LoginHint, "share": l.Share, "login_host": l.LoginHost,
	} {
		if v != "" {
			q.Set(k, v)
		}
	}
	return connectionPagePath + "?" + q.Encode()
}

// connectSubmit is the connection page's form: its link, and what the
// member entered.
type connectSubmit struct {
	Provider  string `json:"provider"`
	Org       string `json:"org"`
	Owner     string `json:"owner"`
	Reconnect string `json:"reconnect"`
	ClientID  string `json:"client_id"`
	ReturnTo  string `json:"return_to"`
	LoginHint string `json:"login_hint"`
	Share     string `json:"share"`
	LoginHost string `json:"login_host"`

	Name string `json:"name"`
	// Shared lets the org's connectors read with a member's connection.
	Shared bool `json:"shared"`
	// Values are a form provider's fields. Secret ones are never sent back.
	Values map[string]string `json:"values"`
}

func (s connectSubmit) link() connectLink {
	return connectLink{
		Provider: s.Provider, Org: s.Org, Owner: s.Owner, Reconnect: s.Reconnect,
		ClientID: s.ClientID, ReturnTo: s.ReturnTo, LoginHint: s.LoginHint, Share: s.Share,
		LoginHost: s.LoginHost,
	}
}

// connectionError is what the page shows of a submit that failed, with the
// non-secret values to fill back in.
type connectionError struct {
	Message string            `json:"message"`
	Name    string            `json:"name"`
	Values  map[string]string `json:"values"`
}

// connectTarget is a link that passed every check.
type connectTarget struct {
	person    syntax.DID
	org       syntax.DID
	owner     connectionOwner
	member    syntax.DID // "" for an org connection
	provider  credentials.Provider
	reconnect credentials.ConnectionID
	// returnTo is the app's checked return address, "" for pear's Done page.
	returnTo string
	option   credentials.ConnectOption
	// loginHost is where the member signs in, "" for the provider's usual
	// host. The page shows it, and connecting uses it.
	loginHost string
}

// checkConnectLink runs the connection page's checks, in order. A non-nil
// response means show it instead: sign-in, the wrong-person page, a notice,
// or the error page.
func (o *OAuthServer) checkConnectLink(
	r *web.Request, link connectLink,
) (connectTarget, *web.Response) {
	ctx := r.Context()
	// 1. Signed in.
	person, ok := o.currentPerson(r)
	if !ok {
		return connectTarget{}, leave(r, signInPath(link.path(), link.LoginHint),
			seeOther(signInPath(link.path(), link.LoginHint)))
	}
	// 2. The person the link is for.
	if hinted := o.hintedPerson(ctx, link.LoginHint); hinted != "" && hinted != person {
		return connectTarget{}, inertia.Render("connections/wrong-person", inertia.Props{
			"signedInAs": o.displayName(r, person),
			"linkFor":    o.displayName(r, hinted),
			// Sign out, then sign in as the link's person and come back.
			"switchTo": signInPath(link.path(), hinted.String()),
		})
	}
	notValid := web.Abortf(http.StatusNotFound, msgConnectionLink)
	// 3. Provider.
	if o.credentials == nil || o.credentialProviders == nil {
		return connectTarget{}, notValid
	}
	providerID := credentials.ProviderID(link.Provider)
	provider, ok := o.credentialProviders.Get(providerID)
	if !ok || provider.Private || !o.credentialProviders.Requestable(providerID) {
		return connectTarget{}, notValid
	}
	// Whoever wrote the link chose the login host.
	loginHost := strings.ToLower(link.LoginHost)
	if loginHost != "" &&
		(provider.CheckLoginHost == nil || provider.CheckLoginHost(loginHost) != nil) {
		return connectTarget{}, notValid
	}
	// 4. Org: the person is a member, checked live.
	org, err := syntax.ParseDID(link.Org)
	if err != nil {
		return connectTarget{}, notValid
	}
	member, err := o.groups.IsMember(ctx, org, person)
	if err != nil {
		return connectTarget{}, web.Abortf(
			http.StatusInternalServerError, "failed to check membership: %w", err)
	}
	if !member || org == person {
		return connectTarget{}, notValid
	}
	t := connectTarget{person: person, org: org, provider: provider, loginHost: loginHost}
	// 5. Permission.
	switch connectionOwner(link.Owner) {
	case ownerOrg:
		t.owner = ownerOrg
		manage, err := o.groups.AllowsCredential(
			ctx, org, person, link.Provider, "", scope.CredentialManage)
		if err != nil {
			return connectTarget{}, web.Abortf(
				http.StatusInternalServerError, "failed to check roles: %w", err)
		}
		if !manage {
			return connectTarget{}, o.connectionNotice(r, t, "adminRequired").
				WithStatus(http.StatusForbidden)
		}
	case ownerMember:
		// Any member may connect their own account, which only pear's
		// gateways, and connectors they share it with, use on their behalf.
		t.owner, t.member = ownerMember, person
	default:
		return connectTarget{}, notValid
	}
	// 6. Reconnect.
	if link.Reconnect != "" {
		c, err := o.credentials.GetConnection(ctx, org, credentials.ConnectionID(link.Reconnect))
		if err != nil || c.Provider != providerID || c.Member != t.member {
			return connectTarget{}, notValid
		}
		t.reconnect = c.ID
		if t.loginHost == "" && provider.CheckLoginHost != nil {
			t.loginHost = c.Params[credentials.LoginHostParam]
		}
	}
	// 7. Return: dropped, never an error, when it can't be checked.
	t.returnTo = o.checkedReturnTo(ctx, org, link.ClientID, link.ReturnTo)
	// 8. Client.
	if t.member != "" {
		t.option, err = o.credentials.MemberConnectOptionFor(ctx, org, providerID)
	} else {
		t.option, err = o.credentials.ConnectOptionFor(ctx, org, providerID)
	}
	switch {
	case errors.Is(err, credentials.ErrNoClient):
		return connectTarget{}, o.connectionNotice(r, t, "notSetUp")
	case err != nil:
		return connectTarget{}, web.Abortf(
			http.StatusInternalServerError, "failed to find how to connect: %w", err)
	}
	return t, nil
}

// hintedPerson is the DID a link's login_hint names, or "" for none or one
// that doesn't resolve: it is only a hint.
func (o *OAuthServer) hintedPerson(ctx context.Context, hint string) syntax.DID {
	if hint == "" {
		return ""
	}
	if did, err := syntax.ParseDID(hint); err == nil {
		return did
	}
	did, err := o.resolveLoginHint(ctx, hint)
	if err != nil {
		return ""
	}
	return did
}

// checkedReturnTo returns returnTo if the org already uses the app clientID
// names (it has an app-access record) and returnTo has the origin of one of
// that client's registered redirect URIs. Anyone can register a client with
// any redirect URIs, so the client alone would prove nothing.
func (o *OAuthServer) checkedReturnTo(
	ctx context.Context, org syntax.DID, clientID, returnTo string,
) string {
	if clientID == "" || returnTo == "" {
		return ""
	}
	ret, err := url.Parse(returnTo)
	if err != nil || !webOrigin(ret) {
		return ""
	}
	uses, err := o.groups.HasAppAccess(ctx, org, clientID)
	if err != nil {
		slog.WarnContext(ctx, "check app access", "error", err)
		return ""
	}
	if !uses {
		return ""
	}
	client, err := o.storage.GetClient(ctx, clientID)
	if err != nil {
		return ""
	}
	for _, raw := range client.GetRedirectURIs() {
		u, err := url.Parse(raw)
		if err == nil && webOrigin(u) &&
			strings.EqualFold(u.Scheme, ret.Scheme) && strings.EqualFold(u.Host, ret.Host) {
			return ret.String()
		}
	}
	return ""
}

// webOrigin reports whether u is an absolute http(s) URL with a host and no
// credentials.
func webOrigin(u *url.URL) bool {
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "https" || scheme == "http") && u.Host != "" && u.User == nil
}

// connectionNotice is the page for a link that is fine but can't be
// followed now: kind "adminRequired" (owner=org without manage) or
// "notSetUp" (a redirect provider with no client for the org).
func (o *OAuthServer) connectionNotice(r *web.Request, t connectTarget, kind string) *web.Response {
	return inertia.Render("connections/notice", inertia.Props{
		"kind":         kind,
		"signedInAs":   o.displayName(r, t.person),
		"providerName": providerName(t.provider),
		"orgName":      o.orgName(r.Context(), t.org),
	})
}

func providerName(p credentials.Provider) string {
	if p.Name != "" {
		return p.Name
	}
	return string(p.ID)
}

// orgName is the org's display name, or its DID.
func (o *OAuthServer) orgName(ctx context.Context, org syntax.DID) string {
	if about, err := o.groups.About(ctx, org); err == nil && about.DisplayName != "" {
		return about.DisplayName
	}
	return org.String()
}

// connectionField is one of a form provider's fields.
type connectionField struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional"`
}

// connectionPage shows the member what they are about to connect. It changes
// nothing.
func (o *OAuthServer) connectionPage(r *web.Request) *web.Response {
	link := linkFromQuery(r.URL.Query())
	t, stop := o.checkConnectLink(r, link)
	if stop != nil {
		return stop
	}
	ctx := r.Context()
	name := string(t.provider.ID)
	if t.reconnect == "" {
		names, err := o.freeNames(ctx, t.org, t.member, string(t.provider.ID))
		if err != nil {
			return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
		}
		if len(names) > 0 {
			name = names[0]
		}
	}
	using, err := o.usingClient(ctx, t)
	if err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to list clients: %w", err)
	}
	fields := []connectionField{}
	if t.option.Kind == credentials.ConnectForm {
		for _, f := range t.option.Fields {
			fields = append(fields, connectionField{
				Name: f.Name, Label: f.Label, Secret: f.Secret, Optional: f.Optional,
			})
		}
	}
	props := inertia.Props{
		"link":       link,
		"signedInAs": o.displayName(r, t.person),
		// Signing out returns to sign-in, and then back here.
		"signOutReturn": signInPath(link.path(), ""),
		"provider":      string(t.provider.ID),
		"providerName":  providerName(t.provider),
		"orgName":       o.orgName(ctx, t.org),
		"owner":         string(t.owner),
		"reconnect":     t.reconnect != "",
		"kind":          string(t.option.Kind),
		"using":         using,
		"fields":        fields,
		"name":          name,
		// Only a new member connection of a Shareable provider may be shared.
		"shareable":  t.member != "" && t.provider.Shareable && t.reconnect == "",
		"share":      link.Share == "1",
		"loginHost":  t.loginHost,
		"returnHost": returnHost(t.returnTo),
		"cancel": finishURL(
			t.returnTo,
			connectOutcome{Provider: t.provider.ID, Error: codeCancelled},
		),
	}
	if failed, ok := r.Session().Value[connectionError](connectionErrorKey); ok {
		props["error"] = failed
	}
	return inertia.Render("connections/connect", props)
}

// usingClient says whose app a redirect provider signs in through: "org"
// for the org's own client, "habitat" for Habitat's, "" for a form or a
// provider with no app.
func (o *OAuthServer) usingClient(ctx context.Context, t connectTarget) (string, error) {
	if t.option.Kind != credentials.ConnectRedirect || t.provider.App == "" {
		return "", nil
	}
	clients, err := o.credentials.ListClients(ctx, t.org)
	if err != nil {
		return "", err
	}
	for _, c := range clients {
		if c.App == t.provider.App && c.Name == "" {
			return "org", nil
		}
	}
	return "habitat", nil
}

func returnHost(returnTo string) string {
	if u, err := url.Parse(returnTo); err == nil && returnTo != "" {
		return u.Host
	}
	return ""
}

// connectionSubmit connects the account the page shows, after checking the
// link again.
func (o *OAuthServer) connectionSubmit(r *web.Request) *web.Response {
	form, err := r.Bind[connectSubmit]()
	if err != nil {
		return web.Fail(err)
	}
	link := form.link()
	t, stop := o.checkConnectLink(r, link)
	if stop != nil {
		return stop
	}
	ctx := r.Context()
	in := credentials.ConnectInput{
		Org: t.org, Member: t.member, Provider: t.provider.ID,
		Reconnect: t.reconnect, Actor: t.person,
		// credentials refuses Shared on any other connection.
		Shared: form.Shared && t.member != "" && t.provider.Shareable && t.reconnect == "",
	}
	if t.loginHost != "" {
		in.Params = credentials.Params{credentials.LoginHostParam: t.loginHost}
	}
	names := []string{""}
	if t.reconnect == "" {
		if name := strings.TrimSpace(form.Name); name != "" {
			names = []string{name}
		} else if names, err = o.freeNames(ctx, t.org, t.member, string(t.provider.ID)); err != nil {
			return web.Abortf(http.StatusInternalServerError, "failed to list connections: %w", err)
		}
		if len(names) == 0 {
			return o.connectionFailed(r, link, t, form, credentials.ErrNameTaken)
		}
	}
	if t.option.Kind == credentials.ConnectRedirect {
		in.Name = names[0]
		return o.startPageRedirect(r, link, t, form, in)
	}
	lastErr := credentials.ErrNameTaken
	var made credentials.Connection
	for _, name := range names {
		in.Name = name
		made, lastErr = o.credentials.ConnectWithForm(ctx, in, form.Values)
		// A name taken since freeNames looked is raced; try the next.
		if !errors.Is(lastErr, credentials.ErrNameTaken) {
			break
		}
	}
	if lastErr != nil {
		return o.connectionFailed(r, link, t, form, lastErr)
	}
	return o.finishPage(r, t.returnTo, connectOutcome{Connection: made.ID, Provider: t.provider.ID})
}

// startPageRedirect sends the member to the provider to connect, to come
// back to pear's credential callback (see finishPageConnection).
func (o *OAuthServer) startPageRedirect(
	r *web.Request, link connectLink, t connectTarget, form connectSubmit,
	in credentials.ConnectInput,
) *web.Response {
	ctx := r.Context()
	authURL, err := o.credentials.StartConnection(ctx, in, o.issuer+credentialCallbackPath)
	if err != nil {
		return o.connectionFailed(r, link, t, form, err)
	}
	state := ""
	if u, err := url.Parse(authURL); err == nil {
		state = u.Query().Get("state")
	}
	if state == "" {
		return web.Abortf(http.StatusInternalServerError, "provider returned no state")
	}
	if err := o.flows.saveCredentialState(ctx, flowOwner(r), state, credentialFlow{
		Provider: string(t.provider.ID),
		Page:     &pageReturn{Org: t.org, Owner: t.owner, ReturnTo: t.returnTo},
	}); err != nil {
		return web.Abortf(http.StatusInternalServerError, "failed to save connect state: %w", err)
	}
	return leave(r, authURL, seeOther(authURL))
}

// connectionFailed shows the page again with what went wrong and the
// non-secret values. Neither the message nor the log repeats a secret.
func (o *OAuthServer) connectionFailed(
	r *web.Request, link connectLink, t connectTarget, form connectSubmit, err error,
) *web.Response {
	msg := msgCredentialConnect
	if errors.Is(err, credentials.ErrNameTaken) {
		msg = "A connection with this name already exists."
	} else if _, words, ok := strings.Cut(err.Error(), submitFormPrefix); ok {
		msg = redact(words, form.Values)
	}
	slog.WarnContext(r.Context(), "connect credential on the connection page",
		"provider", t.provider.ID, "error", redact(err.Error(), form.Values))
	kept := map[string]string{}
	for _, f := range t.option.Fields {
		if !f.Secret {
			if v, ok := form.Values[f.Name]; ok {
				kept[f.Name] = v
			}
		}
	}
	r.Session().Flash(connectionErrorKey, connectionError{
		Message: msg, Name: strings.TrimSpace(form.Name), Values: kept,
	})
	return seeOther(link.path())
}

// finishPageConnection finishes, at pear's credential callback, a
// connection the member started on the connection page, for the person the
// session belongs to now. A reload lands where the first visit did and
// connects nothing.
func (o *OAuthServer) finishPageConnection(
	r *web.Request, state string, flow credentialFlow,
) *web.Response {
	page := flow.Page
	if flow.Used {
		if page.Outcome != nil {
			return o.finishPage(r, page.ReturnTo, *page.Outcome)
		}
		return o.finishPage(r, page.ReturnTo, connectOutcome{
			Provider: credentials.ProviderID(flow.Provider), Error: codeFailed,
		})
	}
	outcome := o.completePageConnection(r, state, flow)
	flow.Used = true
	page.Outcome = &outcome
	if err := o.flows.keepCredentialState(r.Context(), flowOwner(r), state, flow); err != nil {
		slog.WarnContext(r.Context(), "keep connection page outcome", "error", err)
	}
	return o.finishPage(r, page.ReturnTo, outcome)
}

// completePageConnection completes the provider's callback r.
func (o *OAuthServer) completePageConnection(
	r *web.Request, state string, flow credentialFlow,
) connectOutcome {
	ctx := r.Context()
	query := r.URL.Query()
	provider := credentials.ProviderID(flow.Provider)
	fail := func(code connectCode) connectOutcome {
		return connectOutcome{Provider: provider, Error: code}
	}
	// The sign-in may have reached its limit while the member was at the
	// vendor. The flow record outlives it, so they still go back.
	person, ok := o.currentPerson(r)
	if !ok {
		return fail(codeExpired)
	}
	if query.Get("error") != "" {
		return fail(codeDenied)
	}
	org := flow.Page.Org
	member, err := o.groups.IsMember(ctx, org, person)
	if err != nil || !member {
		return fail(codeFailed)
	}
	if flow.Page.Owner == ownerOrg {
		manage, err := o.groups.AllowsCredential(
			ctx, org, person, flow.Provider, "", scope.CredentialManage)
		if err != nil || !manage {
			return fail(codeFailed)
		}
	}
	// The store refuses a caller other than the one who started the flow.
	made, err := o.credentials.CompleteConnection(ctx, person, state, query)
	if err != nil {
		slog.WarnContext(ctx, "complete connection page credential",
			"provider", provider, "error", err)
		return fail(codeFailed)
	}
	return connectOutcome{Connection: made.ID, Provider: provider}
}

// finishPage ends the connection page: back to the app's checked return
// address with the outcome, else pear's Done page, or the error page.
func (o *OAuthServer) finishPage(
	r *web.Request, returnTo string, outcome connectOutcome,
) *web.Response {
	if returnTo == "" && outcome.Error != "" {
		return web.Abortf(http.StatusBadRequest, "%s", msgConnectOutcome[outcome.Error])
	}
	loc := finishURL(returnTo, outcome)
	if returnTo == "" {
		// pear's own page: an Inertia visit follows the redirect itself.
		return seeOther(loc)
	}
	return leave(r, loc, seeOther(loc))
}

// msgConnectOutcome is the error page of an outcome with no app to return
// to.
var msgConnectOutcome = map[connectCode]string{
	codeCancelled: "Nothing was connected.",
	codeDenied:    "The account was not connected: the provider refused.",
	codeExpired:   "Your sign-in expired before the account was connected. Try again.",
	codeFailed:    msgCredentialConnect,
}

// finishURL is where an outcome sends the member: returnTo with
// connection= and provider= or error= added, or pear's Done page.
func finishURL(returnTo string, outcome connectOutcome) string {
	if returnTo == "" {
		q := url.Values{}
		if outcome.Connection != "" {
			q.Set("provider", string(outcome.Provider))
		}
		if len(q) == 0 {
			return connectionDonePath
		}
		return connectionDonePath + "?" + q.Encode()
	}
	u, err := url.Parse(returnTo)
	if err != nil {
		return connectionDonePath
	}
	q := u.Query()
	if outcome.Error != "" {
		q.Set("error", string(outcome.Error))
	} else {
		q.Set("connection", string(outcome.Connection))
		q.Set("provider", string(outcome.Provider))
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// connectionDonePage is pear's own end of the connection page, for a link
// with no return address it could check.
func (o *OAuthServer) connectionDonePage(r *web.Request) *web.Response {
	props := inertia.Props{"providerName": ""}
	if o.credentialProviders != nil {
		if p, ok := o.credentialProviders.Get(
			credentials.ProviderID(r.URL.Query().Get("provider")),
		); ok && !p.Private {
			props["providerName"] = providerName(p)
		}
	}
	return inertia.Render("connections/done", props)
}
