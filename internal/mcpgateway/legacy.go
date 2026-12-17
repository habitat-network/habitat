package mcpgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"golang.org/x/oauth2"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/mcp"
	"github.com/habitat-network/habitat/internal/encrypt"
)

// Legacy: legacyTokensNamespace is the keyval namespace the token vault kept
// members' tokens in, keyed "org|server|did", before the credentials store.
const legacyTokensNamespace = "mcp_oauth_tokens"

// Legacy: legacyToken is a member's tokens for a server as the token vault
// stored them, CBOR-encoded and encrypted with encrypt.EncryptCBOR.
type legacyToken struct {
	// Generation is the serverRow.Generation the tokens were issued for.
	Generation   string
	AccessToken  string
	TokenType    string
	RefreshToken string
	Expiry       time.Time
}

// legacyEntry is a row of keyval's key_values table, whose Value is the JSON
// encoding of the encrypted token string.
type legacyEntry struct {
	Key   string
	Value []byte
}

// MoveLegacyCredentials copies what pear stored before the credentials store:
// every OAuth server row's client, from its oauth_ columns, becomes its
// integration, and every member's vault token for a server whose row it was
// issued for becomes their connection. It only copies, leaving the legacy
// columns and vault entries for the previous revision. Rows already moved,
// and members already connected, are skipped, so it's idempotent. A server
// that fails is logged and the rest still move; the failures are returned
// together.
func (s *store) MoveLegacyCredentials(ctx context.Context, legacyKey []byte) error {
	var rows []serverRow
	if err := s.db.WithContext(ctx).Order("org_did, name").Find(&rows).Error; err != nil {
		return fmt.Errorf("list mcp servers: %w", err)
	}
	var errs []error
	fail := func(row *serverRow, err error) {
		// Errors name no secret or token, only what failed.
		slog.WarnContext(ctx, "move legacy mcp credentials",
			"org", row.OrgDID, "server", row.Name, "error", err)
		errs = append(errs, fmt.Errorf("mcp server %q of %s: %w", row.Name, row.OrgDID, err))
	}
	byKey := make(map[string]*serverRow, len(rows))
	for i := range rows {
		row := &rows[i]
		byKey[row.OrgDID.String()+"|"+string(row.Name)] = row
		if row.AuthType != AuthTypeOAuth || row.IntegrationID != "" {
			continue
		}
		if err := s.moveLegacyClient(ctx, row, legacyKey); err != nil {
			fail(row, err)
		}
	}

	var entries []legacyEntry
	// As keyval reads them: an expired entry is no longer there.
	if err := s.db.WithContext(ctx).Table("key_values").
		Select("key", "value").
		Where("namespace = ? AND expires_at > ?", legacyTokensNamespace, time.Now()).
		Order("key").
		Find(&entries).Error; err != nil {
		errs = append(errs, fmt.Errorf("list legacy mcp tokens: %w", err))
		return errors.Join(errs...)
	}
	for _, e := range entries {
		orgServer, did, ok := splitLegacyKey(e.Key)
		if !ok {
			continue
		}
		row := byKey[orgServer]
		// The server is gone, or its client didn't move.
		if row == nil || row.AuthType == AuthTypeManual ||
			(row.AuthType == AuthTypeOAuth && row.IntegrationID == "") {
			continue
		}
		if err := s.moveLegacyToken(ctx, row, did, e.Value, legacyKey); err != nil {
			fail(row, err)
		}
	}
	return errors.Join(errs...)
}

// splitLegacyKey splits a vault key "org|server|did" into "org|server" and
// did.
func splitLegacyKey(key string) (orgServer string, did syntax.DID, ok bool) {
	i := strings.LastIndex(key, "|")
	if i < 0 || !strings.Contains(key[:i], "|") {
		return "", "", false
	}
	did, err := syntax.ParseDID(key[i+1:])
	if err != nil {
		return "", "", false
	}
	return key[:i], did, true
}

// moveLegacyClient stores row's legacy client and endpoints as its
// integration and records it on row: as a preset integration, storing no
// secret, when the client is pear's own for a preset.
func (s *store) moveLegacyClient(ctx context.Context, row *serverRow, legacyKey []byte) error {
	old := row.OAuth
	ep := helpers.MCPOAuthEndpoints{
		Resource:              old.Resource,
		Issuer:                old.Issuer,
		AuthURL:               old.AuthURL,
		TokenURL:              old.TokenURL,
		IssParameterSupported: old.IssParameterSupported,
		AuthStyle:             oauth2.AuthStyle(old.AuthStyle),
		Scopes:                strings.Fields(old.Scopes),
	}
	client := helpers.MCPOAuthClient{ID: old.ClientID}
	app := s.presetApp(old.ClientID)
	if app == "" && row.OAuthClientSecretEnc != "" {
		if err := encrypt.DecryptCBOR(
			row.OAuthClientSecretEnc, legacyKey, &client.Secret,
		); err != nil {
			return errors.New("decrypt legacy client secret")
		}
	}
	id, err := s.storeIntegration(ctx, row.OrgDID, row.Name, row.URL, ep, client, app)
	if err != nil {
		return err
	}
	if err := s.db.WithContext(ctx).Model(&serverRow{}).
		Where("org_did = ? AND name = ? AND integration_id = ''", row.OrgDID, row.Name).
		Update("integration_id", id).Error; err != nil {
		return fmt.Errorf("record mcp server integration: %w", err)
	}
	row.IntegrationID = id
	return nil
}

// presetApp is the credentials store app of the preset whose client is
// clientID, or "" if it's no preset's.
func (s *store) presetApp(clientID string) credentials.PresetID {
	if clientID == "" {
		return ""
	}
	for p, c := range s.presetClients {
		if c.ID == clientID && presetServers[p].App != "" {
			return presetServers[p].App
		}
	}
	return ""
}

// moveLegacyToken imports did's vault entry value for row as their
// connection to it, unless it was issued for another generation of row or
// did already has a connection named for row.
func (s *store) moveLegacyToken(
	ctx context.Context,
	row *serverRow,
	did syntax.DID,
	value []byte,
	legacyKey []byte,
) error {
	var sealed string
	if err := json.Unmarshal(value, &sealed); err != nil {
		return errors.New("decode legacy member token")
	}
	var t legacyToken
	if err := encrypt.DecryptCBOR(sealed, legacyKey, &t); err != nil {
		return errors.New("decrypt legacy member token")
	}
	if t.Generation != row.Generation {
		return nil
	}
	conns, err := s.creds.ListConnections(ctx, row.OrgDID, did)
	if err != nil {
		return fmt.Errorf("list mcp connections: %w", err)
	}
	if _, ok := memberConnection(row, conns); ok {
		return nil
	}
	cred, err := helpers.OAuth2Credential(&oauth2.Token{
		AccessToken:  t.AccessToken,
		TokenType:    t.TokenType,
		RefreshToken: t.RefreshToken,
		Expiry:       t.Expiry,
	}, "")
	if err != nil {
		return fmt.Errorf("encode member token: %w", err)
	}
	if _, err := s.creds.ImportConnection(ctx, credentials.ConnectInput{
		Org:         row.OrgDID,
		Member:      did,
		Provider:    mcp.ID,
		Integration: row.IntegrationID,
		Name:        connectionName(row.Name),
		Params:      credentials.Params{"url": row.URL},
	}, cred); err != nil {
		return fmt.Errorf("import member token: %w", err)
	}
	return nil
}
