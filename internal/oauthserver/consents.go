package oauthserver

import (
	"context"
	"fmt"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"go.laravel.com/web"

	"github.com/habitat-network/habitat/internal/connections"
	"github.com/habitat-network/habitat/internal/signin"
)

// consents looks up the authorization requests that credentials are connected
// for.
type consents struct {
	o *OAuthServer
}

var _ connections.Consents = consents{}

// Consent is consentRequest for a connection.
func (c consents) Consent(
	r *web.Request, key string,
) (connections.Consent, *web.Response) {
	requester, stop := c.o.pageRequest(r, key)
	if stop != nil {
		return c.expired(r, key), stop
	}
	proof, stop := c.o.consentProof(r, key, requester)
	if stop != nil {
		return connections.Consent{}, stop
	}
	return connections.Consent{
		Return:    pagePath(consentPath, key),
		Org:       proof.Subject,
		Member:    proof.Authorizer,
		Requested: requester.GetRequestedScopes(),
	}, nil
}

// expired is what remains of a request that is gone: the member who signed in
// for it and their org, if they still are signed in and a member, else
// nothing.
func (c consents) expired(r *web.Request, key string) connections.Consent {
	ctx := r.Context()
	proof, ok := c.o.flows.proof(ctx, key, signin.Browser(r))
	if !ok || !c.o.signin.IsSignedIn(r, proof.person()) ||
		c.o.requireGroupAuthorizer(ctx, proof.Subject, proof.Authorizer) != nil {
		return connections.Consent{}
	}
	return connections.Consent{Org: proof.Subject, Member: proof.Authorizer}
}

// Grantable is grantableScopes for consent.
func (c consents) Grantable(
	ctx context.Context, consent connections.Consent,
) (connections.Grantable, *web.Response) {
	return c.o.grantableScopes(ctx, consent.Org, consent.Member, consent.Requested)
}

// apps looks up the apps that signed in to an org.
type apps struct {
	o *OAuthServer
}

var _ connections.Apps = apps{}

// RedirectURIs returns the redirect URIs of clientID's client, or none if org
// has no app-access record for it.
func (a apps) RedirectURIs(
	ctx context.Context, org syntax.DID, clientID string,
) ([]string, error) {
	// This comes before resolving the client, which may fetch whatever URL the
	// link named.
	used, err := a.o.groups.HasAppAccess(ctx, org, clientID)
	if err != nil {
		return nil, fmt.Errorf("check app access: %w", err)
	}
	if !used {
		return nil, nil
	}
	client, err := a.o.storage.GetClient(ctx, clientID)
	if err != nil {
		return nil, fmt.Errorf("get client: %w", err)
	}
	return client.GetRedirectURIs(), nil
}
