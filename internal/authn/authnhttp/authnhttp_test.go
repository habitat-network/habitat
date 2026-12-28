package authnhttp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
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
			name:      "the session was not granted the scope",
			err:       fmt.Errorf("%w: calling com.example.method", authn.ErrScopeMissing),
			status:    http.StatusForbidden,
			errorName: "ScopeMissingError",
		},
		{
			name:      "a group session refused in its group",
			err:       fmt.Errorf("%w: calling com.example.method", authn.ErrSessionRefused),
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
			authnhttp.WriteMintError(
				w,
				httptest.NewRequest(http.MethodGet, "/", http.NoBody),
				tc.err,
			)
			require.Equal(t, tc.status, w.Code)
			var body struct{ Error string }
			require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
			require.Equal(t, tc.errorName, body.Error)
		})
	}
}

// TestWriteErrorNamesServiceAuthRefusals: a refused service auth token is
// answered 401 under the name its verification gave it, with no
// WWW-Authenticate, as the reference group host answers.
func TestWriteErrorNamesServiceAuthRefusals(t *testing.T) {
	dir := identity.NewMockDirectory()
	serviceAuth := authn.NewServiceAuthMethod(dir, "did:web:host.test", "https://host.test")
	for name, authorization := range map[string]string{
		"AuthMissing": "",
		"BadJwt":      "Bearer not-a-jwt",
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/xrpc/com.example.method", http.NoBody)
			if authorization != "" {
				r.Header.Set("Authorization", authorization)
			}
			_, err := serviceAuth.Authenticate(r)
			require.Error(t, err)

			w := httptest.NewRecorder()
			authnhttp.WriteError(w, r, err)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			require.Empty(t, w.Header().Get("WWW-Authenticate"))
			var body atclient.ErrorBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, name, body.Name)
		})
	}
}
