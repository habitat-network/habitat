package login

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/habitat-network/habitat/internal/atgrp"
	"github.com/habitat-network/habitat/internal/emaildomain"
)

// GoogleIssuer is the OIDC issuer of Google sign-in, which a link written
// after it names.
const GoogleIssuer = "https://accounts.google.com"

// LinkWriter records an org's attestation that a member proved an email by
// signing in with it; bridge.LinkStore is the one pear uses.
type LinkWriter interface {
	AttestOIDC(
		ctx context.Context, group, member syntax.DID, email emaildomain.Email, issuer string,
	) error
}

// ErrWrongAccount is returned for a sign-in that completed with an account
// other than the one it was started for.
var ErrWrongAccount = errors.New("signed in with a different account")

type Router struct {
	Pds    Provider
	Google Provider
	// Passthrough, if set along with Directory, signs in DIDs whose handle
	// ends in PassthroughHandleSuffix without any authentication. Dev/test only.
	Passthrough Provider
	// Directory resolves a DID to its handle for the Passthrough check.
	Directory identity.Directory
	// EmailStore, if set, routes DIDs provisioned via email-domain sign-in
	// (see identity.EmailResolver) through their domain's login method.
	EmailStore *emaildomain.Store
	// Groups, if set, admits an email-provisioned DID to its org once it
	// completes sign-in (see Exchange). identity.EmailResolver mints such a
	// DID without joining it to the org, so a mistyped or unowned email never
	// becomes a ghost member.
	Groups *atgrp.Store
	// Links, if set, records in its org that an email-provisioned DID proved
	// its email by completing sign-in (see Exchange).
	Links LinkWriter
}

// emailProvider returns the login provider for an email domain's login
// method and the OIDC issuer it signs in through, or a nil provider if it
// isn't configured on this instance.
func (r *Router) emailProvider(method emaildomain.LoginMethod) (Provider, string) {
	switch method {
	case emaildomain.LoginMethodGoogle:
		return r.Google, GoogleIssuer
	}
	return nil, ""
}

// emailSignIn is how a DID provisioned for an email signs in.
type emailSignIn struct {
	provider Provider
	email    emaildomain.Email
	// issuer is the provider's OIDC issuer.
	issuer string
}

// emailLogin returns how did signs in if it was provisioned for an email; ok
// is false for any other DID.
func (r *Router) emailLogin(
	ctx context.Context,
	did syntax.DID,
) (emailSignIn, bool, error) {
	if r.EmailStore == nil {
		return emailSignIn{}, false, nil
	}
	method, ok, err := r.EmailStore.GetLoginMethod(ctx, did)
	if err != nil {
		return emailSignIn{}, false, fmt.Errorf("get email login method: %w", err)
	}
	if !ok {
		return emailSignIn{}, false, nil
	}
	email, ok, err := r.EmailStore.GetEmail(ctx, did)
	if err != nil {
		return emailSignIn{}, false, fmt.Errorf("get provisioned email: %w", err)
	}
	if !ok {
		return emailSignIn{}, false, fmt.Errorf("no email provisioned for %s", did)
	}
	provider, issuer := r.emailProvider(method)
	if provider == nil {
		return emailSignIn{}, false, fmt.Errorf("unsupported login provider for %s", did)
	}
	return emailSignIn{provider: provider, email: email, issuer: issuer}, true, nil
}

// provisionEmailMember admits did to its org now that it has verified its
// provisioned email via sign-in: the org's first member becomes its admin,
// later ones get its default roles (see atgrp.Store.Admit). It then records
// in the org, through Links, that did proved the email. Each step is skipped
// when its store (Groups, Links) isn't set, and both are for a personal
// email, which belongs to no org and joins groups only by accepting their
// invites.
func (r *Router) provisionEmailMember(
	ctx context.Context,
	did syntax.DID,
	signIn emailSignIn,
) error {
	if r.Groups == nil && r.Links == nil {
		return nil
	}
	orgDID, ok, err := r.EmailStore.GetOrgDID(ctx, did)
	if err != nil {
		return fmt.Errorf("get provisioned org: %w", err)
	}
	if !ok {
		return nil
	}
	if r.Groups != nil {
		if err := r.Groups.Admit(ctx, orgDID, did); err != nil {
			return fmt.Errorf("admit group member: %w", err)
		}
	}
	if r.Links != nil {
		// Failing here fails the sign-in rather than leave the org's links
		// behind; the next sign-in writes the link again.
		if err := r.Links.AttestOIDC(ctx, orgDID, did, signIn.email, signIn.issuer); err != nil {
			return fmt.Errorf("link signed-in email: %w", err)
		}
	}
	return nil
}

// passthroughLogin reports whether did should skip authentication: it's a
// did:web:*.test DID, or its handle ends in PassthroughHandleSuffix.
func (r *Router) passthroughLogin(ctx context.Context, did syntax.DID) bool {
	if r.Passthrough == nil {
		return false
	}
	if strings.HasPrefix(string(did), "did:web:") &&
		strings.HasSuffix(string(did), PassthroughHandleSuffix) {
		return true
	}
	if r.Directory == nil {
		return false
	}
	ident, err := r.Directory.LookupDID(ctx, did)
	if err != nil {
		return false
	}
	return strings.HasSuffix(string(ident.Handle), PassthroughHandleSuffix)
}

func (r *Router) Authorize(
	ctx context.Context,
	did syntax.DID,
) (string, string, string, error) {
	if r.passthroughLogin(ctx, did) {
		return r.Passthrough.Authorize(ctx, did.String())
	}
	// email-domain member login
	if signIn, ok, err := r.emailLogin(ctx, did); err != nil {
		return "", "", "", err
	} else if ok {
		return signIn.provider.Authorize(ctx, string(signIn.email))
	}
	// Everything else signs in through its PDS.
	return r.Pds.Authorize(ctx, did.String())
}

func (r *Router) Exchange(
	ctx context.Context,
	did syntax.DID,
	query url.Values,
	providerStateKey string,
) error {
	if r.passthroughLogin(ctx, did) {
		if _, _, err := r.Passthrough.Exchange(ctx, query, providerStateKey); err != nil {
			return fmt.Errorf("failed to exchange code: %w", err)
		}
		return nil
	}
	// email-domain member login
	if signIn, ok, err := r.emailLogin(ctx, did); err != nil {
		return err
	} else if ok {
		loginID, _, err := signIn.provider.Exchange(ctx, query, providerStateKey)
		if err != nil {
			return fmt.Errorf("failed to exchange code: %w", err)
		}
		if !strings.EqualFold(loginID, string(signIn.email)) {
			return fmt.Errorf(
				"login id mismatch: %w: %s != %s", ErrWrongAccount, signIn.email, loginID,
			)
		}
		return r.provisionEmailMember(ctx, did, signIn)
	}
	// Everything else signs in through its PDS.
	loginID, _, err := r.Pds.Exchange(ctx, query, providerStateKey)
	if err != nil {
		return fmt.Errorf("failed to exchange code: %w", err)
	}
	if loginID != did.String() {
		return fmt.Errorf("login id mismatch: %w: %s != %s", ErrWrongAccount, did, loginID)
	}
	return nil
}
