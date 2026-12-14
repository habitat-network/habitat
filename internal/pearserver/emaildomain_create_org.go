package pearserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"

	atgrp_api "github.com/habitat-network/habitat/api/atgrp"
	"github.com/habitat-network/habitat/api/habitat"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
	"github.com/habitat-network/habitat/internal/hive"
	"github.com/habitat-network/habitat/internal/httpx"
)

// emailOrg is an org whose members sign in with Google-verified emails.
type emailOrg struct {
	handle string
	about  atgrp_api.OrgAtgrpAbout
	// creator is the first admin's email, or empty if the first to sign in at
	// domain becomes the admin.
	creator emaildomain.Email
	// domain is the email domain whose users join by signing in, or empty if
	// everyone but the creator is invited.
	domain string
}

// CreateEmailDomainOrg implements network.habitat.emaildomain.createOrg. It is
// unauthenticated: creating an org grants the caller nothing, since only
// someone completing Google OAuth for creatorEmail, or for an address at the
// domain, can ever sign in to it. Given both, the creator must be at the
// domain, or an outsider could be admin of an org its people join.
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
	if input.Domain == "" && input.CreatorEmail == "" {
		httpx.WriteInvalidRequest(ctx, w, "domain or creatorEmail is required", nil)
		return
	}
	in := emailOrg{handle: input.Handle, about: atgrp_api.OrgAtgrpAbout{
		DisplayName: cmp.Or(strings.TrimSpace(input.DisplayName), input.Handle),
		Description: strings.TrimSpace(input.Description),
	}}
	if input.CreatorEmail != "" {
		creator, ok := parseEmail(ctx, w, input.CreatorEmail)
		if !ok {
			return
		}
		in.creator = creator
	}
	if input.Domain != "" {
		domain, ok := p.parseUnclaimedDomain(ctx, w, input.Domain)
		if !ok {
			return
		}
		if in.creator != "" && in.creator.Domain() != domain {
			httpx.WriteInvalidRequest(
				ctx, w, "creatorEmail must be an address at domain", nil,
			)
			return
		}
		in.domain = domain
	}
	org, err := p.createEmailOrg(ctx, in)
	switch {
	case errors.Is(err, hive.ErrNotCreated):
		writeHandleTaken(ctx, w)
	case errors.Is(err, emaildomain.ErrDomainTaken):
		writeDomainTaken(ctx, w)
	case errors.Is(err, identity.ErrInvalidHandle):
		httpx.WriteInvalidRequest(ctx, w, "invalid handle: "+input.Handle, err)
	case errors.Is(err, atgrp.ErrInvalidRecord):
		httpx.WriteInvalidRequest(ctx, w, err.Error(), err)
	case err != nil:
		httpx.WriteServerError(ctx, w, err)
	default:
		httpx.WriteJSON(
			ctx, w, http.StatusOK,
			habitat.NetworkHabitatEmaildomainCreateOrgOutput{Org: org.String()})

	}
}

// parseEmail parses an email someone typed. It answers failures on w.
func parseEmail(
	ctx context.Context, w http.ResponseWriter, raw string,
) (emaildomain.Email, bool) {
	email, err := emaildomain.ParseEmail(strings.TrimSpace(raw))
	if err != nil {
		httpx.WriteError(ctx, w, "InvalidEmail", err.Error(), http.StatusBadRequest)
		return "", false
	}
	return email, true
}

// parseUnclaimedDomain parses an email domain an org may claim: one that isn't
// a public email provider's, nor already another org's. It answers failures on
// w.
func (p *PearServer) parseUnclaimedDomain(
	ctx context.Context, w http.ResponseWriter, raw string,
) (string, bool) {
	// Handle syntax is DNS-name syntax, which is what an email domain must be.
	parsed, err := syntax.ParseHandle(strings.ToLower(raw))
	if err != nil {
		httpx.WriteInvalidRequest(ctx, w, fmt.Sprintf("invalid domain: %s", raw), err)
		return "", false
	}
	domain := parsed.String()
	if emaildomain.IsPublicDomain(domain) {
		httpx.WriteError(
			ctx, w, "PublicDomain", domain+" is a public email provider", http.StatusBadRequest,
		)
		return "", false
	}
	// Checked up front so a taken domain fails before any work; creating the
	// org still catches a concurrent claim.
	_, _, taken, err := p.emailDomainStore.LookupDomain(ctx, domain)
	if err != nil {
		httpx.WriteServerError(ctx, w, fmt.Errorf("lookup domain: %w", err))
		return "", false
	}
	if taken {
		writeDomainTaken(ctx, w)
		return "", false
	}
	return domain, true
}

// createEmailOrg creates an org.atgrp group, maps its domain to it and makes
// its creator the admin, whichever of those it has, in one transaction so a
// failure leaves no group or identity behind. Without a creator, the first
// member to sign in becomes its admin (see atgrp.Store.Admit).
func (p *PearServer) createEmailOrg(ctx context.Context, in emailOrg) (syntax.DID, error) {
	var org syntax.DID
	err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		org, err = p.provisioner.WithTx(tx).CreateGroup(ctx, atgrp.CreateGroupInput{
			Handle: in.handle, About: in.about,
		})
		if err != nil {
			return err
		}
		// Before the creator, whose identity is recorded under a domain
		// that is already mapped.
		if in.domain != "" {
			if err := p.emailDomainStore.WithTx(tx).CreateDomainMapping(
				ctx, in.domain, org, emaildomain.LoginMethodGoogle,
			); err != nil {
				return err
			}
		}
		if in.creator == "" {
			return nil
		}
		creator, err := p.emailResolver.WithTx(tx).Provision(ctx, in.creator, org)
		if err != nil {
			return err
		}
		return p.groups.WithTx(tx).Admit(ctx, org, creator.DID)
	})
	if err != nil {
		return "", fmt.Errorf("create email org: %w", err)
	}
	return org, nil
}

func writeDomainTaken(ctx context.Context, w http.ResponseWriter) {
	httpx.WriteError(
		ctx, w, "DomainTaken", "email domain is already mapped to an org", http.StatusConflict,
	)
}
