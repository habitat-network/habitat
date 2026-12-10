// Package usersession is pear's own browser session: an opaque, revocable
// cookie naming a server-side record of who is signed in.
package usersession

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/keyval"
)

const (
	// CookieName is the cookie carrying the session ID.
	CookieName = "habitat_session"
	// Lifetime is how long a session lives after it starts.
	Lifetime = 30 * 24 * time.Hour
)

// ID is the unguessable identifier held in the cookie and used as the keyval key.
type ID string

// Session is the record stored for a signed-in browser.
type Session struct {
	DID       syntax.DID `json:"did"`
	CreatedAt time.Time  `json:"createdAt"`
}

// Manager starts, reads and ends sessions.
type Manager struct {
	kv  keyval.Store
	now func() time.Time
}

// New returns a Manager storing sessions in kv.
func New(kv keyval.Store) *Manager {
	return &Manager{kv: kv, now: time.Now}
}

func (m *Manager) cookie(value string, maxAge time.Duration) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   int(maxAge.Seconds()),
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

func (m *Manager) expire(w http.ResponseWriter) {
	c := m.cookie("", 0)
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// Start ends any session r carries, stores a new one for did and sets its cookie.
func (m *Manager) Start(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	did syntax.DID,
) error {
	if c, err := r.Cookie(CookieName); err == nil {
		if err := m.delete(ctx, c.Value); err != nil {
			return fmt.Errorf("end previous session: %w", err)
		}
	}
	id := ID(rand.Text())
	s := Session{DID: did, CreatedAt: m.now()}
	if err := m.kv.Put(ctx, string(id), s, Lifetime); err != nil {
		return fmt.Errorf("store session: %w", err)
	}
	http.SetCookie(w, m.cookie(string(id), Lifetime))
	return nil
}

// Read returns r's session. ok is false, with a nil error, when r has no
// cookie or the cookie names no live record; in the latter case the cookie
// is expired on w.
func (m *Manager) Read(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
) (s Session, ok bool, err error) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return Session{}, false, nil
	}
	err = m.kv.Get(ctx, c.Value, &s)
	if errors.Is(err, keyval.ErrNotFound) {
		m.expire(w)
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, fmt.Errorf("load session: %w", err)
	}
	return s, true, nil
}

// End deletes r's session record and expires the cookie. No session is not an error.
func (m *Manager) End(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return nil
	}
	m.expire(w)
	return m.delete(ctx, c.Value)
}

func (m *Manager) delete(ctx context.Context, id string) error {
	if err := m.kv.Delete(ctx, id); err != nil && !errors.Is(err, keyval.ErrNotFound) {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}
