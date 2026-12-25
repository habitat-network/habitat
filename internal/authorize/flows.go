package authorize

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/habitat-network/habitat/internal/keyval"
	"github.com/habitat-network/habitat/internal/signin"
)

const (
	// flowNamespace is the keyval namespace holding the state of authorization
	// requests in the browser.
	flowNamespace = "oauth_flows"
	// flowTTL bounds how long a step may take. Every record gets it, so an
	// abandoned request cleans itself up.
	flowTTL = 10 * time.Minute
)

// flowStore keeps how far the browser is through each authorization request in
// keyval, under the request's key rather than in one blob per browser. A Laravel
// session is saved whole at the end of each request, so two flows in one browser
// (two tabs, or a member's own PDS login, nested in a group's) would overwrite
// each other's state there. Each record carries the signin.BrowserID it belongs
// to, not the session ID, which changes when someone signs in, so a request key
// copied into another browser is refused.
type flowStore struct {
	kv keyval.Store
}

func newFlowStore(kv keyval.Store) *flowStore {
	return &flowStore{kv: kv.Namespace(flowNamespace)}
}

// flowRecord is what every key stores: the value and the browser that owns it.
type flowRecord[T any] struct {
	Browser signin.BrowserID `json:"b"`
	Value   T                `json:"v"`
}

func stepKey(requestKey string) string  { return "step:" + requestKey }
func proofKey(requestKey string) string { return "proof:" + requestKey }
func hintKey(requestKey string) string  { return "hint:" + requestKey }
func bindKey(requestKey string) string  { return "bind:" + requestKey }

func putFlow[T any](
	ctx context.Context, kv keyval.Store, key string, browser signin.BrowserID, v T,
) error {
	return kv.Put(ctx, key, flowRecord[T]{Browser: browser, Value: v}, flowTTL)
}

// getFlow returns the value under key if it exists and belongs to browser.
func getFlow[T any](
	ctx context.Context, kv keyval.Store, key string, browser signin.BrowserID,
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
func (f *flowStore) bind(ctx context.Context, requestKey string, browser signin.BrowserID) error {
	return putFlow(ctx, f.kv, bindKey(requestKey), browser, struct{}{})
}

// owns reports whether requestKey is bound to this browser.
func (f *flowStore) owns(ctx context.Context, requestKey string, browser signin.BrowserID) bool {
	_, ok := getFlow[struct{}](ctx, f.kv, bindKey(requestKey), browser)
	return ok
}

// saveStep replaces the step of any earlier sign-in for requestKey.
func (f *flowStore) saveStep(
	ctx context.Context, requestKey string, browser signin.BrowserID, s signInStep,
) error {
	return putFlow(ctx, f.kv, stepKey(requestKey), browser, s)
}

// step returns what requestKey does once the person it sent to sign in is back,
// if it is still waiting for that.
func (f *flowStore) step(
	ctx context.Context, requestKey string, browser signin.BrowserID,
) (signInStep, bool) {
	return getFlow[signInStep](ctx, f.kv, stepKey(requestKey), browser)
}

// takeStep is step for the one caller that goes on to do it: no other gets it
// again.
func (f *flowStore) takeStep(
	ctx context.Context, requestKey string, browser signin.BrowserID,
) (signInStep, bool) {
	// Read first, so that another browser which learned the key can't use up the
	// owner's step.
	if _, ok := f.step(ctx, requestKey, browser); !ok {
		return signInStep{}, false
	}
	var rec flowRecord[signInStep]
	if err := f.kv.Consume(ctx, stepKey(requestKey), &rec); err != nil {
		if !errors.Is(err, keyval.ErrNotFound) {
			slog.WarnContext(ctx, "take sign-in step", "error", err)
		}
		return signInStep{}, false
	}
	return rec.Value, rec.Browser == browser
}

// putBackStep undoes takeStep, unless requestKey has another step by now.
func (f *flowStore) putBackStep(
	ctx context.Context, requestKey string, browser signin.BrowserID, s signInStep,
) error {
	err := f.kv.PutIfAbsent(
		ctx, stepKey(requestKey), flowRecord[signInStep]{Browser: browser, Value: s}, flowTTL,
	)
	if errors.Is(err, keyval.ErrAlreadyExists) {
		return nil
	}
	return err
}

// saveProof is keyed by p.RequestKey.
func (f *flowStore) saveProof(ctx context.Context, browser signin.BrowserID, p loginProof) error {
	return putFlow(ctx, f.kv, proofKey(p.RequestKey), browser, p)
}

func (f *flowStore) proof(
	ctx context.Context,
	requestKey string,
	browser signin.BrowserID,
) (loginProof, bool) {
	return getFlow[loginProof](ctx, f.kv, proofKey(requestKey), browser)
}

func (f *flowStore) saveHint(
	ctx context.Context, requestKey string, browser signin.BrowserID, h signInHint,
) error {
	return putFlow(ctx, f.kv, hintKey(requestKey), browser, h)
}

func (f *flowStore) hint(
	ctx context.Context, requestKey string, browser signin.BrowserID,
) signInHint {
	h, _ := getFlow[signInHint](ctx, f.kv, hintKey(requestKey), browser)
	return h
}
