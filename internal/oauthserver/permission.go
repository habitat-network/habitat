package oauthserver

import (
	"slices"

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
