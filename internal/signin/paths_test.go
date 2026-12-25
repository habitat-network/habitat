package signin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSafeReturn(t *testing.T) {
	for raw, want := range map[string]string{
		"/ui/connections/connect?provider=slack.com": "/ui/connections/connect?provider=slack.com",
		"/":                    "/",
		"//evil.example":       "/",
		`/\evil.example`:       "/",
		"/\t/evil.example":     "/",
		"https://evil.example": "/",
		`\\evil`:               "/",
		"":                     "/",
		"relative":             "/",
		"/%zz":                 "/",
	} {
		require.Equal(t, want, SafeReturn(raw), "%q", raw)
	}
}

func TestWithLoginHint(t *testing.T) {
	require.Equal(t, "/p?a=1&login_hint=did%3Aplc%3Aalice", WithLoginHint("/p?a=1", didA))
	require.Equal(t,
		"/p?a=1&login_hint=did%3Aplc%3Abob#top",
		WithLoginHint("/p?login_hint=alice.example.com&a=1#top", didB),
	)
	require.Equal(t, "/p?a=1#top", WithLoginHint("/p?login_hint=x&a=1#top", ""))
	require.Equal(t, "/p", WithLoginHint("/p?login_hint=x", ""))
}
