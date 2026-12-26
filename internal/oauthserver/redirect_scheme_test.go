package oauthserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	appURI     = "com.example.app:/callback"
	refusedURI = "about://client.example/callback"
)

// publicDocument is the document of a native app that has no keys, and may be
// sent to any of uris.
func publicDocument(uris ...string) map[string]any {
	document := signingDocument(signingClientID)
	delete(document, "jwks")
	delete(document, "token_endpoint_auth_signing_alg")
	document["token_endpoint_auth_method"] = "none"
	document["redirect_uris"] = uris
	return document
}

// newRedirectServer is a server with one client, an app with publicDocument.
func newRedirectServer(t *testing.T, uris ...string) *OAuthServer {
	t.Helper()
	return newTestServer(t, WithOutboundClient(&http.Client{
		Transport: documents{signingClientID: publicDocument(uris...)},
	}))
}

func TestIsRefusedRedirect(t *testing.T) {
	for _, uri := range []string{
		"javascript:x", "vbscript:x", "data:x", "file:///x", "ftp://x", "blob:x", "about:x",
		"About:x", "ABOUT:x", " about:x", "\x00\x1f \nabout:x", "a\tb\ro\nut:x", "about\n:x",
		// Browsers read these relative to the page they are on.
		"https:/ui/x", "https:x", "https:?x", "https:", "HTTPS:/ui/x", "http:/ui/x", "http:x",
		"ht\ttps:/\n", "https:\\x",
		// As Go writes https:/\x, which a browser would open at x.
		"https:/%5Cx",
	} {
		require.True(t, IsRefusedRedirect(uri), "%q", uri)
	}
	for _, uri := range []string{
		"", "about", "/about:x", "https://client.example/about:x", "http://127.0.0.1/x", appURI,
		"https:///client.example/callback", "HTTPS://client.example", "https:/\t/client.example",
		"about.example:/x", "x-about:x", "ab out:x", "\u00a0about:x",
	} {
		require.False(t, IsRefusedRedirect(uri), "%q", uri)
	}
}

func TestRefusedRedirectAtPAR(t *testing.T) {
	o := newRedirectServer(t, appURI, refusedURI)
	push := func(uri string) (int, string) {
		form := signingRequest(signingClientID)
		form.Set("redirect_uri", uri)
		w := postBody(t, o.HandlePAR, "/", bodyEncodings["urlencoded"], form)
		return w.Code, w.Body.String()
	}
	status, body := push(refusedURI)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Contains(t, body, "invalid_request")
	require.Contains(t, body, "another site")
	status, body = push(appURI)
	require.Equal(t, http.StatusCreated, status, body)
}

// However a request got in, and whatever else is wrong with it.
func TestRefusedRedirectIsNotAnswered(t *testing.T) {
	o := newRedirectServer(t, appURI, refusedURI)
	for _, door := range []Door{ATProto, MCP} {
		for name, open := range map[string]func(form url.Values) (*Request, error){
			"open": func(form url.Values) (*Request, error) {
				return o.OpenRequest(t.Context(), door, form)
			},
			"replay": func(form url.Values) (*Request, error) {
				return o.ReplayRequest(t.Context(), door, form)
			},
		} {
			for _, scope := range []string{"atproto", "atproto transition:generic"} {
				t.Run(name+" "+string(door)+" "+scope, func(t *testing.T) {
					form := signingRequest(signingClientID)
					form.Set("scope", scope)
					form.Set("redirect_uri", refusedURI)
					req, err := open(form)
					require.ErrorIs(t, err, ErrInvalidClient)
					require.Equal(t, signingClientID, req.Client().ID)

					form.Set("redirect_uri", appURI)
					_, err = open(form)
					require.NotErrorIs(t, err, ErrInvalidClient)
				})
			}
		}
	}
}

// A pushed request may have been saved before its redirect URI was checked.
func TestPushedRequestWithRefusedRedirect(t *testing.T) {
	o := newRedirectServer(t, appURI, refusedURI)
	for uri, want := range map[string]error{appURI: nil, refusedURI: ErrInvalidClient} {
		form, name := signingRequest(signingClientID), newRequestURI()
		form.Set("redirect_uri", uri)
		require.NoError(t, o.storage.kv.Put(
			t.Context(), requestEntryKey(name), pushedRequest{Form: form}, parSessionTTL,
		))
		_, err := o.OpenRequest(t.Context(), ATProto, url.Values{
			"request_uri": {name}, "client_id": {signingClientID},
		})
		require.ErrorIs(t, err, want, uri)
	}
}
