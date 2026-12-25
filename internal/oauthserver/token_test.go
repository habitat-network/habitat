package oauthserver

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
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

// moveClock gives o's store a clock that stands still until it is moved with
// what this returns. fosite and the store's expiry have the real time.
func moveClock(o *OAuthServer) (advance func(time.Duration)) {
	now := time.Now()
	o.storage.now = func() time.Time { return now }
	return func(d time.Duration) { now = now.Add(d) }
}

// pastGrace is long enough for a second use to count as reuse.
const pastGrace = reuseGrace + time.Second

// hookedStore runs before ahead of every call, which fails with its error.
type hookedStore struct {
	keyval.Store
	before func(op, key string, ttl time.Duration) error
}

func (s hookedStore) Get(ctx context.Context, key string, dst any) error {
	if err := s.before("Get", key, 0); err != nil {
		return err
	}
	return s.Store.Get(ctx, key, dst)
}

func (s hookedStore) Put(ctx context.Context, key string, value any, ttl time.Duration) error {
	if err := s.before("Put", key, ttl); err != nil {
		return err
	}
	return s.Store.Put(ctx, key, value, ttl)
}

func (s hookedStore) PutIfAbsent(
	ctx context.Context, key string, value any, ttl time.Duration,
) error {
	if err := s.before("PutIfAbsent", key, ttl); err != nil {
		return err
	}
	return s.Store.PutIfAbsent(ctx, key, value, ttl)
}

func (s hookedStore) Consume(ctx context.Context, key string, dst any) error {
	if err := s.before("Consume", key, 0); err != nil {
		return err
	}
	return s.Store.Consume(ctx, key, dst)
}

func (s hookedStore) Delete(ctx context.Context, key string) error {
	if err := s.before("Delete", key, 0); err != nil {
		return err
	}
	return s.Store.Delete(ctx, key)
}

// postWithHook sends form to the token endpoint, and runs hook ahead of its
// store call number n, counted from 0. call is that one, such as
// "Get refresh", or "" if there were no more than n. What hook itself sends
// isn't counted.
func postWithHook(
	t *testing.T, o *OAuthServer, form url.Values, n int, hook func() error,
) (w *httptest.ResponseRecorder, call string) {
	t.Helper()
	return postContextWithHook(t.Context(), t, o, form, n, hook)
}

// postContextWithHook is postWithHook for a request with ctx.
func postContextWithHook(
	ctx context.Context,
	t *testing.T, o *OAuthServer, form url.Values, n int, hook func() error,
) (w *httptest.ResponseRecorder, call string) {
	t.Helper()
	kv, seen := o.storage.kv, 0
	defer func() { o.storage.kv = kv }()
	o.storage.kv = hookedStore{kv, func(op, key string, _ time.Duration) error {
		seen++
		if seen != n+1 {
			return nil
		}
		kind, _, _ := strings.Cut(key, "/")
		call = op + " " + kind
		return hook()
	}}
	r := httptest.NewRequestWithContext(
		ctx, http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()),
	)
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	o.HandleToken(w, r)
	return w, call
}

// requireRefused checks that w is a client's error with nothing in it that
// only pear should see.
func requireRefused(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
	require.Regexp(t, `^{"error":"invalid_(grant|request)","error_description":"[^"]+"}$`, w.Body)
	for _, private := range []string{
		"access_token", "keyval", "can not be found", "invalidated",
	} {
		require.NotContains(t, w.Body.String(), private)
	}
}

func requireServerError(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body)
	require.Contains(t, w.Body.String(), `"error":"server_error"`)
	require.NotContains(t, w.Body.String(), "access_token")
	require.NotContains(t, w.Body.String(), "10.0.0.1")
}

// tokensOf is what w gave, which must be tokens.
func tokensOf(t *testing.T, w *httptest.ResponseRecorder) issuedTokens {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body)
	var tokens issuedTokens
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tokens))
	require.NotEmpty(t, tokens.Refresh)
	return tokens
}

// signInTokens signs testPerson in to newRequestForm's client, which it also
// returns, and exchanges the code.
func signInTokens(t *testing.T, o *OAuthServer) (clientID string, tokens issuedTokens) {
	t.Helper()
	params := newRequestForm()
	clientID = params.Get("client_id")
	return clientID, requestTokens(t, o, codeForm(clientID, signIn(t, o, ATProto, params)))
}

// makeOld replaces the record of a refresh token with one from before grants
// had an ID.
func makeOld(t *testing.T, o *OAuthServer, clientID, token string) {
	t.Helper()
	require.NoError(t, o.storage.kv.Put(t.Context(),
		refreshKey(signatureOf(t, o, fosite.RefreshToken, token)),
		json.RawMessage(fmt.Sprintf(
			`{"client_id":%q,"subject":%q,"scopes":"atproto","expires_at":%q}`,
			clientID, testPerson, time.Now().Add(time.Hour).Format(time.RFC3339),
		)),
		time.Hour,
	))
}

const (
	codeWasUsed    = "The authorization code has already been used."
	refreshWasUsed = "The refresh token was already used."
	refreshIsWrong = "The refresh token is malformed or not valid."
)

func TestCodeWorksOnce(t *testing.T) {
	for name, by := range map[string]string{
		"by its client": newRequestForm().Get("client_id"),
		// Whoever has the code now, it has leaked.
		"by another client": "another",
	} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			registerTestClient(t, o, "another", []string{"http://127.0.0.1/callback"})
			params := newRequestForm()
			clientID := params.Get("client_id")
			_, other := signInTokens(t, o)
			code := signIn(t, o, ATProto, params)
			tokens := requestTokens(t, o, codeForm(clientID, code))
			// Its session is known by the code however often it was refreshed.
			tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))

			requireInvalidGrant(t, o, codeForm(by, code), codeWasUsed)
			requireInvalidGrant(t, o, refreshForm(clientID, tokens.Refresh), refreshIsWrong)
			requireInvalidGrant(t, o, codeForm(clientID, code), codeWasUsed)
			requestTokens(t, o, refreshForm(clientID, other.Refresh))
		})
	}
}

// atOnce sends form twice, and holds each request at its call of op on a kind
// of key until the other is there too.
func atOnce(
	t *testing.T, o *OAuthServer, form url.Values, op, kind string,
) (won issuedTokens, lost *httptest.ResponseRecorder) {
	t.Helper()
	kv := o.storage.kv
	defer func() { o.storage.kv = kv }()
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	o.storage.kv = hookedStore{kv, func(gotOp, key string, _ time.Duration) error {
		if gotOp != op || !strings.HasPrefix(key, kind+"/") {
			return nil
		}
		arrived.Done()
		select {
		case <-both:
			return nil
		case <-time.After(10 * time.Second):
			return errors.New("the other request never came")
		}
	}}

	answers := make([]*httptest.ResponseRecorder, 2)
	var done sync.WaitGroup
	for i := range answers {
		done.Go(func() { answers[i] = postToken(t, o, form) })
	}
	done.Wait()
	if answers[0].Code != http.StatusOK {
		answers[0], answers[1] = answers[1], answers[0]
	}
	return tokensOf(t, answers[0]), answers[1]
}

func TestTwoExchangesAtOnce(t *testing.T) {
	o := newTestServer(t)
	params := newRequestForm()
	clientID := params.Get("client_id")
	form := codeForm(clientID, signIn(t, o, ATProto, params))

	won, lost := atOnce(t, o, form, "PutIfAbsent", "code-used")
	requireRefused(t, lost)
	require.Contains(t, lost.Body.String(), `"invalid_grant"`)
	require.Contains(t, lost.Body.String(), codeWasUsed)
	requestTokens(t, o, refreshForm(clientID, won.Refresh))
}

func TestReusedRefreshTokenSignsOut(t *testing.T) {
	o := newTestServer(t)
	advance := moveClock(o)
	clientID, first := signInTokens(t, o)
	_, other := signInTokens(t, o)
	second := requestTokens(t, o, refreshForm(clientID, first.Refresh))
	advance(pastGrace)

	requireInvalidGrant(t, o, refreshForm(clientID, first.Refresh), refreshWasUsed)
	requireInvalidGrant(t, o, refreshForm(clientID, second.Refresh), refreshIsWrong)
	// It stays that way.
	requireInvalidGrant(t, o, refreshForm(clientID, first.Refresh), refreshWasUsed)
	requireInvalidGrant(t, o, refreshForm(clientID, second.Refresh), refreshIsWrong)
	// Another sign-in of the same person and client isn't affected.
	requestTokens(t, o, refreshForm(clientID, other.Refresh))
}

func TestReuseWithinAMinuteIsOnlyRefused(t *testing.T) {
	o := newTestServer(t)
	advance := moveClock(o)
	clientID, tokens := signInTokens(t, o)
	first := tokens
	tokens = requestTokens(t, o, refreshForm(clientID, first.Refresh))
	for _, wait := range []time.Duration{0, reuseGrace} {
		advance(wait)
		requireInvalidGrant(t, o, refreshForm(clientID, first.Refresh), refreshIsWrong)
		tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
	}
}

// Whichever record the two read, reuse signs out the session that won.
func TestTwoRefreshesAtOnce(t *testing.T) {
	for name, old := range map[string]bool{"new record": false, "old record": true} {
		t.Run(name, func(t *testing.T) {
			o := newTestServer(t)
			advance := moveClock(o)
			clientID, tokens := signInTokens(t, o)
			if old {
				makeOld(t, o, clientID, tokens.Refresh)
			}
			form := refreshForm(clientID, tokens.Refresh)

			won, lost := atOnce(t, o, form, "Consume", "refresh")
			requireRefused(t, lost)
			won = requestTokens(t, o, refreshForm(clientID, won.Refresh))

			advance(pastGrace)
			requireInvalidGrant(t, o, form, refreshWasUsed)
			requireInvalidGrant(t, o, refreshForm(clientID, won.Refresh), refreshIsWrong)
		})
	}
}

// Whenever a second exchange of a code runs during the first, one gets tokens.
// They only refresh if each request found the code unused when it started.
func TestExchangeDuringAnother(t *testing.T) {
	for n := 0; ; n++ {
		o := newTestServer(t)
		params := newRequestForm()
		clientID := params.Get("client_id")
		form := codeForm(clientID, signIn(t, o, ATProto, params))
		var won, lost *httptest.ResponseRecorder
		won, call := postWithHook(t, o, form, n, func() error {
			lost = postToken(t, o, form)
			return nil
		})
		if call == "" {
			require.Greater(t, n, 3)
			return
		}
		t.Log("before", n, call)
		// The first request starts by reading the code and its marker, calls 0
		// and 1. If it won all the same, the second came after the marker.
		signedOut := n < 2 || won.Code == http.StatusOK
		if won.Code != http.StatusOK {
			won, lost = lost, won
		}
		requireRefused(t, lost)
		require.Contains(t, lost.Body.String(), codeWasUsed)
		refresh := refreshForm(clientID, tokensOf(t, won).Refresh)
		if signedOut {
			requireInvalidGrant(t, o, refresh, refreshIsWrong)
		} else {
			requestTokens(t, o, refresh)
		}
	}
}

// Whenever a second refresh with the token runs during the first, one gets
// tokens, which work, and reuse signs out that one's session.
func TestRefreshDuringAnother(t *testing.T) {
	for name, old := range map[string]bool{"new record": false, "old record": true} {
		t.Run(name, func(t *testing.T) {
			for n := 0; ; n++ {
				o := newTestServer(t)
				advance := moveClock(o)
				clientID, tokens := signInTokens(t, o)
				if old {
					makeOld(t, o, clientID, tokens.Refresh)
				}
				form := refreshForm(clientID, tokens.Refresh)
				var won, lost *httptest.ResponseRecorder
				won, call := postWithHook(t, o, form, n, func() error {
					lost = postToken(t, o, form)
					return nil
				})
				if call == "" {
					require.Greater(t, n, 3)
					return
				}
				t.Log("before", n, call)
				if won.Code != http.StatusOK {
					won, lost = lost, won
				}
				requireRefused(t, lost)
				next := requestTokens(t, o, refreshForm(clientID, tokensOf(t, won).Refresh))

				advance(pastGrace)
				requireInvalidGrant(t, o, form, refreshWasUsed)
				requireInvalidGrant(t, o, refreshForm(clientID, next.Refresh), refreshIsWrong)
			}
		})
	}
}

func TestRefreshRecordFromBefore(t *testing.T) {
	o := newTestServer(t)
	advance := moveClock(o)
	clientID, tokens := signInTokens(t, o)
	makeOld(t, o, clientID, tokens.Refresh)

	second := requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
	third := requestTokens(t, o, refreshForm(clientID, second.Refresh))
	advance(pastGrace)
	requireInvalidGrant(t, o, refreshForm(clientID, tokens.Refresh), refreshWasUsed)
	requireInvalidGrant(t, o, refreshForm(clientID, third.Refresh), refreshIsWrong)
}

// Whenever a session is signed out during a refresh, the tokens the refresh
// may still get don't refresh again.
func TestRevokedFamilyStaysRevoked(t *testing.T) {
	for n := 0; ; n++ {
		o := newTestServer(t)
		advance := moveClock(o)
		clientID, first := signInTokens(t, o)
		second := requestTokens(t, o, refreshForm(clientID, first.Refresh))
		advance(pastGrace)

		w, call := postWithHook(t, o, refreshForm(clientID, second.Refresh), n, func() error {
			requireInvalidGrant(t, o, refreshForm(clientID, first.Refresh), refreshWasUsed)
			return nil
		})
		if call == "" {
			require.Greater(t, n, 3)
			return
		}
		t.Log("before", call)
		if w.Code != http.StatusOK {
			requireRefused(t, w)
			continue
		}
		requireInvalidGrant(t, o, refreshForm(clientID, tokensOf(t, w).Refresh), refreshIsWrong)
	}
}

// The store failing at any call gives a server error and no tokens.
func TestStoreFailureRefuses(t *testing.T) {
	for name, tt := range map[string]struct {
		// prepare returns the request to send, and reads the calls it must
		// make.
		prepare func(t *testing.T, o *OAuthServer) url.Values
		calls   []string
	}{
		"code": {
			func(t *testing.T, o *OAuthServer) url.Values {
				params := newRequestForm()
				return codeForm(params.Get("client_id"), signIn(t, o, ATProto, params))
			},
			[]string{"Get code", "Get code-used", "PutIfAbsent code-used", "Put refresh"},
		},
		"used code": {
			func(t *testing.T, o *OAuthServer) url.Values {
				params := newRequestForm()
				form := codeForm(params.Get("client_id"), signIn(t, o, ATProto, params))
				requestTokens(t, o, form)
				return form
			},
			[]string{"Get code", "Get code-used", "Put revoked"},
		},
		"refresh token": {
			func(t *testing.T, o *OAuthServer) url.Values {
				clientID, tokens := signInTokens(t, o)
				return refreshForm(clientID, tokens.Refresh)
			},
			[]string{
				"Get refresh", "Get revoked", "Put refresh-used", "Consume refresh", "Put refresh",
			},
		},
		"used refresh token": {
			func(t *testing.T, o *OAuthServer) url.Values {
				advance := moveClock(o)
				clientID, tokens := signInTokens(t, o)
				form := refreshForm(clientID, tokens.Refresh)
				requestTokens(t, o, form)
				advance(pastGrace)
				return form
			},
			[]string{"Get refresh", "Get refresh-used", "Put revoked"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls []string
			for n := 0; ; n++ {
				o := newTestServer(t)
				form := tt.prepare(t, o)
				w, call := postWithHook(t, o, form, n, func() error {
					return errors.New("connection to 10.0.0.1 lost")
				})
				if call == "" {
					break
				}
				t.Log("failing", call)
				requireServerError(t, w)
				calls = append(calls, call)
			}
			require.Subset(t, calls, tt.calls)
		})
	}
}

// A refresh that fails before its token is used up can be tried again, however
// long after, and the token is recognised once it was used.
func TestFailedRefreshCanBeTriedAgain(t *testing.T) {
	var calls []string
	for n := 0; ; n++ {
		o := newTestServer(t)
		advance := moveClock(o)
		clientID, tokens := signInTokens(t, o)
		form := refreshForm(clientID, tokens.Refresh)
		w, call := postWithHook(t, o, form, n, func() error {
			return errors.New("connection to 10.0.0.1 lost")
		})
		t.Log("failing", call)
		requireServerError(t, w)
		calls = append(calls, call)
		advance(pastGrace)
		if call == "Put refresh" {
			// The new token is lost, and the old one is used.
			requireInvalidGrant(t, o, form, refreshWasUsed)
			break
		}

		tokens = requestTokens(t, o, form)
		// The minute counts from when it worked.
		requireInvalidGrant(t, o, form, refreshIsWrong)
		tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
		advance(pastGrace)
		requireInvalidGrant(t, o, form, refreshWasUsed)
		requireInvalidGrant(t, o, refreshForm(clientID, tokens.Refresh), refreshIsWrong)
	}
	require.Contains(t, calls, "Put refresh-used")
	require.Contains(t, calls, "Consume refresh")
}

func TestReuseIsLoggedWithoutSecrets(t *testing.T) {
	o := newTestServer(t)
	advance := moveClock(o)
	params := newRequestForm()
	clientID := params.Get("client_id")
	code := signIn(t, o, ATProto, params)
	first := requestTokens(t, o, codeForm(clientID, code))
	// Its family is named after its signature.
	makeOld(t, o, clientID, first.Refresh)
	second := requestTokens(t, o, refreshForm(clientID, first.Refresh))
	advance(pastGrace)

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	for name, form := range map[string]url.Values{
		"code": codeForm(clientID, code), "refresh token": refreshForm(clientID, first.Refresh),
	} {
		logs.Reset()
		postToken(t, o, form)
		require.Regexp(
			t,
			`level=WARN msg="[^"]*`+name+`[^"]*used again[^"]*" client_id="`,
			logs.String(),
		)
	}
	for _, form := range []url.Values{
		codeForm(clientID, code), refreshForm(clientID, first.Refresh),
		refreshForm(clientID, second.Refresh),
	} {
		postToken(t, o, form)
	}
	for _, secret := range []string{
		code, signatureOf(t, o, fosite.AuthorizeCode, code),
		first.Refresh, signatureOf(t, o, fosite.RefreshToken, first.Refresh),
		second.Refresh, signatureOf(t, o, fosite.RefreshToken, second.Refresh),
	} {
		require.NotContains(t, logs.String(), secret)
	}
}

// Once pear has seen that a code or refresh token is used again, its client
// can't stop the session from being signed out by hanging up. Before that,
// nothing has happened, and the next try is seen.
func TestReuseSignsOutWhenTheClientHangsUp(t *testing.T) {
	for name, tt := range map[string]struct {
		kind   fosite.TokenType
		before []string // the calls before it has seen it
		after  []string
	}{
		"code": {
			fosite.AuthorizeCode, []string{"Get code", "Get code-used"}, []string{"Put revoked"},
		},
		"refresh token": {
			fosite.RefreshToken, []string{"Get refresh", "Get refresh-used"},
			[]string{"Delete refresh", "Put revoked"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls []string
			for n := 0; ; n++ {
				o := newTestServer(t)
				advance := moveClock(o)
				params := newRequestForm()
				clientID := params.Get("client_id")
				form := codeForm(clientID, signIn(t, o, ATProto, params))
				tokens := requestTokens(t, o, form)
				if tt.kind == fosite.RefreshToken {
					form = refreshForm(clientID, tokens.Refresh)
					tokens = requestTokens(t, o, form)
					advance(pastGrace)
				}

				ctx, hangUp := context.WithCancel(t.Context())
				w, call := postContextWithHook(ctx, t, o, form, n, func() error {
					hangUp()
					return nil
				})
				hangUp()
				require.NotContains(t, w.Body.String(), "access_token")
				if call == "" {
					break
				}
				t.Log("hanging up before", call)
				if slices.Contains(tt.before, call) {
					tokens = requestTokens(t, o, refreshForm(clientID, tokens.Refresh))
					postToken(t, o, form)
				}
				requireInvalidGrant(t, o, refreshForm(clientID, tokens.Refresh), refreshIsWrong)
				calls = append(calls, call)
			}
			require.Equal(t, append(tt.before, tt.after...), calls)
		})
	}
}
