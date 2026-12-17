package llmgateway_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/llmgateway"
)

const legacyOrg = syntax.DID("did:web:a.example.com")

// seedLegacy inserts a connection row as the previous revision stored it:
// with its key in api_key_enc and no credential. A "" key leaves it empty.
func seedLegacy(
	t *testing.T,
	s testStore,
	org syntax.DID,
	name, provider, baseURL, apiKey string,
) {
	t.Helper()
	var enc string
	if apiKey != "" {
		var err error
		enc, err = encrypt.EncryptCBOR(apiKey, encrypt.TestKey)
		require.NoError(t, err)
	}
	require.NoError(t, s.db.Exec(
		"INSERT INTO llm_connections (org_did, name, description, provider, model, base_url,"+
			" api_key_enc, credential_id, created_at, updated_at)"+
			" VALUES (?, ?, '', ?, 'm', ?, ?, '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)",
		org, name, provider, baseURL, enc).Error)
}

func credentialID(t *testing.T, s testStore, org syntax.DID, name string) string {
	t.Helper()
	var id string
	require.NoError(t, s.db.Raw(
		"SELECT credential_id FROM llm_connections WHERE org_did = ? AND name = ?", org, name).
		Scan(&id).Error)
	return id
}

func TestMoveLegacyKeysCopiesKeys(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "gpt", "openai", up.URL+"/v1", "sk-legacy")

	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	conn, err := s.Get(t.Context(), legacyOrg, "gpt")
	require.NoError(t, err)
	require.True(t, conn.HasAPIKey)
	cred, err := s.creds.GetConnection(
		t.Context(), legacyOrg, credentials.ConnectionID(credentialID(t, s, legacyOrg, "gpt")))
	require.NoError(t, err)
	require.Equal(t, "llm:gpt", cred.Name)
	require.Empty(t, cred.Member)
	grants, err := s.creds.ListGrants(t.Context(), legacyOrg, cred.ID)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, credentials.ConsumerLLMGateway, grants[0].Consumer)
	require.Equal(t, []credentials.Action{credentials.ActionProxy}, grants[0].Actions)

	require.NoError(t, chat(t, s, legacyOrg, "gpt"))
	require.Equal(t, "Bearer sk-legacy", up.lastAuth())

	// The legacy column stays for the previous revision.
	var enc string
	require.NoError(t, s.db.Raw("SELECT api_key_enc FROM llm_connections").Scan(&enc).Error)
	require.NotEmpty(t, enc)
}

func TestMoveLegacyKeysIsIdempotent(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "gpt", "openai", up.URL+"/v1", "sk-legacy")

	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))
	first := credentialID(t, s, legacyOrg, "gpt")
	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	require.Equal(t, first, credentialID(t, s, legacyOrg, "gpt"))
	conns, err := s.creds.ListConnections(t.Context(), legacyOrg, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.NoError(t, chat(t, s, legacyOrg, "gpt"))
}

// A move that stopped after importing the key, before recording it, is
// finished with that credential, not a duplicate or a deletion.
func TestMoveLegacyKeysReusesOrphanedConnection(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "gpt", "openai", up.URL+"/v1", "sk-legacy")
	orphan, err := s.creds.ImportConnection(t.Context(), credentials.ConnectInput{
		Org: legacyOrg, Provider: openai.ID, Name: "llm:gpt",
		Params: credentials.Params{"baseUrl": up.URL + "/v1"},
	}, credentials.Credential{Data: []byte("sk-legacy")})
	require.NoError(t, err)

	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	require.Equal(t, string(orphan.ID), credentialID(t, s, legacyOrg, "gpt"))
	conns, err := s.creds.ListConnections(t.Context(), legacyOrg, "")
	require.NoError(t, err)
	require.Len(t, conns, 1)
	require.NoError(t, chat(t, s, legacyOrg, "gpt"))
	require.Equal(t, "Bearer sk-legacy", up.lastAuth())
}

// An Ollama connection, which has no key, moves with an empty credential and
// is called without an Authorization header.
func TestMoveLegacyKeysOllamaWithoutKey(t *testing.T) {
	s := newHTTPStore(t)
	var requests atomic.Int64
	var auth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		auth.Store(r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"hi"},"done":true}`+"\n")
	}))
	t.Cleanup(srv.Close)
	seedLegacy(t, s, legacyOrg, "local", "ollama", srv.URL, "")

	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	require.NotEmpty(t, credentialID(t, s, legacyOrg, "local"))
	require.NoError(t, chat(t, s, legacyOrg, "local"))
	require.EqualValues(t, 1, requests.Load())
	require.Empty(t, auth.Load())
}

// One row that can't move doesn't stop the others, or the migration.
func TestMoveLegacyKeysSkipsRowsThatFail(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "a-good", "openai", up.URL+"/v1", "sk-a")
	seedLegacy(t, s, legacyOrg, "b-corrupt", "openai", up.URL+"/v1", "sk-b")
	require.NoError(t, s.db.Exec(
		"UPDATE llm_connections SET api_key_enc = 'not-encrypted' WHERE name = 'b-corrupt'").Error)
	seedLegacy(t, s, legacyOrg, "c-keyless", "anthropic", "", "")
	seedLegacy(t, s, legacyOrg, "d-good", "openai", up.URL+"/v1", "sk-d")

	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	require.NotEmpty(t, credentialID(t, s, legacyOrg, "a-good"))
	require.NotEmpty(t, credentialID(t, s, legacyOrg, "d-good"))
	require.Empty(t, credentialID(t, s, legacyOrg, "b-corrupt"))
	require.Empty(t, credentialID(t, s, legacyOrg, "c-keyless"))
	require.NoError(t, chat(t, s, legacyOrg, "d-good"))
	require.Equal(t, "Bearer sk-d", up.lastAuth())
}

// A key replaced after the move isn't restored by the next one, even if the
// row lost its credential in a failed update.
func TestMoveLegacyKeysDoesNotRestoreReplacedKey(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "gpt", "openai", up.URL+"/v1", "sk-old")
	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	newKey := "sk-new"
	_, err := s.Update(t.Context(), legacyOrg, "gpt", llmgateway.ConnectionUpdate{
		APIKey: &newKey, Actor: admin,
	})
	require.NoError(t, err)
	var enc string
	require.NoError(t, s.db.Raw("SELECT api_key_enc FROM llm_connections").Scan(&enc).Error)
	require.Empty(t, enc)

	require.NoError(t, s.db.Exec("UPDATE llm_connections SET credential_id = ''").Error)
	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	require.Empty(t, credentialID(t, s, legacyOrg, "gpt"))
}

// A base URL change replaces the credential, and forgets the legacy key too.
func TestStoreUpdateBaseURLForgetsLegacyKey(t *testing.T) {
	s := newHTTPStore(t)
	up := newUpstream(t)
	seedLegacy(t, s, legacyOrg, "gpt", "openai", up.URL+"/v1", "sk-old")
	require.NoError(t, s.MoveLegacyKeys(t.Context(), encrypt.TestKey))

	baseURL, key := up.URL+"/v2", "sk-new"
	_, err := s.Update(t.Context(), legacyOrg, "gpt", llmgateway.ConnectionUpdate{
		BaseURL: &baseURL, APIKey: &key, Actor: admin,
	})
	require.NoError(t, err)

	var enc string
	require.NoError(t, s.db.Raw("SELECT api_key_enc FROM llm_connections").Scan(&enc).Error)
	require.Empty(t, enc)
	require.NoError(t, chat(t, s, legacyOrg, "gpt"))
	require.Equal(t, "Bearer sk-new", up.lastAuth())
}
