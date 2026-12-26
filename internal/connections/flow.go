package connections

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/habitat-network/habitat/internal/signin"
)

const (
	// flowNamespace is the keyval namespace holding connections in progress,
	// which the OAuth server's authorization requests share.
	flowNamespace = "oauth_flows"
	// flowTTL bounds how long connecting at a provider may take.
	flowTTL = 10 * time.Minute
)

// flowRecord is what every key stores: the value and the browser that owns it.
type flowRecord struct {
	Browser signin.BrowserID `json:"b"`
	Value   credentialFlow   `json:"v"`
}

func credentialStateKey(state string) string { return "cred:" + state }

// credentialFlow is a credential connection a member started at a provider
// during consent.
type credentialFlow struct {
	RequestKey string `json:"r"`
	Provider   string `json:"p"`
	// Return is the consent page's path. It is empty in a record from before
	// it was added; see returnPath.
	Return string `json:"t,omitempty"`
	// Used is set once the provider's redirect has come back, so a reload of
	// it is not taken for a new one.
	Used bool `json:"u,omitempty"`
}

// returnPath is the consent page the connection was started from.
func (f credentialFlow) returnPath() string {
	if f.Return != "" {
		return f.Return
	}
	return "/ui/login/consent?" + url.Values{"request": {f.RequestKey}}.Encode()
}

// saveCredentialState remembers that the browser started flow, which the
// provider's redirect returns as state.
func (s *Service) saveCredentialState(
	ctx context.Context, browser signin.BrowserID, state string, flow credentialFlow,
) error {
	if state == "" {
		return errors.New("credential provider returned no state")
	}
	return s.flows.Put(ctx, credentialStateKey(state),
		flowRecord{Browser: browser, Value: flow}, flowTTL)
}

// credentialState returns the connection state names, if this browser started
// it, and marks it used: the first call returns it with Used false, later
// ones with Used true.
func (s *Service) credentialState(
	ctx context.Context, browser signin.BrowserID, state string,
) (credentialFlow, bool) {
	if state == "" {
		return credentialFlow{}, false
	}
	var rec flowRecord
	if err := s.flows.Consume(ctx, credentialStateKey(state), &rec); err != nil {
		return credentialFlow{}, false
	}
	// Put it back: used if its owner is the one asking, so a reload finds it;
	// as it was otherwise, so a foreign tab that learned the state can't
	// burn the owner's.
	owner := rec.Browser == browser
	kept := rec
	kept.Value.Used = rec.Value.Used || owner
	if err := s.flows.Put(ctx, credentialStateKey(state), kept, flowTTL); err != nil {
		slog.WarnContext(ctx, "keep credential state", "error", err)
	}
	if !owner {
		return credentialFlow{}, false
	}
	return rec.Value, true
}
