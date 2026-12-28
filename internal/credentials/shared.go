package credentials

import (
	"context"

	"github.com/bluesky-social/indigo/atproto/syntax"
)

const (
	actionShare   = "share"
	actionUnshare = "unshare"
)

// shareable reports whether provider is registered and Shareable.
func (s *Store) shareable(provider ProviderID) bool {
	p, ok := s.reg.Get(provider)
	return ok && p.Shareable
}

// SetShared shares member's own connection id with the org's connectors, or
// stops sharing it, and records a "share" or "unshare" event by member. An org
// connection, and another member's, are ErrNotFound; one of a provider that
// is not Shareable is ErrNotShareable.
func (s *Store) SetShared(
	ctx context.Context,
	org, member syntax.DID,
	id ConnectionID,
	shared bool,
) error {
	if member == "" {
		return ErrNotFound
	}
	row, err := s.getRow(ctx, org, id)
	if err != nil {
		return err
	}
	if row.MemberDID != string(member) {
		return ErrNotFound
	}
	if !s.shareable(ProviderID(row.Provider)) {
		return ErrNotShareable
	}
	res := s.db.WithContext(ctx).Model(&connectionRow{}).
		Where("org_did = ? AND id = ? AND member_did = ?", org, id, member).
		Updates(map[string]any{"shared": shared, "updated_at": s.now()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	action := actionUnshare
	if shared {
		action = actionShare
	}
	s.record(ctx, Event{
		Org: org, Connection: id, Actor: member, Action: action, Outcome: outcomeOK,
	})
	return nil
}

// ListSharedConnections lists org's member connections that their members
// shared, of providers that are Shareable, whose members are still members of
// org. Without a Membership it lists none.
func (s *Store) ListSharedConnections(ctx context.Context, org syntax.DID) ([]Connection, error) {
	if s.members == nil {
		return nil, nil
	}
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ? AND member_did <> '' AND shared = ?", org, true).
		Order("name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(rows))
	stillMember := map[string]bool{}
	for _, r := range rows {
		if !s.shareable(ProviderID(r.Provider)) {
			continue
		}
		ok, seen := stillMember[r.MemberDID]
		if !seen {
			var err error
			if ok, err = s.members.IsMember(ctx, org, syntax.DID(r.MemberDID)); err != nil {
				return nil, err
			}
			stillMember[r.MemberDID] = ok
		}
		if !ok {
			continue
		}
		c, err := r.connection()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}
