package pearserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
)

// CreateEmailDomainOrg implements network.habitat.emaildomain.createOrg. It is
// unauthenticated: mapping a domain grants the caller nothing,
// since only someone completing Google OAuth for an address at the domain
// can ever sign in to the org, and the first such sign-in becomes admin.
func (p *PearServer) CreateEmailDomainOrg(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var input habitat.NetworkHabitatEmaildomainCreateOrgInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		httpx.WriteInvalidRequest(ctx, w, "decode request body", err)
		return
	}
	if !parseHandle(ctx, w, input.Handle) {
		return
	}
	// Handle syntax is DNS-name syntax, which is what an email domain must be.
	domain, err := syntax.ParseHandle(strings.ToLower(input.Domain))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, fmt.Sprintf("invalid domain: %s", input.Domain), err)
		return
	}
	// Checked up front so a taken domain fails before any work; the
	// transaction below still catches a concurrent claim.
	_, _, taken, err := p.emailDomainStore.LookupDomain(ctx, domain.String())
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("lookup domain: %w", err))
		return
	}
	if taken {
		writeDomainTaken(ctx, w)
		return
	}
	org, err := p.createEmailDomainOrg(ctx, input.Handle, domain.String())
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		writeHandleTaken(ctx, w)
	case errors.Is(err, emaildomain.ErrDomainTaken):
		writeDomainTaken(ctx, w)
	case err != nil:
		httpx.WriteServerError(ctx, w, err)
	default:
		httpx.WriteJSON(
			ctx, w, http.StatusOK,
			habitat.NetworkHabitatEmaildomainCreateOrgOutput{Org: org.String()})

	}
}

// createEmailDomainOrg creates an org.atgrp group with no members and maps
// domain to it, in one transaction so a failed mapping leaves no group behind.
// Its first member to sign in becomes its admin (see atgrp.Store.Admit).
func (p *PearServer) createEmailDomainOrg(
	ctx context.Context, handle, domain string,
) (syntax.DID, error) {
	var org syntax.DID
	err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		org, err = p.provisioner.WithTx(tx).CreateGroup(ctx, atgrp.CreateGroupInput{
			Handle: handle,
			About:  atgrp_api.OrgAtgrpAbout{DisplayName: handle},
		})
		if err != nil {
			return err
		}
		return p.emailDomainStore.WithTx(tx).CreateDomainMapping(
			ctx, domain, org, emaildomain.LoginMethodGoogle,
		)
	})
	if err != nil {
		return "", fmt.Errorf("create email domain org: %w", err)
	}
	return org, nil
}

func writeDomainTaken(ctx context.Context, w http.ResponseWriter) {
	httpx.WriteError(
		ctx, w, "DomainTaken", "email domain is already mapped to an org", http.StatusConflict,
	)
}
