package webui

import (
	"context"
	"errors"
	"time"

	"go.laravel.com/session"

	"github.com/habitat-network/habitat/internal/keyval"
)

// KeyvalSessions returns a session.Store that keeps session payloads in kv,
// so the session cookie carries only the session ID. Laravel's cookie driver
// would put the payload in the cookie instead, which needs its encrypter and
// the full-app scope that pear doesn't build.
//
// The caller passes kv already bound to its namespace (pear uses
// "ui_sessions"). Each write renews the entry's TTL to lifetime, so lifetime
// is how long an idle session lives.
func KeyvalSessions(kv keyval.Store, lifetime time.Duration) session.Store {
	return keyvalSessions{kv: kv, lifetime: lifetime}
}

type keyvalSessions struct {
	kv       keyval.Store
	lifetime time.Duration
}

func (s keyvalSessions) Read(ctx context.Context, id string) ([]byte, error) {
	var payload []byte
	if err := s.kv.Get(ctx, id, &payload); err != nil {
		// session.Store's contract: a missing or expired session is nil, nil,
		// which StartSession turns into a fresh session.
		if errors.Is(err, keyval.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return payload, nil
}

func (s keyvalSessions) Write(ctx context.Context, id string, payload []byte, _ session.Write) error {
	return s.kv.Put(ctx, id, payload, s.lifetime)
}

func (s keyvalSessions) Destroy(ctx context.Context, id string) error {
	if err := s.kv.Delete(ctx, id); err != nil && !errors.Is(err, keyval.ErrNotFound) {
		return err
	}
	return nil
}
