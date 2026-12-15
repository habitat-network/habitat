package bridge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/bluesky-social/indigo/atproto/atdata"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	habitat_api "github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ErrSpaceKeyTypeMismatch is returned by [KitSpaces.Create] for a key the
// connection already uses for a space of another type.
var ErrSpaceKeyTypeMismatch = errors.New("space key already used with another space type")

// ScopeCollection is the collection of the record describing a bridged space,
// kept under the rkey "self" in the space.
const ScopeCollection = syntax.NSID("network.habitat.bridge.scope")

var skeyEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// SpaceKey returns the skey of the space conn creates for key: lowercase
// base32, without padding, of sha256(conn || 0x00 || key). It never changes
// for a scope, and two connections never share one.
func SpaceKey(conn ConnectionID, key string) habitat_syntax.SpaceKey {
	h := sha256.New()
	h.Write([]byte(conn))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return habitat_syntax.SpaceKey(strings.ToLower(skeyEncoding.EncodeToString(h.Sum(nil))))
}

// SpaceInfo describes a scope, for the record that labels its space.
type SpaceInfo struct {
	// Name is the scope's name; the key is used when it is empty.
	Name string
	// URL is the scope's page in the source, if it has one.
	URL string
	// Parent is the URI of the space this one sits under, if any.
	Parent string
}

// KitSpaces creates and manages the connection's spaces.
type KitSpaces struct{ k *Kit }

// Spaces returns the kit's spaces part.
func (k *Kit) Spaces() *KitSpaces { return &KitSpaces{k: k} }

// Create returns the space of key, creating it under the group with policy if
// it does not exist. For a key whose space exists, policy is applied as
// [KitSpaces.SetPolicy] would, and the space's description updated, so a job
// retried after a crash finishes what it started.
func (s *KitSpaces) Create(
	ctx context.Context,
	spaceType syntax.NSID,
	key string,
	policy spaces.Policy,
	info SpaceInfo,
) (habitat_syntax.SpaceURI, error) {
	k := s.k
	if !slices.Contains(k.spaceTypes, spaceType) ||
		!habitat_syntax.IsBridgeSpaceType(spaceType) {
		return "", fmt.Errorf("%w: %s", ErrSpaceTypeNotDeclared, spaceType)
	}
	policy, err := readOnly(policy)
	if err != nil {
		return "", err
	}
	if info.Name == "" {
		info.Name = key
	}
	uri := habitat_syntax.ConstructSpaceURI(k.conn.Group, spaceType, SpaceKey(k.conn.ID, key))
	err = k.writeReaders(ctx, func(tx *gorm.DB, changed *readerChanges) error {
		row, found, err := ownedSpace(ctx, tx, "connection = ? AND key = ?", k.conn.ID, key)
		if err != nil {
			return err
		}
		switch {
		case !found:
			row = Space{
				Connection: k.conn.ID, Key: key, Space: uri,
				PolicyKind: policy.Type, Name: info.Name, State: SpaceStateCreating,
			}
			if err := tx.Create(&row).Error; err != nil {
				return fmt.Errorf("record space: %w", err)
			}
		case row.Space != uri:
			return fmt.Errorf(
				"%w: key %q is the key of %s",
				ErrSpaceKeyTypeMismatch,
				key,
				row.Space,
			)
		case row.State == SpaceStateDeleting:
			// A deletion that never finished: finish it, then start afresh.
			if err := s.removeSpace(ctx, tx, uri); err != nil {
				return err
			}
		}
		// Whatever the row's state, a missing space is created: an active row
		// whose space is gone is recreated on purpose, so a retried job
		// repairs the space rather than failing on it.
		exists, err := k.deps.Spaces.WithTx(tx).CheckSpaceExists(ctx, uri)
		if err != nil {
			return err
		}
		if exists {
			var applied bool
			applied, err = s.applyPolicy(ctx, tx, uri, policy)
			if applied {
				changed.space(uri)
			}
		} else {
			err = s.createSpace(ctx, tx, uri, policy)
		}
		if err != nil {
			return err
		}
		if err := s.putScope(ctx, tx, uri, info); err != nil {
			return err
		}
		if err := putSpaceRoles(ctx, tx, uri, policy); err != nil {
			return err
		}
		return tx.Model(&Space{}).
			Where("connection = ? AND key = ?", k.conn.ID, key).
			Updates(map[string]any{
				"state": SpaceStateActive, "policy_kind": policy.Type, "name": info.Name,
				"url": info.URL, "public_read": policy.PublicRead,
			}).Error
	})
	if err != nil {
		return "", fmt.Errorf("create bridged space: %w", err)
	}
	return uri, nil
}

// SetPolicy replaces the policy of a space the connection created. A change
// of kind validates the new policy, then revokes everything the old kind
// granted (a memberspace's member list and its relationship tuples, the
// connection's member grants, a group policy's role grants) before the new
// policy applies, all in the kit's fenced transaction. It adds nobody to the
// new kind: the connector grants afterwards, narrow first. Moving away from
// a relationspace is [ErrUnsupportedKindChange].
func (s *KitSpaces) SetPolicy(
	ctx context.Context, space habitat_syntax.SpaceURI, policy spaces.Policy,
) error {
	policy, err := readOnly(policy)
	if err != nil {
		return err
	}
	k := s.k
	err = k.writeReaders(ctx, func(tx *gorm.DB, changed *readerChanges) error {
		if _, err := s.owned(ctx, tx, space); err != nil {
			return err
		}
		applied, err := s.applyPolicy(ctx, tx, space, policy)
		if err != nil {
			return err
		}
		if applied {
			changed.space(space)
		}
		if err := putSpaceRoles(ctx, tx, space, policy); err != nil {
			return err
		}
		return tx.Model(&Space{}).
			Where("connection = ? AND space = ?", k.conn.ID, space).
			Updates(map[string]any{
				"policy_kind": policy.Type, "public_read": policy.PublicRead,
			}).Error
	})
	if err != nil {
		return fmt.Errorf("set bridged space policy: %w", err)
	}
	return nil
}

// Delete deletes a space the connection created, with its records and every
// row the host keeps about it.
func (s *KitSpaces) Delete(ctx context.Context, space habitat_syntax.SpaceURI) error {
	k := s.k
	err := k.write(ctx, func(tx *gorm.DB) error {
		row, err := s.owned(ctx, tx, space)
		if err != nil {
			return err
		}
		mine := tx.Where("connection = ? AND key = ?", k.conn.ID, row.Key)
		if err := mine.Model(&Space{}).Update("state", SpaceStateDeleting).Error; err != nil {
			return err
		}
		if err := s.removeSpace(ctx, tx, space); err != nil {
			return err
		}
		return tx.Where("connection = ? AND key = ?", k.conn.ID, row.Key).
			Delete(&Space{}).Error
	})
	if err != nil {
		return fmt.Errorf("delete bridged space: %w", err)
	}
	return nil
}

// Get returns the space of key, if it was created and is active.
func (s *KitSpaces) Get(ctx context.Context, key string) (habitat_syntax.SpaceURI, bool, error) {
	row, found, err := ownedSpace(ctx, s.k.deps.DB,
		"connection = ? AND key = ? AND state = ?", s.k.conn.ID, key, SpaceStateActive)
	if err != nil || !found {
		return "", false, err
	}
	return row.Space, true, nil
}

// List returns every space the connection created, in any state, by key.
func (s *KitSpaces) List(ctx context.Context) ([]Space, error) {
	var rows []Space
	err := s.k.deps.DB.WithContext(ctx).
		Where("connection = ?", s.k.conn.ID).Order("key").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list bridged spaces: %w", err)
	}
	return rows, nil
}

// owned returns the ledger row of space, or ErrNotOwned when the kit's
// connection did not create it.
func (s *KitSpaces) owned(
	ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI,
) (Space, error) {
	row, found, err := ownedSpace(ctx, tx, "connection = ? AND space = ?", s.k.conn.ID, space)
	if err != nil {
		return Space{}, err
	}
	if !found {
		return Space{}, fmt.Errorf("%w: %s", ErrNotOwned, space)
	}
	return row, nil
}

func ownedSpace(ctx context.Context, db *gorm.DB, query string, args ...any) (Space, bool, error) {
	var row Space
	err := db.WithContext(ctx).Where(query, args...).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Space{}, false, nil
	}
	if err != nil {
		return Space{}, false, fmt.Errorf("get bridged space: %w", err)
	}
	return row, true, nil
}

// readOnly checks policy is of a kind the kit keeps a ledger for and grants
// nobody but the group write, and marks a group policy unlisted: bridged
// spaces stay off the group's space index.
func readOnly(policy spaces.Policy) (spaces.Policy, error) {
	if !slices.Contains(bridgeKinds, policy.Type) {
		return spaces.Policy{}, fmt.Errorf("%w: %q", ErrUnsupportedPolicyKind, policy.Type)
	}
	if policy.PublicWrite {
		return spaces.Policy{}, fmt.Errorf("%w: public write", ErrWriteGrant)
	}
	if policy.Type != spaces.PolicyAtgrp {
		return policy, nil
	}
	for _, g := range policy.Grants {
		if g.Write {
			return spaces.Policy{}, fmt.Errorf("%w: role %q", ErrWriteGrant, g.Role)
		}
	}
	policy.Grants = slices.Clone(policy.Grants)
	policy.Unlisted = true
	return policy, nil
}

// bridgeKinds are the policy kinds a bridged space may have.
var bridgeKinds = []string{
	spaces.PolicyAtgrp, spaces.PolicyMemberSpace, spaces.PolicyPersonalSpace,
}

// createSpace creates the space under policy: a group policy through the
// group store, every other kind through the lifecycle.
func (s *KitSpaces) createSpace(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, policy spaces.Policy,
) error {
	deps := s.k.deps
	var err error
	if policy.Type == spaces.PolicyAtgrp {
		_, err = deps.Groups.WithTx(tx).
			CreateSpace(ctx, uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey(), policy)
	} else {
		_, err = deps.Lifecycle.WithTx(tx).
			Create(ctx, uri.SpaceAuthority(), uri.SpaceType(), uri.SpaceKey(), policy)
	}
	return err
}

// applyPolicy replaces the policy of an existing space, unless it is the
// policy already stored, and reports whether it replaced it. A change of
// kind goes through [KitSpaces.changeKind].
func (s *KitSpaces) applyPolicy(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, policy spaces.Policy,
) (bool, error) {
	deps := s.k.deps
	old, err := deps.Spaces.WithTx(tx).GetSpacePolicy(ctx, uri)
	if err != nil {
		return false, err
	}
	if samePolicy(old, policy) {
		return false, nil
	}
	switch {
	case old.Type != policy.Type:
		err = s.changeKind(ctx, tx, uri, old, policy)
	case policy.Type == spaces.PolicyAtgrp:
		err = deps.Groups.WithTx(tx).SetSpacePolicy(ctx, uri, policy)
	default:
		err = deps.Lifecycle.WithTx(tx).SetPolicy(ctx, uri, policy)
	}
	return err == nil, err
}

// changeKind moves uri from old's kind to policy's, in the kit's fenced
// transaction tx: it validates policy, then revokes everything the old kind
// granted, then applies policy. Readers change only when tx commits, from
// the old kind's to the new one's, with one exception: memberspace's
// relationship tuples are written outside any transaction, so a failure
// after the revoke leaves those revoked (narrower, never wider).
//
// Validation comes first so that a rejected policy revokes nothing: the
// kit checked the policy is read only, and here it must parse; a group
// policy's roles are checked under the group's lock by
// [atgrp.Store.MoveBridgeSpaceToGroupPolicy] before its discard step runs.
//
// The locks follow the global order: the member grant rows of uri first,
// then (for a group policy) the group's lock, then the repo locks the
// revoke and the new policy's records take.
func (s *KitSpaces) changeKind(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, old, policy spaces.Policy,
) error {
	deps := s.k.deps
	if !slices.Contains(revocableKinds, old.Type) {
		return fmt.Errorf("%w: %s", ErrUnsupportedKindChange, old.Type)
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("%w: %w", spaces.ErrInvalidPolicy, err)
	}
	if _, err := spaces.ParsePolicy(raw); err != nil {
		return err
	}
	granted, err := s.lockMemberGrants(ctx, tx, uri)
	if err != nil {
		return err
	}
	revoke := func(tx *gorm.DB) error {
		if old.Type == spaces.PolicyMemberSpace {
			if err := s.removeListed(ctx, tx, uri, granted); err != nil {
				return err
			}
		}
		// A group policy's role rows are rewritten by the caller, with the
		// row's kind and public read, once the new policy applied.
		return tx.Where("connection = ? AND target = ? AND kind = ?",
			s.k.conn.ID, string(uri), GrantKindMember).Delete(&Grant{}).Error
	}
	if policy.Type == spaces.PolicyAtgrp {
		return deps.Groups.WithTx(tx).MoveBridgeSpaceToGroupPolicy(ctx, uri, policy,
			func(tx *gorm.DB) error {
				if err := revoke(tx); err != nil {
					return err
				}
				return deps.Lifecycle.WithTx(tx).DiscardBridgeKind(ctx, uri)
			})
	}
	if err := revoke(tx); err != nil {
		return err
	}
	return deps.Lifecycle.WithTx(tx).ReplaceBridgeKind(ctx, uri, policy)
}

// revocableKinds are the kinds a bridged space can move away from: the
// kinds the kit grants with (its ledger says what to revoke) and managed
// spaces, whose readers the policy itself decides, so they go with it.
var revocableKinds = []string{
	spaces.PolicyAtgrp, spaces.PolicyMemberSpace, spaces.PolicyPersonalSpace,
	spaces.PolicyManagedSpace,
}

// samePolicy reports whether a and b encode to the same policy object.
func samePolicy(a, b spaces.Policy) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// lockMemberGrants locks the member grant rows of uri and returns their
// members. Grant rows come first: see the lock order at
// [Store.RevokeMemberGrants].
func (s *KitSpaces) lockMemberGrants(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI,
) ([]syntax.DID, error) {
	var dids []syntax.DID
	err := tx.WithContext(ctx).Model(&Grant{}).Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("connection = ? AND target = ? AND kind = ?",
			s.k.conn.ID, string(uri), GrantKindMember).
		Pluck("member", &dids).Error
	if err != nil {
		return nil, fmt.Errorf("list grants: %w", err)
	}
	return dids, nil
}

// removeListed takes everyone out of uri's member list, the members granted
// in the ledger and anyone else listed, with the relationship tuples the
// list keeps.
func (s *KitSpaces) removeListed(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, granted []syntax.DID,
) error {
	lists := s.k.deps.Members(tx)
	listed, err := lists.ListMembers(ctx, uri)
	if err != nil {
		return fmt.Errorf("list members: %w", err)
	}
	dids := slices.Clone(granted)
	for _, entry := range listed {
		if !slices.Contains(dids, entry.DID) {
			dids = append(dids, entry.DID)
		}
	}
	dids = slices.DeleteFunc(dids, func(did syntax.DID) bool { return did == uri.SpaceAuthority() })
	if len(dids) == 0 {
		return nil
	}
	if err := lists.RemoveMembers(ctx, uri, dids); err != nil {
		return fmt.Errorf("revoke member grants: %w", err)
	}
	return nil
}

// removeSpace deletes the space, if it exists, and the grant, discovery and
// item rows the connection keeps for it.
func (s *KitSpaces) removeSpace(
	ctx context.Context,
	tx *gorm.DB,
	uri habitat_syntax.SpaceURI,
) error {
	k := s.k
	// Grant rows first: see the lock order at [Store.RevokeMemberGrants].
	if err := tx.Where("connection = ? AND target = ?", k.conn.ID, string(uri)).
		Delete(&Grant{}).Error; err != nil {
		return fmt.Errorf("delete grants: %w", err)
	}
	if err := putSpaceRoles(ctx, tx, uri, spaces.Policy{}); err != nil {
		return err
	}
	store := k.deps.Spaces.WithTx(tx)
	exists, err := store.CheckSpaceExists(ctx, uri)
	if err != nil {
		return err
	}
	if exists {
		policy, err := store.GetSpacePolicy(ctx, uri)
		if err != nil {
			return err
		}
		if policy.Type == spaces.PolicyAtgrp {
			err = k.deps.Groups.WithTx(tx).DeleteSpace(ctx, uri)
		} else {
			err = k.deps.Lifecycle.WithTx(tx).Delete(ctx, uri)
		}
		if err != nil {
			return err
		}
	}
	if err := tx.Where("connection = ? AND space = ?", k.conn.ID, uri).
		Delete(&Item{}).Error; err != nil {
		return fmt.Errorf("delete items: %w", err)
	}
	return nil
}

// putScope writes the space's description record, unless it already says
// the same.
func (s *KitSpaces) putScope(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, info SpaceInfo,
) error {
	k := s.k
	store := k.deps.Spaces.WithTx(tx)
	scope := habitat_api.NetworkHabitatBridgeScope{
		Name: info.Name, Url: info.URL, Parent: info.Parent, Source: k.conn.Source,
	}
	raw, err := json.Marshal(scope)
	if err != nil {
		return err
	}
	want, err := atdata.UnmarshalJSON(raw)
	if err != nil {
		return fmt.Errorf("%w: %w", spaces.ErrInvalidRecord, err)
	}
	existing, err := store.GetRecord(ctx, uri, k.conn.Group, ScopeCollection, "self")
	switch {
	case err == nil && reflect.DeepEqual(existing.Value, want):
		return nil
	case err != nil && !errors.Is(err, spaces.ErrRecordNotFound):
		return err
	}
	value, err := spaces.MarshalRecord(scope)
	if err != nil {
		return err
	}
	_, _, err = store.PutRecord(ctx, uri, k.conn.Group, ScopeCollection, "self", value)
	return err
}

// putSpaceRoles makes uri's bridge_space_roles rows the roles policy grants
// read: those of an org.atgrp.policy, and none for any other kind.
func putSpaceRoles(
	ctx context.Context, tx *gorm.DB, uri habitat_syntax.SpaceURI, policy spaces.Policy,
) error {
	tx = tx.WithContext(ctx)
	if err := tx.Where("space = ?", uri).Delete(&SpaceRole{}).Error; err != nil {
		return fmt.Errorf("delete space roles: %w", err)
	}
	if policy.Type != spaces.PolicyAtgrp {
		return nil
	}
	var rows []SpaceRole
	for _, g := range policy.Grants {
		if !g.Read ||
			slices.ContainsFunc(rows, func(r SpaceRole) bool { return r.RoleID == g.Role }) {
			continue
		}
		rows = append(rows, SpaceRole{Space: uri, RoleID: g.Role, Group: uri.SpaceAuthority()})
	}
	if len(rows) == 0 {
		return nil
	}
	if err := tx.Create(&rows).Error; err != nil {
		return fmt.Errorf("record space roles: %w", err)
	}
	return nil
}
