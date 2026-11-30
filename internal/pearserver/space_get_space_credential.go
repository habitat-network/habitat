package pearserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/identity"

	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/clientmetadata"
	"github.com/habitat-network/habitat/internal/httpsig"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/spacepolicy"
	"github.com/habitat-network/habitat/internal/spaces"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
	"github.com/habitat-network/habitat/internal/utils"
)

func (p *PearServer) GetSpaceCredential(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatSpaceGetSpaceCredentialInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "failed to parse params", err)
		return
	}
	spaceURI, ok := httpx.ParseSpaceURIInput(ctx, w, input.Space, "space uri")
	if !ok {
		return
	}
	token, ok := p.issueCredential(ctx, w, spaceURI, credentialRequest{
		credentialKey:     input.CredentialKid,
		delegationToken:   input.DelegationToken,
		clientAttestation: input.ClientAttestation,
		userNotAuthorized: "UserNotAuthorized",
	})
	if !ok {
		return
	}
	httpx.WriteJSON(ctx, w, habitat.NetworkHabitatSpaceGetSpaceCredentialOutput{Credential: token})
}

// credentialRequest is what getSpaceCredential and authorizeSpaceSync share.
type credentialRequest struct {
	// credentialKey is the did:key the credential is bound to.
	credentialKey     string
	delegationToken   string
	clientAttestation string
	// userNotAuthorized is the error name answered when the delegation token's
	// user may not read the space, which the two endpoints spell differently.
	userNotAuthorized string
}

// issueCredential authorizes req under the space's policy and mints the
// space credential, writing the error response itself and returning false
// when it can't.
func (p *PearServer) issueCredential(
	ctx context.Context,
	w http.ResponseWriter,
	spaceURI habitat_syntax.SpaceURI,
	req credentialRequest,
) (string, bool) {
	// A deleted space answers SpaceDeleted before any authorization, so a
	// syncer that missed the notifySpaceDeleted learns of it when it renews:
	// the deletion revoked every member, so it would otherwise only learn that
	// it is no longer one.
	deleted, err := p.spacesStore.IsSpaceDeleted(ctx, spaceURI)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check space deleted: %w", err))
		return "", false
	} else if deleted {
		httpx.WriteError(ctx, w, "SpaceDeleted", "space was deleted", http.StatusBadRequest)
		return "", false
	}
	// The credential is bound to the credential key: every request presenting
	// it must be signed by that key.
	if !httpsig.IsP256DIDKey(req.credentialKey) {
		httpx.WriteInvalidRequest(
			ctx, w, "credentialKey must be a P-256 did:key",
			fmt.Errorf("bad credentialKey %q", req.credentialKey),
		)
		return "", false
	}
	inbox := spaceURI.SpaceType() == atgrp.InboxSpaceType
	if inbox && req.delegationToken == "" {
		httpx.WriteSpaceNotFound(ctx, w, errors.New("delegation token required"))
		return "", false
	}
	// Without a delegation token the request acts for nobody, which only a
	// public space admits.
	var actor spacepolicy.Actor = spacepolicy.AnonymousActor{}
	if req.delegationToken != "" {
		user, err := p.delegations.Verify(ctx, req.delegationToken, spaceURI)
		if errors.Is(err, authn.ErrInvalidDelegationToken) {
			httpx.WriteError(ctx, w, "InvalidDelegationToken", err.Error(), http.StatusBadRequest)
			return "", false
		} else if err != nil {
			httpx.WriteServerError(ctx, w, err)
			return "", false
		}
		if inbox && user != spaceURI.SpaceAuthority() {
			httpx.WriteError(ctx, w, req.userNotAuthorized, "", http.StatusBadRequest)
			return "", false
		}
		actor = spacepolicy.UserActor{DID: user}
	}
	authorize := func(client *spacepolicy.ClientID) (spacepolicy.Decision, error) {
		return p.enforcer.Authorize(ctx, spacepolicy.Request{
			Space: spaceURI, Actor: actor, Action: spacepolicy.ActionRead, Client: client,
		})
	}
	decision, err := authorize(nil)
	// The attestation is only verified when the policy turned the request down
	// without it, so a space that never asks for an app doesn't depend on
	// resolving the client's metadata.
	if err == nil && !decision.Allowed && req.clientAttestation != "" {
		client, ok := p.attestedClient(ctx, w, spaceURI, req.clientAttestation)
		if !ok {
			return "", false
		}
		decision, err = authorize(client)
	}
	switch {
	case errors.Is(err, spaces.ErrSpaceNotFound):
		httpx.WriteSpaceNotFound(ctx, w, err)
		return "", false
	case errors.Is(err, spacepolicy.ErrSpaceDeleted):
		httpx.WriteError(ctx, w, "SpaceDeleted", "space was deleted", http.StatusBadRequest)
		return "", false
	case err != nil:
		httpx.WriteServerError(ctx, w, fmt.Errorf("authorize credential: %w", err))
		return "", false
	}
	if !decision.Allowed {
		_, identified := actor.Account()
		switch {
		case decision.Reason == spacepolicy.DenyAppNotAuthorized:
			httpx.WriteError(
				ctx, w, "AppNotAuthorized", "the space doesn't allow this app",
				http.StatusBadRequest,
			)
		case identified:
			httpx.WriteError(ctx, w, req.userNotAuthorized, "", http.StatusBadRequest)
		default:
			// Answering SpaceNotFound doesn't reveal whether the space exists.
			httpx.WriteSpaceNotFound(ctx, w, errors.New("delegation token required"))
		}
		return "", false
	}
	privKey, err := p.hive.PrivateKeyForDID(ctx, spaceURI.SpaceAuthority())
	if errors.Is(err, identity.ErrDIDNotFound) {
		// Spaces owned by the pear host itself are signed with the host key,
		// which the host's DID document publishes as #atproto.
		privKey = p.hostKey
	} else if err != nil {
		httpx.WriteSpaceNotFound(ctx, w, fmt.Errorf("failed to get host private key: %w", err))
		return "", false
	}
	token, err := utils.SpaceCredential(
		privKey, spaceURI, utils.WithConfirmationKey(req.credentialKey),
	)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("failed to sign token: %w", err))
		return "", false
	}
	return token, true
}

// attestedClient verifies a client attestation, if the request carries one,
// and returns the attested client_id. A public client has no signing key, so
// it can't attest, and its requests carry none.
func (p *PearServer) attestedClient(
	ctx context.Context,
	w http.ResponseWriter,
	spaceURI habitat_syntax.SpaceURI,
	attestation string,
) (*spacepolicy.ClientID, bool) {
	if attestation == "" {
		return nil, true
	}
	clientID, err := clientmetadata.VerifyAttestation(
		ctx, p.clientMeta, attestation, spaceURI.SpaceAuthority(),
	)
	if errors.Is(err, clientmetadata.ErrInvalidAttestation) {
		httpx.WriteInvalidClientAttestation(ctx, w, err.Error(), err)
		return nil, false
	} else if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("verify attestation: %w", err))
		return nil, false
	}
	client := spacepolicy.ClientID(clientID)
	return &client, true
}
