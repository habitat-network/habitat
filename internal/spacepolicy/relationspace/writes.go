package relationspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

var (
	// ErrRelationNotFound is returned for a relation record that does not
	// exist.
	ErrRelationNotFound = errors.New("relation not found")
	// ErrUnsupportedAccess is returned for access that no relation record can
	// state yet. Records still name a role, so they grant only what one of the
	// roles grants.
	ErrUnsupportedAccess = errors.New("no relationship role grants exactly this access")
)

// legacyRoleFor returns the role that grants exactly access.
func legacyRoleFor(access []habitat_syntax.Access) (string, bool) {
	for role, granted := range legacyRoleGrants {
		if len(granted) == len(access) && !slices.ContainsFunc(access,
			func(a habitat_syntax.Access) bool { return !slices.Contains(granted, a) }) {
			return role, true
		}
	}
	return "", false
}

// legacySubjectRole returns the role whose holders on a subject space a holds.
func legacySubjectRole(a habitat_syntax.Access) (string, bool) {
	for role, check := range legacyRoleCheck {
		if check == a {
			return role, true
		}
	}
	return "", false
}

// SetUserRelation grants subject access on space, replacing what subject was
// granted before: the authority's repo holds one userRelation per subject.
func (p Policy) SetUserRelation(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	subject syntax.DID,
	access []habitat_syntax.Access,
) (habitat_syntax.SpaceRecordURI, error) {
	role, ok := legacyRoleFor(access)
	if !ok {
		return "", fmt.Errorf("%w: %v", ErrUnsupportedAccess, access)
	}
	value, err := spaces.MarshalRecord(habitat.NetworkHabitatRelationshipUserRelation{
		Subject:   subject.String(),
		Relation:  role,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return "", fmt.Errorf("marshal user relation: %w", err)
	}
	uri, _, err := p.records.PutRecord(ctx, space, space.SpaceAuthority(),
		habitat_syntax.UserRelationCollection, userRelationRkey(subject), value)
	if err != nil {
		return "", fmt.Errorf("put user relation: %w", err)
	}
	return uri, nil
}

// SetSpaceRelation grants access on space to whoever holds subjectAccess on
// subject, replacing what the same subject and subject access were granted
// before.
func (p Policy) SetSpaceRelation(
	ctx context.Context,
	space, subject habitat_syntax.SpaceURI,
	subjectAccess habitat_syntax.Access,
	access []habitat_syntax.Access,
) (habitat_syntax.SpaceRecordURI, error) {
	subjectRole, ok := legacySubjectRole(subjectAccess)
	if !ok {
		return "", fmt.Errorf("%w: subject access %s", ErrUnsupportedAccess, subjectAccess)
	}
	role, ok := legacyRoleFor(access)
	if !ok {
		return "", fmt.Errorf("%w: %v", ErrUnsupportedAccess, access)
	}
	value, err := spaces.MarshalRecord(habitat.NetworkHabitatRelationshipSpaceRelation{
		Subject:     subject.String(),
		SubjectRole: subjectRole,
		Relation:    role,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return "", fmt.Errorf("marshal space relation: %w", err)
	}
	uri, _, err := p.records.PutRecord(ctx, space, space.SpaceAuthority(),
		habitat_syntax.SpaceRelationCollection, spaceRelationRkey(subject, subjectRole), value)
	if err != nil {
		return "", fmt.Errorf("put space relation: %w", err)
	}
	return uri, nil
}

// DeleteRelation deletes the relation record at uri, or answers
// [ErrRelationNotFound] when there is none.
func (p Policy) DeleteRelation(ctx context.Context, uri habitat_syntax.SpaceRecordURI) error {
	collection := uri.Collection()
	if !slices.Contains(relationCollections, collection) {
		return ErrRelationNotFound
	}
	space := uri.SpaceURI()
	// Deleting a record that isn't there succeeds, so look first.
	_, err := p.records.GetRecord(ctx, space, space.SpaceAuthority(), collection, uri.Rkey())
	switch {
	case errors.Is(err, spaces.ErrRecordNotFound), errors.Is(err, spaces.ErrSpaceNotFound):
		return ErrRelationNotFound
	case err != nil:
		return fmt.Errorf("get relation: %w", err)
	}
	if err := p.records.DeleteRecord(ctx, space, space.SpaceAuthority(), collection,
		uri.Rkey().String()); err != nil {
		return fmt.Errorf("delete relation: %w", err)
	}
	return nil
}
