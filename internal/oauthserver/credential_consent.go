package oauthserver

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

// Credentials is what consent, the connection page and the client page need
// from the credential store.
type Credentials interface {
	ListConnections(ctx context.Context, org, member syntax.DID) ([]credentials.Connection, error)
	GetConnection(
		ctx context.Context, org syntax.DID, id credentials.ConnectionID,
	) (credentials.Connection, error)
	Provider(id credentials.ProviderID) (credentials.Provider, bool)
	// OrgClientFor is the org's own client for app, if it has registered one.
	OrgClientFor(
		ctx context.Context, org syntax.DID, app credentials.AppID,
	) (credentials.OrgClient, bool, error)
	ConnectOptionFor(
		ctx context.Context, org syntax.DID, provider credentials.ProviderID,
	) (credentials.ConnectOption, error)
	Supports(provider credentials.ProviderID, action credentials.Action) bool
	// ProviderName is the provider's display name, or "" for an unknown one.
	ProviderName(provider credentials.ProviderID) string
	ConnectWithForm(
		ctx context.Context, in credentials.ConnectInput, values map[string]string,
	) (credentials.Connection, error)
	StartConnection(
		ctx context.Context, in credentials.ConnectInput, redirectURI string,
	) (string, error)
	CompleteConnection(
		ctx context.Context, caller syntax.DID, state string, callback url.Values,
	) (credentials.Connection, error)
	// AppProviders are the providers one client of app serves.
	AppProviders(app credentials.AppID) []credentials.Provider
	PutClient(
		ctx context.Context, org syntax.DID, in credentials.NewClient,
	) (credentials.OrgClient, error)
	ListClientConnections(
		ctx context.Context, org syntax.DID, id credentials.ClientID,
	) ([]credentials.Connection, error)
	OrgClientSecretNames(
		ctx context.Context, org syntax.DID, id credentials.ClientID,
	) ([]string, error)
}

// WithCredentials sets the store consent lists an org's connections from.
// Without it consent builds no credential entries, so no credential scope is
// granted.
func WithCredentials(c Credentials) Option {
	return func(o *OAuthServer) { o.credentials = c }
}

// The states of a credentialEntry.
const (
	entryReady        = "ready"
	entryNeedsSetup   = "needsSetup"
	entryNeedsManager = "needsManager"
	entryUnavailable  = "unavailable"
)

// noteSetUpInSettings is the note of a provider only a manager can set up.
const noteSetUpInSettings = "Set this provider up in settings first."

// noteProviderCannot is the note of a provider that serves none of the
// actions the app asked for.
const noteProviderCannot = "This provider can't do what the app asked."

// errUnknownConnection: the member chose a connection their consent entry did
// not offer.
var errUnknownConnection = errors.New("oauthserver: connection not offered")

// credentialEntry is what the consent page shows of one requested provider.
type credentialEntry struct {
	// Scope is the first credential scope granted for the provider, which is
	// the one requested unless the member's roles narrowed it.
	Scope    string `json:"scope"`
	Provider string `json:"provider"`
	// ProviderName is the provider's display name, "" if it is unknown.
	ProviderName string `json:"providerName"`
	// Actions are the actions that can be granted.
	Actions []string `json:"actions"`
	State   string   `json:"state"`
	Note    string   `json:"note,omitempty"`
	// Connections are the org connections the member may choose among.
	Connections []credentialConnection `json:"connections"`
	// Connect is set when the member holds manage and can connect the
	// provider here: the first connection, or another one.
	Connect *credentialConnect `json:"connect,omitempty"`
}

type credentialConnection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Account is the vendor account the connection signed in as, "" if the
	// provider reports none.
	Account string `json:"account"`
}

// credentialConnect is how a missing connection can be made in place.
type credentialConnect struct {
	Kind   string            `json:"kind"`
	Fields []credentialField `json:"fields,omitempty"`
}

type credentialField struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional"`
}

// consentActions are the actions an app may be granted, in the order
// [scope.Format] writes them.
var consentActions = []scope.CredentialAction{
	scope.CredentialProxy, scope.CredentialToken, scope.CredentialVerify,
}

// grantedCredentials is the credential scopes granted for one provider.
type grantedCredentials struct {
	raw   string   // the first scope granted
	raws  []string // every scope granted, as written
	perms []scope.Credential
}

// allows reports whether the granted scopes permit action on connection.
func (g grantedCredentials) allows(connection string, action scope.CredentialAction) bool {
	return slices.ContainsFunc(g.perms, func(c scope.Credential) bool {
		return c.Action == action &&
			(c.Connection == scope.Any || string(c.Connection) == connection)
	})
}

// allowsAny reports whether the granted scopes permit action on any
// connection at all.
func (g grantedCredentials) allowsAny(action scope.CredentialAction) bool {
	return slices.ContainsFunc(g.perms, func(c scope.Credential) bool { return c.Action == action })
}

// asRequested reports whether the granted scopes name no connection and only
// actions in actions, so are the scopes as the app requested them.
func (g grantedCredentials) asRequested(actions []string) bool {
	return !slices.ContainsFunc(g.perms, func(c scope.Credential) bool {
		return c.Connection != scope.Any || !slices.Contains(actions, string(c.Action))
	})
}

// everyConnection reports whether the granted scopes permit action on every
// connection, as opposed to named ones.
func (g grantedCredentials) everyConnection(action scope.CredentialAction) bool {
	return slices.ContainsFunc(g.perms, func(c scope.Credential) bool {
		return c.Action == action && c.Connection == scope.Any
	})
}

// credentialsByProvider groups the credential scopes in scopes by provider,
// in the order the providers first appear.
func credentialsByProvider(scopes []string) ([]string, map[string]*grantedCredentials) {
	var order []string
	byProvider := map[string]*grantedCredentials{}
	for _, raw := range scopes {
		if !strings.HasPrefix(raw, credentialScopePrefix) {
			continue
		}
		parsed, err := scope.Parse(raw, scopeStrategySelf)
		if err != nil {
			continue
		}
		for _, p := range parsed {
			c, ok := p.(scope.Credential)
			if !ok {
				continue
			}
			provider := string(c.Provider)
			g := byProvider[provider]
			if g == nil {
				g = &grantedCredentials{raw: raw}
				byProvider[provider] = g
				order = append(order, provider)
			}
			if !slices.Contains(g.raws, raw) {
				g.raws = append(g.raws, raw)
			}
			g.perms = append(g.perms, c)
		}
	}
	return order, byProvider
}

// credentialEntries is offeredEntries for org's member authorizer to consent
// to, with how to connect each provider they manage.
func (o *OAuthServer) credentialEntries(
	ctx context.Context, org, authorizer syntax.DID, g grantable,
) ([]credentialEntry, error) {
	entries, err := o.offeredEntries(ctx, org, g)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if err := o.offerConnect(ctx, org, authorizer, &entries[i]); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// offeredEntries builds one entry per requested provider, sorted by provider,
// with the connections the member may choose among.
func (o *OAuthServer) offeredEntries(
	ctx context.Context, org syntax.DID, g grantable,
) ([]credentialEntry, error) {
	entries := []credentialEntry{}
	if o.credentials == nil {
		return entries, nil
	}
	_, withheld := credentialsByProvider(g.Withheld)
	for provider, w := range withheld {
		entries = append(entries, credentialEntry{
			Scope: w.raw, Provider: provider,
			ProviderName: o.credentials.ProviderName(credentials.ProviderID(provider)),
			Actions:      []string{},
			State:        entryUnavailable, Connections: []credentialConnection{},
		})
	}
	order, granted := credentialsByProvider(g.Granted)
	if len(order) > 0 {
		conns, err := o.credentials.ListConnections(ctx, org, "")
		if err != nil {
			return nil, fmt.Errorf("list connections: %w", err)
		}
		for _, provider := range order {
			entries = append(entries, o.grantedEntry(provider, granted[provider], conns))
		}
	}
	slices.SortFunc(entries, func(a, b credentialEntry) int {
		return strings.Compare(a.Provider, b.Provider)
	})
	return entries, nil
}

// grantedEntry is the entry of a provider whose scopes the authorizer's roles
// hold, from the org's connections.
func (o *OAuthServer) grantedEntry(
	provider string, g *grantedCredentials, conns []credentials.Connection,
) credentialEntry {
	entry := credentialEntry{
		Scope: g.raw, Provider: provider,
		ProviderName: o.credentials.ProviderName(credentials.ProviderID(provider)),
		Actions:      []string{},
		Connections:  []credentialConnection{},
	}
	var actions []scope.CredentialAction
	for _, action := range consentActions {
		if g.allowsAny(action) {
			if o.credentials.Supports(
				credentials.ProviderID(provider),
				credentials.Action(action),
			) {
				actions = append(actions, action)
				entry.Actions = append(entry.Actions, string(action))
			}
		}
	}
	if len(actions) == 0 {
		entry.State = entryUnavailable
		entry.Note = noteProviderCannot
		return entry
	}
	for _, c := range conns {
		if string(c.Provider) != provider || c.Status != credentials.StatusActive {
			continue
		}
		if slices.ContainsFunc(actions, func(a scope.CredentialAction) bool {
			return g.allows(string(c.ID), a)
		}) {
			entry.Connections = append(entry.Connections,
				credentialConnection{ID: string(c.ID), Name: c.Name, Account: c.Account})
		}
	}
	entry.State = entryNeedsManager
	if len(entry.Connections) > 0 {
		entry.State = entryReady
	}
	return entry
}

// offerConnect adds to entry how authorizer may connect its provider here, the
// first connection or another one, if they manage it.
func (o *OAuthServer) offerConnect(
	ctx context.Context, org, authorizer syntax.DID, entry *credentialEntry,
) error {
	if entry.State == entryUnavailable {
		return nil
	}
	provider, ready := entry.Provider, entry.State == entryReady
	manage, err := o.groups.AllowsCredential(
		ctx, org, authorizer, provider, "", scope.CredentialManage)
	if err != nil {
		return fmt.Errorf("check manage on %s: %w", provider, err)
	}
	if !manage {
		return nil
	}
	option, err := o.credentials.ConnectOptionFor(ctx, org, credentials.ProviderID(provider))
	switch {
	case err == nil:
		if !ready {
			entry.State = entryNeedsSetup
		}
		entry.Connect = &credentialConnect{Kind: string(option.Kind)}
		for _, f := range option.Fields {
			entry.Connect.Fields = append(entry.Connect.Fields, credentialField{
				Name: f.Name, Label: f.Label, Secret: f.Secret, Optional: f.Optional,
			})
		}
	case errors.Is(err, credentials.ErrNoClient):
		if !ready {
			entry.Note = noteSetUpInSettings
		}
	case errors.Is(err, credentials.ErrNotFound):
	default:
		return fmt.Errorf("connect option for %s: %w", provider, err)
	}
	return nil
}

// narrowCredentials rewrites granted's credential scopes from the member's
// choices (provider to connection IDs; a provider absent from chosen has every
// connection its entry lists). A provider whose entry is not ready, or has no
// chosen connection, is left out. A scope the roles already narrowed to
// connections is never widened. It returns errUnknownConnection for a chosen
// ID the provider's entry does not list.
func narrowCredentials(
	granted []string, entries []credentialEntry, chosen map[string][]string,
) ([]string, error) {
	byProvider := map[string]credentialEntry{}
	for _, e := range entries {
		byProvider[e.Provider] = e
	}
	_, held := credentialsByProvider(granted)
	var out []string
	done := map[string]bool{}
	for _, raw := range granted {
		providers := credentialProviders(raw)
		if len(providers) == 0 {
			out = append(out, raw)
			continue
		}
		for _, provider := range providers {
			if done[provider] {
				continue
			}
			done[provider] = true
			scopes, err := narrowProvider(provider, held[provider], byProvider, chosen)
			if err != nil {
				return nil, err
			}
			out = append(out, scopes...)
		}
	}
	return out, nil
}

// narrowProvider is the scopes granted for one provider after the member's
// choice.
func narrowProvider(
	provider string,
	g *grantedCredentials,
	byProvider map[string]credentialEntry,
	chosen map[string][]string,
) ([]string, error) {
	entry, ok := byProvider[provider]
	chose, chooses := chosen[provider]
	var offered []string
	for _, c := range entry.Connections {
		offered = append(offered, c.ID)
	}
	for _, id := range chose {
		if !slices.Contains(offered, id) {
			return nil, fmt.Errorf("%w: %q for %s", errUnknownConnection, id, provider)
		}
	}
	if !ok || entry.State != entryReady || g == nil {
		return nil, nil
	}
	selected := offered
	if chooses {
		selected = slices.DeleteFunc(slices.Clone(offered), func(id string) bool {
			return !slices.Contains(chose, id)
		})
	}
	if len(selected) == 0 {
		return nil, nil
	}
	all := len(selected) == len(offered)
	if all && g.asRequested(entry.Actions) {
		return g.raws, nil
	}
	var perms []scope.Scope
	for _, name := range entry.Actions {
		action := scope.CredentialAction(name)
		if all && g.everyConnection(action) {
			perms = append(perms, scope.Credential{
				Provider: scope.Selector(provider), Action: action, Connection: scope.Any,
			})
			continue
		}
		for _, id := range selected {
			if g.allows(id, action) {
				perms = append(perms, scope.Credential{
					Provider: scope.Selector(
						provider,
					),
					Action:     action,
					Connection: scope.Selector(id),
				})
			}
		}
	}
	return scope.Format(perms, ""), nil
}
