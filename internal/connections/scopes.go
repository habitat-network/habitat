package connections

import (
	"fmt"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/scope"
)

// credentialScopePrefix starts every credential scope.
const credentialScopePrefix = "credential:"

// scopeStrategySelf stands in for the granting account when scopes are parsed.
// Credential scopes name no account, so any fixed DID works.
const scopeStrategySelf = syntax.DID("did:web:self.invalid")

// CheckRequested returns an error naming the first requested credential scope
// an app may not ask for. Without providers, that is any credential scope.
func (s *Service) CheckRequested(scopes []string) error {
	return validateCredentialScopes(s.providers, scopes)
}

// validateCredentialScopes returns an error naming the first requested
// credential scope an app may not ask for: one that is malformed, names every
// provider, asks to manage, narrows to a connection, or names a provider that
// is not requestable. Other scopes are not its concern.
func validateCredentialScopes(providers Providers, requested []string) error {
	for _, raw := range requested {
		if !strings.HasPrefix(raw, credentialScopePrefix) {
			continue
		}
		parsed, err := scope.Parse(raw, scopeStrategySelf)
		if err != nil {
			return fmt.Errorf("credential scope %q is not valid: %w", raw, err)
		}
		for _, p := range parsed {
			c, ok := p.(scope.Credential)
			if !ok || !c.Requestable() ||
				providers == nil || !providers.Requestable(credentials.ProviderID(c.Provider)) {
				return fmt.Errorf("credential scope %q may not be requested", raw)
			}
		}
	}
	return nil
}

// credentialProviders returns the providers a credential scope names, or none
// if raw is not a credential scope or does not parse.
func credentialProviders(raw string) []string {
	if !strings.HasPrefix(raw, credentialScopePrefix) {
		return nil
	}
	parsed, err := scope.Parse(raw, scopeStrategySelf)
	if err != nil {
		return nil
	}
	var providers []string
	for _, p := range parsed {
		if c, ok := p.(scope.Credential); ok && !slices.Contains(providers, string(c.Provider)) {
			providers = append(providers, string(c.Provider))
		}
	}
	return providers
}

// Withheld returns the requested credential scopes whose provider no granted
// scope names.
func Withheld(requested, granted []string) []string {
	held := map[string]bool{}
	for _, raw := range granted {
		for _, provider := range credentialProviders(raw) {
			held[provider] = true
		}
	}
	var withheld []string
	for _, raw := range requested {
		providers := credentialProviders(raw)
		if len(providers) > 0 &&
			!slices.ContainsFunc(providers, func(p string) bool { return held[p] }) {
			withheld = append(withheld, raw)
		}
	}
	return withheld
}

// WithoutCredentials returns scopes less every credential scope.
func WithoutCredentials(scopes []string) []string {
	if scopes == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(scopes), func(raw string) bool {
		return strings.HasPrefix(raw, credentialScopePrefix)
	})
}
