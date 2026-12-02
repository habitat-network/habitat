// Package notify persists the notification endpoints syncers register through
// com.atproto.space.authorizeSpaceSync and delivers notifySpaceUpdate to them
// when a space changes, per the permissioned-data sync proposal.
package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// webhook is the GORM model for a notification endpoint registered through
// com.atproto.space.authorizeSpaceSync. It is delivered to without service
// auth: the endpoint and token together identify it, and the token travels in
// each request body. It stays active while the credential it was registered with
// is valid (ExpiresAt).
type webhook struct {
	// SpaceRef holds the parts of Space and is the key
	SpaceRef habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Endpoint string                       `gorm:"primaryKey"`
	Token    string                       `gorm:"primaryKey"`
	// ExpiresAt is when the credential the registration was made with expires.
	ExpiresAt time.Time
	// ExpiryNotified is set once the endpoint was sent registrationExpired, so
	// that is sent in place of the first update after expiry and not again.
	ExpiryNotified bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (webhook) TableName() string { return "space_webhooks" }

// Webhook is the public view of a registered notification endpoint.
type Webhook struct {
	Space          habitat_syntax.SpaceURI
	Endpoint       string
	Token          string
	ExpiresAt      time.Time
	ExpiryNotified bool
}

// Store persists syncer notification endpoints.
type Store interface {
	// RegisterWebhook upserts a notification endpoint for space, refreshing its
	// expiry to expiresAt and re-arming its registrationExpired notice. The
	// endpoint and token together identify the registration.
	RegisterWebhook(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		endpoint string,
		token string,
		expiresAt time.Time,
	) error
	// ListWebhooks returns every registered endpoint for space, including those
	// whose registration has lapsed, which still receive deletion notices.
	ListWebhooks(ctx context.Context, space habitat_syntax.SpaceURI) ([]Webhook, error)
	// MarkWebhookExpiryNotified records that w was sent registrationExpired.
	MarkWebhookExpiryNotified(ctx context.Context, w Webhook) error
}

type store struct {
	db *gorm.DB
}

var _ Store = &store{}

func NewStore(db *gorm.DB) (*store, error) {
	return &store{db: db}, nil
}

func (s *store) RegisterWebhook(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	endpoint string,
	token string,
	expiresAt time.Time,
) error {
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "space_owner"},
			{Name: "space_type"},
			{Name: "space_skey"},
			{Name: "endpoint"},
			{Name: "token"},
		},
		DoUpdates: clause.Assignments(map[string]any{
			"expires_at":      expiresAt,
			"expiry_notified": false,
			"updated_at":      time.Now(),
		}),
	}).Create(&webhook{
		SpaceRef:  habitat_syntax.ToModel(space),
		Endpoint:  strings.TrimRight(endpoint, "/"),
		Token:     token,
		ExpiresAt: expiresAt,
	}).Error
}

func (s *store) ListWebhooks(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]Webhook, error) {
	var rows []webhook
	if err := s.db.WithContext(ctx).
		Scopes(habitat_syntax.InSpace(space)).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	out := make([]Webhook, len(rows))
	for i, r := range rows {
		out[i] = Webhook{
			Space: r.SpaceRef.URI(), Endpoint: r.Endpoint, Token: r.Token,
			ExpiresAt: r.ExpiresAt, ExpiryNotified: r.ExpiryNotified,
		}
	}
	return out, nil
}

func (s *store) MarkWebhookExpiryNotified(ctx context.Context, w Webhook) error {
	err := s.db.WithContext(ctx).Model(&webhook{}).
		Scopes(habitat_syntax.InSpace(w.Space)).
		Where("endpoint = ? AND token = ?", w.Endpoint, w.Token).
		Update("expiry_notified", true).Error
	if err != nil {
		return fmt.Errorf("mark webhook expiry notified: %w", err)
	}
	return nil
}

// time p was read: matching retry_at leaves alone a row another worker claimed
// or a later deletion re-queued.
// Models returns the GORM models this package persists. Their tables are
// created by db.Migrate.
func Models() []any {
	return []any{&webhook{}}
}
