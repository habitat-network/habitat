package connections

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

// The states of an Entry.
const (
	EntryReady        = "ready"
	EntryNeedsSetup   = "needsSetup"
	EntryNeedsManager = "needsManager"
	EntryUnavailable  = "unavailable"
)

// noteSetUpInSettings is the note of a provider only a manager can set up.
const noteSetUpInSettings = "Set this provider up in settings first."

// noteProviderCannot is the note of a provider that serves none of the
// actions the app asked for.
const noteProviderCannot = "This provider can't do what the app asked."

// Entry is what the consent page shows of one requested provider.
type Entry struct {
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
	Connections []EntryConnection `json:"connections"`
	// MembersShare: the app reads with members' own accounts too, as each
	// member shares theirs with the org's connectors, so the provider serves
	// the app without an org connection.
	MembersShare bool `json:"membersShare,omitempty"`
	// Connect is set when the member holds manage and can connect the
	// provider here: the first connection, or another one.
	Connect *EntryConnect `json:"connect,omitempty"`
}

// EntryConnection is an org connection the member may choose.
type EntryConnection struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Account is the vendor account the connection signed in as, "" if the
	// provider reports none.
	Account string `json:"account"`
}

// EntryConnect is how a missing connection can be made in place.
type EntryConnect struct {
	Kind   string       `json:"kind"`
	Fields []EntryField `json:"fields,omitempty"`
}

// EntryField is a field of the form that makes a connection.
type EntryField struct {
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

// Entries is offeredEntries for org's member authorizer to consent to, with how
// to connect each provider they manage.
func (s *Service) Entries(
	ctx context.Context, org, authorizer syntax.DID, g Grantable,
) ([]Entry, error) {
	entries, err := s.offeredEntries(ctx, org, g)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if err := s.offerConnect(ctx, org, authorizer, &entries[i]); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

// offeredEntries builds one entry per requested provider, sorted by provider,
// with the connections the member may choose among.
func (s *Service) offeredEntries(
	ctx context.Context, org syntax.DID, g Grantable,
) ([]Entry, error) {
	entries := []Entry{}
	if s.store == nil {
		return entries, nil
	}
	_, withheld := credentialsByProvider(g.Withheld)
	for provider, w := range withheld {
		entries = append(entries, Entry{
			Scope: w.raw, Provider: provider,
			ProviderName: s.store.ProviderName(credentials.ProviderID(provider)),
			Actions:      []string{},
			State:        EntryUnavailable, Connections: []EntryConnection{},
		})
	}
	order, granted := credentialsByProvider(g.Granted)
	if len(order) > 0 {
		conns, err := s.store.ListConnections(ctx, org, "")
		if err != nil {
			return nil, fmt.Errorf("list connections: %w", err)
		}
		for _, provider := range order {
			entries = append(entries, s.grantedEntry(provider, granted[provider], conns))
		}
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		return strings.Compare(a.Provider, b.Provider)
	})
	return entries, nil
}

// grantedEntry is the entry of a provider whose scopes the authorizer's roles
// hold, from the org's connections.
func (s *Service) grantedEntry(
	provider string, g *grantedCredentials, conns []credentials.Connection,
) Entry {
	entry := Entry{
		Scope: g.raw, Provider: provider,
		ProviderName: s.store.ProviderName(credentials.ProviderID(provider)),
		Actions:      []string{},
		Connections:  []EntryConnection{},
	}
	var actions []scope.CredentialAction
	for _, action := range consentActions {
		if g.allowsAny(action) {
			if s.store.Supports(
				credentials.ProviderID(provider),
				credentials.Action(action),
			) {
				actions = append(actions, action)
				entry.Actions = append(entry.Actions, string(action))
			}
		}
	}
	if len(actions) == 0 {
		entry.State = EntryUnavailable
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
				EntryConnection{ID: string(c.ID), Name: c.Name, Account: c.Account})
		}
	}
	entry.MembersShare = slices.Contains(actions, scope.CredentialProxy) &&
		s.membersShare(provider, g)
	entry.State = EntryNeedsManager
	if len(entry.Connections) > 0 || entry.MembersShare {
		entry.State = EntryReady
	}
	return entry
}

// membersShare reports whether an app granted g on provider may use the
// connections members share: only proxying does (see credentials.Provider), and
// only a scope that names no connection covers them.
func (s *Service) membersShare(provider string, g *grantedCredentials) bool {
	p, ok := s.store.Provider(credentials.ProviderID(provider))
	return ok && p.Shareable && g.everyConnection(scope.CredentialProxy)
}

// offerConnect adds to entry how authorizer may connect its provider here, the
// first connection or another one, if they manage it.
func (s *Service) offerConnect(
	ctx context.Context, org, authorizer syntax.DID, entry *Entry,
) error {
	if entry.State == EntryUnavailable {
		return nil
	}
	provider, ready := entry.Provider, entry.State == EntryReady
	manage, err := s.roles.AllowsCredential(
		ctx, org, authorizer, provider, "", scope.CredentialManage)
	if err != nil {
		return fmt.Errorf("check manage on %s: %w", provider, err)
	}
	if !manage {
		return nil
	}
	option, err := s.store.ConnectOptionFor(ctx, org, credentials.ProviderID(provider))
	switch {
	case err == nil:
		if !ready {
			entry.State = EntryNeedsSetup
		}
		entry.Connect = &EntryConnect{Kind: string(option.Kind)}
		for _, f := range option.Fields {
			entry.Connect.Fields = append(entry.Connect.Fields, EntryField{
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
