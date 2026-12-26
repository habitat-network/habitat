package helpers_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func client(t *testing.T) credentials.Client {
	t.Helper()
	return credentials.Client{ID: "cid", Secrets: map[string]string{"client_secret": "shh"}}
}

func tokenServer(
	t *testing.T,
	handler func(w http.ResponseWriter, r *http.Request),
) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	return srv
}

func TestOAuth2CodeFlow(t *testing.T) {
	var form url.Values
	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		form = r.PostForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(
			[]byte(
				`{"access_token":"at","token_type":"bearer","refresh_token":"rt","expires_in":3600}`,
			),
		)
	})
	o := helpers.OAuth2{
		AuthURL:    "https://auth.example.com/authorize",
		TokenURL:   srv.URL,
		Scopes:     []string{"a", "b"},
		AuthParams: map[string]string{"access_type": "offline"},
		PKCE:       true,
	}
	in := client(t)
	u, flow, err := o.Begin(context.Background(), credentials.BeginInput{
		State: "st", RedirectURI: "https://pear/cb", Client: in,
	})
	require.NoError(t, err)
	parsed, err := url.Parse(u)
	require.NoError(t, err)
	q := parsed.Query()
	require.Equal(t, "st", q.Get("state"))
	require.Equal(t, "a b", q.Get("scope"))
	require.Equal(t, "cid", q.Get("client_id"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	require.NotEmpty(t, q.Get("code_challenge"))
	require.Equal(t, "offline", q.Get("access_type"))
	require.NotEmpty(t, flow)

	cred, params, err := o.Complete(context.Background(), credentials.CompleteInput{
		Flow: flow, RedirectURI: "https://pear/cb",
		Callback: url.Values{"code": {"thecode"}, "state": {"st"}},
		Client:   in, HTTPClient: srv.Client(),
	})
	require.NoError(t, err)
	require.Nil(t, params)
	require.Equal(t, "thecode", form.Get("code"))
	require.NotEmpty(t, form.Get("code_verifier"))
	require.Equal(t, "https://pear/cb", form.Get("redirect_uri"))
	require.WithinDuration(t, time.Now().Add(time.Hour), cred.ExpiresAt, time.Minute)

	tok, typ, exp, err := o.AccessToken(context.Background(), credentials.Source{Credential: cred})
	require.NoError(t, err)
	require.Equal(t, "at", tok)
	require.Equal(t, "Bearer", typ)
	require.Equal(t, cred.ExpiresAt, exp)

	req, _ := http.NewRequest(http.MethodGet, "https://x.example.com", http.NoBody)
	require.NoError(t, o.Authorize(req, credentials.Source{Credential: cred}))
	require.Equal(t, "Bearer at", req.Header.Get("Authorization"))
}

func TestOAuth2NoPKCE(t *testing.T) {
	o := helpers.OAuth2{
		AuthURL: "https://auth.example.com/a", TokenURL: "https://t",
		Scopes: []string{"default.scope"},
	}
	u, flow, err := o.Begin(context.Background(), credentials.BeginInput{
		State: "s", RedirectURI: "https://pear/cb", Client: client(t),
	})
	require.NoError(t, err)
	parsed, _ := url.Parse(u)
	require.Equal(t, "default.scope", parsed.Query().Get("scope"))
	require.Empty(t, parsed.Query().Get("code_challenge"))
	_ = flow
}

func refreshSource(t *testing.T, rt string) credentials.Source {
	t.Helper()
	data, err := cbor.Marshal(
		helpers.OAuth2Token{AccessToken: "old", TokenType: "Bearer", RefreshToken: rt},
	)
	require.NoError(t, err)
	return credentials.Source{
		Credential: credentials.Credential{Data: data},
		Client:     client(t),
	}
}

func TestOAuth2RefreshKeepsRefreshToken(t *testing.T) {
	srv := tokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.Equal(t, "refresh_token", r.PostForm.Get("grant_type"))
		require.Equal(t, "oldrt", r.PostForm.Get("refresh_token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"new","token_type":"Bearer","expires_in":60}`))
	})
	o := helpers.OAuth2{TokenURL: srv.URL}
	cred, err := o.Refresh(context.Background(), srv.Client(), refreshSource(t, "oldrt"))
	require.NoError(t, err)
	var tok helpers.OAuth2Token
	require.NoError(t, cbor.Unmarshal(cred.Data, &tok))
	require.Equal(t, "new", tok.AccessToken)
	require.Equal(t, "oldrt", tok.RefreshToken)
}

func TestOAuth2RefreshInvalidGrant(t *testing.T) {
	srv := tokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"secret-token-xyz"}`))
	})
	o := helpers.OAuth2{TokenURL: srv.URL}
	_, err := o.Refresh(context.Background(), srv.Client(), refreshSource(t, "oldrt"))
	require.ErrorIs(t, err, credentials.ErrReauthRequired)
	require.NotContains(t, err.Error(), "secret-token-xyz")
}

func TestOAuth2RefreshOtherErrorHasNoBody(t *testing.T) {
	srv := tokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`leaky-body-abc`))
	})
	o := helpers.OAuth2{TokenURL: srv.URL}
	_, err := o.Refresh(context.Background(), srv.Client(), refreshSource(t, "oldrt"))
	require.Error(t, err)
	require.False(t, errors.Is(err, credentials.ErrReauthRequired))
	require.NotContains(t, err.Error(), "leaky-body-abc")
}

func TestOAuth2CompleteProviderError(t *testing.T) {
	called := false
	srv := tokenServer(t, func(http.ResponseWriter, *http.Request) { called = true })
	o := helpers.OAuth2{TokenURL: srv.URL}
	_, _, err := o.Complete(context.Background(), credentials.CompleteInput{
		Callback: url.Values{"error": {"access_denied"}, "error_description": {"leak"}},
		Client:   client(t), HTTPClient: srv.Client(),
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "access_denied")
	require.NotContains(t, err.Error(), "leak")
	require.False(t, called)

	_, _, err = o.Complete(context.Background(), credentials.CompleteInput{
		Callback: url.Values{"error": {"bad value\nwith junk"}},
		Client:   client(t), HTTPClient: srv.Client(),
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "junk")

	_, _, err = o.Complete(context.Background(), credentials.CompleteInput{
		Callback: url.Values{}, Client: client(t), HTTPClient: srv.Client(),
	})
	require.Error(t, err)
	require.False(t, called)
}

var _ = oauth2.AuthStyleInParams

func TestOAuth2ClientForm(t *testing.T) {
	var f credentials.ClientForm = helpers.OAuth2ClientForm{Extra: []credentials.Field{
		{Name: "extra", Label: "Extra", Secret: true, Optional: true},
	}}
	require.Equal(t, []credentials.Field{
		{Name: "client_id", Label: "Client ID"},
		{Name: "client_secret", Label: "Client secret", Secret: true, Optional: true},
		{Name: "extra", Label: "Extra", Secret: true, Optional: true},
	}, f.Fields())

	got, err := f.Client(map[string]string{"client_id": "a", "client_secret": "s"})
	require.NoError(t, err)
	require.Equal(t, credentials.Client{
		ID: "a", Secrets: map[string]string{helpers.ClientSecretKey: "s"},
	}, got)

	// Values are trimmed, and only the form's fields are taken.
	got, err = f.Client(map[string]string{
		"client_id": " a\n", "client_secret": " s ", "extra": "\te ", "other": "o",
	})
	require.NoError(t, err)
	require.Equal(t, credentials.Client{
		ID: "a", Secrets: map[string]string{helpers.ClientSecretKey: "s", "extra": "e"},
	}, got)

	// An empty secret is left out, so PutClient keeps the stored ones.
	got, err = f.Client(map[string]string{"client_id": "a", "client_secret": "  ", "extra": ""})
	require.NoError(t, err)
	require.Empty(t, got.Secrets)

	for _, id := range []string{"", " \t"} {
		_, err = f.Client(map[string]string{"client_id": id, "client_secret": "s"})
		require.EqualError(t, err, "client ID is required")
	}
}
