package scope

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const credSelf = "did:plc:self"

func cred(provider string, action CredentialAction, connection string) Credential {
	return Credential{
		Provider:   Selector(provider),
		Action:     action,
		Connection: Selector(connection),
	}
}

func TestScopeParseCredential(t *testing.T) {
	tests := []struct {
		raw  string
		want []Scope
	}{
		{"credential:github.com", []Scope{cred("github.com", CredentialProxy, "*")}},
		{"credential:github.com?action=proxy&action=token", []Scope{
			cred("github.com", CredentialProxy, "*"), cred("github.com", CredentialToken, "*"),
		}},
		{"credential:github.com?action=proxy&connection=c1&connection=c2", []Scope{
			cred("github.com", CredentialProxy, "c1"), cred("github.com", CredentialProxy, "c2"),
		}},
		{"credential:*?action=manage", []Scope{cred("*", CredentialManage, "*")}},
	}
	for _, tt := range tests {
		got, err := Parse(tt.raw, credSelf)
		require.NoError(t, err, tt.raw)
		require.ElementsMatch(t, tt.want, got, tt.raw)
	}
	for _, raw := range []string{
		"credential:",
		"credential",
		"credential:github.com?action=write",
		"credential:github.com?connection=",
		"credential:github.com?foo=1",
		"credential:github.com?connection=*",
		"credential:github.com?connection=c1&connection=%2A",
		"credential:GitHub.com",
	} {
		_, err := Parse(raw, credSelf)
		require.ErrorIs(t, err, ErrMalformed, raw)
	}
}

func TestScopeGrantsCredential(t *testing.T) {
	require.True(t, All().GrantsCredential("github.com", CredentialProxy))
	one := Set{}.With(cred("github.com", CredentialProxy, "c1"))
	require.True(t, one.GrantsCredential("github.com", CredentialProxy))
	require.False(t, one.GrantsCredential("github.com", CredentialToken))
	require.False(t, one.GrantsCredential("slack.com", CredentialProxy))
	every := Set{}.With(cred("*", CredentialProxy, "*"))
	require.True(t, every.GrantsCredential("slack.com", CredentialProxy))
	require.False(t, Set{}.GrantsCredential("slack.com", CredentialProxy))
}

func TestScopeCredentialCovers(t *testing.T) {
	require.True(
		t,
		Covers(cred("*", CredentialProxy, "*"), cred("github.com", CredentialProxy, "c1")),
	)
	held := cred("github.com", CredentialProxy, "c1")
	require.False(t, Covers(held, cred("github.com", CredentialProxy, "*")))
	require.False(t, Covers(held, cred("github.com", CredentialToken, "c1")))
	require.False(t, Covers(held, cred("slack.com", CredentialProxy, "c1")))

	all := cred("*", CredentialProxy, "*")
	require.False(t, Covers(all, RPC{Method: Any, Aud: Any}))
	require.False(t, Covers(all, Space{Type: Any, Authority: Any, Key: Any}))
	require.False(t, Covers(RPC{Method: Any, Aud: Any}, all))
	require.False(t, Covers(Space{Type: Any, Authority: Any, Key: Any}, all))
}

func TestScopeCredentialIntersect(t *testing.T) {
	got := Intersect(
		[]Scope{cred("github.com", CredentialProxy, "*"), cred("github.com", CredentialToken, "*")},
		[]Scope{cred("*", CredentialProxy, "c1")},
	)
	require.Equal(t, []Scope{cred("github.com", CredentialProxy, "c1")}, got)
}

func TestScopeFormatCredentialRoundTrips(t *testing.T) {
	sets := [][]string{
		{"credential:github.com"},
		{"credential:github.com?action=proxy&action=token"},
		{"credential:github.com?action=proxy&connection=c1&connection=c2"},
		{"credential:*?action=proxy&action=token&action=verify&action=manage"},
		{
			"credential:github.com?action=proxy&connection=c1",
			"credential:github.com?action=proxy&connection=c2",
			"credential:github.com?action=token&connection=c1",
		},
		{
			"credential:github.com?action=proxy&action=token",
			"credential:github.com?action=proxy&connection=c1",
		},
	}
	for _, raws := range sets {
		want, err := ParseSet(raws, credSelf)
		require.NoError(t, err)
		formatted := Format(want.Scopes(), credSelf)
		got, err := ParseSet(formatted, credSelf)
		require.NoError(t, err, formatted)
		require.ElementsMatch(t, want.Scopes(), got.Scopes(), "%v -> %v", raws, formatted)
	}
}

func TestScopeFormatCredentialRoundTripsCoverage(t *testing.T) {
	for _, raws := range [][]string{
		{"credential:github.com?action=proxy", "credential:github.com?action=proxy&connection=c1"},
		{"credential:github.com?action=proxy&action=token", "credential:github.com?action=proxy&connection=c1"},
	} {
		want, err := ParseSet(raws, credSelf)
		require.NoError(t, err)
		got, err := ParseSet(Format(want.Scopes(), credSelf), credSelf)
		require.NoError(t, err)
		require.True(t, got.AllowsAll(want.Scopes()), raws)
		require.True(t, want.AllowsAll(got.Scopes()), raws)
	}
}

func TestScopeFormatCredential(t *testing.T) {
	scopes := []Scope{
		cred("adp.com", CredentialProxy, "*"),
		cred("github.com", CredentialToken, "c2"),
		cred("github.com", CredentialProxy, "c2"),
		cred("github.com", CredentialProxy, "c1"),
		cred("github.com", CredentialToken, "c1"),
		cred("slack.com", CredentialVerify, "*"),
		cred("slack.com", CredentialVerify, "c1"),
	}
	require.Equal(t, []string{
		"credential:adp.com?action=proxy",
		"credential:github.com?action=proxy&action=token&connection=c1&connection=c2",
		"credential:slack.com?action=verify",
	}, Format(scopes, credSelf))
}

func TestScopeSetAllowsCredential(t *testing.T) {
	set, err := ParseSet([]string{"credential:github.com?connection=c1"}, credSelf)
	require.NoError(t, err)
	require.True(t, set.AllowsCredential("github.com", "c1", CredentialProxy))
	require.False(t, set.AllowsCredential("github.com", "c2", CredentialProxy))
	require.False(t, set.AllowsCredential("github.com", "c1", CredentialToken))
	require.True(t, All().AllowsCredential("anything.example", "c9", CredentialManage))
}

func TestScopeCredentialRequestable(t *testing.T) {
	require.False(t, cred("*", CredentialProxy, "*").Requestable())
	require.False(t, cred("github.com", CredentialManage, "*").Requestable())
	require.False(t, cred("github.com", CredentialProxy, "c1").Requestable())
	require.True(t, cred("github.com", CredentialToken, "*").Requestable())
}

func TestScopeGrantedSkipsMalformedCredential(t *testing.T) {
	set := Granted([]string{
		"credential:github.com?action=write", "rpc:app.example.method?aud=*",
	}, credSelf)
	require.True(t, set.Allows(RPC{Method: "app.example.method", Aud: Any}))
	require.False(t, set.AllowsCredential("github.com", "c1", CredentialProxy))
	require.Len(t, set.Scopes(), 1)
}
