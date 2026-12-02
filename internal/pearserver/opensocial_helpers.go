package pearserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	opensocial_api "github.com/habitat-network/habitat/api/opensocial"
	"github.com/habitat-network/habitat/internal/authn"
	"github.com/habitat-network/habitat/internal/httpx"
	"github.com/habitat-network/habitat/internal/opensocial"
	"github.com/habitat-network/habitat/internal/telemetry"
)

// annotateAuthz records on the request's span the org a community endpoint
// acts on, what the caller had to hold, and whether they did, so traces can
// be found by org and denied requests told apart from failed ones.
func annotateAuthz(ctx context.Context, org syntax.DID, required string, authorized bool) {
	trace.SpanFromContext(ctx).SetAttributes(
		telemetry.Org(org),
		attribute.String("habitat.opensocial.required", required),
		attribute.Bool("habitat.opensocial.authorized", authorized),
	)
}

func inviteToView(invite opensocial.Invite) opensocial_api.CommunityOpensocialDefsInviteView {
	return opensocial_api.CommunityOpensocialDefsInviteView{
		Id:        invite.ID,
		Org:       invite.Org.String(),
		Invitee:   invite.Invitee.String(),
		Roles:     invite.Roles,
		CreatedAt: invite.CreatedAt.Format(time.RFC3339),
	}
}

// requireLegacyGroup refuses a legacy community.opensocial write to org once
// org is an org.atgrp group, writing a GroupMigrated error and returning false.
// The legacy migrator only adds the org.atgrp side and leaves the legacy
// records in place, while access to the group's spaces is decided by its
// org.atgrp records: a legacy write would change one side only, so that, for
// example, an ejected member would keep their org.atgrp membership.
func (p *PearServer) requireLegacyGroup(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
) bool {
	if p.groups == nil {
		return true
	}
	group, err := p.groups.IsGroup(ctx, org)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check group: %w", err))
		return false
	}
	if group {
		httpx.WriteError(
			ctx, w, "GroupMigrated",
			"this group uses org.atgrp: change its members, roles, invites and spaces "+
				"with com.atproto.space record writes and org.atgrp methods",
			http.StatusBadRequest,
		)
		return false
	}
	return true
}

// requireAdmin validates that caller holds the community's admin role,
// writing an appropriate error response and returning false if not.
func (p *PearServer) requireAdmin(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	caller syntax.DID,
) bool {
	roles, err := p.opensocialStore.GetUserRoles(ctx, org, caller)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("get user roles: %w", err))
		return false
	}
	authorized := slices.Contains(roles, opensocial.AdminRoleRkey)
	annotateAuthz(ctx, org, "role:"+opensocial.AdminRoleRkey, authorized)
	if !authorized {
		httpx.WriteUnauthorized(ctx, w, "caller is not an admin of this community", nil)
		return false
	}
	return true
}

// isLegacyMember reports whether did is a member of org: it holds a role in
// the legacy opensocial community, or is a member of the org.atgrp group. Only
// the legacy community.opensocial endpoints use it; they go with the legacy
// model.
func (p *PearServer) isLegacyMember(ctx context.Context, org, did syntax.DID) (bool, error) {
	roles, err := p.opensocialStore.GetUserRoles(ctx, org, did)
	if err != nil {
		return false, fmt.Errorf("get user roles: %w", err)
	}
	if len(roles) > 0 {
		return true, nil
	}
	return p.isMember(ctx, org, did)
}

// requireLegacyMember is requireMember for the legacy community.opensocial
// endpoints, accepting a legacy community member too (see isLegacyMember).
func (p *PearServer) requireLegacyMember(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	caller syntax.DID,
) bool {
	member, err := p.isLegacyMember(ctx, org, caller)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return false
	}
	annotateAuthz(ctx, org, "member", member)
	if !member {
		httpx.WriteUnauthorized(ctx, w, "caller is not a member of this community", nil)
		return false
	}
	return true
}

// requireSpaceAuthority validates that credInfo may create a space under org,
// writing an appropriate error response and returning false if not. The org
// acts through OAuth, as an admin-approved app holding a credential for the
// org's own identity; members act through service auth, since Atproto-Proxy
// re-signs a member's session as a service-auth token for that member's DID.
// A member's own OAuth credential is not accepted — org spaces come from the
// org's credential, or from a member's through the proxy.
func (p *PearServer) requireSpaceAuthority(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	credInfo *authn.CredentialInfo,
) bool {
	if credInfo.Method == authn.ValidatorMethodOAuth {
		annotateAuthz(ctx, org, "org_credential", credInfo.Subject == org)
		if credInfo.Subject != org {
			httpx.WriteUnauthorized(
				ctx, w, "only the organization's own OAuth credential may do this", nil,
			)
			return false
		}
		return true
	}
	return p.requireLegacyMember(ctx, w, org, credInfo.Subject)
}

// requireAction validates that caller is authorized to perform action in
// org — i.e. holds a role bound to it in the community's
// community.opensocial.permissions record — writing an appropriate error
// response and returning false if not.
func (p *PearServer) requireAction(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	caller syntax.DID,
	action opensocial.Action,
) bool {
	ok, err := p.opensocialStore.CheckAction(ctx, org, caller, action)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("check action: %w", err))
		return false
	}
	annotateAuthz(ctx, org, "action:"+string(action), ok)
	if !ok {
		httpx.WriteUnauthorized(
			ctx, w,
			fmt.Sprintf("caller is not authorized to perform the %q action", action),
			nil,
		)
		return false
	}
	return true
}
