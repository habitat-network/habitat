package simplespace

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

type Store struct {
	db     *gorm.DB
	spaces spaces.Store
	perms  perms.Store
	// members is the native member list memberspaces are authorized by. The
	// relationship roles are written alongside it so what still reads them
	// (search audiences, relationship endpoints) keeps seeing the same members.
	members *memberspace.Store

	clock   *syntax.TIDClock
	hostDid syntax.DID
}

var (
	ErrCannotRemoveOrg    = errors.New("cannot remove the org from the space")
	ErrSpaceAlreadyExists = errors.New("space already exists")
)

func NewStore(
	db *gorm.DB,
	spaces spaces.Store,
	perms perms.Store,
	members *memberspace.Store,
	hostDid syntax.DID,
) *Store {
	return &Store{
		hostDid: hostDid,
		members: members,
		db:      db,
		spaces:  spaces,
		clock:   syntax.NewTIDClock(0),
		perms:   perms,
	}
}

// WithTx implements [Store], returning a manager whose DB operations run on tx.
func (m *Store) WithTx(tx *gorm.DB) *Store {
	return &Store{
		db:      tx,
		spaces:  m.spaces,
		perms:   m.perms,
		members: m.members.WithTx(tx),
		clock:   m.clock,
		hostDid: m.hostDid,
	}
}

// CreateSpace implements [Store].
func (m *Store) CreateSpace(
	ctx context.Context,
	creator syntax.DID,
	spaceType syntax.NSID,
	skey habitat_syntax.SpaceKey,
	policy spaces.Policy,
) (habitat_syntax.SpaceURI, error) {
	var uri habitat_syntax.SpaceURI
	err := m.db.Transaction(func(tx *gorm.DB) error {
		var err error
		uri, err = m.spaces.WithTx(tx).CreateSpace(ctx, m.hostDid, spaceType, skey, policy)
		if errors.Is(err, spaces.ErrSpaceAlreadyExists) {
			return ErrSpaceAlreadyExists
		} else if err != nil {
			return fmt.Errorf("err creating space: %w", err)
		}

		_, err = m.perms.WithTx(tx).
			SetUserRelation(ctx, creator, uri, habitat_syntax.SpaceRoleOwner)
		if err != nil {
			return fmt.Errorf("err writing permissions: %w", err)
		}
		return m.republish(ctx, tx, uri)
	})
	if err != nil {
		return "", fmt.Errorf("err creating space: %w", err)
	}

	return uri, nil
}

// DeleteSpace implements [Store].
func (m *Store) DeleteSpace(ctx context.Context, uri habitat_syntax.SpaceURI) error {
	// everything after this point is idempotent — use a transaction
	err := m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := m.spaces.WithTx(tx).DeleteSpace(ctx, uri)
		if err != nil {
			return fmt.Errorf("err deleting space: %w", err)
		}

		// delete all stored relations/permissions for this space
		if err := m.perms.WithTx(tx).UnsafeRevokeAllSpaceRoles(ctx, uri); err != nil {
			return fmt.Errorf("err deleting space permissions: %w", err)
		}
		if err := m.members.WithTx(tx).DeleteSpace(ctx, uri); err != nil {
			return fmt.Errorf("err deleting space members: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("err deleting space: %w", err)
	}

	return nil
}

// ListMembers lists the space's members with their access.
func (m *Store) ListMembers(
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
func (m *Store) AddMember(ctx context.Context, uri habitat_syntax.SpaceURI, did syntax.DID) error {
	return m.PutMember(ctx, uri, did, memberspace.Member{Read: true, Write: true})
}

// PutMember adds did to the space with the given access, or changes its access
// if it is a member already.
func (m *Store) PutMember(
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
		if err := m.publishMember(ctx, tx, uri, did, &member); err != nil {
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
func (m *Store) revokeWriter(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	if err := m.spaces.RemoveWriter(ctx, uri, did); err != nil {
		return fmt.Errorf("err removing writer: %w", err)
	}
	return nil
}

// RemoveMember implements [Store].
// Semantics of RemoveMember is that the user is no longer part of the space, not in any role.
func (m *Store) RemoveMember(
	ctx context.Context,
	uri habitat_syntax.SpaceURI,
	did syntax.DID,
) error {
	if did == uri.SpaceAuthority() {
		return ErrCannotRemoveOrg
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
		if err := m.publishMember(ctx, tx, uri, did, nil); err != nil {
			return err
		}
		return m.perms.WithTx(tx).RevokeUser(ctx, did, uri)
	})
	if err != nil {
		return fmt.Errorf("err removing member: %w", err)
	}
	return m.revokeWriter(ctx, uri, did)
}

func (m *Store) IsMember(
	ctx context.Context,
	org syntax.DID,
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
func (m *Store) BackfillMembers(ctx context.Context) error {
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
