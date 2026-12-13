package pearserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"
	"gorm.io/gorm"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
)

// ProvisionEmailMember implements network.habitat.emaildomain.provisionMember:
// it gives an email a group is inviting an identity, and an inbox for the
// group's invite. Writing the invite is left to the group, as for anyone else
// it invites, so the caller must be a session that may write it.
func (p *PearServer) ProvisionEmailMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, err := p.authn.Authenticate(r, authn.ValidatorMethodOAuth)
	if err != nil {
		p.fail(w, r, err)
		return
	}
	session, ok := caller.AsGroupSession()
	if !ok {
		httpx.WriteError(
			ctx, w, "NotAuthorized", "only a group can invite by email", http.StatusForbidden,
		)
		return
	}
	var input habitat.NetworkHabitatEmaildomainProvisionMemberInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	email, ok := parseEmail(ctx, w, input.Email)
	if !ok {
		return
	}
	var invitee *identity.Identity
	err = p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		invitee, err = p.emailResolver.WithTx(tx).Provision(ctx, email, session.Group)
		if err != nil {
			return fmt.Errorf("provision email: %w", err)
		}
		// The same check the invite's own write will get. It needs the
		// invitee's DID, so a refusal rolls the new identity back.
		return p.groups.WithTx(tx).AuthorizeSessionWrites(
			ctx, atgrp.InboxSpace(invitee.DID), session.Group, session.Authorizer, session.Scopes,
			[]spaces.Write{{Action: spaces.WriteCreate, Collection: atgrp.InviteCollection}},
		)
	})
	if !p.writeAtgrpError(w, r, err) {
		return
	}
	// Outside the transaction: an identity left without an inbox by a failure
	// here gets one when the group tries again, or when they sign in.
	_, err = p.lifecycle.Create(
		ctx, invitee.DID, atgrp.InboxSpaceType, "self",
		spaces.Policy{Type: spaces.PolicyMemberSpace, PublicWrite: true},
	)
	if err != nil && !errors.Is(err, spacepolicy.ErrSpaceAlreadyExists) &&
		!errors.Is(err, spaces.ErrSpaceAlreadyExists) {
		httpx.WriteServerError(ctx, w, fmt.Errorf("create inbox: %w", err))
		return
	}
	httpx.WriteJSON(ctx, w, http.StatusOK, habitat.NetworkHabitatEmaildomainProvisionMemberOutput{
		Did: invitee.DID.String(),
	})
}
