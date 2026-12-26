package signin

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/keyval"
)

const (
	// attemptNamespace is the keyval namespace holding sign-ins in progress.
	attemptNamespace = "signin"
	// attemptTTL bounds how long signing in at a login provider may take.
	attemptTTL = 10 * time.Minute
)

// AttemptID names one sign-in someone was sent to their login provider for.
type AttemptID string

// attempt is a sign-in. It outlasts the callback so that the caller of Start
// can ask how it went.
type attempt struct {
	// Browser is the only one that may finish the attempt or ask about it.
	Browser BrowserID  `json:"b"`
	Person  syntax.DID `json:"p"`
	// Return is the path on pear to go back to.
	Return   string `json:"r"`
	Finished bool   `json:"f,omitempty"`
}

// providerState is what a login provider's redirect back is matched by. It is
// kept apart from the attempt since it is used up and the attempt is not.
type providerState struct {
	Attempt AttemptID `json:"a"`
	// ProviderKey is the provider's key to what it saved for this sign-in.
	ProviderKey string `json:"k"`
}

func attemptKey(id AttemptID) string { return "attempt:" + string(id) }

func stateKey(state string) string { return "state:" + state }

// read decodes what is under key into dst, reporting whether it is there.
func (s *Service) read(ctx context.Context, key string, dst any) bool {
	err := s.attempts.Get(ctx, key, dst)
	// A store failure counts as missing so the step fails closed, but is
	// logged: unlike an expired sign-in, it isn't something the person did.
	if err != nil && !errors.Is(err, keyval.ErrNotFound) {
		slog.WarnContext(ctx, "read sign-in attempt", "error", err)
	}
	return err == nil
}
