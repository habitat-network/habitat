package connections

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/signin"
)

const (
	// flowNamespace is the keyval namespace holding connections in progress,
	// which the OAuth server's sign-ins in progress share.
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

// credentialFlow is a connection a member started at a provider, during
// consent or from the connection page.
type credentialFlow struct {
	RequestKey string `json:"r"`
	Provider   string `json:"p"`
	// Return is the consent page's path. It is empty in a record from before
	// it was added, and in one with a Page; see returnPath.
	Return string `json:"t,omitempty"`
	// Used is set once the provider's redirect has come back, so a reload of
	// it is not taken for a new one.
	Used bool `json:"u,omitempty"`
	// Page is set when the connection page started this, not consent.
	Page *pageFlow `json:"g,omitempty"`
}

// pageFlow is a connection the member started from the connection page.
type pageFlow struct {
	Person   syntax.DID      `json:"n"` // who started it
	Org      syntax.DID      `json:"o"`
	Owner    connectionOwner `json:"w"`
	ReturnTo string          `json:"t,omitempty"` // validated
	// Outcome is how the first visit to the callback ended, for a reload;
	// nil until it has.
	Outcome *pageOutcome `json:"e,omitempty"`
}

// pageOutcome is how a connection-page visit ended: with the connection made,
// or with the code saying why there is none.
type pageOutcome struct {
	Code       returnCode               `json:"c,omitempty"` // "" on success
	Connection credentials.ConnectionID `json:"i,omitempty"`
	Provider   credentials.ProviderID   `json:"p,omitempty"`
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

// setCredentialResult records how the callback of the connection-page flow
// under state ended.
func (s *Service) setCredentialResult(
	ctx context.Context, browser signin.BrowserID, state string, outcome pageOutcome,
) error {
	var rec flowRecord
	if err := s.flows.Get(ctx, credentialStateKey(state), &rec); err != nil {
		return fmt.Errorf("read connection-page flow: %w", err)
	}
	if rec.Browser != browser || rec.Value.Page == nil {
		return errors.New("no connection-page flow to record a result on")
	}
	rec.Value.Page.Outcome = &outcome
	return s.saveCredentialState(ctx, browser, state, rec.Value)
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
