package bridge_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/habitat-network/habitat/internal/bridge"
	"github.com/habitat-network/habitat/internal/bridge/bridgetest"
)

const testSchema = `{
	"type": "object",
	"required": ["team"],
	"properties": {
		"team": {"type": "string", "minLength": 2},
		"mode": {"enum": ["a", "b"]},
		"token": {"type": "string", "pattern": "^tok-", "writeOnly": true},
		"pin": {"enum": ["1234"], "writeOnly": true}
	}
}`

// schemaStub is the all-passes stub with a settings schema.
type schemaStub struct {
	bridge.Connector
	schema string
}

func (s schemaStub) SettingsSchema() json.RawMessage { return json.RawMessage(s.schema) }

func newSchemaHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(s *stub) bridge.Connector {
		return schemaStub{Connector: newAllStub(s), schema: testSchema}
	})
	h.env.DropConn()
	return h
}

func (h *harness) create(creds, config any) (bridge.Connection, error) {
	return h.host.CreateConnection(h.t.Context(), h.env.Group, bridgetest.SourceName, "x",
		creds, config, bridge.ConnectionOptions{})
}

func (h *harness) connCount() int {
	h.t.Helper()
	conns, err := h.env.Store.ListConnections(h.t.Context())
	require.NoError(h.t, err)
	return len(conns)
}

func TestCreateConnectionValidatesSettings(t *testing.T) {
	h := newSchemaHarness(t)
	_, err := h.create(nil, map[string]string{"mode": "a"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	require.Zero(t, h.connCount())

	_, err = h.create(nil, map[string]string{"team": "t1", "mode": "c"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	require.Zero(t, h.connCount())
}

func TestInvalidSettingsIsAConfigError(t *testing.T) {
	h := newSchemaHarness(t)
	_, err := h.create(nil, nil)
	var ce *bridge.ConfigError
	require.ErrorAs(t, err, &ce)
	require.Equal(t, "invalid-settings", ce.Reason)
	require.NotEmpty(t, ce.Remedy)
}

func TestCreateConnectionRejectsSecretInConfig(t *testing.T) {
	h := newSchemaHarness(t)
	_, err := h.create(nil, map[string]string{"team": "t1", "token": "tok-leak"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	require.NotContains(t, err.Error(), "tok-leak")
	require.Zero(t, h.connCount())
}

func TestCreateConnectionRejectsPlainFieldInSecrets(t *testing.T) {
	h := newSchemaHarness(t)
	for _, creds := range []map[string]string{
		{"team": "t1"},    // declared, not a secret
		{"unknown": "x1"}, // not declared
	} {
		_, err := h.create(creds, map[string]string{"team": "t1"})
		require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	}
	require.Zero(t, h.connCount())
}

func TestValidSettingsStored(t *testing.T) {
	h := newSchemaHarness(t)
	conn, err := h.create(
		map[string]string{"token": "tok-1"}, map[string]string{"team": "t1", "mode": "b"})
	require.NoError(t, err)
	stored := h.conn(conn.ID)
	require.JSONEq(t, `{"team":"t1","mode":"b"}`, string(stored.Config))
	require.NotEmpty(t, stored.CredentialsEnc)
	require.NotContains(t, string(stored.Config), "tok-1")
}

func TestInvalidSettingsNeverEchoSecrets(t *testing.T) {
	h := newSchemaHarness(t)
	_, err := h.create(
		map[string]string{"token": "wrong-prefix-S3CRET", "pin": "9999"},
		map[string]string{"team": "t1"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	for _, secret := range []string{"wrong-prefix-S3CRET", "9999"} {
		require.NotContains(t, err.Error(), secret)
	}
}

func TestNonObjectCredentialsRefused(t *testing.T) {
	h := newSchemaHarness(t)
	_, err := h.create("just-a-string", map[string]string{"team": "t1"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
	require.NotContains(t, err.Error(), "just-a-string")
}

func TestConnectorWithoutSchemaAcceptsAnything(t *testing.T) {
	h := newHarness(t, newAllStub)
	h.env.DropConn()
	_, err := h.create("whatever", []int{1})
	require.NoError(t, err)
}

func TestFakeConnectorSettings(t *testing.T) {
	h := newHarness(t, func(*stub) bridge.Connector {
		return bridgetest.NewFakeConnector(bridgetest.NewSource())
	})
	h.env.DropConn()
	_, err := h.create(map[string]string{"token": "t"},
		map[string]any{"orgWideRoles": []string{"r1"}})
	require.NoError(t, err)

	h = newHarness(t, func(*stub) bridge.Connector {
		return bridgetest.NewFakeConnector(bridgetest.NewSource())
	})
	h.env.DropConn()
	_, err = h.create(nil, map[string]any{"orgWideRoles": "r1", "token": "t"})
	require.ErrorIs(t, err, bridge.ErrInvalidSettings)
}

func TestHostSettingsSchema(t *testing.T) {
	h := newSchemaHarness(t)
	raw, err := h.host.SettingsSchema(bridgetest.SourceName)
	require.NoError(t, err)
	require.JSONEq(t, testSchema, string(raw))
	_, err = h.host.SettingsSchema("nope")
	require.ErrorIs(t, err, bridge.ErrUnknownSource)
}

func TestValidateSettingsBadSchema(t *testing.T) {
	require.NoError(t, bridge.ValidateSettings(nil, nil, nil))
	require.Error(t, bridge.ValidateSettings(json.RawMessage(`{"type": 5}`), nil, nil))
	require.Error(t, bridge.ValidateSettings(json.RawMessage(`not json`), nil, nil))
}
