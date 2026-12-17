package relationship

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	"github.com/habitat-network/habitat/internal/spacepolicy/relationspace"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// The relationship methods still name roles (owner|manager|writer|reader) on
// the wire. Each role grants a set of access, and is held by whoever holds
// the access only it and the roles above it grant.

// roleGrants returns the access role grants.
func roleGrants(role string) ([]habitat_syntax.Access, error) {
	access, ok := relationspace.LegacyRoleGrants(role)
	if !ok {
		return nil, fmt.Errorf("invalid role: %s", role)
	}
	return access, nil
}

// roleCheck returns the access that holders of role hold.
func roleCheck(role string) (habitat_syntax.Access, error) {
	access, ok := relationspace.LegacyRoleCheck(role)
	if !ok {
		return "", fmt.Errorf("invalid role: %s", role)
	}
	return access, nil
}

// accessHolder authenticates a relationship method's request with one of
// methods and asks whether the caller holds a on space. It answers failures
// on w.
func accessHolder(
	s *services.Services,
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
	methods ...authn.ValidatorMethod,
) (authn.Caller, bool) {
	caller, err := s.Authenticator.Authenticate(r, methods...)
	if err != nil {
		handlers.Fail(w, r, err)
		return nil, false
	}
	if err := caller.HoldAccess(r.Context(), space, a); err != nil {
		handlers.Fail(w, r, err)
		return nil, false
	}
	return caller, true
}

// holdsAccess reports whether caller holds a on space. A refusal, or a space
// that is gone, is false; err is only what could not be decided.
func holdsAccess(
	ctx context.Context,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) (bool, error) {
	err := caller.HoldAccess(ctx, space, a)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, authn.ErrDenied), errors.Is(err, authn.ErrSpaceNotFound),
		errors.Is(err, authn.ErrCredentialMismatch):
		return false, nil
	default:
		return false, err
	}
}

// authorizeOwnerChange reports whether caller, who holds manage:update on
// space, may make a change that touches ownership, writing an error response
// and returning false if not. Holders of manage:delete may make any change;
// anyone else may neither grant nor remove manage:delete (touchesOwner names
// which) nor change the relation of a subject who holds it.
func authorizeOwnerChange(
	s *services.Services,
	ctx context.Context,
	w http.ResponseWriter,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	touchesOwner string,
) bool {
	isCallerOwner, err := holdsAccess(ctx, caller, space, habitat_syntax.AccessManageDelete)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check owner: %w", err))
		return false
	}
	if isCallerOwner || touchesOwner == "" {
		return true
	}
	httpx.WriteInvalidRequest(ctx, w, touchesOwner, nil)
	return false
}

// ownerChange is the refusal a non-owner gets for granting access to a
// subject that currently is or isn't an owner, or "" when the grant touches
// no ownership.
func ownerChange(access []habitat_syntax.Access, isSubjectCurrentlyOwner bool) string {
	switch {
	case slices.Contains(access, habitat_syntax.AccessManageDelete):
		return "caller must be owner to grant ownership to others"
	case isSubjectCurrentlyOwner:
		return "caller must be owner to change other owners"
	default:
		return ""
	}
}

// listUserRelationViews reads and filters the userRelation records governing
// space.
func listUserRelationViews(
	s *services.Services,
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	params habitat.NetworkHabitatRelationshipListRelationsParams,
) ([]any, error) {
	records, err := s.SpacesStore.ListRecords(
		ctx,
		space,
		space.SpaceAuthority(),
		new(habitat_syntax.UserRelationCollection),
	)
	if err != nil {
		return nil, err
	}
	views := make([]any, 0, len(records))
	for _, rec := range records {
		subjectDID, _ := rec.Value["subject"].(string)
		relation, _ := rec.Value["relation"].(string)
		if params.SubjectDid != "" && subjectDID != params.SubjectDid {
			continue
		}
		if params.Relation != "" && relation != params.Relation {
			continue
		}
		views = append(views, habitat.NetworkHabitatRelationshipListRelationsUserRelationView{
			Uri: habitat_syntax.ConstructSpaceRecordURI(
				space, rec.Owner, rec.Collection, rec.Rkey,
			).AtSpace().String(),
			Subject:  subjectDID,
			Relation: relation,
			Object:   space.AtSpace().String(),
		})
	}
	return views, nil
}

// listSpaceRelationViews reads and filters the spaceRelation records
// governing space.
func listSpaceRelationViews(
	s *services.Services,
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	params habitat.NetworkHabitatRelationshipListRelationsParams,
) ([]any, error) {
	records, err := s.SpacesStore.ListRecords(
		ctx,
		space,
		space.SpaceAuthority(),
		new(habitat_syntax.SpaceRelationCollection),
	)
	if err != nil {
		return nil, err
	}
	views := make([]any, 0, len(records))
	for _, rec := range records {
		subject, _ := rec.Value["subject"].(string)
		subjectRole, _ := rec.Value["subjectRole"].(string)
		relation, _ := rec.Value["relation"].(string)
		// subjectDid only filters userRelation records; a spaceRelation's
		// subject is a space, never a DID.
		if params.SubjectDid != "" {
			continue
		}
		if params.Relation != "" && relation != params.Relation {
			continue
		}
		views = append(views, habitat.NetworkHabitatRelationshipListRelationsSpaceRelationView{
			Uri: habitat_syntax.ConstructSpaceRecordURI(
				space, rec.Owner, rec.Collection, rec.Rkey,
			).AtSpace().String(),
			Subject:     subject,
			SubjectRole: subjectRole,
			Relation:    relation,
			Object:      space.AtSpace().String(),
		})
	}
	return views, nil
}
