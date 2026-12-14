package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"github.com/habitat-network/habitat/internal/emaildomain"
)

// EmailMinter is identity.EmailResolver's minting call: it returns the
// identity provisioned for email, minting one if there is none.
type EmailMinter interface {
	ResolveEmailIdentity(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}

// linkResolver resolves principals through the group's identity links,
// falling back for an email at a domain mapped to the group to the account
// provisioned (or minted) for it, which it then links.
type linkResolver struct {
	links  *LinkStore
	emails *emaildomain.Store
	minter EmailMinter
	now    func() time.Time
}

// NewLinkResolver returns the [Resolver] that reads the group's identity
// links. An account resolves only through its link. An email resolves
// through its link, or, when its domain is mapped to the group, to the
// account the group's email domain provisioned for it, minted by minter if
// there is none; the resolver then writes a [MethodDomain] link, so that the
// next call reads the link. That write never replaces a link written since
// the lookup ([LinkStore.PutIfAbsent]): that link wins. An email provisioned under another org, or as a
// personal email, never resolves without a link: nothing is linked or minted
// across orgs.
func NewLinkResolver(links *LinkStore, emails *emaildomain.Store, minter EmailMinter) Resolver {
	return &linkResolver{links: links, emails: emails, minter: minter, now: time.Now}
}

// Resolve implements [Resolver].
func (r *linkResolver) Resolve(
	ctx context.Context, group syntax.DID, p Principal,
) (syntax.DID, bool, error) {
	p, err := NormalizePrincipal(p)
	if err != nil {
		return "", false, nil //nolint:nilerr // an invalid principal names nobody
	}
	row, ok, err := r.links.Lookup(ctx, group, p)
	if err != nil {
		return "", false, err
	}
	if ok {
		return row.DID, true, nil
	}
	if p.Kind != PrincipalEmail {
		return "", false, nil
	}
	did, ok, err := r.domainAccount(ctx, group, emaildomain.Email(p.Value))
	if err != nil || !ok {
		return "", false, err
	}
	written, err := r.links.PutIfAbsent(ctx, Link{
		Group: group, Principal: p, Subject: did, Method: MethodDomain, At: r.now(),
	})
	if err != nil {
		return "", false, fmt.Errorf("link %s: %w", p, err)
	}
	if !written {
		// A link was written since the lookup, such as a sign-in's: it
		// stands, and names the member.
		row, ok, err := r.links.Lookup(ctx, group, p)
		if err != nil || !ok {
			return "", false, err
		}
		return row.DID, true, nil
	}
	slog.InfoContext(ctx, "bridge: linked email by domain",
		"group", group, "subject", did)
	return did, true, nil
}

// domainAccount returns the account of the group's email domain provisioned
// for email, minting one if there is none. It is false for an email whose
// domain is not mapped to group, and for one provisioned under another org
// or as a personal email.
func (r *linkResolver) domainAccount(
	ctx context.Context, group syntax.DID, email emaildomain.Email,
) (syntax.DID, bool, error) {
	org, _, ok, err := r.emails.LookupDomain(ctx, email.Domain())
	if err != nil {
		return "", false, fmt.Errorf("look up email domain: %w", err)
	}
	if !ok || org != group {
		return "", false, nil
	}
	did, ok, err := r.emails.GetDID(ctx, email)
	if err != nil {
		return "", false, err
	}
	if !ok {
		// The minter returns an identity provisioned meanwhile, whatever its
		// org, so the org is checked below for a minted one too.
		ident, err := r.minter.ResolveEmailIdentity(ctx, email)
		if err != nil {
			return "", false, fmt.Errorf("mint identity for email: %w", err)
		}
		did = ident.DID
	}
	org, ok, err = r.emails.GetOrgDID(ctx, did)
	if err != nil {
		return "", false, err
	}
	if !ok || org != group {
		return "", false, nil
	}
	return did, true, nil
}
