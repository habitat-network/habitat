package sap

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/stretchr/testify/require"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	sap_testutil "github.com/habitat-network/habitat/pkg/sap/testutil"
)

// TestSapNotificationsRequireTheSpaceToken pins that both notification methods
// answer only for the token sap issued for the space: confirmRegistration
// echoes the challenge for it and refuses anything else, and notifySpaceUpdate
// refuses a delivery carrying another space's token.
func TestSapNotificationsRequireTheSpaceToken(t *testing.T) {
	cfg := oauth.NewPublicConfig(
		"https://sap.example.com/client-metadata.json",
		"https://sap.example.com/oauth-callback",
		[]string{"atproto"},
	)
	s, err := New(Config{
		DB:           sap_testutil.NewSapDB(t),
		OAuthClient:  oauth.NewClientApp(&cfg, oauth.NewMemStore()),
		Endpoint:     "https://sap.example.com",
		NotifySecret: []byte("secret"),
	})
	require.NoError(t, err)
	mux := http.NewServeMux()
	s.HandleNotifications(mux)

	space := habitat_syntax.SpaceURI("at:space/did:plc:org/network.habitat.group/s1")
	other := habitat_syntax.SpaceURI("at:space/did:plc:org/network.habitat.group/s2")
	post := func(method string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(
			http.MethodPost, "/xrpc/com.atproto.space."+method, bytes.NewReader(raw),
		))
		return w
	}

	w := post("confirmRegistration", map[string]string{
		"space": space.String(), "token": s.notifyTokens.Token(space), "challenge": "c1",
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"challenge":"c1"}`, w.Body.String())

	w = post("confirmRegistration", map[string]string{
		"space": space.String(), "token": s.notifyTokens.Token(other), "challenge": "c1",
	})
	require.Equal(t, http.StatusBadRequest, w.Code)

	w = post("notifySpaceUpdate", map[string]any{
		"space": space.String(), "token": s.notifyTokens.Token(other),
		"update": map[string]any{"$type": "com.atproto.space.notifySpaceUpdate#spaceDeleted"},
	})
	require.Equal(t, http.StatusBadRequest, w.Code)
}
