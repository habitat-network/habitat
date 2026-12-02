// Package credential mints, caches, and renews space credentials for sap's
// repo-host reads, through com.atproto.space.authorizeSpaceSync. Each mint can
// also register sap's notification endpoint, so a space sap reads keeps
// notifying it for as long as the credential is valid. A credential authorizes reads at a space's own host — the
// habitat instance its owner's repo lives on, resolved fresh per space —
// rather than an individual member's access token or home instance, so a
// syncer talks to the space's host as the space itself (authorized by the
// space's membership).
package credential

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/atcrypto"
	"github.com/bluesky-social/indigo/atproto/auth/oauth"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"

	"github.com/habitat-network/habitat/api/comatproto"
	"github.com/habitat-network/habitat/internal/httpsig"
	habitat_syntax "github.com/habitat-network/habitat/internal/syntax"
)

// renewalLead is how far before a credential's expiry it is renewed. Hosts
// mint credentials with a 10 minute default lifetime, so this keeps a cached
// credential from being used in its last couple of minutes.
const renewalLead = 2 * time.Minute

// defaultCredentialTTL is assumed for a credential whose exp claim can't be
// read: the spec's default lifetime.
const defaultCredentialTTL = 10 * time.Minute

// Delegator mints a short-lived delegation token authorizing a read of
// space, using some session that can access it. getDelegationToken is served
// by that session's own host, authenticated with the session's own access
// token (OAuth, or an equivalent JWT-bearer token) — never with the space
// credential this token is later exchanged for.
type Delegator interface {
	DelegationToken(ctx context.Context, space habitat_syntax.SpaceURI) (string, error)
}

// Directory resolves a space's own host: the habitat instance its owner's
// repo lives on, which is the only host that can mint or verify a credential
// for that space. Satisfied by identity.Directory.
type Directory interface {
	LookupDID(ctx context.Context, did syntax.DID) (*identity.Identity, error)
}

// spaceCred is a cached credential for one space, paired with the host it
// was minted for and is only valid against.
type spaceCred struct {
	token  string
	host   string
	expire time.Time
}

// signingTransport signs every outgoing request per RFC 9421 with key, over
// its credential and the Atproto-Space-Audience header, which it sets to the
// DID the request addresses: the repo owner for repo methods, which name it in
// the repo parameter, and otherwise the space authority.
type signingTransport struct {
	base      http.RoundTripper
	key       atcrypto.PrivateKey
	authority syntax.DID
}

func (t signingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// RoundTrippers must not modify the caller's request.
	req = req.Clone(req.Context())
	audience := t.authority.String()
	if repo := req.URL.Query().Get("repo"); repo != "" {
		audience = repo
	}
	req.Header.Set(httpsig.AudienceHeader, audience)
	if err := httpsig.Sign(req, t.key, "authorization", "atproto-space-audience"); err != nil {
		return nil, fmt.Errorf("sign request: %w", err)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// Manager mints and caches space credentials, one per space, each scoped to
// that space's own host. Credentials are minted lazily on first use, shared
// across callers via singleflight, and renewed just before they expire.
// Every credential is bound to a P-256 key the manager generates on first use
// (cnf.kid), and each request presenting one is signed per RFC 9421.
type Manager struct {
	dir      Directory           // resolves a space's own host
	httpc    *http.Client        // for the credential exchange and repo-host reads
	deleg    Delegator           // mints delegation tokens
	attester *oauth.ClientConfig // signs client attestations; must be a confidential client
	keyOnce  sync.Once
	key      atcrypto.PrivateKey // P-256 key credentials are bound to (cnf.kid)
	keyErr   error
	sf       singleflight.Group

	mu    sync.Mutex
	creds map[habitat_syntax.SpaceURI]spaceCred

	// onSpaceDeleted, when set, is told of a space whose host answered
	// SpaceDeleted; see OnSpaceDeleted.
	onSpaceDeleted func(ctx context.Context, space habitat_syntax.SpaceURI)

	// notifyEndpoint and notifyTokens, when set, register sap for each
	// space's notifications with every credential minted; see
	// RegisterNotifications.
	notifyEndpoint string
	notifyTokens   *NotifyTokens
}

// ErrSpaceDeleted is returned for a space whose host answered SpaceDeleted
// when asked for a credential: the space was deleted, and sap may have missed
// the notification that said so.
var ErrSpaceDeleted = errors.New("space deleted")

// OnSpaceDeleted sets f to be called whenever a credential request finds a
// space deleted, so the caller can drop its copy as it would on a deletion
// notice. f runs on the minting goroutine and must not block on
// credentials for the same space. Set it before the manager is used.
func (m *Manager) OnSpaceDeleted(f func(ctx context.Context, space habitat_syntax.SpaceURI)) {
	m.onSpaceDeleted = f
}

// RegisterNotifications has every credential the manager mints also register
// endpoint, sap's public base URL, for the space's notifySpaceUpdate, with a
// token from tokens. A registration lasts as long as its credential, and the
// host prompts a lapsed one with registrationExpired, which sap answers with
// [Manager.Reauthorize]. Set it before the manager is used.
func (m *Manager) RegisterNotifications(endpoint string, tokens *NotifyTokens) {
	m.notifyEndpoint = endpoint
	m.notifyTokens = tokens
}

// NewManager builds a manager. httpc must not attach any auth of its own —
// the manager sends the delegation token in authorizeSpaceSync's body and
// sets each later request's Authorization header to the minted credential.
// attester signs authorizeSpaceSync's client attestation with the same confidential-client
// key it already publishes at its own client-metadata.json; it must be
// confidential (a configured client secret) — sap always runs as one.
func NewManager(
	dir Directory,
	httpc *http.Client,
	deleg Delegator,
	attester *oauth.ClientConfig,
) *Manager {
	return &Manager{
		dir:      dir,
		httpc:    httpc,
		deleg:    deleg,
		attester: attester,
		creds:    make(map[habitat_syntax.SpaceURI]spaceCred),
	}
}

// signingKey returns the manager's credential binding key, generating it on
// first use.
func (m *Manager) signingKey() (atcrypto.PrivateKey, error) {
	m.keyOnce.Do(func() {
		m.key, m.keyErr = atcrypto.GeneratePrivateKeyP256()
	})
	if m.keyErr != nil {
		return nil, fmt.Errorf("generate credential binding key: %w", m.keyErr)
	}
	return m.key, nil
}

// credential returns a valid space credential for space, minting or renewing
// it as needed. Concurrent mints for the same space are deduped.
func (m *Manager) credential(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (spaceCred, error) {
	m.mu.Lock()
	c, ok := m.creds[space]
	m.mu.Unlock()
	if ok && time.Until(c.expire) > renewalLead {
		return c, nil
	}
	v, err, _ := m.sf.Do(space.String(), func() (any, error) {
		return m.mint(ctx, space)
	})
	if err != nil {
		return spaceCred{}, err
	}
	return v.(spaceCred), nil
}

// mint resolves the space's own host, exchanges a fresh delegation token for
// a space credential bound to the manager's key there, and caches the pair.
// The host mints short-lived credentials (10 minutes by default); renewing
// just before the credential's exp (see renewalLead) keeps them from going
// stale.
func (m *Manager) mint(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (spaceCred, error) {
	host, err := m.hostForSpace(ctx, space)
	if err != nil {
		return spaceCred{}, fmt.Errorf("resolve space host: %w", err)
	}
	var notify *comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify
	if m.notifyTokens != nil {
		notify = &comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify{
			Endpoint: m.notifyEndpoint,
			Token:    m.notifyTokens.Token(space),
		}
	}
	out, err := m.authorize(ctx, host, space, notify)
	var apiErr *atclient.APIError
	if notify != nil && errors.As(err, &apiErr) && apiErr.Name == "RegistrationNotConfirmed" {
		// The host couldn't reach sap's endpoint to confirm the registration.
		// Reading the space doesn't depend on it, so take the credential
		// without notifications; the recrawl still converges the space.
		slog.WarnContext(ctx, "notification registration not confirmed",
			"space", space, "endpoint", m.notifyEndpoint, "err", err)
		out, err = m.authorize(ctx, host, space, nil)
	}
	if err != nil {
		// Only the space's own host answers for the space, so its SpaceDeleted
		// is authoritative. Any other failure says nothing about the space.
		if errors.As(err, &apiErr) && apiErr.Name == "SpaceDeleted" {
			if m.onSpaceDeleted != nil {
				m.onSpaceDeleted(ctx, space)
			}
			return spaceCred{}, fmt.Errorf("authorize space sync: %w: %w", ErrSpaceDeleted, err)
		}
		return spaceCred{}, fmt.Errorf("authorize space sync: %w", err)
	}
	c := spaceCred{token: out.Credential, host: host, expire: credentialExpiry(out.Credential)}
	m.mu.Lock()
	m.creds[space] = c
	m.mu.Unlock()
	return c, nil
}

// authorize calls authorizeSpaceSync at host for a credential bound to the
// manager's key, registering notify when it is set. Each call presents a fresh
// delegation token and client attestation, since a host accepts each only once.
func (m *Manager) authorize(
	ctx context.Context,
	host string,
	space habitat_syntax.SpaceURI,
	notify *comatproto.ComAtprotoSpaceAuthorizeSpaceSyncNotify,
) (comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput, error) {
	var out comatproto.ComAtprotoSpaceAuthorizeSpaceSyncOutput
	delegation, err := m.deleg.DelegationToken(ctx, space)
	if err != nil {
		return out, fmt.Errorf("get delegation token: %w", err)
	}
	attestation, err := m.attester.NewClientAssertion(
		space.SpaceAuthority().String() + "#atproto_pds",
	)
	if err != nil {
		return out, fmt.Errorf("sign client attestation: %w", err)
	}
	key, err := m.signingKey()
	if err != nil {
		return out, err
	}
	pub, err := key.PublicKey()
	if err != nil {
		return out, fmt.Errorf("get credential binding key: %w", err)
	}
	// The request carries no auth of its own: the delegation token and the
	// key to bind the credential to (credentialKey) travel in the body.
	client := &atclient.APIClient{Client: m.httpc, Host: host}
	err = client.Post(ctx, "com.atproto.space.authorizeSpaceSync",
		comatproto.ComAtprotoSpaceAuthorizeSpaceSyncInput{
			Space:             space.String(),
			CredentialKey:     pub.DIDKey(),
			DelegationToken:   delegation,
			ClientAttestation: attestation,
			Notify:            notify,
		}, &out)
	return out, err
}

// credentialExpiry reads a credential's exp claim without verifying it (the
// space host verifies on use), falling back to the default lifetime for a
// token that doesn't carry one.
func credentialExpiry(token string) time.Time {
	claims := jwt.RegisteredClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, &claims); err == nil &&
		claims.ExpiresAt != nil {
		return claims.ExpiresAt.Time
	}
	return time.Now().Add(defaultCredentialTTL)
}

// refreshTransport retries a space host request once with a freshly minted
// credential when the host rejects the one it carried with a 401: an expired
// or revoked credential (see com.atproto.space.notifyCredentialsRevoked) is
// handled by re-fetching rather than surfacing the failure.
type refreshTransport struct {
	m     *Manager
	space habitat_syntax.SpaceURI
	next  http.RoundTripper
}

func (t *refreshTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	// A request body that can't be replayed can't be retried.
	if req.Body != nil && req.GetBody == nil {
		return resp, nil
	}
	stale := strings.TrimPrefix(req.Header.Get("Authorization"), httpsig.CredentialScheme+" ")
	t.m.invalidate(t.space, stale)
	c, err := t.m.credential(req.Context(), t.space)
	if err != nil || c.token == stale {
		return resp, nil
	}
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return resp, nil
		}
	}
	// next re-signs the retry: the signature covers the new credential.
	retry.Header.Set("Authorization", httpsig.CredentialScheme+" "+c.token)
	_ = resp.Body.Close()
	return t.next.RoundTrip(retry)
}

// invalidate evicts space's cached credential if it is still token.
func (m *Manager) invalidate(space habitat_syntax.SpaceURI, token string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.creds[space].token == token {
		delete(m.creds, space)
	}
}

// hostForSpace resolves the habitat host that serves space: a space's
// records live in its owner's repo, so that owner's own habitat instance is
// the only host that can mint (and later verify) a credential for it.
func (m *Manager) hostForSpace(ctx context.Context, space habitat_syntax.SpaceURI) (string, error) {
	owner := space.SpaceAuthority()
	ident, err := m.dir.LookupDID(ctx, owner)
	if err != nil {
		return "", fmt.Errorf("lookup space owner %s: %w", owner, err)
	}
	// A space authority resolves like any other account: its PDS is the
	// space host.
	host := ident.PDSEndpoint()
	if host == "" {
		return "", fmt.Errorf("space owner %s has no atproto_pds service", owner)
	}
	return host, nil
}

// Reauthorize mints a fresh credential for space, registering sap's
// notification endpoint again, as a registrationExpired notice asks. It
// returns ErrSpaceDeleted, after calling OnSpaceDeleted's function, when the
// host reports the space deleted, which is how a deletion notice is confirmed.
func (m *Manager) Reauthorize(ctx context.Context, space habitat_syntax.SpaceURI) error {
	m.DropSpace(space)
	_, err := m.credential(ctx, space)
	return err
}

// DropSpace evicts the cached credential for a deleted space.
func (m *Manager) DropSpace(space habitat_syntax.SpaceURI) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.creds, space)
}

// ClientForSpace returns an atproto API client that reads space at its own
// host, authenticated with a valid key-bound space credential. Every request
// is signed per RFC 9421 over the credential and its audience, the space
// owner's DID. A request rejected with 401 is retried once with a freshly
// minted credential.
func (m *Manager) ClientForSpace(
	ctx context.Context,
	space habitat_syntax.SpaceURI,
) (*atclient.APIClient, error) {
	c, err := m.credential(ctx, space)
	if err != nil {
		return nil, err
	}
	key, err := m.signingKey()
	if err != nil {
		return nil, err
	}
	// The refresh transport sits above the signing one so a retried request,
	// carrying a new credential, is signed again.
	signed := signingTransport{base: m.httpc.Transport, key: key, authority: space.SpaceAuthority()}
	httpc := *m.httpc
	httpc.Transport = &refreshTransport{m: m, space: space, next: signed}
	return &atclient.APIClient{
		Client: &httpc,
		Host:   c.host,
		Headers: http.Header{
			"Authorization": []string{httpsig.CredentialScheme + " " + c.token},
		},
	}, nil
}
