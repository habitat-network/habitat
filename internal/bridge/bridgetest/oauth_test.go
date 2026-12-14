package bridgetest

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/bridge"
)

const testRedirect = "https://pear.example.com/callback"

// fakeLinker returns the fake connector's account linker over a source that
// signs in through srv.
func fakeLinker(srv *OAuthServer) bridge.AccountLinker {
	src := NewSource()
	src.SetOAuth(srv)
	return &fakeConnector{src: src}
}

// signInAs runs a whole sign-in through linker as account and returns the
// token-bearing client.
func signInAs(
	t *testing.T, srv *OAuthServer, linker bridge.AccountLinker, account string,
) *http.Client {
	t.Helper()
	ctx := t.Context()
	cfg, err := linker.LinkOAuth(ctx, bridge.LinkEnv{})
	require.NoError(t, err)
	cfg.RedirectURL = testRedirect
	verifier := oauth2.GenerateVerifier()
	authURL := cfg.AuthCodeURL("st", oauth2.S256ChallengeOption(verifier))
	state, code := srv.SignIn(t, authURL, account)
	require.Equal(t, "st", state)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	require.NoError(t, err)
	return cfg.Client(ctx, token)
}

func TestOAuthServerSignsInAsTheAccount(t *testing.T) {
	t.Parallel()
	srv := NewOAuthServer(t)
	linker := fakeLinker(srv)
	client := signInAs(t, srv, linker, "U7")
	got, err := linker.Whoami(t.Context(), bridge.LinkEnv{}, client)
	require.NoError(t, err)
	require.Equal(t, bridge.LinkedAccount{ExternalID: "U7", Name: "Fake U7"}, got)
	require.Len(t, srv.IssuedTokens(), 1)
}

func TestOAuthServerRefusesBadExchanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := NewOAuthServer(t)
	cfg, err := srv.LinkOAuth(ctx, bridge.LinkEnv{})
	require.NoError(t, err)
	cfg.RedirectURL = testRedirect
	verifier := oauth2.GenerateVerifier()
	authURL := cfg.AuthCodeURL("st", oauth2.S256ChallengeOption(verifier))

	_, code := srv.SignIn(t, authURL, "U7")
	_, err = cfg.Exchange(ctx, code, oauth2.VerifierOption(oauth2.GenerateVerifier()))
	require.ErrorContains(t, err, "invalid_grant", "the wrong verifier")
	_, err = cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	require.ErrorContains(t, err, "invalid_grant", "a code is used once")

	_, code = srv.SignIn(t, authURL, "U7")
	other := *cfg
	other.ClientSecret = "wrong"
	_, err = other.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	require.ErrorContains(t, err, "invalid_client")

	_, code = srv.SignIn(t, authURL, "U7")
	other = *cfg
	other.RedirectURL = "https://elsewhere.example.com/"
	_, err = other.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	require.ErrorContains(t, err, "invalid_grant", "the redirect must match")

	resp, err := http.Get(srv.URL + "/authorize?client_id=" + OAuthClientID)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "no PKCE")

	q := url.Values{
		"client_id": {OAuthClientID}, "redirect_uri": {"%zz"},
		"code_challenge_method": {"S256"}, "code_challenge": {"c"},
	}
	resp, err = http.Get(srv.URL + "/authorize?" + q.Encode())
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a bad redirect uri")

	resp, err = http.Post(srv.URL+"/token", "application/x-www-form-urlencoded",
		strings.NewReader("%zz"))
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode, "a bad form")
	require.Empty(t, srv.IssuedTokens())
}

func TestOAuthServerWhoamiRefusesUnknownToken(t *testing.T) {
	t.Parallel()
	srv := NewOAuthServer(t)
	_, err := srv.Whoami(t.Context(), bridge.LinkEnv{}, http.DefaultClient)
	require.ErrorIs(t, err, ErrUserinfo)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = srv.Whoami(ctx, bridge.LinkEnv{}, http.DefaultClient)
	require.ErrorIs(t, err, context.Canceled)
}

func TestFakeConnectorLinksOnlyWithOAuth(t *testing.T) {
	t.Parallel()
	linker := &fakeConnector{src: NewSource()}
	_, err := linker.LinkOAuth(t.Context(), bridge.LinkEnv{})
	require.ErrorIs(t, err, ErrNoOAuth)
	_, err = linker.Whoami(t.Context(), bridge.LinkEnv{}, http.DefaultClient)
	require.ErrorIs(t, err, ErrNoOAuth)
}
