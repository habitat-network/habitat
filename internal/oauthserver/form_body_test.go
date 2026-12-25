package oauthserver

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/login"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	"github.com/habitat-network/habitat/internal/signin"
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

// requireOAuthError checks that w is the error want.
func requireOAuthError(
	t *testing.T, w *httptest.ResponseRecorder, status int, want string,
) {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body)
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Equal(t, want, body["error"], w.Body)
}

// What pear checks about a pushed request is what fosite goes on to read,
// however it was sent.
func TestPushedRequestBodies(t *testing.T) {
	for encoding, encode := range bodyEncodings {
		t.Run(encoding, func(t *testing.T) {
			o := newBrowserFixture(t).o
			registerTestClient(t, o, "native", []string{"http://127.0.0.1/callback"})
			params := url.Values{
				"client_id": {"native"}, "response_type": {"code"}, "state": {"state-aaaa"},
				"code_challenge": {strings.Repeat("x", 43)}, "code_challenge_method": {"S256"},
				// Rewritten to the address the client registered.
				"redirect_uri": {"http://localhost:4321/callback"},
				"login_hint":   {testPerson},
			}
			// The second has a query that can't be read, which doesn't matter.
			for _, target := range []string{"/", "/?a;b"} {
				w := postBody(t, o.HandlePAR, target, encode, params)
				require.Equal(t, http.StatusCreated, w.Code, w.Body)
				var pushed struct {
					RequestURI string `json:"request_uri"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &pushed))
				stored, err := o.storage.GetPARSession(t.Context(), pushed.RequestURI)
				require.NoError(t, err)
				require.Equal(t, testPerson, stored.GetSession().GetSubject())
			}

			var err error
			o.signin, err = signin.New(
				&login.Router{},
				unknownHandles{
					pdsoauth.NewDummyDirectory("http://pds.url"),
				},
				nil,
				nil,
				keyval_testutil.New(t),
				noop.Meter{},
				time.Now,
			)
			require.NoError(t, err)
			w := postBody(t, o.HandlePAR, "/", encode, params)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body)
			require.Contains(t, w.Body.String(), "failed to resolve login hint")
		})
	}
}

func TestUnparsableForm(t *testing.T) {
	o := newBrowserFixture(t).o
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
