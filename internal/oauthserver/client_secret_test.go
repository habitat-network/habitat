package oauthserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A registered client is never given a secret, so one that sends one is
// mistaken about who it is.
func TestRegisteredClientSecretIsRefused(t *testing.T) {
	o := newTestServer(t)
	registerTestClient(t, o, "registered", []string{"http://127.0.0.1/callback"})
	pushed := newRequestForm()
	pushed.Del("scope")

	for name, tt := range map[string]struct {
		handle http.HandlerFunc
		form   url.Values
		// Without a secret the client is let in, and the request goes on to
		// this.
		wantStatus int
		wantError  string
	}{
		"token": {
			o.HandleToken,
			url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"unknown"}},
			http.StatusBadRequest, "invalid_grant",
		},
		"par": {o.HandlePAR, pushed, http.StatusCreated, ""},
	} {
		t.Run(name, func(t *testing.T) {
			send := func() (status int, oauthError string) {
				r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.form.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				w := httptest.NewRecorder()
				tt.handle(w, r)
				var body struct {
					Error string `json:"error"`
				}
				require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
				return w.Code, body.Error
			}
			tt.form.Set("client_id", "registered")
			status, oauthError := send()
			require.Equal(t, tt.wantStatus, status)
			require.Equal(t, tt.wantError, oauthError)

			tt.form.Set("client_secret", "guess")
			status, oauthError = send()
			require.Equal(t, http.StatusUnauthorized, status)
			require.Equal(t, "invalid_client", oauthError)
		})
	}
}
