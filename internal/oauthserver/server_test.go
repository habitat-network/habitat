package oauthserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/habitat-network/habitat/internal/clientmetadata"
	dbtestutil "github.com/habitat-network/habitat/internal/db/testutil"
	"github.com/habitat-network/habitat/internal/encrypt"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
)

// newTestServer returns a server at testIssuer that accepts every scope and
// knows no login hints. Tests that sign someone in are in package authorize.
func newTestServer(t *testing.T, opts ...Option) *OAuthServer {
	t.Helper()
	o, err := NewOAuthServer(
		encrypt.TestKey,
		pdsoauth.NewDummyDirectory("http://pds.url"),
		dbtestutil.NewDB(t, Models()),
		keyval_testutil.New(t),
		noop.Meter{},
		testIssuer,
		NewJWTBearerStore(),
		Hooks{
			CheckScopes: func([]string) error { return nil },
			ResolveHint: func(context.Context, string) (syntax.DID, error) { return "", nil },
			CodeExchanged: func(context.Context, syntax.DID, string, []string) error {
				return nil
			},
		},
		opts...,
	)
	require.NoError(t, err)
	return o
}

func TestNewOAuthServerRejectsInvalidSecret(t *testing.T) {
	_, err := NewOAuthServer(
		[]byte("not valid base64"),
		nil, nil, nil, noop.Meter{},
		testIssuer,
		NewJWTBearerStore(),
		Hooks{},
	)
	require.Error(t, err)
}

// jwksHost serves an empty JWKS for every URL and records which were asked for.
type jwksHost struct {
	requested []string
}

func (h *jwksHost) RoundTrip(req *http.Request) (*http.Response, error) {
	h.requested = append(h.requested, req.URL.String())
	w := httptest.NewRecorder()
	if _, err := w.WriteString(`{"keys":[]}`); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func TestJWKSFetchedWithOutboundClient(t *testing.T) {
	host := &jwksHost{}
	o := newTestServer(t, WithOutboundClient(&http.Client{Transport: host}))

	const jwksURI = "https://client.example/jwks.json"
	_, err := o.config.GetJWKSFetcherStrategy(t.Context()).Resolve(t.Context(), jwksURI, true)
	require.NoError(t, err)
	require.Equal(t, []string{jwksURI}, host.requested)

	// Client metadata goes through the same client; the host's answer to it
	// names no client.
	const clientID = "https://client.example/client-metadata.json"
	_, err = o.storage.GetClient(t.Context(), clientID)
	require.ErrorIs(t, err, clientmetadata.ErrClientIDMismatch)
	require.Equal(t, []string{jwksURI, clientID}, host.requested)
}
