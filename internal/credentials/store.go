package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"
	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/keyval"
)

type (
	ConnectionID  string
	IntegrationID string
	// ConsumerID names a consumer of connections, such as "pear:mcp-gateway".
	ConsumerID string
)

type Status string

const (
	StatusActive      Status = "active"
	StatusNeedsReauth Status = "needs_reauth"
	StatusRevoked     Status = "revoked"
)

var (
	ErrNotFound         = errors.New("credentials: not found")
	ErrIntegrationInUse = errors.New("credentials: integration in use by a connection")
	ErrUnknownProvider  = errors.New("credentials: unknown provider")
	ErrNameTaken        = errors.New("credentials: name taken")
)

// Integration is an org's registered application for a provider. The client
// secret is never returned: HasSecret says whether one is stored.
type Integration struct {
	ID       IntegrationID
	Org      syntax.DID
	Provider ProviderID
	Name     string
	ClientID string
	Scopes   []string
	Config   Params
	// Preset, when set, names the PresetApp supplying the secret; none is stored.
	Preset    PresetID
	HasSecret bool
}

// NewIntegration is an integration to create or update, by name.
type NewIntegration struct {
	Provider ProviderID
	Name     string
	ClientID string
	Scopes   []string
	Config   Params
	// Secret is stored sealed. Empty keeps the stored secret on an update.
	Secret IntegrationSecret
	// Preset uses pear's own app of that name for the secret (and the client
	// ID, if ClientID is empty). It excludes Secret.
	Preset PresetID
	// Actor is who makes the change, for the audit event.
	Actor syntax.DID
}

// Connection is a credential held for an org or one of its members. The
// credential is never returned: HasCredential says whether one is stored.
type Connection struct {
	ID               ConnectionID
	Org, Member      syntax.DID
	Provider         ProviderID
	Integration      IntegrationID
	Name             string
	Params           Params
	Status           Status
	HasCredential    bool
	ExpiresAt        time.Time
	SecretExpiresAt  time.Time
	LastUsedAt       time.Time
	LastRefreshError string
}

// Membership says whether a DID is a member of an org. atgrp.Store satisfies it.
type Membership interface {
	IsMember(ctx context.Context, org, did syntax.DID) (bool, error)
}

// ConsumerStatus says whether an org has paused a consumer.
type ConsumerStatus interface {
	Paused(ctx context.Context, org syntax.DID, consumer ConsumerID) (bool, error)
}

type neverPaused struct{}

func (neverPaused) Paused(context.Context, syntax.DID, ConsumerID) (bool, error) {
	return false, nil
}

// Store persists integrations, connections, grants and audit events, and
// holds the credentials sealed.
type Store struct {
	db       *gorm.DB
	sealer   *encrypt.Sealer
	flows    keyval.EncryptedStore
	reg      *Registry
	members  Membership
	consumer ConsumerStatus
	public   *http.Client
	private  *http.Client
	now      func() time.Time
	presets  map[ProviderID]IntegrationConfig
	apps     map[PresetID]PresetApp
	events   *eventBuffer
	// margin is how long before expiry an access token is refreshed.
	margin time.Duration
	// refreshes collapses this process's concurrent refreshes of a connection.
	refreshes singleflight.Group
	// tlsTransports caches client-certificate transports; see use.go.
	tlsMu         sync.Mutex
	tlsTransports map[tlsKey]tlsEntry
	// lastUsed throttles last_used_at writes per connection.
	usedMu   sync.Mutex
	lastUsed map[ConnectionID]time.Time
}

type Option func(*Store)

func WithMembership(m Membership) Option         { return func(s *Store) { s.members = m } }
func WithConsumerStatus(c ConsumerStatus) Option { return func(s *Store) { s.consumer = c } }

// WithHTTPClients sets the client for public hosts and the one for private ones.
func WithHTTPClients(public, private *http.Client) Option {
	return func(s *Store) { s.public, s.private = public, private }
}

func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }

// WithPresets sets pear's own apps, used by connections with no integration.
func WithPresets(p map[ProviderID]IntegrationConfig) Option {
	return func(s *Store) { s.presets = p }
}

// PresetID names one of pear's own apps, configured with WithPresetSecrets.
type PresetID string

// PresetApp is pear's own OAuth client. Secret has the format the provider
// reads from an integration secret; the store treats it as opaque.
type PresetApp struct {
	ClientID string
	Secret   IntegrationSecret
}

// WithPresetSecrets sets the apps that integrations may name with Preset.
func WithPresetSecrets(m map[PresetID]PresetApp) Option {
	return func(s *Store) { s.apps = m }
}

func NewStore(
	db *gorm.DB,
	sealer *encrypt.Sealer,
	flows keyval.EncryptedStore,
	reg *Registry,
	opts ...Option,
) (*Store, error) {
	if db == nil || sealer == nil || flows == nil || reg == nil {
		return nil, errors.New("credentials: NewStore needs a db, sealer, flow store and registry")
	}
	s := &Store{
		db:       db,
		sealer:   sealer,
		flows:    flows,
		reg:      reg,
		consumer: neverPaused{},
		public:   httpx.NewPublicClient(),
		private:  httpx.NewClient(),
		now:      time.Now,
		events:   newEventBuffer(),
		margin:   defaultRefreshMargin,

		tlsTransports: map[tlsKey]tlsEntry{},
		lastUsed:      map[ConnectionID]time.Time{},
	}
	for _, o := range opts {
		o(s)
	}
	// Every time the store writes or compares is in UTC: SQLite compares
	// times as text, so a mix of zones would order them wrongly.
	clock := s.now
	s.now = func() time.Time { return clock().UTC() }
	go s.runFlusher()
	return s, nil
}

func integrationAAD(id string) string { return "credential_integrations|" + id + "|secret_enc" }
func connectionAAD(id string) string  { return "credential_connections|" + id + "|credential_enc" }

func marshalJSON(v any) (datatypes.JSON, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("credentials: encode json: %w", err)
	}
	return b, nil
}

func unmarshalJSON(b datatypes.JSON, dst any) error {
	if len(b) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("credentials: decode json: %w", err)
	}
	return nil
}

func (s *Store) integration(r integrationRow) (Integration, error) {
	in := Integration{
		ID:        IntegrationID(r.ID),
		Org:       syntax.DID(r.OrgDID),
		Provider:  ProviderID(r.Provider),
		Name:      r.Name,
		ClientID:  r.ClientID,
		Preset:    PresetID(r.Preset),
		HasSecret: r.SecretEnc != "" || len(s.apps[PresetID(r.Preset)].Secret) > 0,
	}
	if err := unmarshalJSON(r.Scopes, &in.Scopes); err != nil {
		return Integration{}, err
	}
	if err := unmarshalJSON(r.Config, &in.Config); err != nil {
		return Integration{}, err
	}
	return in, nil
}

func (r connectionRow) connection() (Connection, error) {
	c := Connection{
		ID:               ConnectionID(r.ID),
		Org:              syntax.DID(r.OrgDID),
		Member:           syntax.DID(r.MemberDID),
		Provider:         ProviderID(r.Provider),
		Integration:      IntegrationID(r.IntegrationID),
		Name:             r.Name,
		Status:           Status(r.Status),
		HasCredential:    r.CredentialEnc != "",
		LastRefreshError: r.LastRefreshError,
	}
	if r.ExpiresAt != nil {
		c.ExpiresAt = *r.ExpiresAt
	}
	if r.SecretExpiresAt != nil {
		c.SecretExpiresAt = *r.SecretExpiresAt
	}
	if r.LastUsedAt != nil {
		c.LastUsedAt = *r.LastUsedAt
	}
	if err := unmarshalJSON(r.Params, &c.Params); err != nil {
		return Connection{}, err
	}
	return c, nil
}

// PutIntegration creates the org's integration called in.Name, or updates it.
// An empty in.Secret keeps the stored one. An update that would change the
// hosts of a connection using the integration fails with ErrHostChanged:
// moving a credential to another host needs the credential supplied again.
func (s *Store) PutIntegration(
	ctx context.Context,
	org syntax.DID,
	in NewIntegration,
) (Integration, error) {
	p, ok := s.reg.Get(in.Provider)
	if !ok {
		return Integration{}, ErrUnknownProvider
	}
	if in.Name == "" {
		return Integration{}, errors.New("credentials: integration name is required")
	}
	if in.Preset != "" {
		if len(in.Secret) > 0 {
			return Integration{}, errors.New("credentials: a preset integration stores no secret")
		}
		if _, ok := s.apps[in.Preset]; !ok {
			return Integration{}, fmt.Errorf("credentials: unknown preset %q", in.Preset)
		}
	}
	scopes, err := marshalJSON(in.Scopes)
	if err != nil {
		return Integration{}, err
	}
	config, err := marshalJSON(in.Config)
	if err != nil {
		return Integration{}, err
	}
	var out integrationRow
	created := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row integrationRow
		err := tx.Where("org_did = ? AND name = ?", org, in.Name).Take(&row).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			created = true
			row = integrationRow{
				ID:        uuid.NewString(),
				OrgDID:    string(org),
				Name:      in.Name,
				CreatedAt: s.now(),
			}
		case err != nil:
			return err
		case ProviderID(row.Provider) != in.Provider:
			return ErrNameTaken
		default:
			if err := s.checkConfigHosts(tx, p, row, in.Config); err != nil {
				return err
			}
		}
		row.Provider = string(in.Provider)
		row.ClientID = in.ClientID
		row.Scopes = scopes
		row.Config = config
		row.Preset = string(in.Preset)
		row.UpdatedAt = s.now()
		if in.Preset != "" {
			row.SecretEnc = ""
		}
		if len(in.Secret) > 0 {
			enc, err := s.sealer.Seal(integrationAAD(row.ID), in.Secret)
			if err != nil {
				return fmt.Errorf("credentials: seal integration secret: %w", err)
			}
			row.SecretEnc = enc
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		out = row
		return nil
	})
	if err != nil {
		return Integration{}, err
	}
	action := actionIntegrationUpdate
	if created {
		action = actionIntegrationCreate
	}
	s.record(
		ctx,
		Event{Org: org, Actor: in.Actor, Action: action, Outcome: outcomeOK, Detail: out.ID},
	)
	return s.integration(out)
}

// checkConfigHosts fails with ErrHostChanged if config, replacing row's,
// changes the hosts of any connection using row.
func (s *Store) checkConfigHosts(
	tx *gorm.DB,
	p Provider,
	row integrationRow,
	config Params,
) error {
	var oldConfig Params
	if err := unmarshalJSON(row.Config, &oldConfig); err != nil {
		return err
	}
	var conns []connectionRow
	if err := tx.Select("id, params").
		Where("org_did = ? AND integration_id = ?", row.OrgDID, row.ID).
		Find(&conns).Error; err != nil {
		return err
	}
	for _, c := range conns {
		var params Params
		if err := unmarshalJSON(c.Params, &params); err != nil {
			return err
		}
		before, err := p.Hosts(params, oldConfig)
		if err != nil {
			return fmt.Errorf("credentials: connection hosts: %w", err)
		}
		after, err := p.Hosts(params, config)
		if err != nil || !sameHosts(before, after) {
			return ErrHostChanged
		}
	}
	return nil
}

// sameHosts reports whether a and b hold the same rules, in any order.
func sameHosts(a, b []HostRule) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// DeleteIntegration fails with ErrIntegrationInUse while a connection uses
// it. by is who deletes it, for the audit event.
func (s *Store) DeleteIntegration(
	ctx context.Context,
	org syntax.DID,
	id IntegrationID,
	by syntax.DID,
) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row integrationRow
		if err := tx.Where("org_did = ? AND id = ?", org, id).Take(&row).Error; err != nil {
			return notFound(err)
		}
		var n int64
		if err := tx.Model(&connectionRow{}).
			Where("integration_id = ?", id).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrIntegrationInUse
		}
		return tx.Delete(&row).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, Event{
		Org:     org,
		Actor:   by,
		Action:  actionIntegrationDelete,
		Outcome: outcomeOK,
		Detail:  string(id),
	})
	return nil
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

func (s *Store) ListIntegrations(ctx context.Context, org syntax.DID) ([]Integration, error) {
	var rows []integrationRow
	if err := s.db.WithContext(ctx).Where("org_did = ?", org).
		Order("name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Integration, 0, len(rows))
	for _, r := range rows {
		in, err := s.integration(r)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// ListIntegrationConnections lists every connection, the org's and its
// members', on the org's integration id, ordered by member then name.
func (s *Store) ListIntegrationConnections(
	ctx context.Context,
	org syntax.DID,
	id IntegrationID,
) ([]Connection, error) {
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ? AND integration_id = ?", org, id).
		Order("member_did, name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(rows))
	for _, r := range rows {
		c, err := r.connection()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Store) getRow(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
) (connectionRow, error) {
	var row connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ? AND id = ?", org, id).Take(&row).Error; err != nil {
		return connectionRow{}, notFound(err)
	}
	return row, nil
}

func (s *Store) GetConnection(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
) (Connection, error) {
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return Connection{}, err
	}
	return row.connection()
}

// ConnectionHosts is the hosts a connection's credential may be sent to.
func (s *Store) ConnectionHosts(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
) ([]HostRule, error) {
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return nil, err
	}
	p, src, err := s.loadSource(ctx, row)
	if err != nil {
		return nil, err
	}
	return p.Hosts(src.Params, src.Integration.Config)
}

// ListConnections lists member's connections in org; member "" lists the
// org's own.
func (s *Store) ListConnections(
	ctx context.Context,
	org, member syntax.DID,
) ([]Connection, error) {
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ? AND member_did = ?", org, member).
		Order("name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(rows))
	for _, r := range rows {
		c, err := r.connection()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// DeleteConnection runs the provider's Disconnecter best-effort, deletes the
// connection and its grants, and records a "disconnect" event by actor.
func (s *Store) DeleteConnection(
	ctx context.Context,
	org syntax.DID,
	id ConnectionID,
	actor syntax.DID,
) error {
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return err
	}
	detail := ""
	if p, src, err := s.loadSource(ctx, row); err != nil {
		detail = "disconnect_skipped"
	} else if d, ok := p.(Disconnecter); ok {
		if err := d.BeforeDelete(ctx, s.ownerClient(syntax.DID(row.MemberDID)), src); err != nil {
			detail = "disconnect_failed"
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("connection_id = ?", id).Delete(&grantRow{}).Error; err != nil {
			return err
		}
		return tx.Where("org_did = ? AND id = ?", org, id).Delete(&connectionRow{}).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, Event{
		Org: org, Connection: id, Actor: actor, Action: "disconnect", Outcome: outcomeOK,
		Detail: detail,
	})
	return nil
}

// loadSource decrypts a connection's credential and its integration's
// secret. A connection with no integration uses the provider's preset, if any.
func (s *Store) loadSource(ctx context.Context, row connectionRow) (Provider, Source, error) {
	p, ok := s.reg.Get(ProviderID(row.Provider))
	if !ok {
		return nil, Source{}, ErrUnknownProvider
	}
	src := Source{}
	if err := unmarshalJSON(row.Params, &src.Params); err != nil {
		return nil, Source{}, err
	}
	if row.CredentialEnc != "" {
		if err := s.sealer.Open(
			connectionAAD(row.ID),
			row.CredentialEnc,
			&src.Credential,
		); err != nil {
			return nil, Source{}, fmt.Errorf("credentials: open credential: %w", err)
		}
	}
	cfg, err := s.integrationConfig(
		ctx,
		s.db,
		syntax.DID(row.OrgDID),
		IntegrationID(row.IntegrationID),
		p.ID(),
	)
	if err != nil {
		return nil, Source{}, err
	}
	src.Integration = cfg
	return p, src, nil
}

// integrationConfig loads the config of the org's integration id for provider,
// opening its secret. An empty id uses the provider's preset, if any.
func (s *Store) integrationConfig(
	ctx context.Context,
	db *gorm.DB,
	org syntax.DID,
	id IntegrationID,
	provider ProviderID,
) (IntegrationConfig, error) {
	if id == "" {
		return s.presets[provider], nil
	}
	var ir integrationRow
	if err := db.WithContext(ctx).Where("org_did = ? AND id = ?", org, id).
		Take(&ir).Error; err != nil {
		return IntegrationConfig{}, notFound(err)
	}
	if ProviderID(ir.Provider) != provider {
		return IntegrationConfig{}, ErrNotFound
	}
	cfg := IntegrationConfig{ClientID: ir.ClientID}
	if err := unmarshalJSON(ir.Scopes, &cfg.Scopes); err != nil {
		return IntegrationConfig{}, err
	}
	if err := unmarshalJSON(ir.Config, &cfg.Config); err != nil {
		return IntegrationConfig{}, err
	}
	if ir.Preset != "" {
		app, ok := s.apps[PresetID(ir.Preset)]
		if !ok {
			return IntegrationConfig{}, fmt.Errorf("credentials: unknown preset %q", ir.Preset)
		}
		cfg.Secret = app.Secret
		if cfg.ClientID == "" {
			cfg.ClientID = app.ClientID
		}
	}
	if ir.SecretEnc != "" {
		if err := s.sealer.Open(integrationAAD(ir.ID), ir.SecretEnc, &cfg.Secret); err != nil {
			return IntegrationConfig{}, fmt.Errorf("credentials: open integration secret: %w", err)
		}
	}
	return cfg, nil
}

// saveCredential seals c into the connection's row within tx.
func (s *Store) saveCredential(tx *gorm.DB, id ConnectionID, c Credential) error {
	enc, err := s.sealer.Seal(connectionAAD(string(id)), c)
	if err != nil {
		return fmt.Errorf("credentials: seal credential: %w", err)
	}
	updates := map[string]any{
		"credential_enc":    enc,
		"expires_at":        utcOrNil(c.ExpiresAt),
		"secret_expires_at": utcOrNil(c.SecretExpiresAt),
		"updated_at":        s.now(),
	}
	res := tx.Model(&connectionRow{}).Where("id = ?", id).UpdateColumns(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// utcOrNil is t in UTC, or nil for the zero time. A provider's expiry can
// be in any zone (golang.org/x/oauth2 gives local time); see NewStore.
func utcOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &t
}

// ownerClient is the client for requests made for a connection's owner rather
// than a consumer: connect, its hook, disconnect and idle refresh. Member
// connections use the private client, since only pear's internal consumers,
// which may reach private hosts, can use them; org connections the public
// one, since any consumer may be granted them.
func (s *Store) ownerClient(member syntax.DID) *http.Client {
	if member != "" {
		return s.private
	}
	return s.public
}

// insertConnection creates a connection row, sealing c. Connect flows and
// tests use it.
func (s *Store) insertConnection(
	ctx context.Context,
	org, member syntax.DID,
	provider ProviderID,
	integration IntegrationID,
	name string,
	params Params,
	c Credential,
) (ConnectionID, error) {
	pj, err := marshalJSON(params)
	if err != nil {
		return "", err
	}
	id := ConnectionID(uuid.NewString())
	now := s.now()
	row := connectionRow{
		ID:            string(id),
		OrgDID:        string(org),
		MemberDID:     string(member),
		Provider:      string(provider),
		IntegrationID: string(integration),
		Name:          name,
		Params:        pj,
		Status:        string(StatusActive),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return s.createConnection(tx, row, c)
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// createConnection inserts row and seals c into it within tx.
func (s *Store) createConnection(tx *gorm.DB, row connectionRow, c Credential) error {
	if err := tx.Create(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrNameTaken
		}
		return err
	}
	return s.saveCredential(tx, ConnectionID(row.ID), c)
}

func newID() string { return uuid.NewString() }

// Requestable reports whether id is a registered provider an app may request
// credentials of; see [Registry.Requestable].
func (s *Store) Requestable(id ProviderID) bool {
	return s.reg.Requestable(id)
}
