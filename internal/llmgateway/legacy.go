package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/encrypt"
)

// MoveLegacyKeys copies the API keys pear stored before the credential store:
// every connection that names no credential gets one, holding the key of its
// legacy api_key_enc (decrypted with legacyKey), granted to the LLM gateway.
// It only copies, leaving api_key_enc for the previous revision.
//
// Rows already moved are skipped, so it's idempotent. A row whose provider
// needs a key but whose api_key_enc is empty has nothing to move (it has no
// key; an admin can set one) and is skipped, which includes a row whose key
// was replaced in the credential store, since [Store.Update] empties
// api_key_enc then. A provider that takes no key, like Ollama, moves with an
// empty one. If the credential of a row was imported but the row wasn't
// updated (a crash between them), the credential is reused.
//
// A row that fails to move is logged, with its org and name only, and
// skipped: one bad row can't block every migration, and its connection fails
// until an admin sets its key again. It returns an error only when the move
// can't run at all.
func (s *Store) MoveLegacyKeys(ctx context.Context, legacyKey []byte) error {
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("credential_id = ''").
		Order("org_did, name").
		Find(&rows).Error; err != nil {
		return fmt.Errorf("list llm connections: %w", err)
	}
	var movedCount, skipped, failed int
	for i := range rows {
		row := &rows[i]
		moved, err := s.moveLegacyKey(ctx, row, legacyKey)
		if err == nil && moved {
			movedCount++
			continue
		}
		if err == nil {
			skipped++
			err = errors.New("no api key to move")
		} else {
			failed++
		}
		// Errors name no key, only what failed.
		slog.WarnContext(ctx, "skipping llm connection whose api key did not move",
			"org", row.OrgDID, "connection", row.Name, "error", err)
	}
	slog.InfoContext(ctx, "moved legacy llm api keys",
		"moved", movedCount, "skipped", skipped, "failed", failed)
	return nil
}

// moveLegacyKey gives row a credential holding its legacy key. moved is false
// with no error for a row that has no key to move.
func (s *Store) moveLegacyKey(
	ctx context.Context,
	row *connectionRow,
	legacyKey []byte,
) (moved bool, err error) {
	spec, ok := providers[row.Provider]
	if !ok {
		return false, ErrInvalidProvider
	}
	var apiKey string
	switch {
	case row.APIKeyEnc != "":
		if err := encrypt.DecryptCBOR(row.APIKeyEnc, legacyKey, &apiKey); err != nil {
			return false, errors.New("decrypt legacy api key")
		}
	case spec.needsAPIKey:
		return false, nil
	}
	id, err := s.legacyCredential(ctx, row, apiKey)
	if err != nil {
		return false, err
	}
	err = s.creds.Grant(
		ctx, row.OrgDID, id, credentials.ConsumerLLMGateway,
		[]credentials.Action{credentials.ActionProxy}, "",
	)
	if err != nil {
		return false, fmt.Errorf("grant llm connection credential: %w", err)
	}
	err = s.db.WithContext(ctx).Model(&connectionRow{}).
		Where("org_did = ? AND name = ? AND credential_id = ''", row.OrgDID, row.Name).
		Update("credential_id", id).Error
	if err != nil {
		return false, fmt.Errorf("record llm connection credential: %w", err)
	}
	return true, nil
}

// legacyCredential is the org connection holding row's key: the one already
// named for it, left by a move that stopped before recording it, or else a new
// one importing apiKey.
func (s *Store) legacyCredential(
	ctx context.Context,
	row *connectionRow,
	apiKey string,
) (credentials.ConnectionID, error) {
	conns, err := s.creds.ListConnections(ctx, row.OrgDID, "")
	if err != nil {
		return "", fmt.Errorf("list llm connection credentials: %w", err)
	}
	for _, c := range conns {
		if c.Name == credentialName(row.Name) {
			return c.ID, nil
		}
	}
	params := credentials.Params{}
	if row.BaseURL != "" {
		params[helpers.BaseURLParam] = row.BaseURL
	}
	conn, err := s.creds.ImportConnection(ctx, credentials.ConnectInput{
		Org:      row.OrgDID,
		Provider: credentialProvider(row.Provider),
		Name:     credentialName(row.Name),
		Params:   params,
	}, credentials.Credential{Data: []byte(apiKey)})
	if err != nil {
		return "", fmt.Errorf("import llm api key: %w", err)
	}
	return conn.ID, nil
}
