package space

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/groupactor"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/pear/handlers"
	"github.com/habitat-network/habitat/internal/pear/services"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// ListSpaces implements com.atproto.space.listSpaces: the spaces the caller's
// account has records in. An installed app is answered with its group's that
// it may read.
func ListSpaces(s *services.Services, w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := s.Authenticator.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	did, isAccount := caller.Subject()
	if isAccount {
		err = notInstalled(ctx, s, caller)
	} else {
		var grant authn.ReadGrant
		grant, err = caller.Reads(ctx)
		did = grant.Reader
	}
	if err != nil {
		handlers.Fail(w, r, err)
		return
	}
	var params comatproto.ComAtprotoSpaceListSpacesParams
	if err := decoder.Decode(&params, r.URL.Query()); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode query params", err)
		return
	}
	owner, spaceType := params.SpaceDid, params.SpaceType
	var filterOwner *syntax.DID
	if owner != "" {
		ownerDid, ok := httpx.ParseDIDInput(ctx, w, owner, "spaceDid")
		if !ok {
			return
		}
		filterOwner = &ownerDid
	}
	var filterType *syntax.NSID
	if spaceType != "" {
		t, ok := httpx.ParseNSIDInput(ctx, w, spaceType, "type filter")
		if !ok {
			return
		}
		filterType = &t
	}
	spaces, err := s.SpacesStore.ListSpaces(
		ctx,
		did,
		filterOwner,
		filterType,
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("list spaces: %w", err))
		return
	}
	if !isAccount {
		spaces, err = readableSpaces(ctx, caller, spaces)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check spaces listed: %w", err))
			return
		}
	}
	views := make([]comatproto.ComAtprotoSpaceListSpacesSpaceView, len(spaces))
	for i, uri := range spaces {
		views[i] = comatproto.ComAtprotoSpaceListSpacesSpaceView{Space: uri.AtSpace().String()}
	}
	httpx.WriteJSON(
		ctx,
		w,
		http.StatusOK,
		comatproto.ComAtprotoSpaceListSpacesOutput{Spaces: views},
	)
}

// readableSpaces returns those of uris that caller may read.
func readableSpaces(
	ctx context.Context, caller authn.Caller, uris []habitat_syntax.SpaceURI,
) ([]habitat_syntax.SpaceURI, error) {
	var readable []habitat_syntax.SpaceURI
	for _, uri := range uris {
		err := caller.ReadSpace(ctx, uri)
		switch {
		case err == nil:
			readable = append(readable, uri)
		case errors.Is(err, authn.ErrDenied), errors.Is(err, authn.ErrSpaceNotFound):
		default:
			return nil, err
		}
	}
	return readable, nil
}

// notInstalled refuses a group's session through an app that is or was
// installed on the group, which must act as its installation. It is for the
// methods that only need to know which account is calling: every question a
// [authn.Caller] answers refuses such a session itself.
func notInstalled(ctx context.Context, s *services.Services, caller authn.Caller) error {
	session, ok := caller.AsGroupSession()
	if !ok {
		return nil
	}
	_, err := s.Groups.InstalledApp(ctx, session.Group, groupactor.ClientID(session.ClientID))
	switch {
	case errors.Is(err, atgrp.ErrNotInstalled):
		return nil
	case err != nil:
		return fmt.Errorf("check installed app: %w", err)
	}
	return fmt.Errorf("%w: the app is installed on the group", authn.ErrSessionRefused)
}
