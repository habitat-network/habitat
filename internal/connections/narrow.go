package connections

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// ErrNotOffered: the member chose a connection their consent entry did not
// offer.
var ErrNotOffered = errors.New("connections: connection not offered")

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

// Narrow returns g's granted scopes with its credential scopes narrowed to the
// member's choices, among what consent offers for org (see narrowCredentials).
func (s *Service) Narrow(
	ctx context.Context, org syntax.DID, g Grantable, chosen map[string][]string,
) ([]string, error) {
	entries, err := s.offeredEntries(ctx, org, g)
	if err != nil {
		return nil, err
	}
	return narrowCredentials(g.Granted, entries, chosen)
}

// narrowCredentials rewrites granted's credential scopes from the member's
// choices (provider to connection IDs; a provider absent from chosen has every
// connection its entry lists). A provider whose entry is not ready, or has no
// chosen connection, is left out. A scope the roles already narrowed to
// connections is never widened. It returns ErrNotOffered for a chosen
// ID the provider's entry does not list.
func narrowCredentials(
	granted []string, entries []Entry, chosen map[string][]string,
) ([]string, error) {
	byProvider := map[string]Entry{}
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
	byProvider map[string]Entry,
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
			return nil, fmt.Errorf("%w: %q for %s", ErrNotOffered, id, provider)
		}
	}
	if !ok || entry.State != EntryReady || g == nil {
		return nil, nil
	}
	if entry.MembersShare {
		// Naming the org connections would shut out the members' own, which
		// the scope has to cover as members share them.
		return g.raws, nil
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
