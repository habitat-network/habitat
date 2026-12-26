package oauthserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMCPOAuthRegisterValidation(t *testing.T) {
	o := newTestServer(t)
	for name, body := range map[string]map[string]any{
		"no redirect uris":       {},
		"non-loopback http":      {"redirect_uris": []string{"http://evil.example/cb"}},
		"javascript scheme":      {"redirect_uris": []string{"javascript:alert(1)"}},
		"https without a host":   {"redirect_uris": []string{"https:///evil.example/cb"}},
		"unsupported grant type": {"redirect_uris": []string{"http://127.0.0.1:9/callback"}, "grant_types": []string{"password"}},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := json.Marshal(body)
			require.NoError(t, err)
			w := httptest.NewRecorder()
			o.HandleMCPRegister(
				w, httptest.NewRequest(http.MethodPost, MCPRegisterPath, bytes.NewReader(b)),
			)
			require.Equal(t, http.StatusBadRequest, w.Code)
			require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		})
	}
	// Native app custom schemes and https are fine.
	for _, uri := range []string{"cursor://anysphere.cursor/callback", "https://claude.ai/api/mcp/auth_callback"} {
		require.NoError(t, validateRedirectURI(uri))
	}
}

func TestMCPOAuthMetadata(t *testing.T) {
	w := httptest.NewRecorder()
	newTestServer(t).HandleMCPMetadata(
		w, httptest.NewRequest(http.MethodGet, MCPMetadataPath, http.NoBody),
	)
	var md map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&md))
	require.Equal(t, testIssuer+"/mcp", md["issuer"])
	require.Equal(t, testIssuer+MCPRegisterPath, md["registration_endpoint"])
	require.Equal(t, testIssuer+MCPAuthorizePath, md["authorization_endpoint"])
	require.NotContains(t, md, "scopes_supported", "clients shouldn't be told to request a scope")
}
