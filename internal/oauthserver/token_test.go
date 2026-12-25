package oauthserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/keyval"
)

const (
	testPerson = "did:plc:person"
	// notTheRedirectURI is what the token endpoint says about another
	// redirect URI. fosite writes its double quotes as single ones.
	notTheRedirectURI = "The 'redirect_uri' from this request does not match the one " +
		"from the authorize request."
)

// signIn approves the request params describe, for the scopes it asks for, and
// returns the code its client gets.
func signIn(t *testing.T, o *OAuthServer, door Door, params url.Values) (code string) {
	t.Helper()
	req, err := o.OpenRequest(t.Context(), door, params)
	require.NoError(t, err)
	// It is approved as package authorize does it, from the form it kept.
	req, err = o.ReplayRequest(t.Context(), req.Door, req.Form())
	require.NoError(t, err)
	answer, err := o.Approve(t.Context(), req, Approval{
		Subject: testPerson, Scopes: req.GetRequestedScopes(),
	})
	require.NoError(t, err)
	location, err := url.Parse(answer.Location)
	require.NoError(t, err)
	code = location.Query().Get("code")
	require.NotEmpty(t, code)
	return code
}

// codeForm is a token request for code, without a redirect URI.
func codeForm(clientID, code string) url.Values {
	return url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID},
		"code": {code}, "code_verifier": {testVerifier},
	}
}

func refreshForm(clientID, token string) url.Values {
	return url.Values{
		"grant_type": {"refresh_token"}, "client_id": {clientID}, "refresh_token": {token},
	}
}

// requireInvalidGrant checks that form is refused as invalid_grant, saying
// hint.
func requireInvalidGrant(t *testing.T, o *OAuthServer, form url.Values, hint string) {
	t.Helper()
	w := postToken(t, o, form)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
	require.Contains(t, w.Body.String(), `"error":"invalid_grant"`)
	require.Contains(t, w.Body.String(), hint)
	require.NotContains(t, w.Body.String(), "access_token")
}

func TestRedirectURIAtTheTokenEndpoint(t *testing.T) {
	const callback = "http://127.0.0.1:5173/callback"
	metadata := newRequestForm().Get("client_id")

	for name, tt := range map[string]struct {
		door             Door
		clientID, signIn string // signIn is the URI the authorize request names
		right, wrong     []string
		pushed           bool // it goes through /oauth/par
	}{
		"client with a document": {
			door: ATProto, clientID: metadata, signIn: callback,
			right: []string{callback, ""},
			wrong: []string{
				"http://127.0.0.1:5174/callback", "http://127.0.0.1:5173/callback/",
				"http://127.0.0.1:5173/other", "https://another.example/callback", "x",
			},
		},
		"client with a document, at the MCP door": {
			door: MCP, clientID: metadata, signIn: callback,
			right: []string{callback, ""}, wrong: []string{"http://127.0.0.1:5174/callback"},
		},
		// It registered both names, without a port.
		"native client as localhost": {
			door: ATProto, clientID: "native", signIn: "http://localhost:5173/callback",
			right: []string{"http://localhost:5173/callback", callback},
			wrong: []string{"http://localhost:5174/callback", "http://localhost:5173/other"},
		},
		"native client as localhost, pushed": {
			door: ATProto, clientID: "native", signIn: "http://localhost:5173/callback",
			right:  []string{"http://localhost:5173/callback", callback},
			wrong:  []string{"http://localhost:5174/callback"},
			pushed: true,
		},
		"native client as 127.0.0.1": {
			door: ATProto, clientID: "native", signIn: callback,
			right: []string{callback, "http://localhost:5173/callback"},
			wrong: []string{"http://127.0.0.1:5174/callback"},
		},
		// localhost with this very port is what it registered, so it isn't
		// another name for 127.0.0.1.
		"client that registered its port": {
			door: MCP, clientID: "exact", signIn: "http://localhost:3000/callback",
			right: []string{"http://localhost:3000/callback"},
			wrong: []string{"http://127.0.0.1:3000/callback"},
		},
		// There is nothing to compare with.
		"client that named none": {
			door: MCP, clientID: "exact",
			right: []string{"http://localhost:3000/callback", ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			registerTestClient(t, o, "native", []string{
				"http://localhost/callback", "http://127.0.0.1/callback",
			})
			registerTestClient(t, o, "exact", []string{"http://localhost:3000/callback"})

			params := newRequestForm()
			params.Set("client_id", tt.clientID)
			params.Set("redirect_uri", tt.signIn)
			if tt.signIn == "" {
				params.Del("redirect_uri")
			}
			if tt.clientID != metadata {
				params.Set("scope", "mcp")
			}
			for _, right := range tt.right {
				request := params
				if tt.pushed {
					request = url.Values{
						"client_id":   {tt.clientID},
						"request_uri": {pushRequest(t, o, params)},
					}
				}
				form := codeForm(tt.clientID, signIn(t, o, tt.door, request))
				// None of the wrong ones uses up the code.
				for _, wrong := range tt.wrong {
					form.Set("redirect_uri", wrong)
					requireInvalidGrant(t, o, form, notTheRedirectURI)
				}
				form.Set("redirect_uri", right)
				if right == "" {
					form.Del("redirect_uri")
				}
				tokens := requestTokens(t, o, form)

				// A refresh has no redirect URI to compare.
				form = refreshForm(tt.clientID, tokens.Refresh)
				form.Set("redirect_uri", "https://another.example/callback")
				requestTokens(t, o, form)
			}
		})
	}
}

func TestRedirectURIInAJSONTokenRequest(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	form := codeForm(params.Get("client_id"), signIn(t, o, ATProto, params))
	post := func(redirectURI string) *httptest.ResponseRecorder {
		body := map[string]string{"redirect_uri": redirectURI}
		for name := range form {
			body[name] = form.Get(name)
		}
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequest(http.MethodPost, "/oauth/token", bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		o.HandleToken(w, r)
		return w
	}
	w := post("http://127.0.0.1:5174/callback")
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
	require.Contains(t, w.Body.String(), notTheRedirectURI)
	w = post(params.Get("redirect_uri"))
	require.Equal(t, http.StatusOK, w.Code, w.Body)
}

// A client that signs its token requests needn't also send its client_id.
func TestRedirectURIOfAClientKnownByItsAssertion(t *testing.T) {
	const clientID = "https://client.example/client-metadata.json"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	o := newTestServer(t, WithOutboundClient(&http.Client{Transport: documents{
		clientID: map[string]any{
			"client_id": clientID, "application_type": "native", "scope": "atproto",
			"redirect_uris":                   []string{"http://127.0.0.1/callback"},
			"grant_types":                     []string{"authorization_code", "refresh_token"},
			"response_types":                  []string{"code"},
			"dpop_bound_access_tokens":        true,
			"token_endpoint_auth_method":      "private_key_jwt",
			"token_endpoint_auth_signing_alg": "ES256",
			"jwks": jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
				{Key: key.Public(), KeyID: "key-1", Use: "sig"},
			}},
		},
	}}))
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", "key-1"),
	)
	require.NoError(t, err)

	params := newRequestForm()
	params.Set("client_id", clientID)
	params.Set("redirect_uri", "http://localhost:5173/callback")
	form := codeForm(clientID, signIn(t, o, ATProto, params))
	form.Del("client_id")
	assert := func(id string) {
		assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: clientID, Subject: clientID, Audience: jwt.Audience{testIssuer}, ID: id,
			Expiry: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		}).CompactSerialize()
		require.NoError(t, err)
		form.Set("client_assertion", assertion)
		form.Set("client_assertion_type", "urn:ietf:params:oauth:client-assertion-type:jwt-bearer")
	}
	assert("1")
	form.Set("redirect_uri", "http://localhost:5174/callback")
	requireInvalidGrant(t, o, form, notTheRedirectURI)
	assert("2")
	form.Set("redirect_uri", "http://localhost:5173/callback")
	requestTokens(t, o, form)
}

func TestTokenType(t *testing.T) {
	metadata := newRequestForm().Get("client_id") + "&scope=atproto+mcp"
	for name, tt := range map[string]struct {
		door            Door
		clientID, scope string
		want            string
	}{
		"atproto":                      {ATProto, metadata, "atproto", "DPoP"},
		"atproto, with an MCP scope":   {ATProto, metadata, "atproto mcp", "DPoP"},
		"MCP":                          {MCP, metadata, "atproto", "Bearer"},
		"registered client":            {MCP, "registered", "mcp", "Bearer"},
		"registered client at atproto": {ATProto, "registered", "mcp", "Bearer"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			registerTestClient(t, o, "registered", []string{"http://127.0.0.1/callback"})
			params := newRequestForm()
			params.Set("client_id", tt.clientID)
			params.Set("scope", tt.scope)

			tokens := requestTokens(t, o, codeForm(tt.clientID, signIn(t, o, tt.door, params)))
			require.Equal(t, tt.want, tokens.Type)
			for range 2 {
				tokens = requestTokens(t, o, refreshForm(tt.clientID, tokens.Refresh))
				require.Equal(t, tt.want, tokens.Type)
			}
		})
	}
}

// Every record of a sign-in says the same of it, and when it began.
func TestSessionKeepsWhenItBegan(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	clientID := params.Get("client_id")
	code := signIn(t, o, MCP, params)

	want := storedCode(t, o, code)
	require.WithinDuration(t, time.Now(), want.Began, 5*time.Second)
	require.NotEmpty(t, want.RequestID)
	require.Equal(t, MCP, want.Door)
	require.Equal(t, params.Get("redirect_uri"), want.RedirectURI)
	require.Equal(t, params.Get("code_challenge"), want.CodeChallenge)
	require.Equal(t, "S256", want.CodeChallengeMethod)
	require.WithinDuration(t, time.Now().Add(15*time.Minute), want.ExpiresAt, 5*time.Second)
	want.RedirectURI, want.CodeChallenge, want.CodeChallengeMethod = "", "", ""

	tokens := requestTokens(t, o, codeForm(clientID, code))
	for range 3 {
		got := storedRefresh(t, o, tokens.Refresh)
		require.WithinDuration(t, time.Now().Add(30*24*time.Hour), got.ExpiresAt, 5*time.Second)
		got.ExpiresAt = want.ExpiresAt
		require.Equal(t, want, got)
		tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
	}
}

// A code or refresh token from before grants had an ID and a start gets both
// the first time it is used, and keeps them.
func TestOldSessionsKeepWhatTheyGain(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	clientID := params.Get("client_id")
	tokens := requestTokens(t, o, codeForm(clientID, signIn(t, o, ATProto, params)))
	old := oldRefreshRecord{
		ClientID: clientID, Subject: testPerson, Scopes: "atproto",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, o.storage.kv.Put(t.Context(),
		refreshKey(signatureOf(t, o, fosite.RefreshToken, tokens.Refresh)), old, time.Hour))
	code := signIn(t, o, ATProto, params)
	require.NoError(t, o.storage.kv.Put(t.Context(),
		codeKey(signatureOf(t, o, fosite.AuthorizeCode, code)), oldCodeRecord{
			ClientID: clientID, Subject: testPerson, Scopes: "atproto",
			CodeChallenge:       params.Get("code_challenge"),
			CodeChallengeMethod: params.Get("code_challenge_method"),
		}, time.Hour))
	// An old code doesn't say which redirect URI it was for.
	codeRequest := codeForm(clientID, code)
	codeRequest.Set("redirect_uri", params.Get("redirect_uri"))

	for name, first := range map[string]url.Values{
		"code": codeRequest, "refresh token": refreshForm(clientID, tokens.Refresh),
	} {
		t.Run(name, func(t *testing.T) {
			tokens := requestTokens(t, o, first)
			require.Equal(t, "DPoP", tokens.Type)
			want := storedRefresh(t, o, tokens.Refresh)
			require.NotEmpty(t, want.RequestID)
			require.WithinDuration(t, time.Now(), want.Began, 5*time.Second)
			require.Equal(t, ATProto, want.Door)
			for range 2 {
				tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
				got := storedRefresh(t, o, tokens.Refresh)
				got.ExpiresAt = want.ExpiresAt
				require.Equal(t, want, got)
			}
		})
	}
}

// unreadable is a store whose reads fail.
type unreadable struct{ keyval.Store }

func (unreadable) Get(_ context.Context, _ string, _ any) error {
	return errors.New("connection to 10.0.0.1 lost")
}

// A code or refresh token that can't be read may still be good, so its client
// isn't told that it's wrong.
func TestUnreadableGrantIsAServerError(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	clientID := params.Get("client_id")
	tokens := requestTokens(t, o, codeForm(clientID, signIn(t, o, ATProto, params)))
	code := signIn(t, o, ATProto, params)
	kv := o.storage.kv

	for name, form := range map[string]url.Values{
		"code": codeForm(clientID, code), "refresh token": refreshForm(clientID, tokens.Refresh),
	} {
		t.Run(name, func(t *testing.T) {
			o.storage.kv = unreadable{kv}
			w := postToken(t, o, form)
			require.Equal(t, http.StatusInternalServerError, w.Code, w.Body)
			var body struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.NewDecoder(strings.NewReader(w.Body.String())).Decode(&body))
			require.Equal(t, "server_error", body.Error)
			require.NotContains(t, w.Body.String(), "10.0.0.1")

			o.storage.kv = kv
			requestTokens(t, o, form)
		})
	}
}
