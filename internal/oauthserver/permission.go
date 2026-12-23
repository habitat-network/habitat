package oauthserver

import (
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/scope"
)

// scopeStrategySelf stands in for the granting account when scopes are
// compared: a scope that leaves its authority unset means "self", and both
// sides of a comparison are about the same account, so any fixed DID works.
const scopeStrategySelf = syntax.DID("did:web:self.invalid")

// scopeStrategy reports whether the scopes in haystack together permit
// everything needle does. Scopes are compared by meaning rather than text:
// the group host narrows a session's scopes to its roles (see
// atgrp.AuthorizeGroupScopes), and each narrowed scope must still read as
// within what the client registered, or the session's refresh is refused.
// Scopes the scope package does not handle, such as atproto, match exactly.
func scopeStrategy(haystack []string, needle string) bool {
	if slices.Contains(haystack, needle) {
		return true
	}
	wanted, err := scope.Parse(needle, scopeStrategySelf)
	if err != nil {
		return false
	}
	return scope.Granted(haystack, scopeStrategySelf).AllowsAll(wanted)
}

// unscoped reports whether scopes, a personal token's, ask for no particular
// access: there are none, as MCP clients are told of none to request, or only
// ones that name nothing they grant. Any other scope, one that does not parse
// included, makes the token a narrowed one.
func unscoped(scopes []string) bool {
	return !slices.ContainsFunc(scopes, func(raw string) bool {
		return raw != scopeMCP && raw != "atproto" &&
			!strings.HasPrefix(raw, "transition:") &&
			// Retired, but still in tokens of clients that requested it.
			!strings.HasPrefix(raw, "org:")
	})
}
