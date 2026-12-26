package connections

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/signin"
)

const (
	// flowNamespace is the keyval namespace holding connections in progress.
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

// outcomeKey is apart from the flow's own key, which a second hit of the
// callback rewrites.
func outcomeKey(state string) string { return "ended:" + state }

// credentialFlow is a credential connection a member started at a provider.
type credentialFlow struct {
	Org syntax.DID `json:"o"`
	// Member is who started it, and who completes it.
	Member   syntax.DID `json:"m"`
	Provider string     `json:"p"`
	// Return is the path on pear to go back to.
	Return string `json:"t"`
	// Used is set once the provider's redirect has come back, so a reload of
	// it is not taken for a new one.
	Used bool `json:"u,omitempty"`
	// Owner is whom the connection is for. A record from before it was added has
	// none, and is the org's.
	Owner connectionOwner `json:"w,omitempty"`
	// Reports is set when Return says how connecting ended, refusals too, as
	// [Service.finishStep] does. Otherwise the callback answers those itself.
	Reports bool `json:"x,omitempty"`
}

// returnPath is where the callback for state sends the browser.
func (f credentialFlow) returnPath(state string) string {
	if !f.Reports {
		return f.Return
	}
	sep := "?"
	if strings.Contains(f.Return, "?") {
		sep = "&"
	}
	return f.Return + sep + url.Values{"state": {state}}.Encode()
}

// outcome is how connecting for org at a provider ended: with a connection, or
// with the code saying why there is none.
type outcome struct {
	Org        syntax.DID               `json:"o"`
	Code       returnCode               `json:"c,omitempty"` // "" on success
	Connection credentials.ConnectionID `json:"i,omitempty"`
	Provider   credentials.ProviderID   `json:"p,omitempty"`
}

// outcomeRecord is an outcome and the browser that may read it.
type outcomeRecord struct {
	Browser signin.BrowserID `json:"b"`
	Value   outcome          `json:"v"`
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

// setOutcome keeps how the flow browser started under state ended, for the page
// it returns to.
func (s *Service) setOutcome(
	ctx context.Context, browser signin.BrowserID, state string, o outcome,
) error {
	return s.flows.Put(ctx, outcomeKey(state), outcomeRecord{Browser: browser, Value: o}, flowTTL)
}

// ended returns how the flow under state ended, if it has and browser started
// it. It uses nothing up.
func (s *Service) ended(
	ctx context.Context, browser signin.BrowserID, state string,
) (outcome, bool) {
	var rec outcomeRecord
	if err := s.flows.Get(ctx, outcomeKey(state), &rec); err != nil {
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "read how connecting ended", "error", err)
		}
		return outcome{}, false
	}
	if rec.Browser != browser {
		return outcome{}, false
	}
	return rec.Value, true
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
	if rec.Value.Member == "" {
		// From before records said who connects.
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

// completing reports whether the provider has sent browser back for the flow
// under state. Until it has ended, that visit is still at work on it.
func (s *Service) completing(ctx context.Context, browser signin.BrowserID, state string) bool {
	var rec flowRecord
	if err := s.flows.Get(ctx, credentialStateKey(state), &rec); err != nil {
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "read connection in progress", "error", err)
		}
		return false
	}
	return rec.Browser == browser && rec.Value.Used
}
