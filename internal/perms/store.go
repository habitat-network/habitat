package perms

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/db"
	"github.com/habitat-network/habitat/internal/fgastore"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	openfgav1 "github.com/openfga/api/proto/openfga/v1"
	"github.com/openfga/openfga/pkg/tuple"
	"gorm.io/gorm"
)

var fgaRelationFromRole = map[habitat_syntax.SpaceRole]string{
	habitat_syntax.SpaceRoleOwner:   fgastore.RelationSpaceOwner,
	habitat_syntax.SpaceRoleManager: fgastore.RelationSpaceMemberManager,
	habitat_syntax.SpaceRoleWriter:  fgastore.RelationSpaceWriter,
	habitat_syntax.SpaceRoleReader:  fgastore.RelationSpaceReader,
}

type OpenSocialStore interface {
	CheckPermission(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
	) (bool, error)
	// ListMemberSpaces returns the community.opensocial.members spaces did
	// belongs to (every org it holds a permissioned repo in).
	ListMemberSpaces(
		ctx context.Context,
		did syntax.DID,
	) ([]habitat_syntax.SpaceURI, error)
}

type Store interface {
	// Additions
	// Adds a user relation (collection = network.habitat.relationship.userRelation) and returns
	// the record uri for the corresponding relationship record.
	SetUserRelation(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (habitat_syntax.SpaceRecordURI, error)
	// Adds a space relation (collection = network.habitat.relationship.spaceRelation) and returns
	// the record uri for the corresponding relationship record.
	SetSpaceRoleRelation(
		ctx context.Context,
		subject habitat_syntax.SpaceURI,
		subjectRole habitat_syntax.SpaceRole,
		object habitat_syntax.SpaceURI,
		objectRole habitat_syntax.SpaceRole,
	) (habitat_syntax.SpaceRecordURI, error)

	// Revocations
	RevokeUser(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
	) error
	RevokeSpaceRole(
		ctx context.Context,
		subjectSpace habitat_syntax.SpaceURI,
		subjectRole habitat_syntax.SpaceRole,
		objectSpace habitat_syntax.SpaceURI,
	) error

	// DeleteRelation removes the relation record at uri (either a userRelation
	// or a spaceRelation record) from both the governing space and FGA.
	DeleteRelation(ctx context.Context, uri habitat_syntax.SpaceRecordURI) error
	UnsafeRevokeAllSpaceRoles(ctx context.Context, space habitat_syntax.SpaceURI) error

	// Permission checks
	CheckUserHasSpaceRole(
		ctx context.Context,
		did syntax.DID,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) (bool, error)
	CheckSpaceRelationHasSpaceRole(
		ctx context.Context,
		subjectSpace habitat_syntax.SpaceURI,
		subjectRole habitat_syntax.SpaceRole,
		objectSpace habitat_syntax.SpaceURI,
		objectRole habitat_syntax.SpaceRole,
	) (bool, error)

	// List various things using relations
	ListUserSubjects(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) ([]syntax.DID, error)
	ListObjects(
		ctx context.Context,
		did syntax.DID,
		role habitat_syntax.SpaceRole,
		filterType *syntax.NSID,
	) ([]habitat_syntax.SpaceURI, error)
	// ListDependentSpaces returns the spaces whose roles spaceRelations grant,
	// directly or through other such spaces, to holders of a role on space:
	// the spaces whose users change when space's do.
	ListDependentSpaces(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
	) ([]habitat_syntax.SpaceURI, error)

	// ListInheritingSpaces returns the spaces on which holders of role on space
	// also hold role, directly or transitively through spaceRelations and
	// built-in role implications. space itself is excluded.
	ListInheritingSpaces(
		ctx context.Context,
		space habitat_syntax.SpaceURI,
		role habitat_syntax.SpaceRole,
	) ([]habitat_syntax.SpaceURI, error)

	// WithTx returns a copy of the store scoped to the given transaction, so
	// its DB writes participate in a caller-managed transaction rather than
	// opening a second, independent one (which SQLite can't run concurrently
	// with the caller's still-open write transaction).
	db.Store[Store]
}

type store struct {
	db         *gorm.DB
	fga        fgastore.Store
	spaces     spaces.Store
	opensocial OpenSocialStore
}

func NewStore(
	db *gorm.DB,
	spaces spaces.Store,
	fga fgastore.Store,
	opensocialStore OpenSocialStore,
) *store {
	return &store{db: db, spaces: spaces, fga: fga, opensocial: opensocialStore}
}

var ErrRelationNotFound = errors.New("relation not found")

var _ Store = &store{}

// WithTx implements [Store], returning a store whose DB operations run on tx.
func (s *store) WithTx(tx *gorm.DB) Store {
	return &store{db: tx, spaces: s.spaces, fga: s.fga, opensocial: s.opensocial}
}

// AddUserRelation implements [Store].
func (s *store) SetUserRelation(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (habitat_syntax.SpaceRecordURI, error) {
	var uri habitat_syntax.SpaceRecordURI
	err := s.db.Transaction(func(tx *gorm.DB) error {
		recordBytes, err := spaces.MarshalRecord(habitat.NetworkHabitatRelationshipUserRelation{
			Subject:   did.String(),
			Relation:  string(role),
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			return fmt.Errorf("err marshaling relationship record: %w", err)
		}
		uri, _, err = s.spaces.WithTx(tx).
			PutRecord(ctx, space, space.SpaceAuthority(), habitat_syntax.UserRelationCollection, userRelationRkey(did),
				recordBytes)
		if err != nil {
			return fmt.Errorf("err putting relationship record: %w", err)
		}

		// Delete tuples for every other role this did could hold on space, so
		// setting a new role always leaves exactly one in place.
		var deletes []*openfgav1.TupleKeyWithoutCondition
		for otherRole, relation := range fgaRelationFromRole {
			if otherRole == role {
				continue
			}
			deletes = append(deletes, tuple.TupleKeyToTupleKeyWithoutCondition(
				tuple.NewTupleKey(
					fgastore.SpaceObjectKey(space),
					relation,
					fgastore.MemberUserString(did),
				),
			))
		}

		err = s.fga.WriteRaw(ctx, &openfgav1.WriteRequest{
			Writes: &openfgav1.WriteRequestWrites{
				TupleKeys: []*openfgav1.TupleKey{
					tuple.NewTupleKey(
						fgastore.SpaceObjectKey(space),
						fgaRelationFromRole[role],
						fgastore.MemberUserString(did),
					),
				},
				OnDuplicate: "ignore",
			},
			Deletes: &openfgav1.WriteRequestDeletes{
				TupleKeys: deletes,
				OnMissing: "ignore",
			},
		})
		if err != nil {
			return fmt.Errorf("err writing to fga: %w", err)
		}
		return nil
	})

	return uri, err
}

// Add.SpaceRoleRelation implements [Store]. It grants every subject holding
// subjectRole on subject (a userset) objectRole on object — this is what
// powers groups-as-spaces and cross-space role inheritance.
func (s *store) SetSpaceRoleRelation(
	ctx context.Context,
	subject habitat_syntax.SpaceURI,
	subjectRole habitat_syntax.SpaceRole,
	object habitat_syntax.SpaceURI,
	objectRole habitat_syntax.SpaceRole,
) (habitat_syntax.SpaceRecordURI, error) {
	var uri habitat_syntax.SpaceRecordURI
	err := s.db.Transaction(func(tx *gorm.DB) error {
		recordBytes, err := spaces.MarshalRecord(habitat.NetworkHabitatRelationshipSpaceRelation{
			Subject:     subject.String(),
			SubjectRole: string(subjectRole),
			Relation:    string(objectRole),
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			return fmt.Errorf("err marshaling relationship record: %w", err)
		}
		uri, _, err = s.spaces.WithTx(tx).
			PutRecord(ctx, object, object.SpaceAuthority(), habitat_syntax.SpaceRelationCollection, spaceRelationRkey(subject, subjectRole),
				recordBytes)
		if err != nil {
			return fmt.Errorf("err putting relationship record: %w", err)
		}

		userset := fgastore.SpaceUsersetString(subject, fgaRelationFromRole[subjectRole])

		// Delete tuples for every other objectRole this subject/subjectRole
		// userset could hold on object, so setting a new role always leaves
		// exactly one in place.
		var deletes []*openfgav1.TupleKeyWithoutCondition
		for otherRole, relation := range fgaRelationFromRole {
			if otherRole == objectRole {
				continue
			}
			deletes = append(deletes, tuple.TupleKeyToTupleKeyWithoutCondition(
				tuple.NewTupleKey(fgastore.SpaceObjectKey(object), relation, userset),
			))
		}

		err = s.fga.WriteRaw(ctx, &openfgav1.WriteRequest{
			Writes: &openfgav1.WriteRequestWrites{
				TupleKeys: []*openfgav1.TupleKey{
					tuple.NewTupleKey(
						fgastore.SpaceObjectKey(object),
						fgaRelationFromRole[objectRole],
						userset,
					),
				},
				OnDuplicate: "ignore",
			},
			Deletes: &openfgav1.WriteRequestDeletes{
				TupleKeys: deletes,
				OnMissing: "ignore",
			},
		})
		if err != nil {
			return fmt.Errorf("err writing to fga: %w", err)
		}
		return nil
	})

	return uri, err
}

// RevokeUserRelation implements [Store].
func (s *store) RevokeUser(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		collection := syntax.NSID(habitat_syntax.UserRelationCollection)
		if err := s.spaces.WithTx(tx).
			DeleteRecord(ctx, space, space.SpaceAuthority(), collection, userRelationRkey(did).String()); err != nil {
			return fmt.Errorf("err deleting relationship record: %w", err)
		}

		// The relationship record doesn't tell us which role's tuple was
		// written (Set only ever leaves one in place), so delete every
		// possible role's tuple for this did/space rather than reading first.
		deletes := make([]*openfgav1.TupleKeyWithoutCondition, 0, len(fgaRelationFromRole))
		for _, relation := range fgaRelationFromRole {
			deletes = append(deletes, tuple.TupleKeyToTupleKeyWithoutCondition(
				tuple.NewTupleKey(
					fgastore.SpaceObjectKey(space),
					relation,
					fgastore.MemberUserString(did),
				),
			))
		}

		err := s.fga.WriteRaw(ctx, &openfgav1.WriteRequest{
			Deletes: &openfgav1.WriteRequestDeletes{
				TupleKeys: deletes,
				OnMissing: "ignore",
			},
		})
		if err != nil {
			return fmt.Errorf("err removing from fga: %w", err)
		}
		return nil
	})
}

// Revoke.SpaceRoleRelation implements [Store].
func (s *store) RevokeSpaceRole(
	ctx context.Context,
	subjectSpace habitat_syntax.SpaceURI,
	subjectRole habitat_syntax.SpaceRole,
	objectSpace habitat_syntax.SpaceURI,
) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		collection := syntax.NSID(habitat_syntax.SpaceRelationCollection)
		rkey := spaceRelationRkey(subjectSpace, subjectRole)
		if err := s.spaces.WithTx(tx).
			DeleteRecord(ctx, objectSpace, objectSpace.SpaceAuthority(), collection, rkey.String()); err != nil {
			return fmt.Errorf("err deleting relationship record: %w", err)
		}

		userset := fgastore.SpaceUsersetString(subjectSpace, fgaRelationFromRole[subjectRole])

		// The relationship record doesn't tell us which objectRole's tuple
		// was written (Set only ever leaves one in place), so delete every
		// possible objectRole's tuple for this subject/subjectRole userset
		// rather than reading first.
		deletes := make([]*openfgav1.TupleKeyWithoutCondition, 0, len(fgaRelationFromRole))
		for _, relation := range fgaRelationFromRole {
			deletes = append(deletes, tuple.TupleKeyToTupleKeyWithoutCondition(
				tuple.NewTupleKey(fgastore.SpaceObjectKey(objectSpace), relation, userset),
			))
		}

		err := s.fga.WriteRaw(ctx, &openfgav1.WriteRequest{
			Deletes: &openfgav1.WriteRequestDeletes{
				TupleKeys: deletes,
				OnMissing: "ignore",
			},
		})
		if err != nil {
			return fmt.Errorf("err writing to fga: %w", err)
		}
		return nil
	})
}

// UnsafeRevokeAllhabitat_syntax.SpaceRoles implements [Store]. It reads back every tuple stored
// against space, so it doesn't need to know which roles/subjects exist, then
// deletes them all, along with every relationship record persisted into the
// space — for use when a space is deleted.
//
// This is only meant to be used upon space deletion--if this is called on a space that is
// still used, it will be in a broken state.
func (s *store) UnsafeRevokeAllSpaceRoles(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) error {
	tuples, err := s.fga.Read(ctx, fgastore.Tuple{Object: fgastore.SpaceObjectKey(space)})
	if err != nil {
		return err
	}

	return s.db.Transaction(func(tx *gorm.DB) error {
		for _, collection := range []syntax.NSID{habitat_syntax.UserRelationCollection, habitat_syntax.SpaceRelationCollection} {
			records, err := s.spaces.WithTx(tx).
				ListRecords(ctx, space, space.SpaceAuthority(), &collection)
			if err != nil {
				return fmt.Errorf("err listing relationship records: %w", err)
			}
			for _, record := range records {
				if err := s.spaces.WithTx(tx).
					DeleteRecord(ctx, space, space.SpaceAuthority(), collection, record.Rkey.String()); err != nil {
					return fmt.Errorf("err deleting relationship record: %w", err)
				}
			}
		}

		if len(tuples) == 0 {
			return nil
		}

		deletes := make([]*openfgav1.TupleKeyWithoutCondition, len(tuples))
		for i, t := range tuples {
			deletes[i] = tuple.TupleKeyToTupleKeyWithoutCondition(
				tuple.NewTupleKey(t.Object, t.Relation, t.User),
			)
		}
		err = s.fga.WriteRaw(ctx, &openfgav1.WriteRequest{
			Deletes: &openfgav1.WriteRequestDeletes{
				TupleKeys: deletes,
				OnMissing: "ignore",
			},
		})
		if err != nil {
			return fmt.Errorf("err removing from fga: %w", err)
		}
		return nil
	})
}

// CheckUserHashabitat_syntax.SpaceRole implements [Store]. The space's owner is treated as
// an implicit habitat_syntax.SpaceRoleOwner, and members of belongsToOrg (the caller's own
// org) as implicit habitat_syntax.SpaceRoleReaders, without either needing a stored tuple.
//
// For a reader or writer check, an opensocial community.opensocial.access
// grant is also accepted: opensocial spaces are never given FGA tuples
// (their access is governed entirely by their own access/role records), so
// without this an opensocial member could never pass an FGA-backed check at
// all — including writing their own community.opensocial.acceptance record
// into the org's members space, which is a member's own responsibility
// (see community.opensocial.acceptance's lexicon description).
func (s *store) CheckUserHasSpaceRole(
	ctx context.Context,
	did syntax.DID,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	// No relation may allow another account to see the contents of an
	// inbox. The repo author's narrow CRUD path does not grant a space role.
	if space.SpaceType() == atgrp.InboxSpaceType {
		return space.SpaceAuthority() == did, nil
	}
	contextualTuples := []fgastore.Tuple{fgastore.OwnerContextualTuple(space)}
	if role == habitat_syntax.SpaceRoleReader || role == habitat_syntax.SpaceRoleWriter {
		allowed, err := s.opensocial.CheckPermission(ctx, did, space)
		if err != nil {
			return false, fmt.Errorf("check opensocial permission: %w", err)
		}
		if allowed {
			return true, nil
		}
		// A spaceRelation can grant this role to every member of an org by
		// naming that org's members space as its subject, with subjectRole
		// reader (see network.habitat.relationship.spaceRelation). Since
		// opensocial spaces are never given real FGA tuples, OpenFGA's own
		// userset expansion for such a tuple has nothing to expand — inject
		// a contextual tuple per org did actually belongs to, asserting it
		// holds reader on that org's members space, so the expansion
		// resolves instead of silently matching nobody.
		memberSpaces, err := s.opensocial.ListMemberSpaces(ctx, did)
		if err != nil {
			return false, fmt.Errorf("list opensocial member spaces: %w", err)
		}
		for _, memberSpace := range memberSpaces {
			contextualTuples = append(contextualTuples, fgastore.Tuple{
				User:     fgastore.MemberUserString(did),
				Relation: fgastore.RelationSpaceReader,
				Object:   fgastore.SpaceObjectKey(memberSpace),
			})
		}
	}
	return s.fga.Check(
		ctx,
		fgastore.MemberUserString(did),
		fgaRelationFromRole[role],
		fgastore.SpaceObjectKey(space),
		contextualTuples...,
	)
}

// CheckSpaceRelationHashabitat_syntax.SpaceRole implements [Store]: whether every subject
// holding subjectRole on subjectSpace also holds objectRole on objectSpace.
func (s *store) CheckSpaceRelationHasSpaceRole(
	ctx context.Context,
	subjectSpace habitat_syntax.SpaceURI,
	subjectRole habitat_syntax.SpaceRole,
	objectSpace habitat_syntax.SpaceURI,
	objectRole habitat_syntax.SpaceRole,
) (bool, error) {
	return s.fga.Check(
		ctx,
		fgastore.SpaceUsersetString(subjectSpace, fgaRelationFromRole[subjectRole]),
		fgaRelationFromRole[objectRole],
		fgastore.SpaceObjectKey(objectSpace),
		fgastore.OwnerContextualTuple(objectSpace),
	)
}

// ListUserSubjects implements [Store]. Unlike ListSubjects, this expands
// implicit grantees (the space's owner, and members of the owning org) via
// contextual tuples, since callers want the full set of users who can read
// the space rather than just its stored tuples.
func (s *store) ListUserSubjects(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) ([]syntax.DID, error) {
	if space.SpaceType() == atgrp.InboxSpaceType {
		return []syntax.DID{space.SpaceAuthority()}, nil
	}
	users, err := s.fga.ListUsers(
		ctx,
		fgastore.SpaceObjectKey(space),
		fgaRelationFromRole[role],
		fgastore.OwnerContextualTuple(space),
	)
	if err != nil {
		return nil, fmt.Errorf("perms: list user subjects: %w", err)
	}

	dids := make([]syntax.DID, 0, len(users))
	for _, user := range users {
		did, err := fgastore.MemberUserToDID(user)
		if err != nil {
			return nil, fmt.Errorf("perms: list user subjects: %w", err)
		}
		dids = append(dids, did)
	}
	return dids, nil
}

// ListObjects implements [Store]. It returns the spaces `did` holds `role` on.
// This includes implicit grants from the relationship graph and role interitance.
func (s *store) ListObjects(
	ctx context.Context,
	did syntax.DID,
	role habitat_syntax.SpaceRole,
	filterType *syntax.NSID,
) ([]habitat_syntax.SpaceURI, error) {
	keys, err := s.fga.ListObjects(
		ctx,
		fgastore.MemberUserString(did),
		fgaRelationFromRole[role],
		fgastore.TypeSpace,
	)
	if err != nil {
		return nil, err
	}

	spaceURIs := make([]habitat_syntax.SpaceURI, 0, len(keys))
	for _, key := range keys {
		uri, err := fgastore.ParseSpaceObjectKey(key)
		if err != nil {
			return nil, fmt.Errorf("perms: list objects: %w", err)
		}
		if uri.SpaceType() == atgrp.InboxSpaceType && uri.SpaceAuthority() != did {
			continue
		}
		if filterType != nil && uri.SpaceType() != *filterType {
			continue
		}
		spaceURIs = append(spaceURIs, uri)
	}
	return spaceURIs, nil
}

// ListDependentSpaces implements [Store].
func (s *store) ListDependentSpaces(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) ([]habitat_syntax.SpaceURI, error) {
	seen := map[habitat_syntax.SpaceURI]bool{space: true}
	var dependents []habitat_syntax.SpaceURI
	// Breadth-first over spaceRelation tuples, whose user is a userset
	// naming a role on the subject space.
	for queue := []habitat_syntax.SpaceURI{space}; len(queue) > 0; queue = queue[1:] {
		for _, relation := range fgaRelationFromRole {
			tuples, err := s.fga.Read(ctx, fgastore.Tuple{
				User:   fgastore.SpaceUsersetString(queue[0], relation),
				Object: fgastore.TypeSpace + ":",
			})
			if err != nil {
				return nil, fmt.Errorf("perms: list dependent spaces: %w", err)
			}
			for _, t := range tuples {
				uri, err := fgastore.ParseSpaceObjectKey(t.Object)
				if err != nil {
					return nil, fmt.Errorf("perms: list dependent spaces: %w", err)
				}
				if !seen[uri] {
					seen[uri] = true
					dependents = append(dependents, uri)
					queue = append(queue, uri)
				}
			}
		}
	}
	return dependents, nil
}

// ListInheritingSpaces implements [Store]. It asks OpenFGA which spaces the
// userset "all holders of role on space" holds role on, which resolves
// transitive spaceRelations and role implications.
func (s *store) ListInheritingSpaces(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) ([]habitat_syntax.SpaceURI, error) {
	keys, err := s.fga.ListObjects(
		ctx,
		fgastore.SpaceUsersetString(space, fgaRelationFromRole[role]),
		fgaRelationFromRole[role],
		fgastore.TypeSpace,
	)
	if err != nil {
		return nil, fmt.Errorf("perms: list inheriting spaces: %w", err)
	}

	spaceURIs := make([]habitat_syntax.SpaceURI, 0, len(keys))
	for _, key := range keys {
		uri, err := fgastore.ParseSpaceObjectKey(key)
		if err != nil {
			return nil, fmt.Errorf("perms: list inheriting spaces: %w", err)
		}
		// A userset trivially holds its own role on the space it is defined on.
		if uri == space {
			continue
		}
		spaceURIs = append(spaceURIs, uri)
	}
	return spaceURIs, nil
}

// DeleteRelation implements [Store].
func (s *store) DeleteRelation(ctx context.Context, uri habitat_syntax.SpaceRecordURI) error {
	space := uri.SpaceURI()
	collection := uri.Collection()

	record, err := s.spaces.GetRecord(ctx, space, space.SpaceAuthority(), collection, uri.Rkey())
	if errors.Is(err, spaces.ErrRecordNotFound) {
		return ErrRelationNotFound
	} else if err != nil {
		return fmt.Errorf("perms: get relation record: %w", err)
	}

	switch collection {
	case habitat_syntax.UserRelationCollection:
		subjectStr, _ := record.Value["subject"].(string)
		did, err := syntax.ParseDID(subjectStr)
		if err != nil {
			return fmt.Errorf("perms: invalid subject did in relation record: %w", err)
		}
		err = s.RevokeUser(ctx, did, space)
		if err != nil {
			return fmt.Errorf("revoking user relation: %w", err)
		}
		return nil

	case habitat_syntax.SpaceRelationCollection:
		subjectStr, _ := record.Value["subject"].(string)
		subjectRoleStr, _ := record.Value["subjectRole"].(string)
		subject, err := habitat_syntax.ParseSpaceURI(subjectStr)
		if err != nil {
			return fmt.Errorf("perms: invalid subject space uri in relation record: %w", err)
		}
		err = s.RevokeSpaceRole(
			ctx,
			subject,
			habitat_syntax.SpaceRole(subjectRoleStr),
			space,
		)
		if err != nil {
			return fmt.Errorf("revoking space relation: %w", err)
		}
		return nil

	default:
	}
	return ErrRelationNotFound
}

// SpaceCleanup returns the cleanup that revokes every relationship recorded
// for a space when it is deleted.
func SpaceCleanup(s Store) func(context.Context, *gorm.DB, habitat_syntax.SpaceURI) error {
	return func(ctx context.Context, tx *gorm.DB, space habitat_syntax.SpaceURI) error {
		return s.WithTx(tx).UnsafeRevokeAllSpaceRoles(ctx, space)
	}
}
