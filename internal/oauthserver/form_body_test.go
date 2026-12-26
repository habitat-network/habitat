package oauthserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// bodyEncodings are the ways to send a form that HandlePAR and HandleToken
// accept. Each returns a body, and its content type.
var bodyEncodings = map[string]func(t *testing.T, form url.Values) (io.Reader, string){
	"urlencoded": func(_ *testing.T, form url.Values) (io.Reader, string) {
		return strings.NewReader(form.Encode()), "application/x-www-form-urlencoded"
	},
	"multipart": func(t *testing.T, form url.Values) (io.Reader, string) {
		t.Helper()
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		for name := range form {
			require.NoError(t, w.WriteField(name, form.Get(name)))
		}
		require.NoError(t, w.Close())
		return &body, w.FormDataContentType()
	},
	"JSON": func(t *testing.T, form url.Values) (io.Reader, string) {
		t.Helper()
		fields := map[string]string{}
		for name := range form {
			fields[name] = form.Get(name)
		}
		body, err := json.Marshal(fields)
		require.NoError(t, err)
		return bytes.NewReader(body), "application/json"
	},
}

// postBody sends form to handle at target, encoded by one of bodyEncodings.
func postBody(
	t *testing.T, handle http.HandlerFunc, target string,
	encode func(*testing.T, url.Values) (io.Reader, string), form url.Values,
) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := encode(t, form)
	r := httptest.NewRequest(http.MethodPost, target, body)
	r.Header.Set("Content-Type", contentType)
	w := httptest.NewRecorder()
	handle(w, r)
	return w
}

// What pear checks about a pushed request is what fosite goes on to read,
// however it was sent.
func TestPushedRequestBodies(t *testing.T) {
	for encoding, encode := range bodyEncodings {
		t.Run(encoding, func(t *testing.T) {
			var hint string
			o := newTestServer(t)
			o.hooks.CheckHint = func(_ context.Context, got string) error {
				hint = got
				if got == "unknown.example.com" {
					return errors.New("no such account")
				}
				return nil
			}
			registerTestClient(t, o, "native", []string{"http://127.0.0.1/callback"})
			params := newRequestForm()
			params.Set("client_id", "native")
			params.Del("scope") // it has none
			// Rewritten to the address the client registered.
			params.Set("redirect_uri", "http://localhost:4321/callback")
			params.Set("login_hint", "person.example.com")
			// The second has a query that can't be read, which doesn't matter.
			for _, target := range []string{"/", "/?a;b"} {
				w := postBody(t, o.HandlePAR, target, encode, params)
				require.Equal(t, http.StatusCreated, w.Code, w.Body)
				require.Equal(t, "person.example.com", hint)
			}

			params.Set("login_hint", "unknown.example.com")
			w := postBody(t, o.HandlePAR, "/", encode, params)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
			require.Contains(t, w.Body.String(), "failed to resolve login hint")
		})
	}
}

func TestUnparsableForm(t *testing.T) {
	o := newTestServer(t)
	for name, handle := range map[string]http.HandlerFunc{
		"PAR": o.HandlePAR, "token": o.HandleToken,
	} {
		t.Run(name, func(t *testing.T) {
			w := postBody(t, handle, "/", func(*testing.T, url.Values) (io.Reader, string) {
				return strings.NewReader("--x\r\ncut off"), "multipart/form-data; boundary=x"
			}, nil)
			requireOAuthError(t, w, http.StatusBadRequest, "invalid_request")
			require.Contains(t, w.Body.String(), "Unable to parse HTTP body")
		})
	}
}
