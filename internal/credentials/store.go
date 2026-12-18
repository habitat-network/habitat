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
	ConnectionID string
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
	ErrNotFound        = errors.New("credentials: not found")
	ErrUnknownProvider = errors.New("credentials: unknown provider")
	ErrNameTaken       = errors.New("credentials: name taken")
	// ErrNotShareable is returned when sharing is asked of a connection that
	// cannot be shared: an org connection, or one of a provider that is not
	// Shareable.
	ErrNotShareable = errors.New("credentials: connection cannot be shared")
)

// Connection is a credential held for an org or one of its members. The
// credential is never returned: HasCredential says whether one is stored.
type Connection struct {
	ID          ConnectionID
	Org, Member syntax.DID
	Provider    ProviderID
	// Client is the org's client the connection was made with; "" for
	// Habitat's, or for a provider with no app.
	Client ClientID
	Name   string
	// Account is the vendor account the connection signed in as (a Slack
	// team name, a Google email); "" when the provider reports none.
	Account string
	// Shared says the member lets the org's connectors proxy requests
	// through this connection; always false for an org connection.
	Shared           bool
	Params           Params
	Status           Status
	HasCredential    bool
	ExpiresAt        time.Time
	SecretExpiresAt  time.Time
	LastUsedAt       time.Time
	LastRefreshError string
	CreatedAt        time.Time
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

// Store persists org clients, connections and audit events, and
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
	clients  map[AppID]Client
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

func connectionAAD(id string) string { return "credential_connections|" + id + "|credential_enc" }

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

func (r connectionRow) connection() (Connection, error) {
	c := Connection{
		ID:               ConnectionID(r.ID),
		Org:              syntax.DID(r.OrgDID),
		Member:           syntax.DID(r.MemberDID),
		Provider:         ProviderID(r.Provider),
		Client:           ClientID(r.ClientID),
		Name:             r.Name,
		Account:          r.Account,
		Shared:           r.Shared,
		Status:           Status(r.Status),
		HasCredential:    r.CredentialEnc != "",
		LastRefreshError: r.LastRefreshError,
		CreatedAt:        r.CreatedAt,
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

// sameHosts reports whether a and b hold the same rules, in any order.
func sameHosts(a, b []HostRule) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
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
	return p.Hosts(src.Params)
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
// connection, and records a "disconnect" event by actor.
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
	} else if p.Disconnecter != nil {
		client := s.ownerClient(syntax.DID(row.MemberDID))
		if err := p.Disconnecter.BeforeDelete(ctx, client, src); err != nil {
			detail = "disconnect_failed"
		}
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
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

// loadSource decrypts a connection's credential and opens the client it was
// made with.
func (s *Store) loadSource(ctx context.Context, row connectionRow) (Provider, Source, error) {
	p, ok := s.reg.Get(ProviderID(row.Provider))
	if !ok {
		return Provider{}, Source{}, ErrUnknownProvider
	}
	src := Source{}
	if err := unmarshalJSON(row.Params, &src.Params); err != nil {
		return Provider{}, Source{}, err
	}
	if row.CredentialEnc != "" {
		if err := s.sealer.Open(
			connectionAAD(row.ID),
			row.CredentialEnc,
			&src.Credential,
		); err != nil {
			return Provider{}, Source{}, fmt.Errorf("credentials: open credential: %w", err)
		}
	}
	client, err := s.usedClient(ctx, syntax.DID(row.OrgDID), p, ClientID(row.ClientID))
	if err != nil {
		return Provider{}, Source{}, err
	}
	src.Client = client
	return p, src, nil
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
// connections use the private client, since pear's internal consumers, which
// may reach private hosts, use them as their member (an app using a shared
// one goes through the public client, see clientFor); org connections the
// public one, since any consumer may use them.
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
	client ClientID,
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
		ID:        string(id),
		OrgDID:    string(org),
		MemberDID: string(member),
		Provider:  string(provider),
		ClientID:  string(client),
		Name:      name,
		Params:    pj,
		Status:    string(StatusActive),
		CreatedAt: now,
		UpdatedAt: now,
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
