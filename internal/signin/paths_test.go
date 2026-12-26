package signin

import (
	"strings"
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

// offSite are paths that look local until re-serializing them turns their %2F
// into a slash.
var offSite = []string{
	"/%2Fevil.example/é",
	`/%2Fevil.example/"`,
	"/%2Fevil.example/ ",
}

// requireOnPear checks a browser would read path as one on the same site.
func requireOnPear(t *testing.T, path string) {
	t.Helper()
	require.True(t, strings.HasPrefix(path, "/"), "%q", path)
	require.False(t, strings.HasPrefix(path, "//"), "%q", path)
	require.False(t, strings.HasPrefix(path, `/\`), "%q", path)
}

func TestReturnStaysOnPearOnceReserialized(t *testing.T) {
	for _, raw := range offSite {
		requireOnPear(t, SafeReturn(raw))
		requireOnPear(t, WithLoginHint(SafeReturn(raw), didA))
		requireOnPear(t, WithLoginHint(SafeReturn(raw), ""))
		requireOnPear(t, WithLoginHint(raw, didA))
	}
}
