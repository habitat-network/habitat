package scope

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/auth"
)

// CredentialAction is what a credential: scope lets its holder do with a
// stored provider credential.
type CredentialAction string

const (
	CredentialProxy  CredentialAction = "proxy"
	CredentialToken  CredentialAction = "token"
	CredentialVerify CredentialAction = "verify"
	CredentialManage CredentialAction = "manage"
)

// credentialActions is every action, in the order [Format] writes them.
var credentialActions = []CredentialAction{
	CredentialProxy, CredentialToken, CredentialVerify, CredentialManage,
}

// Credential is one action on the credentials of one provider, for one
// connection or all of them. Provider and Connection are plain selectors: this
// package holds no provider list, so any non-empty domain parses.
type Credential struct {
	Provider   Selector // a provider ID (domain), or Any
	Action     CredentialAction
	Connection Selector // a connection ID, or Any
}

func (Credential) isScope() {}

// Requestable reports whether an app may ask for c: a named provider, not
// manage, every connection.
func (c Credential) Requestable() bool {
	return c.Provider != Any && c.Action != CredentialManage && c.Connection == Any
}

func (g Credential) covers(w Credential) bool {
	return g.Provider.covers(w.Provider) && g.Action == w.Action &&
		g.Connection.covers(w.Connection)
}

// AllowsCredential reports whether s permits action on connection of provider.
func (s Set) AllowsCredential(provider, connection string, action CredentialAction) bool {
	return s.Allows(Credential{
		Provider: Selector(provider), Action: action, Connection: Selector(connection),
	})
}

// GrantsCredential reports whether s permits action on some connection of
// provider, though maybe not on every one.
func (s Set) GrantsCredential(provider string, action CredentialAction) bool {
	return s.all || slices.ContainsFunc(s.scopes, func(held Scope) bool {
		c, ok := held.(Credential)
		return ok && c.Provider.covers(Selector(provider)) && c.Action == action
	})
}

// HoldsCredential reports whether s permits action on some connection of some
// provider.
func (s Set) HoldsCredential(action CredentialAction) bool {
	return s.all || slices.ContainsFunc(s.scopes, func(held Scope) bool {
		c, ok := held.(Credential)
		return ok && c.Action == action
	})
}

// parseCredential splits a credential: scope into one [Credential] per action
// and connection it names.
func parseCredential(generic *auth.GenericPermission) ([]Scope, error) {
	if generic.Positional == "" {
		return nil, fmt.Errorf("empty credential provider")
	}
	if generic.Positional != strings.ToLower(generic.Positional) {
		return nil, fmt.Errorf("credential provider %q is not lowercase", generic.Positional)
	}
	var actions []CredentialAction
	var connections []Selector
	for key, values := range generic.Params {
		switch key {
		case "action":
			for _, v := range values {
				action := CredentialAction(v)
				if !slices.Contains(credentialActions, action) {
					return nil, fmt.Errorf("unknown credential action %q", v)
				}
				if !slices.Contains(actions, action) {
					actions = append(actions, action)
				}
			}
		case "connection":
			for _, v := range values {
				if v == string(Any) {
					return nil, fmt.Errorf("connection %q is not a connection ID", v)
				}
				if !slices.Contains(connections, Selector(v)) {
					connections = append(connections, Selector(v))
				}
			}
		default:
			return nil, fmt.Errorf("unknown credential parameter %q", key)
		}
	}
	if len(actions) == 0 {
		actions = []CredentialAction{CredentialProxy}
	}
	if len(connections) == 0 {
		connections = []Selector{Any}
	}
	var out []Scope
	for _, action := range actions {
		for _, connection := range connections {
			out = append(out, Credential{
				Provider: Selector(generic.Positional), Action: action, Connection: connection,
			})
		}
	}
	return out, nil
}

// formatCredentials writes credentials as wire scopes: per provider, one
// scope for each set of connections that hold the same actions. A scope for
// every connection carries no connection parameter and absorbs the named
// connections with the same actions.
func formatCredentials(creds []Credential) []string {
	type key struct{ provider, connection Selector }
	held := make(map[key]map[CredentialAction]bool)
	var providers []Selector
	for _, c := range creds {
		k := key{c.Provider, c.Connection}
		if held[k] == nil {
			held[k] = make(map[CredentialAction]bool)
		}
		held[k][c.Action] = true
		if !slices.Contains(providers, c.Provider) {
			providers = append(providers, c.Provider)
		}
	}
	actionList := func(set map[CredentialAction]bool) string {
		var parts []string
		for _, a := range credentialActions {
			if set[a] {
				parts = append(parts, "action="+string(a))
			}
		}
		return strings.Join(parts, "&")
	}
	var out []string
	for _, provider := range providers {
		byActions := make(map[string][]string)
		everyConnection := ""
		if set, ok := held[key{provider, Any}]; ok {
			everyConnection = actionList(set)
			out = append(out, credentialString(provider, everyConnection, nil))
		}
		for k, set := range held {
			if k.provider != provider || k.connection == Any {
				continue
			}
			actions := actionList(set)
			if actions != everyConnection {
				byActions[actions] = append(byActions[actions], string(k.connection))
			}
		}
		for actions, connections := range byActions {
			slices.Sort(connections)
			out = append(out, credentialString(provider, actions, connections))
		}
	}
	return out
}

func credentialString(provider Selector, actions string, connections []string) string {
	s := "credential:" + string(provider) + "?" + actions
	for _, c := range connections {
		s += "&connection=" + url.QueryEscape(c)
	}
	return s
}
