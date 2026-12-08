package pearserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// parseSpaceRole validates a role string against the roles known to the
// lexicon (owner|manager|writer|reader) and converts it to
// habitat_syntax.SpaceRole.
func parseSpaceRole(role string) (habitat_syntax.SpaceRole, error) {
	switch habitat_syntax.SpaceRole(role) {
	case habitat_syntax.SpaceRoleOwner,
		habitat_syntax.SpaceRoleManager,
		habitat_syntax.SpaceRoleWriter,
		habitat_syntax.SpaceRoleReader:
		return habitat_syntax.SpaceRole(role), nil
	default:
		return "", fmt.Errorf("invalid role: %s", role)
	}
}

// roleHolder authenticates a relationship method's request with one of
// methods and asks whether the caller holds role on space. It answers
// failures on w.
func (p *PearServer) roleHolder(
	w http.ResponseWriter,
	r *http.Request,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
	methods ...authn.ValidatorMethod,
) (authn.Caller, bool) {
	caller, err := p.authn.Authenticate(r, methods...)
	if err != nil {
		p.fail(w, r, err)
		return nil, false
	}
	if err := caller.HoldRole(r.Context(), space, role); err != nil {
		p.fail(w, r, err)
		return nil, false
	}
	return caller, true
}

// accountMethods are how an account calls the relationship methods: its own
// OAuth session, or service auth its PDS proxied.
var accountMethods = []authn.ValidatorMethod{
	authn.ValidatorMethodOAuth, authn.ValidatorMethodServiceAuth,
}

// holdsRole reports whether caller holds role on space. A refusal, or a
// space that is gone, is false; err is only what could not be decided.
func holdsRole(
	ctx context.Context,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	role habitat_syntax.SpaceRole,
) (bool, error) {
	err := caller.HoldRole(ctx, space, role)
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

// authorizeOwnerChange reports whether caller, a manager of space, may make
// a change that touches ownership, writing an error response and returning
// false if not. Owners may make any change; anyone else may neither grant or
// remove ownership (touchesOwner names which) nor change an owner's role.
func (p *PearServer) authorizeOwnerChange(
	ctx context.Context,
	w http.ResponseWriter,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	touchesOwner string,
) bool {
	isCallerOwner, err := holdsRole(ctx, caller, space, habitat_syntax.SpaceRoleOwner)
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

// ownerChange is the refusal a non-owner gets for granting role to a subject
// that currently is or isn't an owner, or "" when the grant touches no
// ownership.
func ownerChange(role habitat_syntax.SpaceRole, isSubjectCurrentlyOwner bool) string {
	switch {
	case role == habitat_syntax.SpaceRoleOwner:
		return "caller must be owner to grant ownership to others"
	case isSubjectCurrentlyOwner:
		return "caller must be owner to change other owners"
	default:
		return ""
	}
}

// listUserRelationViews reads and filters the userRelation records governing
// space.
func (p *PearServer) listUserRelationViews(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	params habitat.NetworkHabitatRelationshipListRelationsParams,
) ([]any, error) {
	records, err := p.spacesStore.ListRecords(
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
func (p *PearServer) listSpaceRelationViews(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	params habitat.NetworkHabitatRelationshipListRelationsParams,
) ([]any, error) {
	records, err := p.spacesStore.ListRecords(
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
