package oauthserver

import (
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"
)

// BrowserID names one browser's session for as long as it lasts. Unlike the
// cookie's token it does not change when someone signs in.
type BrowserID string

// browserKey is the session key holding the browser's ID.
const browserKey = "browser"

// browserOf returns the session's browser ID, creating it on first use.
func browserOf(r *web.Request) (BrowserID, error) {
	if id, ok := r.Session().Value[BrowserID](browserKey); ok && id != "" {
		return id, nil
	}
	token, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate browser id: %w", err)
	}
	id := BrowserID(token)
	r.Session().Put(browserKey, id)
	return id, nil
}

// signIn records that did proved who they are in this browser and
// regenerates the session ID.
func (o *OAuthServer) signIn(r *web.Request, did syntax.DID) error {
	ctx := r.Context()
	browser, err := browserOf(r)
	if err != nil {
		return err
	}
	if err := o.storage.putAccount(ctx, browser, did, o.now()); err != nil {
		return err
	}
	// Whoever held the session ID before the sign-in, such as someone who
	// planted it, doesn't get the sign-in.
	r.Session().Regenerate()
	o.metrics.sessionSignIn(ctx)
	return nil
}

// accounts returns who is signed in to this browser, newest first.
func (o *OAuthServer) accounts(r *web.Request) ([]browserAccount, error) {
	browser, err := browserOf(r)
	if err != nil {
		return nil, err
	}
	return o.storage.listAccounts(r.Context(), browser, o.now())
}

// isSignedIn reports whether did is one of accounts.
func (o *OAuthServer) isSignedIn(r *web.Request, did syntax.DID) (bool, error) {
	accounts, err := o.accounts(r)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(accounts, func(a browserAccount) bool { return a.DID == did }), nil
}
