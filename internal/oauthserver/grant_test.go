package oauthserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ory/fosite"
	"github.com/ory/fosite/handler/oauth2"
	"github.com/ory/fosite/token/hmac"
	"github.com/stretchr/testify/require"
)

// oldCodeRecord and oldRefreshRecord are what codes and refresh tokens were
// stored as before they shared grant. A deploy that is rolled back reads
// grants as these.
type oldCodeRecord struct {
	ClientID            string   `json:"client_id"`
	Subject             string   `json:"subject"`
	Authorizer          string   `json:"authorizer,omitempty"`
	Scopes              string   `json:"scopes"`
	CodeChallenge       string   `json:"code_challenge"`
	CodeChallengeMethod string   `json:"code_challenge_method"`
	Audience            []string `json:"audience,omitempty"`
}

type oldRefreshRecord struct {
	ClientID   string    `json:"client_id"`
	Subject    string    `json:"subject"`
	Authorizer string    `json:"authorizer,omitempty"`
	Scopes     string    `json:"scopes"`
	Audience   []string  `json:"audience,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// grantClientID is a client that needs no metadata document.
const grantClientID = "http://localhost?scope=atproto+mcp"

// newRefreshGrant returns a refresh token's grant with everything set, and
// newCodeGrant a code's.
func newRefreshGrant() grant {
	return grant{
		RequestID:  "request-1",
		ClientID:   grantClientID,
		Door:       MCP,
		Subject:    "did:plc:group",
		Authorizer: "did:plc:person",
		Scopes:     "atproto mcp",
		Audience:   []string{mcpTestBase + "/did:plc:org"},
		Began:      time.Now().Add(-48 * time.Hour).UTC(),
		ClientKey:  "thumbprint",
		ExpiresAt:  time.Now().Add(time.Hour).UTC(),
	}
}

func newCodeGrant() grant {
	g := newRefreshGrant()
	g.RedirectURI = "http://127.0.0.1:5173/callback"
	g.CodeChallenge = "challenge"
	g.CodeChallengeMethod = "S256"
	return g
}

// signatureOf is what the store knows a code or refresh token by.
func signatureOf(t *testing.T, o *OAuthServer, kind fosite.TokenType, token string) string {
	t.Helper()
	strategy := oauth2.NewHMACSHAStrategy(&hmac.HMACStrategy{Config: o.config}, o.config)
	if kind == fosite.AuthorizeCode {
		return strategy.AuthorizeCodeSignature(t.Context(), token)
	}
	return strategy.RefreshTokenSignature(t.Context(), token)
}

// storedCode and storedRefresh are what is stored of a code and of a refresh
// token.
func storedCode(t *testing.T, o *OAuthServer, code string) grant {
	t.Helper()
	return storedGrant(t, o, codeKey(signatureOf(t, o, fosite.AuthorizeCode, code)))
}

func storedRefresh(t *testing.T, o *OAuthServer, token string) grant {
	t.Helper()
	return storedGrant(t, o, refreshKey(signatureOf(t, o, fosite.RefreshToken, token)))
}

func storedGrant(t *testing.T, o *OAuthServer, key string) grant {
	t.Helper()
	var g grant
	require.NoError(t, o.storage.kv.Get(t.Context(), key, &g))
	return g
}

// Everything in a grant is still there once it has been the request fosite
// works with.
func TestGrantRoundTrip(t *testing.T) {
	o := newTestServer(t)
	store := o.storage

	t.Run("code", func(t *testing.T) {
		want := newCodeGrant()
		require.NoError(t, store.kv.Put(t.Context(), codeKey("first"), want, time.Hour))
		r, err := store.GetAuthorizeCodeSession(t.Context(), "first", nil)
		require.NoError(t, err)
		require.NoError(t, store.CreateAuthorizeCodeSession(t.Context(), "second", r))
		require.Equal(t, want, storedGrant(t, o, codeKey("second")))
	})
	t.Run("refresh token", func(t *testing.T) {
		want := newRefreshGrant()
		require.NoError(t, store.kv.Put(t.Context(), refreshKey("first"), want, time.Hour))
		r, err := store.GetRefreshTokenSession(t.Context(), "first", nil)
		require.NoError(t, err)
		require.NoError(t, store.CreateRefreshTokenSession(t.Context(), "second", "", r))
		require.Equal(t, want, storedGrant(t, o, refreshKey("second")))
	})
	t.Run("a refresh token has nothing of its code's", func(t *testing.T) {
		want := newCodeGrant()
		require.NoError(t, store.kv.Put(t.Context(), codeKey("code"), want, time.Hour))
		r, err := store.GetAuthorizeCodeSession(t.Context(), "code", nil)
		require.NoError(t, err)
		want.RedirectURI, want.CodeChallenge, want.CodeChallengeMethod = "", "", ""
		want.ExpiresAt = want.ExpiresAt.Add(time.Hour)
		r.GetSession().SetExpiresAt(fosite.RefreshToken, want.ExpiresAt)
		require.NoError(t, store.CreateRefreshTokenSession(t.Context(), "of-code", "", r))
		require.Equal(t, want, storedGrant(t, o, refreshKey("of-code")))
	})
}

func TestGrantReadsOldRecords(t *testing.T) {
	o := newTestServer(t)
	registerTestClient(t, o, "registered", []string{"http://127.0.0.1/callback"})
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

	for name, tt := range map[string]struct {
		code   bool
		record string
		want   grant // without what is made up for the record
	}{
		"code": {
			true,
			`{"client_id":"` + grantClientID + `","subject":"did:plc:group",` +
				`"authorizer":"did:plc:person","scopes":"atproto mcp",` +
				`"code_challenge":"challenge","code_challenge_method":"S256",` +
				`"audience":["` + mcpTestBase + `/did:plc:org"]}`,
			grant{
				ClientID: grantClientID, Door: ATProto,
				Subject: "did:plc:group", Authorizer: "did:plc:person",
				Scopes: "atproto mcp", Audience: []string{mcpTestBase + "/did:plc:org"},
				CodeChallenge: "challenge", CodeChallengeMethod: "S256",
			},
		},
		"code of a registered client": {
			true,
			`{"client_id":"registered","subject":"did:plc:person","scopes":"",` +
				`"code_challenge":"challenge","code_challenge_method":"S256",` +
				`"audience":["` + mcpTestBase + `"]}`,
			grant{
				ClientID: "registered", Door: MCP, Subject: "did:plc:person",
				Audience:      []string{mcpTestBase},
				CodeChallenge: "challenge", CodeChallengeMethod: "S256",
			},
		},
		// Its client no longer registers transition:generic.
		"refresh token": {
			false,
			`{"client_id":"` + grantClientID + `","subject":"did:plc:person",` +
				`"scopes":"atproto transition:generic","expires_at":"` + expires.Format(time.RFC3339) + `"}`,
			grant{
				ClientID: grantClientID, Door: ATProto, Subject: "did:plc:person",
				Scopes: "atproto", ExpiresAt: expires,
			},
		},
		"refresh token of a registered client, without an audience": {
			false,
			`{"client_id":"registered","subject":"did:plc:group","authorizer":"did:plc:person",` +
				`"scopes":"mcp","expires_at":"` + expires.Format(time.RFC3339) + `"}`,
			grant{
				ClientID: "registered", Door: MCP,
				Subject: "did:plc:group", Authorizer: "did:plc:person",
				Scopes: "mcp", Audience: []string{mcpTestBase}, ExpiresAt: expires,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			kind := fosite.RefreshToken
			key, read := refreshKey(name), o.storage.GetRefreshTokenSession
			if tt.code {
				kind = fosite.AuthorizeCode
				key, read = codeKey(name), o.storage.GetAuthorizeCodeSession
			}
			require.NoError(t, o.storage.kv.Put(
				t.Context(), key, json.RawMessage(tt.record), time.Hour,
			))
			r, err := read(t.Context(), name, nil)
			require.NoError(t, err)

			got := grantFrom(r, kind)
			// When the session began isn't known, so it begins now.
			require.WithinDuration(t, time.Now(), got.Began, 5*time.Second)
			// Every use of the record agrees on its ID.
			require.Equal(t, name, got.RequestID)
			got.Began, got.RequestID = time.Time{}, ""
			require.Equal(t, tt.want, got)
		})
	}
}

func TestOldVersionReadsGrants(t *testing.T) {
	g := newCodeGrant()
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	var code oldCodeRecord
	require.NoError(t, json.Unmarshal(raw, &code))
	require.Equal(t, oldCodeRecord{
		ClientID: g.ClientID, Subject: g.Subject, Authorizer: g.Authorizer,
		Scopes: "atproto mcp", Audience: g.Audience,
		CodeChallenge: "challenge", CodeChallengeMethod: "S256",
	}, code)

	g = newRefreshGrant()
	raw, err = json.Marshal(g)
	require.NoError(t, err)
	var refresh oldRefreshRecord
	require.NoError(t, json.Unmarshal(raw, &refresh))
	require.Equal(t, oldRefreshRecord{
		ClientID: g.ClientID, Subject: g.Subject, Authorizer: g.Authorizer,
		Scopes: "atproto mcp", Audience: g.Audience, ExpiresAt: g.ExpiresAt,
	}, refresh)
}
