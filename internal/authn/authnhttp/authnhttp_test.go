package authnhttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/authn/authnhttp"
)

func TestWriteError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		status    int
		errorName string
		challenge string
	}{
		{
			name:      "no credential",
			err:       authn.ErrNoCredential,
			status:    http.StatusUnauthorized,
			errorName: "Unauthorized",
		},
		{
			name:      "revoked space credential",
			err:       fmt.Errorf("%w: %w", authn.ErrInvalidCredential, authn.ErrCredentialRevoked),
			status:    http.StatusUnauthorized,
			errorName: "CredentialRevoked",
		},
		{
			name:      "invalid access token",
			err:       fmt.Errorf("oauth: %w: expired", authn.ErrInvalidToken),
			status:    http.StatusUnauthorized,
			errorName: "Unauthorized",
			challenge: `Bearer error="invalid_token"`,
		},
		{
			name:      "malformed credential",
			err:       fmt.Errorf("space credential: %w", authn.ErrMalformedCredential),
			status:    http.StatusBadRequest,
			errorName: "InvalidRequest",
		},
		{
			name:      "any other invalid credential",
			err:       fmt.Errorf("service auth: %w", authn.ErrInvalidCredential),
			status:    http.StatusUnauthorized,
			errorName: "Unauthorized",
		},
		{
			name:      "a credential that could not be checked",
			err:       errors.New("database is down"),
			status:    http.StatusInternalServerError,
			errorName: "ServerError",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/xrpc/any.method", http.NoBody)
			authnhttp.WriteError(w, r, tc.err)

			require.Equal(t, tc.status, w.Code)
			require.Equal(t, tc.challenge, w.Header().Get("WWW-Authenticate"))
			var body atclient.ErrorBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, tc.errorName, body.Name)
		})
	}
}

func TestWriteMintError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		status    int
		errorName string
	}{
		{
			name:      "the caller may not have service auth signed",
			err:       fmt.Errorf("%w: the group account is not one of its members", authn.ErrDenied),
			status:    http.StatusForbidden,
			errorName: "Forbidden",
		},
		{
			name:      "it could not be decided",
			err:       errors.New("database is down"),
			status:    http.StatusInternalServerError,
			errorName: "ServerError",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			authnhttp.WriteMintError(w, httptest.NewRequest(http.MethodGet, "/", http.NoBody), tc.err)
			require.Equal(t, tc.status, w.Code)
			var body struct{ Error, Message string }
			require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
			require.Equal(t, tc.errorName, body.Error)
			if tc.status == http.StatusInternalServerError {
				require.NotContains(t, body.Message, "database")
			}
		})
	}
}
