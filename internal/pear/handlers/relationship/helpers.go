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

// accessNames returns access as the relationship methods answer it.
func accessNames(access []habitat_syntax.Access) []string {
	names := make([]string, 0, len(access))
	for _, a := range access {
		names = append(names, string(a))
	}
	return names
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

// mayNameSubject reports whether caller may name subject as the space whose
// readers a relation is about, answering failures on w. An installed app may
// name only a space it may read: relating another to a space it manages, or
// asking whether one is related, would tell it who that space lets in.
func mayNameSubject(
	w http.ResponseWriter,
	r *http.Request,
	caller authn.Caller,
	subject habitat_syntax.SpaceURI,
) bool {
	if !isInstalled(caller) {
		return true
	}
	if err := caller.HoldAccess(r.Context(), subject, habitat_syntax.AccessRead); err != nil {
		handlers.Fail(w, r, err)
		return false
	}
	return true
}

// isInstalled reports whether caller is an app acting on its own, rather than
// through someone's session.
func isInstalled(caller authn.Caller) bool {
	_, isGroup := caller.AsGroupActor()
	_, isSession := caller.AsGroupSession()
	return isGroup && !isSession
}

// holdsAccess reports whether caller holds a on space. A refusal, or a space
// that is gone, is false; err is only what could not be decided.
func holdsAccess(
	ctx context.Context,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	a habitat_syntax.Access,
) (bool, error) {
	return decided(caller.HoldAccess(ctx, space, a))
}

// decided reads err, from [authn.Caller.HoldAccess], as [holdsAccess]
// reports it.
func decided(err error) (bool, error) {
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
	w http.ResponseWriter,
	r *http.Request,
	caller authn.Caller,
	space habitat_syntax.SpaceURI,
	touchesOwner string,
) bool {
	ctx := r.Context()
	held := caller.HoldAccess(ctx, space, habitat_syntax.AccessManageDelete)
	if touchesOwner != "" && errors.Is(held, authn.ErrSessionRefused) {
		// The group owns the space; it is this session that may not act as
		// its owner now.
		handlers.Fail(w, r, held)
		return false
	}
	isCallerOwner, err := decided(held)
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

// listUserRelationViews reads the userRelation records governing space whose
// subject is subjectDID, if given, and whose access contains filter, if
// given. Records that are not valid relations grant nothing and are left out.
func listUserRelationViews(
	s *services.Services,
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	subjectDID string,
	filter habitat_syntax.Access,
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
		grant, ok := relationspace.ParseRelation(rec.Collection, rec.Value)
		if !ok {
			continue
		}
		subject, _ := rec.Value["subject"].(string)
		if subjectDID != "" && subject != subjectDID {
			continue
		}
		if filter != "" && !slices.Contains(grant.Access, filter) {
			continue
		}
		views = append(views, habitat.NetworkHabitatRelationshipListRelationsUserRelationView{
			Uri: habitat_syntax.ConstructSpaceRecordURI(
				space, rec.Owner, rec.Collection, rec.Rkey,
			).AtSpace().String(),
			Subject: subject,
			Access:  accessNames(grant.Access),
			Object:  space.AtSpace().String(),
		})
	}
	return views, nil
}

// listSpaceRelationViews reads the spaceRelation records governing space
// whose access contains filter, if given. Records that are not valid
// relations grant nothing and are left out.
func listSpaceRelationViews(
	s *services.Services,
	ctx context.Context,
	space habitat_syntax.SpaceURI,
	filter habitat_syntax.Access,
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
		grant, ok := relationspace.ParseRelation(rec.Collection, rec.Value)
		if !ok {
			continue
		}
		if filter != "" && !slices.Contains(grant.Access, filter) {
			continue
		}
		subject, _ := rec.Value["subject"].(string)
		subjectAccess, _ := rec.Value["subjectAccess"].(string)
		views = append(views, habitat.NetworkHabitatRelationshipListRelationsSpaceRelationView{
			Uri: habitat_syntax.ConstructSpaceRecordURI(
				space, rec.Owner, rec.Collection, rec.Rkey,
			).AtSpace().String(),
			Subject:       subject,
			SubjectAccess: subjectAccess,
			Access:        accessNames(grant.Access),
			Object:        space.AtSpace().String(),
		})
	}
	return views, nil
}
