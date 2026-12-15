package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	// ErrConnectionNotFound is returned for an unknown connection id.
	ErrConnectionNotFound = errors.New("bridge connection not found")
	// ErrNotBridged is returned for a space no connection created.
	ErrNotBridged = errors.New("space is not bridged")
)

// Store persists host state: connections and everything a connection owns.
type Store struct {
	db *gorm.DB
}

// NewStore creates a store over db.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// WithTx returns a store whose queries run in tx.
func (s *Store) WithTx(tx *gorm.DB) *Store { return &Store{db: tx} }

// CreateConnection inserts c.
func (s *Store) CreateConnection(ctx context.Context, c Connection) error {
	if err := s.db.WithContext(ctx).Create(&c).Error; err != nil {
		return fmt.Errorf("creating connection: %w", err)
	}
	return nil
}

// GetConnection returns the connection with the given id, or
// ErrConnectionNotFound.
func (s *Store) GetConnection(ctx context.Context, id ConnectionID) (Connection, error) {
	var c Connection
	err := s.db.WithContext(ctx).Where("id = ?", id).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Connection{}, ErrConnectionNotFound
	}
	if err != nil {
		return Connection{}, fmt.Errorf("getting connection: %w", err)
	}
	return c, nil
}

// ListConnections returns every connection, oldest first.
func (s *Store) ListConnections(ctx context.Context) ([]Connection, error) {
	var cs []Connection
	if err := s.db.WithContext(ctx).Order("created_at, id").Find(&cs).Error; err != nil {
		return nil, fmt.Errorf("listing connections: %w", err)
	}
	return cs, nil
}

// DeleteConnectionRows deletes the connection and every row it owns, in every
// table. It does not touch the spaces, roles or records the connection made:
// tearing those down is the host's job, which uses these rows to find them.
func (s *Store) DeleteConnectionRows(ctx context.Context, id ConnectionID) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owned := tx.Model(&Space{}).Select("space").Where("connection = ?", id)
		if err := tx.Where("space IN (?)", owned).Delete(&SpaceRole{}).Error; err != nil {
			return fmt.Errorf("deleting space role rows: %w", err)
		}
		for _, model := range []any{
			&Grant{}, &Role{}, &Watch{}, &Item{}, &State{}, &FailureRow{}, &CoverageRow{}, &Space{},
		} {
			if err := tx.Where("connection = ?", id).Delete(model).Error; err != nil {
				return fmt.Errorf("deleting %T rows: %w", model, err)
			}
		}
		if err := tx.Where("id = ?", id).Delete(&Connection{}).Error; err != nil {
			return fmt.Errorf("deleting connection: %w", err)
		}
		return nil
	})
}

// SetSuspended marks the connection suspended or not, with no remedy text.
func (s *Store) SetSuspended(
	ctx context.Context, id ConnectionID, suspended bool, reason string,
) error {
	return s.SetSuspendedWithRemedy(ctx, id, suspended, reason, "")
}

// SetSuspendedWithRemedy marks the connection suspended or not, recording why
// and how an admin can lift it.
func (s *Store) SetSuspendedWithRemedy(
	ctx context.Context, id ConnectionID, suspended bool, reason, remedy string,
) error {
	res := s.db.WithContext(ctx).Model(&Connection{}).Where("id = ?", id).Updates(map[string]any{
		"suspended":      suspended,
		"suspend_reason": reason,
		"suspend_remedy": remedy,
	})
	if res.Error != nil {
		return fmt.Errorf("setting suspended: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrConnectionNotFound
	}
	return nil
}

// SpaceBySpaceURI returns the bridged space with the given URI and the
// connection that owns it, or ErrNotBridged.
func (s *Store) SpaceBySpaceURI(
	ctx context.Context, uri habitat_syntax.SpaceURI,
) (Space, Connection, error) {
	var sp Space
	err := s.db.WithContext(ctx).Where("space = ?", uri).Take(&sp).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Space{}, Connection{}, ErrNotBridged
	}
	if err != nil {
		return Space{}, Connection{}, fmt.Errorf("getting bridged space: %w", err)
	}
	c, err := s.GetConnection(ctx, sp.Connection)
	if err != nil {
		return Space{}, Connection{}, err
	}
	return sp, c, nil
}

// GrantsForMember returns the grants the connections of group made to member.
func (s *Store) GrantsForMember(
	ctx context.Context, group, member syntax.DID,
) ([]Grant, error) {
	var gs []Grant
	err := s.db.WithContext(ctx).
		Joins("JOIN bridge_connections ON bridge_connections.id = bridge_grants.connection").
		Where("bridge_connections.\"group\" = ? AND bridge_grants.member = ?", group, member).
		Find(&gs).Error
	if err != nil {
		return nil, fmt.Errorf("listing grants for member: %w", err)
	}
	return gs, nil
}

// Grantees returns the distinct members that connections of group have
// granted anything to.
func (s *Store) Grantees(ctx context.Context, group syntax.DID) ([]syntax.DID, error) {
	var members []syntax.DID
	err := s.db.WithContext(ctx).Model(&Grant{}).
		Distinct("bridge_grants.member").
		Joins("JOIN bridge_connections ON bridge_connections.id = bridge_grants.connection").
		Where("bridge_connections.\"group\" = ?", group).
		Order("bridge_grants.member").
		Pluck("bridge_grants.member", &members).Error
	if err != nil {
		return nil, fmt.Errorf("listing grantees: %w", err)
	}
	return members, nil
}

// grantStampsBatch bounds how many members one query of
// [Store.MemberGrantStamps] asks about, under both dialects' bind-variable
// limits.
const grantStampsBatch = 500

// MemberGrantStamps returns, for each of members the connection holds a
// member grant for on space, the membership stamp the grant was made under,
// in one query per 500 members.
func (s *Store) MemberGrantStamps(
	ctx context.Context, conn ConnectionID, space habitat_syntax.SpaceURI, members []syntax.DID,
) (map[syntax.DID]string, error) {
	stamps := make(map[syntax.DID]string, len(members))
	for batch := range slices.Chunk(members, grantStampsBatch) {
		var rows []Grant
		err := s.db.WithContext(ctx).
			Where("connection = ? AND target = ? AND kind = ? AND member IN ?",
				conn, string(space), GrantKindMember, batch).
			Find(&rows).Error
		if err != nil {
			return nil, fmt.Errorf("listing member grants: %w", err)
		}
		for _, row := range rows {
			stamps[row.Member] = row.Membership
		}
	}
	return stamps, nil
}
