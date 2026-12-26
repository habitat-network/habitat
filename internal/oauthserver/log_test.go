package oauthserver

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ory/fosite"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/telemetry/testutil"
)

// fosite answers a pushed request with an error of its own around the cause,
// which says only what kind of error that was.
func TestPushedRequestLogsTheCause(t *testing.T) {
	key := newClientKey(t, "key-1")
	doc := signingDocument(signingClientID)
	delete(doc, "jwks")
	doc["jwks_uri"] = signingKeysURI
	docs := documents{signingClientID: doc}
	o := newTestServer(t, WithOutboundClient(&http.Client{
		Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != signingKeysURI {
				return docs.RoundTrip(r)
			}
			w := httptest.NewRecorder()
			_, err := w.WriteString("<html>")
			return w.Result(), err
		}),
	}))
	assertion := key.assertion(t, signingClientID, "secret-jti", nil)

	logs := testutil.CaptureLogs(t)
	w := postPAR(t, o, signedForm(signingRequest(signingClientID), assertion))
	requireOAuthError(t, w, http.StatusUnauthorized, "invalid_client")
	require.NotContains(t, w.Body.String(), "invalid character", "clients aren't told")

	require.Contains(t, logs.String(), "could not be authenticated")
	require.Contains(t, logs.String(), "Unable to decode JSON Web Keys")
	require.Contains(t, logs.String(), "invalid character '<'")
	for _, part := range append(strings.Split(assertion, "."), "secret-jti", key.thumbprint(t)) {
		require.NotContains(t, logs.String(), part)
	}
}

func TestLogErrorNamesACauseOnce(t *testing.T) {
	inner := fosite.ErrServerError.WithHint("the inner hint").WithDebug("the inner detail")
	var middle error = fosite.ErrInvalidRequest.WithHint("the middle hint").WithWrap(inner)
	outer := fosite.ErrInvalidClient.WithHint("the outer hint").WithDebug("the outer detail")
	for name, tt := range map[string]struct {
		err         error
		once, never []string
	}{
		"no cause": {
			outer, []string{"the outer hint", "the outer detail"}, []string{"cause"},
		},
		"a cause of another kind": {
			outer.WithWrap(errors.New("the outer detail")),
			[]string{"the outer hint", "the outer detail"}, []string{"cause"},
		},
		"the same detail in the cause": {
			fosite.ErrServerError.WithDebug("the inner detail").WithWrap(inner),
			[]string{"the inner hint", "the inner detail"}, []string{"cause_debug"},
		},
		"several causes": {
			outer.WithWrap(fmt.Errorf("while checking: %w", middle)),
			[]string{"the outer hint", "the outer detail", "the inner hint", "the inner detail"},
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := testutil.CaptureLogs(t)
			logError(t.Context(), tt.err)
			for _, text := range tt.once {
				require.Equal(t, 1, strings.Count(logs.String(), text), "%s: %s", text, logs)
			}
			for _, text := range tt.never {
				require.NotContains(t, logs.String(), text)
			}
		})
	}
}
