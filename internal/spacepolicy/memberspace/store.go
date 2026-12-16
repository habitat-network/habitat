package memberspace

import (
	"context"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/spaceevents"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// memberRow is one entry of a space's member list.
type memberRow struct {
	SpaceRef  habitat_syntax.SpaceRefModel `gorm:"embedded;embeddedPrefix:space_"`
	Did       syntax.DID                   `gorm:"primaryKey"`
	Read      bool
	Write     bool
	CreatedAt time.Time
}

// TableName names the table, which is shared by every memberspace.
func (memberRow) TableName() string { return "memberspace_members" }

// Models returns the GORM models the store persists.
func Models() []any { return []any{&memberRow{}} }

// Entry is a member and its access.
type Entry struct {
	DID syntax.DID
	Member
}

// Store keeps memberspaces' member lists in the database. It implements
// [Members].
//
// A member list is part of its space's policy, so each change to one emits
// PolicyChanged in the change's transaction.
type Store struct {
	db     *gorm.DB
	events *spaceevents.Dispatcher
}

// NewStore returns a member store over db that announces changes on events,
// or on a dispatcher with no listeners when events is nil.
func NewStore(db *gorm.DB, events *spaceevents.Dispatcher) *Store {
	if events == nil {
		events = spaceevents.New(nil)
	}
	return &Store{db: db, events: events}
}

// WithTx returns a store whose statements run on tx.
func (s *Store) WithTx(tx *gorm.DB) *Store { return &Store{db: tx, events: s.events} }

// change runs write in a transaction and, if it changed a row, announces
// that the space's policy changed.
func (s *Store) change(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	write func(tx *gorm.DB) (int64, error),
) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		n, err := write(tx)
		if err != nil || n == 0 {
			return err
		}
		return s.events.PolicyChanged.Emit(ctx, tx, spaceevents.PolicyChanged{Space: space})
	})
}

// InTx implements [Members].
func (s *Store) InTx(tx *gorm.DB) Members { return s.WithTx(tx) }

// GetMember implements [Members].
func (s *Store) GetMember(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) (Member, bool, error) {
	var row memberRow
	err := s.db.WithContext(ctx).Scopes(habitat_syntax.InSpace(space)).
		Where("did = ?", did).Limit(1).Find(&row).Error
	if err != nil {
		return Member{}, false, fmt.Errorf("get member: %w", err)
	}
	if row.Did == "" {
		return Member{}, false, nil
	}
	return Member{Read: row.Read, Write: row.Write}, true, nil
}

// ListMembers returns the space's members, ordered by DID.
func (s *Store) ListMembers(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]Entry, error) {
	var rows []memberRow
	err := s.db.WithContext(ctx).Scopes(habitat_syntax.InSpace(space)).
		Order("did").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	entries := make([]Entry, len(rows))
	for i, row := range rows {
		entries[i] = Entry{DID: row.Did, Member: Member{Read: row.Read, Write: row.Write}}
	}
	return entries, nil
}

// PutMember adds did to the space's members, or replaces its access if it is
// one already.
func (s *Store) PutMember(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	member Member,
) error {
	return s.change(ctx, space, func(tx *gorm.DB) (int64, error) {
		res := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{
				{Name: "space_owner"}, {Name: "space_type"}, {Name: "space_skey"}, {Name: "did"},
			},
			DoUpdates: clause.AssignmentColumns([]string{"read", "write"}),
		}).Create(&memberRow{
			SpaceRef: habitat_syntax.ToModel(
				space,
			),
			Did:   did,
			Read:  member.Read,
			Write: member.Write,
		})
		if res.Error != nil {
			return 0, fmt.Errorf("put member: %w", res.Error)
		}
		return res.RowsAffected, nil
	})
}

// AddMemberIfMissing adds did to the space's members unless it is one already,
// leaving an existing entry alone.
func (s *Store) AddMemberIfMissing(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
	member Member,
) error {
	return s.change(ctx, space, func(tx *gorm.DB) (int64, error) {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&memberRow{
			SpaceRef: habitat_syntax.ToModel(
				space,
			),
			Did:   did,
			Read:  member.Read,
			Write: member.Write,
		})
		if res.Error != nil {
			return 0, fmt.Errorf("add member: %w", res.Error)
		}
		return res.RowsAffected, nil
	})
}

// DeleteMember removes did from the space's members. A DID that isn't a member
// is not an error.
func (s *Store) DeleteMember(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	return s.change(ctx, space, func(tx *gorm.DB) (int64, error) {
		res := tx.Scopes(habitat_syntax.InSpace(space)).Where("did = ?", did).Delete(&memberRow{})
		if res.Error != nil {
			return 0, fmt.Errorf("delete member: %w", res.Error)
		}
		return res.RowsAffected, nil
	})
}

// DeleteSpace removes every member of the space. It announces nothing: it
// runs as the space is deleted or leaves memberspace, which announce that.
func (s *Store) DeleteSpace(ctx context.Context, space habitat_syntax.SpaceURI) error {
	err := s.db.WithContext(ctx).Scopes(habitat_syntax.InSpace(space)).
		Delete(&memberRow{}).Error
	if err != nil {
		return fmt.Errorf("delete space members: %w", err)
	}
	return nil
}
