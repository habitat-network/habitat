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

// ErrWrongAccount is returned for a sign-in that completed with an account
// other than the one it was started for.
var ErrWrongAccount = errors.New("signed in with a different account")

// Account is who a sign-in is for.
type Account struct {
	// DID is empty for an email that gets its identity by signing in.
	DID syntax.DID
	// Email is set if the person was named by their email. One pear looked up
	// from a DID doesn't belong here: it may be told to whoever is signing in.
	Email emaildomain.Email
}

// EmailProvisioner gives an email an identity once its owner has signed in
// (see identity.EmailResolver).
type EmailProvisioner interface {
	ProvisionSignedIn(ctx context.Context, email emaildomain.Email) (*identity.Identity, error)
}

// Router signs an Account in through whichever provider it uses.
type Router struct {
	Pds    Provider
	Google Provider
	// Passthrough, if set along with Directory, signs in DIDs whose handle
	// ends in PassthroughHandleSuffix without any authentication. Dev/test only.
	Passthrough Provider
	// Directory resolves a DID to its handle for the Passthrough check.
	Directory identity.Directory
	// EmailStore, if set, routes DIDs provisioned for an email (see
	// identity.EmailResolver) through that email's login method.
	EmailStore *emaildomain.Store
	// Emails, if set along with EmailStore, gives an email at a mapped domain
	// an identity when it first signs in.
	Emails EmailProvisioner
	// Groups, if set, admits an email-provisioned DID to its org once it
	// completes sign-in (see Exchange).
	Groups *atgrp.Store
}

// emailProvider returns the login provider for an email domain's login
// method, or nil if it isn't configured on this instance.
func (r *Router) emailProvider(method emaildomain.LoginMethod) Provider {
	switch method {
	case emaildomain.LoginMethodGoogle:
		return r.Google
	}
	return nil
}

// emailLogin returns the login provider and provisioned email for did if it
// was provisioned for an email; ok is false for any other DID.
func (r *Router) emailLogin(
	ctx context.Context,
	did syntax.DID,
) (Provider, emaildomain.Email, bool, error) {
	if r.EmailStore == nil {
		return nil, "", false, nil
	}
	method, ok, err := r.EmailStore.GetLoginMethod(ctx, did)
	if err != nil {
		return nil, "", false, fmt.Errorf("get email login method: %w", err)
	}
	if !ok {
		return nil, "", false, nil
	}
	email, ok, err := r.EmailStore.GetEmail(ctx, did)
	if err != nil {
		return nil, "", false, fmt.Errorf("get provisioned email: %w", err)
	}
	if !ok {
		return nil, "", false, fmt.Errorf("no email provisioned for %s", did)
	}
	provider := r.emailProvider(method)
	if provider == nil {
		return nil, "", false, fmt.Errorf("unsupported login provider for %s", did)
	}
	return provider, email, true, nil
}

// provisionEmailMember admits did to the org its email's domain is mapped to,
// now that it has verified that email via sign-in: the org's first member
// becomes its admin, later ones get its default roles (see atgrp.Store.Admit).
// It's a no-op if Groups isn't set, or for an email without such an org, which
// joins groups only by accepting their invites.
func (r *Router) provisionEmailMember(ctx context.Context, did syntax.DID) error {
	if r.Groups == nil {
		return nil
	}
	orgDID, ok, err := r.EmailStore.GetOrgDID(ctx, did)
	if err != nil {
		return fmt.Errorf("get provisioned org: %w", err)
	}
	if !ok {
		return nil
	}
	if err := r.Groups.Admit(ctx, orgDID, did); err != nil {
		return fmt.Errorf("admit group member: %w", err)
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

// Authorize starts signing account in. Its email goes to the provider only as
// account names it: the redirect is readable by whoever started the sign-in,
// who may know just a handle.
func (r *Router) Authorize(
	ctx context.Context,
	account Account,
) (string, string, string, error) {
	if account.DID == "" {
		provider, err := r.newEmailProvider(ctx, account.Email)
		if err != nil {
			return "", "", "", err
		}
		return provider.Authorize(ctx, string(account.Email))
	}
	if r.passthroughLogin(ctx, account.DID) {
		return r.Passthrough.Authorize(ctx, account.DID.String())
	}
	// email login
	if provider, _, ok, err := r.emailLogin(ctx, account.DID); err != nil {
		return "", "", "", err
	} else if ok {
		return provider.Authorize(ctx, string(account.Email))
	}
	// Everything else signs in through its PDS.
	return r.Pds.Authorize(ctx, account.DID.String())
}

// Exchange completes the sign-in Authorize started for account and returns who
// signed in: account's DID, or the one its email was given just now. It
// returns ErrWrongAccount if the provider signed in anyone else.
func (r *Router) Exchange(
	ctx context.Context,
	account Account,
	query url.Values,
	providerStateKey string,
) (syntax.DID, error) {
	if account.DID == "" {
		return r.exchangeNewEmail(ctx, account, query, providerStateKey)
	}
	if r.passthroughLogin(ctx, account.DID) {
		if _, _, err := r.Passthrough.Exchange(ctx, query, providerStateKey); err != nil {
			return "", fmt.Errorf("failed to exchange code: %w", err)
		}
		return account.DID, nil
	}
	// email login
	if provider, email, ok, err := r.emailLogin(ctx, account.DID); err != nil {
		return "", err
	} else if ok {
		if err := exchangeEmail(
			ctx, provider, email, account, query, providerStateKey,
		); err != nil {
			return "", err
		}
		if err := r.provisionEmailMember(ctx, account.DID); err != nil {
			return "", err
		}
		return account.DID, nil
	}
	// Everything else signs in through its PDS.
	loginID, _, err := r.Pds.Exchange(ctx, query, providerStateKey)
	if err != nil {
		return "", fmt.Errorf("failed to exchange code: %w", err)
	}
	if loginID != account.DID.String() {
		return "", fmt.Errorf(
			"login id mismatch: %w: sign in with %s", ErrWrongAccount, account.DID,
		)
	}
	return account.DID, nil
}

// exchangeNewEmail completes the first sign-in of an email at a mapped domain,
// which is what gives it an identity.
func (r *Router) exchangeNewEmail(
	ctx context.Context,
	account Account,
	query url.Values,
	providerStateKey string,
) (syntax.DID, error) {
	provider, err := r.newEmailProvider(ctx, account.Email)
	if err != nil {
		return "", err
	}
	if err := exchangeEmail(
		ctx, provider, account.Email, account, query, providerStateKey,
	); err != nil {
		return "", err
	}
	ident, err := r.Emails.ProvisionSignedIn(ctx, account.Email)
	if err != nil {
		return "", fmt.Errorf("provision signed-in email: %w", err)
	}
	if err := r.provisionEmailMember(ctx, ident.DID); err != nil {
		return "", err
	}
	return ident.DID, nil
}

// newEmailProvider returns the login provider for an email without an identity.
// It returns identity.ErrDIDNotFound if its domain isn't mapped to an org,
// since signing in wouldn't get it one.
func (r *Router) newEmailProvider(
	ctx context.Context,
	email emaildomain.Email,
) (Provider, error) {
	if r.EmailStore == nil || r.Emails == nil {
		return nil, identity.ErrDIDNotFound
	}
	_, method, ok, err := r.EmailStore.LookupDomain(ctx, email.Domain())
	if err != nil {
		return nil, fmt.Errorf("get email login method: %w", err)
	}
	if !ok {
		return nil, identity.ErrDIDNotFound
	}
	provider := r.emailProvider(method)
	if provider == nil {
		return nil, fmt.Errorf("unsupported login provider for %s", email.Domain())
	}
	return provider, nil
}

// exchangeEmail completes a sign-in that has to be email's. The error for any
// other names the right one only if account does, like Authorize.
func exchangeEmail(
	ctx context.Context,
	provider Provider,
	email emaildomain.Email,
	account Account,
	query url.Values,
	providerStateKey string,
) error {
	loginID, _, err := provider.Exchange(ctx, query, providerStateKey)
	if err != nil {
		return fmt.Errorf("failed to exchange code: %w", err)
	}
	if strings.EqualFold(loginID, string(email)) {
		return nil
	}
	if account.Email == "" {
		return fmt.Errorf("login id mismatch: %w", ErrWrongAccount)
	}
	return fmt.Errorf("login id mismatch: %w: sign in with %s", ErrWrongAccount, account.Email)
}
