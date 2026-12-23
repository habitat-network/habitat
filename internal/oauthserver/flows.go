package oauthserver

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/keyval"
)

const (
	// flowNamespace is the keyval namespace holding in-progress browser sign-in
	// state.
	flowNamespace = "oauth_flows"
	// flowTTL bounds how long a sign-in may take. Every record gets it, so an
	// abandoned flow cleans itself up.
	flowTTL = 10 * time.Minute
)

// flowStore keeps the state of browser sign-in flows in keyval, one record per
// request rather than one blob per browser. A Laravel session is saved whole at
// the end of each request, so two flows in one browser (two tabs, or opensocial's
// nested PDS login) would overwrite each other's state there. Each record
// carries the BrowserID it belongs to, not the session ID, which changes when
// someone signs in, so a request key or provider state copied into another
// browser is refused.
type flowStore struct {
	kv keyval.Store
}

func newFlowStore(kv keyval.Store) *flowStore {
	return &flowStore{kv: kv.Namespace(flowNamespace)}
}

// flowRecord is what every key stores: the value and the browser that owns it.
type flowRecord[T any] struct {
	Browser BrowserID `json:"b"`
	Value   T         `json:"v"`
}

func hopKey(state string) string        { return "hop:" + state }
func proofKey(requestKey string) string { return "proof:" + requestKey }
func hintKey(requestKey string) string  { return "hint:" + requestKey }
func bindKey(requestKey string) string  { return "bind:" + requestKey }

func credentialStateKey(state string) string { return "cred:" + state }

func putFlow[T any](
	ctx context.Context, kv keyval.Store, key string, browser BrowserID, v T,
) error {
	return kv.Put(ctx, key, flowRecord[T]{Browser: browser, Value: v}, flowTTL)
}

// getFlow returns the value under key if it exists and belongs to browser.
func getFlow[T any](
	ctx context.Context, kv keyval.Store, key string, browser BrowserID,
) (T, bool) {
	var rec flowRecord[T]
	var zero T
	if err := kv.Get(ctx, key, &rec); err != nil {
		// A store failure counts as missing so the step fails closed, but is
		// logged: unlike an expired flow, it isn't something the person did.
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "read sign-in flow", "error", err)
		}
		return zero, false
	}
	if rec.Browser != browser {
		return zero, false
	}
	return rec.Value, true
}

// bind makes this browser the owner of requestKey, replacing any earlier owner
// so the latest browser to start a request is the one that finishes it.
func (f *flowStore) bind(ctx context.Context, requestKey string, browser BrowserID) error {
	return putFlow(ctx, f.kv, bindKey(requestKey), browser, struct{}{})
}

// owns reports whether requestKey is bound to this browser.
func (f *flowStore) owns(ctx context.Context, requestKey string, browser BrowserID) bool {
	_, ok := getFlow[struct{}](ctx, f.kv, bindKey(requestKey), browser)
	return ok
}

func (f *flowStore) saveHop(
	ctx context.Context,
	state string,
	browser BrowserID,
	hop loginHop,
) error {
	if state == "" {
		return errors.New("login provider returned no state")
	}
	return putFlow(ctx, f.kv, hopKey(state), browser, hop)
}

// takeHop consumes the hop saved under state, which a provider redirect
// returns exactly once.
func (f *flowStore) takeHop(ctx context.Context, state string, browser BrowserID) (loginHop, bool) {
	if state == "" {
		return loginHop{}, false
	}
	var rec flowRecord[loginHop]
	if err := f.kv.Consume(ctx, hopKey(state), &rec); err != nil {
		return loginHop{}, false
	}
	if rec.Browser != browser {
		// Consume already removed it. Put it back so a foreign tab that learned
		// the state can't burn the owner's hop. The TTL restarts, which only
		// lengthens a record the owner could already have used.
		if err := f.kv.Put(ctx, hopKey(state), rec, flowTTL); err != nil {
			// The owner's flow is lost; its next step reports an expired login.
			slog.WarnContext(ctx, "restore login hop", "error", err)
		}
		return loginHop{}, false
	}
	if rec.Value.Subject == "" {
		return loginHop{}, false
	}
	return rec.Value, true
}

// saveProof is keyed by p.RequestKey.
func (f *flowStore) saveProof(ctx context.Context, browser BrowserID, p loginProof) error {
	return putFlow(ctx, f.kv, proofKey(p.RequestKey), browser, p)
}

func (f *flowStore) proof(
	ctx context.Context,
	requestKey string,
	browser BrowserID,
) (loginProof, bool) {
	return getFlow[loginProof](ctx, f.kv, proofKey(requestKey), browser)
}

// saveHint stores h, or removes the record when h is zero.
func (f *flowStore) saveHint(
	ctx context.Context,
	requestKey string,
	browser BrowserID,
	h signInHint,
) error {
	if h == (signInHint{}) {
		if err := f.kv.Delete(
			ctx,
			hintKey(requestKey),
		); err != nil &&
			!errors.Is(err, keyval.ErrNotFound) {
			return err
		}
		return nil
	}
	return putFlow(ctx, f.kv, hintKey(requestKey), browser, h)
}

func (f *flowStore) hint(ctx context.Context, requestKey string, browser BrowserID) signInHint {
	h, _ := getFlow[signInHint](ctx, f.kv, hintKey(requestKey), browser)
	return h
}

// credentialFlow is a connection a member started at a provider, during
// consent or from the connection page.
type credentialFlow struct {
	RequestKey string `json:"r"`
	Provider   string `json:"p"`
	// Used is set once the provider's redirect has come back, so a reload of
	// it is not taken for a new one.
	Used bool      `json:"u,omitempty"`
	Page *pageFlow `json:"g,omitempty"` // nil: started during consent (RequestKey set)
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

// saveCredentialState remembers that the browser started a connection of
// provider for requestKey, which the provider's redirect returns as state.
func (f *flowStore) saveCredentialState(
	ctx context.Context, browser BrowserID, requestKey, state, provider string,
) error {
	return f.saveCredentialFlow(ctx, browser, state,
		credentialFlow{RequestKey: requestKey, Provider: provider})
}

// saveCredentialFlow remembers that the browser started flow, which the
// provider's redirect returns as state.
func (f *flowStore) saveCredentialFlow(
	ctx context.Context, browser BrowserID, state string, flow credentialFlow,
) error {
	if state == "" {
		return errors.New("credential provider returned no state")
	}
	return putFlow(ctx, f.kv, credentialStateKey(state), browser, flow)
}

// setCredentialResult records how the callback of the connection-page flow
// under state ended.
func (f *flowStore) setCredentialResult(
	ctx context.Context, browser BrowserID, state string, outcome pageOutcome,
) error {
	flow, ok := getFlow[credentialFlow](ctx, f.kv, credentialStateKey(state), browser)
	if !ok || flow.Page == nil {
		return errors.New("no connection-page flow to record a result on")
	}
	flow.Page.Outcome = &outcome
	return f.saveCredentialFlow(ctx, browser, state, flow)
}

// credentialState returns the connection state names, if this browser started
// it, and marks it used: the first call returns it with Used false, later
// ones with Used true.
func (f *flowStore) credentialState(
	ctx context.Context, browser BrowserID, state string,
) (credentialFlow, bool) {
	if state == "" {
		return credentialFlow{}, false
	}
	var rec flowRecord[credentialFlow]
	if err := f.kv.Consume(ctx, credentialStateKey(state), &rec); err != nil {
		return credentialFlow{}, false
	}
	// Put it back: used if its owner is the one asking, so a reload finds it;
	// as it was otherwise, so a foreign tab that learned the state can't
	// burn the owner's.
	owner := rec.Browser == browser
	kept := rec
	kept.Value.Used = rec.Value.Used || owner
	if err := f.kv.Put(ctx, credentialStateKey(state), kept, flowTTL); err != nil {
		slog.WarnContext(ctx, "keep credential state", "error", err)
	}
	if !owner {
		return credentialFlow{}, false
	}
	return rec.Value, true
}
