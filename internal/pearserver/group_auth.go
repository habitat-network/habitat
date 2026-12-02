package pearserver

import (
	"context"
	"fmt"
	"net/http"

	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/httpx"
)

// isMember reports whether did is a member of the org.atgrp group org.
func (p *PearServer) isMember(ctx context.Context, org, did syntax.DID) (bool, error) {
	if p.groups == nil {
		return false, nil
	}
	member, err := p.groups.IsMember(ctx, org, did)
	if err != nil {
		return false, fmt.Errorf("check group member: %w", err)
	}
	return member, nil
}

// requireMember validates that caller is a member of the group org, writing
// an appropriate error response and returning false if not.
func (p *PearServer) requireMember(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	caller syntax.DID,
) bool {
	member, err := p.isMember(ctx, org, caller)
	if err != nil {
		httpx.WriteServerError(ctx, w, err)
		return false
	}
	annotateAuthz(ctx, org, "member", member)
	if !member {
		httpx.WriteUnauthorized(ctx, w, "caller is not a member of this group", nil)
		return false
	}
	return true
}

// requireConfigure validates that caller may call method, one of Habitat's
// group configuration methods, for the group org: their roles must grant
// method's rpc: permission. It writes an appropriate error response and
// returns false if not.
func (p *PearServer) requireConfigure(
	ctx context.Context,
	w http.ResponseWriter,
	org syntax.DID,
	caller syntax.DID,
	method syntax.NSID,
) bool {
	ok := false
	if p.groups != nil {
		var err error
		ok, err = p.groups.AllowsMethod(ctx, org, caller, method)
		if err != nil {
			httpx.WriteServerError(ctx, w, fmt.Errorf("check group permission: %w", err))
			return false
		}
	}
	annotateAuthz(ctx, org, "rpc:"+method.String(), ok)
	if !ok {
		httpx.WriteUnauthorized(
			ctx, w, fmt.Sprintf("caller's roles do not grant %s", method), nil,
		)
		return false
	}
	return true
}
