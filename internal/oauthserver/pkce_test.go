package oauthserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"
)

// Without a hashed challenge, whoever sees a code could use it.
func TestPlainOrMissingChallengeIsRefused(t *testing.T) {
	for name, tt := range map[string]struct{ challenge, method string }{
		"plain":          {testVerifier, "plain"},
		"without method": {testVerifier, ""},
		"missing":        {"", ""},
		"only a method":  {"", "S256"},
	} {
		for _, door := range []Door{ATProto, MCP} {
			t.Run(name+" at "+string(door), func(t *testing.T) {
				o := newTestServer(t)
				params := newRequestForm()
				params.Set("code_challenge", tt.challenge)
				params.Set("code_challenge_method", tt.method)
				// Not OpenRequest, which already refuses it at the MCP door.
				req, err := o.ReplayRequest(t.Context(), door, params)
				require.NoError(t, err)
				_, err = o.Approve(t.Context(), req, Approval{
					Subject: testPerson, Scopes: req.GetRequestedScopes(),
				})
				require.ErrorIs(t, err, fosite.ErrInvalidRequest)
			})
		}

		for with, verifier := range map[string]string{
			"with": testVerifier, "without": "",
		} {
			t.Run(name+" in a stored grant, "+with+" a verifier", func(t *testing.T) {
				o := newTestServer(t)
				clientID := newRequestForm().Get("client_id")
				code := signIn(t, o, ATProto, newRequestForm())
				g := storedCode(t, o, code)
				g.CodeChallenge, g.CodeChallengeMethod = tt.challenge, tt.method
				key := codeKey(signatureOf(t, o, fosite.AuthorizeCode, code))
				require.NoError(t, o.storage.kv.Put(t.Context(), key, g, time.Hour))

				w := postToken(t, o, url.Values{
					"grant_type": {"authorization_code"}, "client_id": {clientID},
					"code": {code}, "code_verifier": {verifier},
				})
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
				require.Contains(t, w.Body.String(), `"error":"invalid_request"`)
				require.NotContains(t, w.Body.String(), "access_token")
			})
		}
	}
}
