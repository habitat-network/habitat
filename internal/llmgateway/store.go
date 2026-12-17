// Package llmgateway lets org admins configure LLM model connections for their
// org, and lets org members call those models through one unified API.
//
// A connection names a provider (see [Provider]), the provider's model ID and,
// optionally, a base URL. It's stored as a row of pear's database, keyed by
// org and the connection's name, which is also the model ID clients request.
// The provider API key is not on the row: it's an org connection of the
// credential store (see [credentials.Store]), named by the row's CredentialID
// and granted to the LLM gateway, and is never returned through the API.
//
// Providers are reached through github.com/tmc/langchaingo, so every provider
// is called the same way (see [ModelFactory]). openai.go translates between
// that and the OpenAI Chat Completions wire format, which pear serves for each
// org.
package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/credentials"
	"github.com/habitat-network/habitat/internal/credentials/helpers"
	"github.com/habitat-network/habitat/internal/credentials/providers/anthropic"
	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/ollama"
	"github.com/habitat-network/habitat/internal/credentials/providers/openai"
)

// Provider is the API pear calls a connection's model through.
type Provider string

const (
	// ProviderOpenAI is OpenAI's API, or any OpenAI-compatible API (such as
	// OpenRouter, Groq or vLLM) at the connection's base URL.
	ProviderOpenAI Provider = "openai"
	// ProviderAnthropic is Anthropic's Messages API.
	ProviderAnthropic Provider = "anthropic"
	// ProviderGoogle is Google's Gemini API.
	ProviderGoogle Provider = "google"
	// ProviderOllama is an Ollama server at the connection's base URL. It
	// takes no API key.
	ProviderOllama Provider = "ollama"
)

// Providers lists every supported Provider.
var Providers = []Provider{ProviderOpenAI, ProviderAnthropic, ProviderGoogle, ProviderOllama}

// baseURLRule is whether a provider's connections take a base URL.
type baseURLRule int

const (
	// baseURLOptional providers have a default URL, which a base URL
	// overrides (for a proxy or a compatible API).
	baseURLOptional baseURLRule = iota
	// baseURLRequired providers have no default URL.
	baseURLRequired
	// baseURLUnsupported providers can't be reached at any other URL.
	baseURLUnsupported
)

// providerSpec is what pear knows about a Provider: what its connections
// need, and how to call it. Supporting a new provider is adding it to
// Providers and here.
type providerSpec struct {
	// needsAPIKey is whether its API rejects unauthenticated calls, so a
	// connection to it can't work without a key; otherwise it takes none.
	needsAPIKey bool
	baseURL     baseURLRule
	// newModel builds a connection's model, calling it over config.Client.
	newModel func(ctx context.Context, config ModelConfig) (Model, error)
}

var providers = map[Provider]providerSpec{
	ProviderOpenAI:    {needsAPIKey: true, baseURL: baseURLOptional, newModel: newOpenAIModel},
	ProviderAnthropic: {needsAPIKey: true, baseURL: baseURLOptional, newModel: newAnthropicModel},
	// langchaingo's googleai always calls Google's API, so a base URL would
	// be silently ignored.
	ProviderGoogle: {needsAPIKey: true, baseURL: baseURLUnsupported, newModel: newGoogleModel},
	ProviderOllama: {needsAPIKey: false, baseURL: baseURLRequired, newModel: newOllamaModel},
}

var (
	// ErrConnectionNotFound is returned when no connection matches the given
	// org and ID.
	ErrConnectionNotFound = errors.New("llm connection not found")
	// ErrInvalidName is returned when a connection name doesn't match
	// namePattern.
	ErrInvalidName = errors.New(
		"name must be 1-64 characters, using only letters, digits, dots, hyphens, and underscores",
	)
	// ErrNameTaken is returned when adding a connection whose name another
	// connection in the same org already uses.
	ErrNameTaken = errors.New("a connection with this name already exists for this org")
	// ErrInvalidProvider is returned for a provider not in [Providers].
	ErrInvalidProvider = errors.New("unsupported provider")
	// ErrMissingModel is returned when a connection names no model.
	ErrMissingModel = errors.New("model is required")
	// ErrInvalidBaseURL is returned for a base URL that isn't an absolute
	// http(s) URL, or a missing one for a provider that needs it.
	ErrInvalidBaseURL = errors.New("base URL must be an absolute http or https URL")
	// ErrBaseURLNotSupported is returned when giving a base URL to a provider
	// that can't be reached at any other URL.
	ErrBaseURLNotSupported = errors.New("this provider doesn't take a base URL")
	// ErrMissingAPIKey is returned when a provider that needs an API key would
	// be left without one.
	ErrMissingAPIKey = errors.New("this provider requires an API key")
	// ErrAPIKeyNotSupported is returned when giving an API key to a provider
	// that takes none.
	ErrAPIKeyNotSupported = errors.New("this provider doesn't take an API key")
	// ErrBaseURLNeedsAPIKey is returned when changing the base URL of a
	// connection that has an API key without giving a new one: the stored
	// key is for the host it was stored with, and would be sent to the new
	// one.
	ErrBaseURLNeedsAPIKey = errors.New(
		"changing the base URL requires giving the API key again, or remove and re-add the connection",
	)
)

// namePattern restricts connection names to a limited, predictable character
// set: they double as the connection's ID and the model ID clients request.
var namePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func validateName(name string) error {
	if !namePattern.MatchString(name) {
		return ErrInvalidName
	}
	// "." and ".." match the pattern but would make confusing model IDs.
	if name == "." || name == ".." {
		return ErrInvalidName
	}
	return nil
}

func validateBaseURL(provider Provider, baseURL string) error {
	rule := providers[provider].baseURL
	if baseURL == "" {
		if rule == baseURLRequired {
			return fmt.Errorf("%w: %s needs its server's URL", ErrInvalidBaseURL, provider)
		}
		return nil
	}
	if rule == baseURLUnsupported {
		return ErrBaseURLNotSupported
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ErrInvalidBaseURL
	}
	return nil
}

// IsConfigError reports whether err is a validation error the caller should
// fix, rather than a failure of the store.
func IsConfigError(err error) bool {
	return errors.Is(err, ErrInvalidName) ||
		errors.Is(err, ErrNameTaken) ||
		errors.Is(err, ErrInvalidProvider) ||
		errors.Is(err, ErrMissingModel) ||
		errors.Is(err, ErrInvalidBaseURL) ||
		errors.Is(err, ErrBaseURLNotSupported) ||
		errors.Is(err, ErrMissingAPIKey) ||
		errors.Is(err, ErrAPIKeyNotSupported) ||
		errors.Is(err, ErrBaseURLNeedsAPIKey)
}

// ConnectionID identifies a connection within its org. It's equal to the
// connection's name, chosen once at creation and immutable afterward.
type ConnectionID string

// Connection is an org's LLM model connection, without its API key.
type Connection struct {
	ID          ConnectionID
	Name        string
	Description string
	Provider    Provider
	// Model is the provider's identifier for the model.
	Model string
	// BaseURL overrides the provider's default API URL. Empty means the
	// provider's default.
	BaseURL string
	// HasAPIKey reports whether an API key is stored for the connection.
	HasAPIKey bool
}

// NewConnection is a connection to add to an org.
type NewConnection struct {
	Name        string
	Description string
	Provider    Provider
	Model       string
	BaseURL     string
	// APIKey is stored in the credential store. Empty stores none.
	APIKey string
	// Actor is the admin adding the connection, for the credential store's
	// audit trail.
	Actor syntax.DID
}

// ConnectionUpdate is a partial update to a connection. Nil fields are left
// unchanged. Name and Provider are immutable.
type ConnectionUpdate struct {
	Description *string
	Model       *string
	// BaseURL moves the connection to another host. If the connection has
	// an API key, APIKey must be set too: see [ErrBaseURLNeedsAPIKey].
	BaseURL *string
	// APIKey replaces the stored key. A pointer to "" deletes it.
	APIKey *string
	// Actor is the admin updating the connection, for the credential
	// store's audit trail.
	Actor syntax.DID
}

// connectionRow is the GORM model for a connection.
type connectionRow struct {
	OrgDID      syntax.DID   `gorm:"column:org_did;primaryKey;size:255"`
	Name        ConnectionID `gorm:"column:name;primaryKey;size:64"`
	Description string       `gorm:"column:description;not null;default:''"`
	Provider    Provider     `gorm:"column:provider;not null"`
	Model       string       `gorm:"column:model;not null"`
	BaseURL     string       `gorm:"column:base_url;not null;default:''"`
	// CredentialID is the org connection in the credential store that holds
	// the API key and the host it is for, or "" before the key was moved
	// there.
	CredentialID credentials.ConnectionID `gorm:"column:credential_id;size:64;not null;default:''"`
	// Legacy: APIKeyEnc is the API key of a connection added before the
	// credential store, encrypted with encrypt.EncryptCBOR. Nothing reads it;
	// new rows leave it empty.
	APIKeyEnc string    `gorm:"column:api_key_enc;not null;default:''"`
	CreatedAt time.Time `gorm:"column:created_at;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;not null"`
}

func (connectionRow) TableName() string { return "llm_connections" }

// Models returns the GORM models this package persists, for db.Migrate.
func Models() []any { return []any{&connectionRow{}} }

func (r *connectionRow) connection() *Connection {
	return &Connection{
		ID:          r.Name,
		Name:        string(r.Name),
		Description: r.Description,
		Provider:    r.Provider,
		Model:       r.Model,
		BaseURL:     r.BaseURL,
		HasAPIKey:   providers[r.Provider].needsAPIKey && r.CredentialID != "",
	}
}

// Store reads and writes org LLM connections in pear's database, with their
// API keys in the credential store.
type Store struct {
	db       *gorm.DB
	creds    *credentials.Store
	newModel ModelFactory
}

// NewStore returns a Store over db, keeping API keys in creds, whose
// registry must have the providers of [credentialProvider]. newModel builds
// the model a connection calls.
func NewStore(db *gorm.DB, creds *credentials.Store, newModel ModelFactory) (*Store, error) {
	if creds == nil {
		return nil, errors.New("llmgateway: credential store is required")
	}
	return &Store{db: db, creds: creds, newModel: newModel}, nil
}

// credentialProvider is the credential store provider holding a Provider's
// connections' keys. It is "" for an unknown Provider.
func credentialProvider(p Provider) credentials.ProviderID {
	switch p {
	case ProviderOpenAI:
		return openai.ID
	case ProviderAnthropic:
		return anthropic.ID
	case ProviderGoogle:
		return google.ID
	case ProviderOllama:
		return ollama.ID
	}
	return ""
}

// credentialName is the name of a connection's credential in its org.
func credentialName(id ConnectionID) string { return "llm:" + string(id) }

// connectCredential stores apiKey as an org connection for the connection
// name of provider, at baseURL, and grants it to the LLM gateway. With
// reconnect set it instead replaces that connection's key, which keeps its
// grant. A connection that fails to be granted is deleted.
func (s *Store) connectCredential(
	ctx context.Context,
	org syntax.DID,
	name ConnectionID,
	provider Provider,
	baseURL, apiKey string,
	reconnect credentials.ConnectionID,
	actor syntax.DID,
) (credentials.ConnectionID, error) {
	params := credentials.Params{}
	if baseURL != "" {
		params[helpers.BaseURLParam] = baseURL
	}
	conn, err := s.creds.ConnectWithForm(ctx, credentials.ConnectInput{
		Org:       org,
		Provider:  credentialProvider(provider),
		Name:      credentialName(name),
		Params:    params,
		Reconnect: reconnect,
		Actor:     actor,
	}, map[string]string{"apiKey": apiKey, helpers.BaseURLParam: baseURL})
	if errors.Is(err, credentials.ErrNameTaken) {
		return "", ErrNameTaken
	} else if err != nil {
		return "", fmt.Errorf("store llm connection api key: %w", err)
	}
	if reconnect != "" {
		return conn.ID, nil
	}
	err = s.creds.Grant(
		ctx, org, conn.ID, credentials.ConsumerLLMGateway,
		[]credentials.Action{credentials.ActionProxy}, actor,
	)
	if err != nil {
		s.dropCredential(ctx, org, conn.ID, actor)
		return "", fmt.Errorf("grant llm connection api key: %w", err)
	}
	return conn.ID, nil
}

// deleteCredential deletes a credential connection, ignoring one that is
// already gone.
func (s *Store) deleteCredential(
	ctx context.Context,
	org syntax.DID,
	id credentials.ConnectionID,
	actor syntax.DID,
) error {
	err := s.creds.DeleteConnection(ctx, org, id, actor)
	if err != nil && !errors.Is(err, credentials.ErrNotFound) {
		return fmt.Errorf("delete llm connection credential: %w", err)
	}
	return nil
}

// dropCredential is deleteCredential for cleanup after another failure: it
// logs the error rather than hiding the one being returned.
func (s *Store) dropCredential(
	ctx context.Context,
	org syntax.DID,
	id credentials.ConnectionID,
	actor syntax.DID,
) {
	if err := s.deleteCredential(ctx, org, id, actor); err != nil {
		slog.ErrorContext(ctx, "clean up llm connection credential", "err", err, "connection", id)
	}
}

// deleteOrphanCredentials deletes org's own credential connections named for
// the connection name. Call it only when no connection row of that name
// references one: a failed Add or Update can leave one behind, which would
// otherwise make every retry fail with [ErrNameTaken].
func (s *Store) deleteOrphanCredentials(
	ctx context.Context,
	org syntax.DID,
	name ConnectionID,
	actor syntax.DID,
) error {
	conns, err := s.creds.ListConnections(ctx, org, "")
	if err != nil {
		return fmt.Errorf("list llm connection credentials: %w", err)
	}
	for _, c := range conns {
		if c.Name != credentialName(name) || c.Member != "" {
			continue
		}
		if err := s.deleteCredential(ctx, org, c.ID, actor); err != nil {
			return err
		}
	}
	return nil
}

// Add adds a connection to org, storing its API key, if any.
func (s *Store) Add(ctx context.Context, org syntax.DID, c NewConnection) (*Connection, error) {
	if err := validateName(c.Name); err != nil {
		return nil, err
	}
	if _, ok := providers[c.Provider]; !ok {
		return nil, fmt.Errorf("%w: %q", ErrInvalidProvider, c.Provider)
	}
	if strings.TrimSpace(c.Model) == "" {
		return nil, ErrMissingModel
	}
	if err := validateBaseURL(c.Provider, c.BaseURL); err != nil {
		return nil, err
	}
	if err := validateAPIKey(c.Provider, c.APIKey); err != nil {
		return nil, err
	}
	name := ConnectionID(c.Name)
	if _, err := getRow(s.db.WithContext(ctx), org, name); err == nil {
		return nil, ErrNameTaken
	} else if !errors.Is(err, ErrConnectionNotFound) {
		return nil, err
	}
	// No row is named for it, so a credential of that name is left over from
	// an Add that failed.
	if err := s.deleteOrphanCredentials(ctx, org, name, c.Actor); err != nil {
		return nil, err
	}
	credID, err := s.connectCredential(
		ctx, org, name, c.Provider, c.BaseURL, c.APIKey, "", c.Actor,
	)
	if err != nil {
		return nil, err
	}
	row := &connectionRow{
		OrgDID:       org,
		Name:         ConnectionID(c.Name),
		Description:  c.Description,
		Provider:     c.Provider,
		Model:        c.Model,
		BaseURL:      c.BaseURL,
		CredentialID: credID,
	}
	err = s.db.WithContext(ctx).Create(row).Error
	if err != nil {
		s.dropCredential(ctx, org, credID, c.Actor)
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return nil, ErrNameTaken
		}
		return nil, fmt.Errorf("insert llm connection: %w", err)
	}
	return row.connection(), nil
}

func validateAPIKey(provider Provider, apiKey string) error {
	needsAPIKey := providers[provider].needsAPIKey
	if apiKey == "" && needsAPIKey {
		return ErrMissingAPIKey
	}
	if apiKey != "" && !needsAPIKey {
		return ErrAPIKeyNotSupported
	}
	return nil
}

// Update applies update to org's connection id. It returns
// [ErrConnectionNotFound] if there's no such connection.
//
// A new API key for the same base URL replaces the credential's key, keeping
// its grant. A new base URL moves the connection to another host, which the
// credential store refuses to do to an existing credential, so it deletes the
// old one and creates another; if that fails midway the connection has no
// working key until an admin sends the update again.
func (s *Store) Update(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
	update ConnectionUpdate,
) (*Connection, error) {
	db := s.db.WithContext(ctx)
	row, err := getRow(db, org, id)
	if err != nil {
		return nil, err
	}
	if update.Description != nil {
		row.Description = *update.Description
	}
	if update.Model != nil {
		if strings.TrimSpace(*update.Model) == "" {
			return nil, ErrMissingModel
		}
		row.Model = *update.Model
	}
	needsKey := providers[row.Provider].needsAPIKey
	moved := update.BaseURL != nil && *update.BaseURL != row.BaseURL
	if moved {
		if err := validateBaseURL(row.Provider, *update.BaseURL); err != nil {
			return nil, err
		}
		if needsKey && update.APIKey == nil {
			return nil, ErrBaseURLNeedsAPIKey
		}
	}
	if update.APIKey != nil {
		if err := validateAPIKey(row.Provider, *update.APIKey); err != nil {
			return nil, err
		}
	}
	baseURL := row.BaseURL
	if moved {
		baseURL = *update.BaseURL
	}
	// A provider that takes no key has nothing to rotate.
	rotated := update.APIKey != nil && needsKey
	switch {
	case moved || (rotated && row.CredentialID == ""):
		apiKey := ""
		if update.APIKey != nil {
			apiKey = *update.APIKey
		}
		replaced := row.CredentialID != ""
		if replaced {
			if err := s.deleteCredential(ctx, org, row.CredentialID, update.Actor); err != nil {
				return nil, err
			}
			row.CredentialID = ""
		}
		// The row names no credential now; one of its name is left over from
		// an update that failed after creating it.
		if err := s.deleteOrphanCredentials(ctx, org, id, update.Actor); err != nil {
			return nil, err
		}
		credID, err := s.connectCredential(
			ctx, org, id, row.Provider, baseURL, apiKey, "", update.Actor,
		)
		if err != nil {
			// The old credential is gone: don't leave the row naming it, or
			// the key it replaced, which the legacy move would restore.
			cleared := map[string]any{"credential_id": ""}
			if replaced {
				cleared["api_key_enc"] = ""
			}
			clearErr := db.Model(&connectionRow{}).
				Where("org_did = ? AND name = ?", org, id).
				Updates(cleared).Error
			if clearErr != nil {
				err = errors.Join(err, fmt.Errorf("clear llm connection credential: %w", clearErr))
			}
			return nil, err
		}
		row.CredentialID = credID
		row.BaseURL = baseURL
		row.APIKeyEnc = ""
	case rotated:
		_, err := s.connectCredential(
			ctx, org, id, row.Provider, baseURL, *update.APIKey, row.CredentialID, update.Actor,
		)
		if errors.Is(err, credentials.ErrNotFound) {
			// The row names a credential that is gone: connect afresh, as for
			// a connection that has none.
			if delErr := s.deleteOrphanCredentials(ctx, org, id, update.Actor); delErr != nil {
				return nil, delErr
			}
			row.CredentialID, err = s.connectCredential(
				ctx, org, id, row.Provider, baseURL, *update.APIKey, "", update.Actor,
			)
		}
		if err != nil {
			return nil, err
		}
		// The key lives in the credential store now: forget the legacy one,
		// which the legacy move would otherwise restore over it.
		row.APIKeyEnc = ""
	}
	if err := db.Save(row).Error; err != nil {
		return nil, fmt.Errorf("update llm connection: %w", err)
	}
	return row.connection(), nil
}

// Remove deletes org's connection id and its API key. It returns
// [ErrConnectionNotFound] if there's no such connection.
func (s *Store) Remove(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
	actor syntax.DID,
) error {
	row, err := getRow(s.db.WithContext(ctx), org, id)
	if err != nil {
		return err
	}
	if row.CredentialID != "" {
		if err := s.deleteCredential(ctx, org, row.CredentialID, actor); err != nil {
			return err
		}
	}
	res := s.db.WithContext(ctx).
		Where("org_did = ? AND name = ?", org, id).
		Delete(&connectionRow{})
	if res.Error != nil {
		return fmt.Errorf("delete llm connection: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrConnectionNotFound
	}
	return nil
}

// Get returns org's connection id, or [ErrConnectionNotFound].
func (s *Store) Get(ctx context.Context, org syntax.DID, id ConnectionID) (*Connection, error) {
	row, err := getRow(s.db.WithContext(ctx), org, id)
	if err != nil {
		return nil, err
	}
	return row.connection(), nil
}

// List returns org's connections, sorted by name.
func (s *Store) List(ctx context.Context, org syntax.DID) ([]*Connection, error) {
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ?", org).
		Order("name").
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list llm connections: %w", err)
	}
	conns := make([]*Connection, len(rows))
	for i := range rows {
		conns[i] = rows[i].connection()
	}
	return conns, nil
}

// Model builds the model behind org's connection id. It calls its provider
// through the credential store, which applies the connection's key, on behalf
// of caller. The caller must Close it. It returns [ErrConnectionNotFound] if
// there's no such connection.
func (s *Store) Model(
	ctx context.Context,
	org syntax.DID,
	caller syntax.DID,
	id ConnectionID,
) (Model, error) {
	row, err := getRow(s.db.WithContext(ctx), org, id)
	if err != nil {
		return nil, err
	}
	rt, err := s.creds.Transport(ctx, credentials.Use{
		Org:        org,
		Connection: row.CredentialID,
		Consumer:   credentials.ConsumerLLMGateway,
		Actor:      caller,
	})
	if err != nil {
		return nil, fmt.Errorf("reach llm connection %s: %w", id, err)
	}
	model, err := s.newModel(ctx, ModelConfig{
		Provider: row.Provider,
		Model:    row.Model,
		BaseURL:  row.BaseURL,
		Client: &http.Client{
			Transport: stripAuth(rt),
			// The transport never follows a redirect, and neither may its
			// client: see credentials.Store.Transport.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("build model for llm connection %s: %w", id, err)
	}
	return model, nil
}

func getRow(db *gorm.DB, org syntax.DID, id ConnectionID) (*connectionRow, error) {
	var row connectionRow
	err := db.Where("org_did = ? AND name = ?", org, id).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrConnectionNotFound
	} else if err != nil {
		return nil, fmt.Errorf("get llm connection: %w", err)
	}
	return &row, nil
}
