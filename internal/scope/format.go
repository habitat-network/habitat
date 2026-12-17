package scope

import (
	"slices"

	"github.com/bluesky-social/indigo/atproto/auth"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Format writes scopes, granted by self, as wire scopes that parse back to
// no more than them. Every wire space: scope carries a record operation, so
// a space management operation is written only alongside a record operation
// on the same spaces, and never adds a read to express it.
func Format(scopes []Scope, self syntax.DID) []string {
	manage := make(map[Space]bool)
	for _, s := range scopes {
		if space, ok := s.(Space); ok && space.Manage {
			manage[space] = true
		}
	}
	out := make(map[string]bool)
	var credentials []Credential
	for _, s := range scopes {
		var perm auth.Permission
		switch s := s.(type) {
		case RPC:
			perm = auth.Permission{
				Resource: "rpc", Endpoint: []string{string(s.Method)}, Audience: string(s.Aud),
			}
		case Space:
			if s.Manage {
				continue
			}
			perm = auth.Permission{
				Resource: "space", SpaceType: string(s.Type), Action: []string{string(s.Action)},
			}
			if s.Authority != Selector(self.String()) {
				perm.Authority = string(s.Authority)
			}
			if s.Key != Any {
				perm.SpaceKey = string(s.Key)
			}
			if s.Collection != Declared && !s.Action.isRead() {
				perm.Collection = []string{string(s.Collection)}
			}
			for _, verb := range recordActions[1:] {
				if managed(manage, Space{
					Type: s.Type, Authority: s.Authority, Key: s.Key,
					Action: verb, Manage: true,
				}) {
					perm.Manage = append(perm.Manage, string(verb))
				}
			}
		case Credential:
			credentials = append(credentials, s)
			continue
		default:
			continue
		}
		out[perm.ScopeString()] = true
	}
	for _, s := range formatCredentials(credentials) {
		out[s] = true
	}
	formatted := make([]string, 0, len(out))
	for scope := range out {
		formatted = append(formatted, scope)
	}
	slices.Sort(formatted)
	return formatted
}

// managed reports whether a management operation on want's exact selectors,
// or on wildcards of them, is in manage.
func managed(manage map[Space]bool, want Space) bool {
	for _, typ := range [2]Selector{want.Type, Any} {
		for _, authority := range [2]Selector{want.Authority, Any} {
			for _, key := range [2]Selector{want.Key, Any} {
				if manage[Space{
					Type: typ, Authority: authority, Key: key,
					Action: want.Action, Manage: true,
				}] {
					return true
				}
			}
		}
	}
	return false
}
