package identity

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	indigoidentity "github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/httpx"
)

func TestNewDirectoryResolvesPLCAgainstGivenURL(t *testing.T) {
	did := syntax.DID("did:plc:abcdefghijklmnopqrstuvwx")
	var requested string
	plc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          did.String(),
			"alsoKnownAs": []string{"at://alice.example.com"},
			"service": []map[string]string{{
				"id":              "#atproto_pds",
				"type":            "AtprotoPersonalDataServer",
				"serviceEndpoint": "https://pds.example.com",
			}},
		})
	}))
	defer plc.Close()

	ident, err := NewDirectory(WithPLCURL(plc.URL)).LookupDID(t.Context(), did)
	require.NoError(t, err)
	require.Equal(t, "/"+did.String(), requested)
	require.Equal(t, "https://pds.example.com", ident.PDSEndpoint())
}

func TestNewDirectoryDefaultsToPublicDirectory(t *testing.T) {
	require.NotNil(t, NewDirectory())
}

// TestNewDirectoryIgnoresEmptyPLCURL checks that an unset HABITAT_PLC_URL
// doesn't wipe out the public directory default.
func TestNewDirectoryIgnoresEmptyPLCURL(t *testing.T) {
	base := directoryBase(t, NewDirectory(WithPLCURL("")))
	require.Equal(t, indigoidentity.DefaultPLCURL, base.PLCURL)
}

// TestNewDirectoryRefusesLoopbackByDefault pins the SSRF protection of the
// default directory: did:web documents are fetched only from public addresses.
func TestNewDirectoryRefusesLoopbackByDefault(t *testing.T) {
	base := directoryBase(t, NewDirectory())
	resp, err := base.HTTPClient.Get("https://127.0.0.1:443/.well-known/did.json")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.ErrorIs(t, err, httpx.ErrNonPublicAddress)
}

// TestNewDirectoryUsesGivenHTTPClient checks that the directory resolves
// through the client it is given, so a test bed or local development can pass
// one that reaches its own network.
func TestNewDirectoryUsesGivenHTTPClient(t *testing.T) {
	// A port nothing is listening on, so the request fails at connect time.
	// What matters is that it is not refused for dialing a loopback address.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())

	client := &http.Client{Timeout: time.Second, Transport: http.DefaultTransport}
	base := directoryBase(t, NewDirectory(WithHTTPClient(client)))

	resp, err := base.HTTPClient.Get("https://" + addr + "/.well-known/did.json")
	if resp != nil {
		_ = resp.Body.Close()
	}
	require.Error(t, err)
	require.NotErrorIs(t, err, httpx.ErrNonPublicAddress)
}

func directoryBase(t *testing.T, dir indigoidentity.Directory) *indigoidentity.BaseDirectory {
	t.Helper()
	cache, ok := dir.(*indigoidentity.CacheDirectory)
	require.True(t, ok)
	base, ok := cache.Inner.(*indigoidentity.BaseDirectory)
	require.True(t, ok)
	return base
}
