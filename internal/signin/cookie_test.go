package signin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/pdsoauth"
)

func TestLoginHintCookieRoundTrip(t *testing.T) {
	c, err := newLoginHintCookie(
		[]byte("secret"),
		".Habitat.Example",
		"https://pear.habitat.example",
	)
	require.NoError(t, err)
	did := syntax.DID("did:web:example.did.com")

	set := []*http.Cookie{c.set(t.Context(), pdsoauth.NewDummyDirectory("http://pds.url"), did)}
	require.Equal(t, "habitat.example", set[0].Domain)
	require.True(t, set[0].Secure)
	require.False(t, set[0].HttpOnly, "apps must be able to read it from JS")
	require.Equal(t, http.SameSiteLaxMode, set[0].SameSite)

	r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	r.AddCookie(set[0])
	got, ok := c.read(r)
	require.True(t, ok)
	require.Equal(t, did, got.DID)

	// The payload half is plain base64url JSON, which is all a JS reader decodes.
	payload, _, _ := strings.Cut(set[0].Value, ".")
	require.NotEmpty(t, payload)

	t.Run("rejects a forged payload", func(t *testing.T) {
		forged := RememberedLogin{DID: "did:web:attacker.example", IssuedAt: time.Now().Unix()}
		b, err := json.Marshal(forged)
		require.NoError(t, err)
		_, sig, _ := strings.Cut(set[0].Value, ".")
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.AddCookie(&http.Cookie{
			Name:  LoginHintCookieName,
			Value: base64.RawURLEncoding.EncodeToString(b) + "." + sig,
		})
		_, ok := c.read(r)
		require.False(t, ok)
	})

	t.Run("rejects a cookie signed with another secret", func(t *testing.T) {
		other, err := newLoginHintCookie([]byte("other"), "", "https://pear.habitat.example")
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		r.AddCookie(set[0])
		_, ok := other.read(r)
		require.False(t, ok)
	})

	t.Run("rejects an expired cookie", func(t *testing.T) {
		later := *c
		later.now = func() time.Time { return time.Now().Add(loginHintCookieMaxAge + time.Hour) }
		_, ok := later.read(r)
		require.False(t, ok)
	})

	t.Run("clear expires it on the same domain", func(t *testing.T) {
		cleared := c.clear()
		require.Equal(t, "habitat.example", cleared.Domain)
		require.Negative(t, cleared.MaxAge)
	})
}

func TestLoginHintCookieRejectsDomainNotCoveringIssuer(t *testing.T) {
	_, err := newLoginHintCookie([]byte("secret"), "other.example", "https://pear.habitat.example")
	require.Error(t, err)
	// A suffix match must be on a label boundary.
	_, err = newLoginHintCookie([]byte("secret"), "tat.example", "https://pear.habitat.example")
	require.Error(t, err)
	_, err = newLoginHintCookie(
		[]byte("secret"),
		"pear.habitat.example",
		"https://pear.habitat.example",
	)
	require.NoError(t, err)
}
