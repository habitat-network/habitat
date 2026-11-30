package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/internal/perms"
	"github.com/habitat-network/habitat/internal/spacepolicy/memberspace"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// Manager implements memberspace's own methods: changing a space's members and
// publishing the member records its policy asks for. It keeps the native member
// list and the relationship roles (which search audiences and the relationship
// endpoints still read) in step. Creating, re-policying and deleting spaces is
// the same for every policy, and goes through [spacepolicy.Lifecycle].
type Manager struct {
	db      *gorm.DB
	spaces  spaces.Store
	perms   perms.Store
	members *memberspace.Store
	publish *memberspace.Publisher
}

var (
	// ErrCannotRemoveAuthority is returned for removing the space's authority
	// from its members.
	ErrCannotRemoveAuthority = errors.New("cannot remove the authority from the space")
)

// NewManager returns a manager over the given stores.
func NewManager(
	db *gorm.DB,
	spaces spaces.Store,
	perms perms.Store,
	members *memberspace.Store,
	publish *memberspace.Publisher,
) *Manager {
	return &Manager{db: db, spaces: spaces, perms: perms, members: members, publish: publish}
}

// WithTx returns a manager whose DB operations run on tx.
func (m *Manager) WithTx(tx *gorm.DB) *Manager {
	return &Manager{
		db: tx, spaces: m.spaces, perms: m.perms, members: m.members.WithTx(tx), publish: m.publish,
	}
}

// ListMembers lists the space's members with their access.
func (m *Manager) ListMembers(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]memberspace.Entry, error) {
	entries, err := m.members.ListMembers(ctx, space)
	if err != nil {
		return nil, fmt.Errorf("err listing members: %w", err)
	}
	return entries, nil
}

// AddMember adds did to the space with read and write access.
func (m *Manager) AddMember(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	return m.PutMember(ctx, uri, did, memberspace.Member{Read: true, Write: true})
}

// PutMember adds did to the space with the given access, or changes its access
// if it is a member already.
func (m *Manager) PutMember(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
	member memberspace.Member,
) error {
	ok, err := m.spaces.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("err checking space existence: %w", err)
	} else if !ok {
		return spaces.ErrSpaceNotFound
	}

	// TODO: there could be a race here between TOCTOU -- the space could get deleted by another process here.
	// We need a way to detect this after the fact and clean it up.

	previous, wasMember, err := m.members.GetMember(ctx, uri, did)
	if err != nil {
		return fmt.Errorf("err reading member: %w", err)
	}
	err = m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := m.members.WithTx(tx).PutMember(ctx, uri, did, member); err != nil {
			return err
		}
		if err := m.publish.PublishMember(ctx, tx, uri, did, &member); err != nil {
			return err
		}
		roles := m.perms.WithTx(tx)
		// A member that lost write keeps read only, so drop the writer role
		// first: setting reader doesn't take it away.
		if err := roles.RevokeUser(ctx, did, uri); err != nil {
			return fmt.Errorf("err resetting roles: %w", err)
		}
		if !member.Read && !member.Write {
			return nil // listed without access, which holds no role
		}
		role := habitat_syntax.SpaceRoleReader
		if member.Write {
			role = habitat_syntax.SpaceRoleWriter
		}
		if _, err := roles.SetUserRelation(ctx, did, uri, role); err != nil {
			return fmt.Errorf("err adding member: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("err adding member: %w", err)
	}
	if wasMember && previous.Write && !member.Write {
		return m.revokeWriter(ctx, uri, did)
	}
	return nil
}

// revokeWriter takes did out of the space's writer set, as a member that lost
// write access must be (0016 says a host SHOULD).
func (m *Manager) revokeWriter(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	if err := m.spaces.RemoveWriter(ctx, uri, did); err != nil {
		return fmt.Errorf("err removing writer: %w", err)
	}
	return nil
}

// RemoveMember takes did out of the space, in every role.
func (m *Manager) RemoveMember(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	if did == uri.SpaceAuthority() {
		return ErrCannotRemoveAuthority
	}

	ok, err := m.spaces.CheckSpaceExists(ctx, uri)
	if err != nil {
		return fmt.Errorf("err checking space existence: %w", err)
	} else if !ok {
		return spaces.ErrSpaceNotFound
	}

	err = m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := m.members.WithTx(tx).DeleteMember(ctx, uri, did); err != nil {
			return err
		}
		if err := m.publish.PublishMember(ctx, tx, uri, did, nil); err != nil {
			return err
		}
		return m.perms.WithTx(tx).RevokeUser(ctx, did, uri)
	})
	if err != nil {
		return fmt.Errorf("err removing member: %w", err)
	}
	return m.revokeWriter(ctx, uri, did)
}

// IsMember reports whether did holds at least the reader role in the space.
func (m *Manager) IsMember(
	ctx context.Context,
	_ syntax.DID,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) (bool, error) {
	ok, err := m.perms.CheckUserHasSpaceRole(ctx, did, uri, habitat_syntax.SpaceRoleReader)
	if err != nil {
		return false, fmt.Errorf("err checking membership: %w", err)
	}
	return ok, nil
}

// BackfillMembers fills the native member list of every memberspace from the
// relationship roles members were recorded under before the list existed.
// Entries already in the list are left alone, so it is safe to run on every
// start, and it does nothing once every memberspace has its list.
func (m *Manager) BackfillMembers(ctx context.Context) error {
	var rows []struct {
		Owner  syntax.DID
		Type   syntax.NSID
		Skey   habitat_syntax.SpaceKey
		Policy []byte
	}
	if err := m.db.WithContext(ctx).Table("spaces").
		Select("owner, type, skey, policy").Find(&rows).Error; err != nil {
		return fmt.Errorf("list spaces: %w", err)
	}
	for _, row := range rows {
		policy, err := spaces.ParsePolicy(row.Policy)
		if err != nil || policy.Type != spaces.PolicyMemberSpace {
			continue
		}
		uri := habitat_syntax.ConstructSpaceURI(row.Owner, row.Type, row.Skey)
		readers, err := m.perms.ListUserSubjects(ctx, uri, habitat_syntax.SpaceRoleReader)
		if err != nil {
			return fmt.Errorf("list readers of %s: %w", uri, err)
		}
		writers, err := m.perms.ListUserSubjects(ctx, uri, habitat_syntax.SpaceRoleWriter)
		if err != nil {
			return fmt.Errorf("list writers of %s: %w", uri, err)
		}
		canWrite := make(map[syntax.DID]bool, len(writers))
		for _, did := range writers {
			canWrite[did] = true
		}
		for _, did := range readers {
			if did == row.Owner {
				continue // the authority needs no entry
			}
			member := memberspace.Member{Read: true, Write: canWrite[did]}
			if err := m.members.AddMemberIfMissing(ctx, uri, did, member); err != nil {
				return fmt.Errorf("backfill %s in %s: %w", did, uri, err)
			}
		}
	}
	return nil
}
