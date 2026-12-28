// Package testutil fakes the credential store that connections uses.
package testutil

import (
	"context"
	"net/url"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
)

// Store is a credential store with the connections and connect options it is
// given. A provider supports every action but those in Unsupported[provider].
type Store struct {
	Conns   []credentials.Connection
	Options map[credentials.ProviderID]credentials.ConnectOption
	// MemberOptions are the options for a member's own connection, where they
	// differ from Options.
	MemberOptions map[credentials.ProviderID]credentials.ConnectOption
	OptionErrs    map[credentials.ProviderID]error
	Unsupported   map[credentials.ProviderID][]credentials.Action
	// Names are the providers' display names; a provider absent from it has
	// none.
	Names map[credentials.ProviderID]string
	// ProviderInfo are the registered providers.
	ProviderInfo map[credentials.ProviderID]credentials.Provider
	// OrgClients are the org's own clients, by app.
	OrgClients map[credentials.AppID]credentials.OrgClient
	// SecretNames are the secrets stored with each client.
	SecretNames map[credentials.ClientID][]string
	// ClientConns are the connections that use each client.
	ClientConns map[credentials.ClientID][]credentials.Connection
	// State records the connect calls and answers them; nil answers
	// ErrNotSupported.
	State *ConnectState
}

// ConnectState is what a Store does with connect calls.
type ConnectState struct {
	// FormErrs are returned by successive ConnectWithForm calls, a nil
	// entry succeeding; calls past the end succeed.
	FormErrs    []error
	StartURL    string
	StartErr    error
	CompleteErr error
	// OnComplete, when set, runs as a CompleteConnection call starts, which
	// then fails if its context is done.
	OnComplete func()

	Forms      []credentials.ConnectInput
	FormValues []map[string]string
	Starts     []credentials.ConnectInput
	Redirects  []string
	Completes  []CompleteCall
	Added      []credentials.Connection

	PutErr error
	Puts   []PutCall
}

// PutCall is one PutClient call.
type PutCall struct {
	Org syntax.DID
	In  credentials.NewClient
}

// CompleteCall is one CompleteConnection call.
type CompleteCall struct {
	Caller syntax.DID
	State  string
	Query  url.Values
}

func (f Store) ListConnections(
	_ context.Context, org, member syntax.DID,
) ([]credentials.Connection, error) {
	var out []credentials.Connection
	conns := slices.Clone(f.Conns)
	if f.State != nil {
		conns = append(conns, f.State.Added...)
	}
	for _, c := range conns {
		if c.Org == org && c.Member == member {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f Store) GetConnection(
	_ context.Context, org syntax.DID, id credentials.ConnectionID,
) (credentials.Connection, error) {
	for _, c := range f.Conns {
		if c.Org == org && c.ID == id {
			return c, nil
		}
	}
	return credentials.Connection{}, credentials.ErrNotFound
}

func (f Store) Provider(id credentials.ProviderID) (credentials.Provider, bool) {
	p, ok := f.ProviderInfo[id]
	return p, ok
}

func (f Store) AppProviders(app credentials.AppID) []credentials.Provider {
	var out []credentials.Provider
	for _, p := range f.ProviderInfo {
		if p.App == app && !p.Private {
			out = append(out, p)
		}
	}
	return out
}

func (f Store) OrgClientFor(
	_ context.Context, _ syntax.DID, app credentials.AppID,
) (credentials.OrgClient, bool, error) {
	c, ok := f.OrgClients[app]
	return c, ok, nil
}

func (f Store) PutClient(
	_ context.Context, org syntax.DID, in credentials.NewClient,
) (credentials.OrgClient, error) {
	if f.State == nil {
		return credentials.OrgClient{}, credentials.ErrNotSupported
	}
	f.State.Puts = append(f.State.Puts, PutCall{org, in})
	return credentials.OrgClient{}, f.State.PutErr
}

func (f Store) ListClientConnections(
	_ context.Context, _ syntax.DID, id credentials.ClientID,
) ([]credentials.Connection, error) {
	return f.ClientConns[id], nil
}

func (f Store) OrgClientSecretNames(
	_ context.Context, _ syntax.DID, id credentials.ClientID,
) ([]string, error) {
	return f.SecretNames[id], nil
}

func (f Store) ConnectOptionFor(
	_ context.Context, _ syntax.DID, provider credentials.ProviderID,
) (credentials.ConnectOption, error) {
	if err := f.OptionErrs[provider]; err != nil {
		return credentials.ConnectOption{}, err
	}
	return f.Options[provider], nil
}

func (f Store) MemberConnectOptionFor(
	ctx context.Context, org syntax.DID, provider credentials.ProviderID,
) (credentials.ConnectOption, error) {
	if option, ok := f.MemberOptions[provider]; ok {
		return option, nil
	}
	return f.ConnectOptionFor(ctx, org, provider)
}

func (f Store) ProviderName(provider credentials.ProviderID) string {
	return f.Names[provider]
}

func (f Store) Supports(provider credentials.ProviderID, action credentials.Action) bool {
	return !slices.Contains(f.Unsupported[provider], action)
}

func (f Store) ConnectWithForm(
	_ context.Context, in credentials.ConnectInput, values map[string]string,
) (credentials.Connection, error) {
	if f.State == nil {
		return credentials.Connection{}, credentials.ErrNotSupported
	}
	f.State.Forms = append(f.State.Forms, in)
	f.State.FormValues = append(f.State.FormValues, values)
	if n := len(f.State.Forms) - 1; n < len(f.State.FormErrs) && f.State.FormErrs[n] != nil {
		return credentials.Connection{}, f.State.FormErrs[n]
	}
	c := Conn(in.Org, "new"+in.Name, string(in.Provider))
	c.Name = in.Name
	f.State.Added = append(f.State.Added, c)
	return c, nil
}

func (f Store) StartConnection(
	_ context.Context, in credentials.ConnectInput, redirectURI string,
) (string, error) {
	if f.State == nil {
		return "", credentials.ErrNotSupported
	}
	f.State.Starts = append(f.State.Starts, in)
	f.State.Redirects = append(f.State.Redirects, redirectURI)
	return f.State.StartURL, f.State.StartErr
}

func (f Store) CompleteConnection(
	ctx context.Context, caller syntax.DID, state string, query url.Values,
) (credentials.Connection, error) {
	if f.State == nil {
		return credentials.Connection{}, credentials.ErrNotSupported
	}
	f.State.Completes = append(f.State.Completes, CompleteCall{caller, state, query})
	if f.State.OnComplete != nil {
		f.State.OnComplete()
	}
	if err := ctx.Err(); err != nil {
		return credentials.Connection{}, err
	}
	if f.State.CompleteErr != nil {
		return credentials.Connection{}, f.State.CompleteErr
	}
	if len(f.State.Starts) == 0 {
		return credentials.Connection{}, credentials.ErrFlowNotFound
	}
	started := f.State.Starts[len(f.State.Starts)-1]
	c := Conn(started.Org, "oauth1", string(started.Provider))
	f.State.Added = append(f.State.Added, c)
	return c, nil
}

// Conn is an active connection of org's, named after id.
func Conn(org syntax.DID, id, provider string) credentials.Connection {
	return credentials.Connection{
		ID: credentials.ConnectionID(id), Org: org, Provider: credentials.ProviderID(provider),
		Name: "name " + id, Status: credentials.StatusActive,
	}
}
