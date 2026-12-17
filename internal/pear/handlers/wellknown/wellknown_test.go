package wellknown_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
	keyval_testutil "github.com/habitat-network/habitat/internal/keyval/testutil"
	"github.com/habitat-network/habitat/internal/pdsoauth"
	wellknownhandler "github.com/habitat-network/habitat/internal/pear/handlers/wellknown"
	"github.com/habitat-network/habitat/internal/pear/services"
)

func serve(
	s *services.Services,
	fn func(*services.Services, http.ResponseWriter, *http.Request),
) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	fn(s, w, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
	return w
}

func TestHealth(t *testing.T) {
	w := serve(nil, wellknownhandler.Health)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "ok", w.Body.String())
}

func TestHostDID(t *testing.T) {
	s := &services.Services{
		HostIdentity: &identity.Identity{DID: syntax.DID("did:web:pear.example.com")},
	}
	w := serve(s, wellknownhandler.HostDID)
	require.Equal(t, http.StatusOK, w.Code)
	var doc struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	require.Equal(t, "did:web:pear.example.com", doc.ID)
}

func TestOAuthClientMetadata(t *testing.T) {
	kv := keyval_testutil.New(t)
	enc, err := keyval.NewEncrypted(kv, encrypt.TestKey)
	require.NoError(t, err)
	secret, err := encrypt.GenerateKey()
	require.NoError(t, err)
	app, err := pdsoauth.NewApp(
		pdsoauth.Config{
			ClientID:    "https://pear.example.com/client-metadata.json",
			ClientURI:   "https://pear.example.com",
			CallbackURL: "https://pear.example.com/oauth-callback",
			Secret:      secret,
		},
		pdsoauth.NewStore(enc, kv, kv.Namespace("requests")),
		identity.NewMockDirectory(),
	)
	require.NoError(t, err)

	w := serve(&services.Services{OAuthClient: app}, wellknownhandler.OAuthClientMetadata)
	require.Equal(t, http.StatusOK, w.Code)
	var meta struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	require.Equal(t, "https://pear.example.com/client-metadata.json", meta.ClientID)
}
