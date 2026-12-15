package bridge

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/habitat-network/habitat/internal/encrypt"
	"github.com/habitat-network/habitat/internal/keyval"
)

// LinkFlowsNamespace is the keyval namespace account-link flows live in,
// under their OAuth state.
const LinkFlowsNamespace = "bridge_link_flows"

// LinkPendingNamespace is the keyval namespace finished sign-ins wait in for
// confirmation, under their [PendingLink.Token]. It is not
// [LinkFlowsNamespace], so a state is never taken for a token, nor the
// reverse.
const LinkPendingNamespace = "bridge_link_pending"

// linkHTTPTimeout bounds each request to the source when
// [LinkFlowOptions.HTTPClient] is nil.
const linkHTTPTimeout = 30 * time.Second

// linkFlowTTL is how long a member has to sign in to the source.
const linkFlowTTL = 10 * time.Minute

var (
	// ErrLinkingNotSupported is returned for linking an account through a
	// connection whose connector is not an [AccountLinker], or on a host
	// without [Host.WithAccountLinking].
	ErrLinkingNotSupported = errors.New("bridge: connection does not link accounts")
	// ErrLinkFlowNotFound is returned for completing a link whose state is
	// unknown, used already or expired.
	ErrLinkFlowNotFound = errors.New("bridge: account link flow not found")
	// ErrLinkFailed is returned when the source did not say who signed in:
	// the code exchange or the connector's Whoami failed, or it named nobody.
	ErrLinkFailed = errors.New("bridge: account link failed")
	// ErrNotLinked is returned for unlinking when the member has no account
	// linked at the connection's source.
	ErrNotLinked = errors.New("bridge: no account linked")
	// ErrNotMember is returned for linking by someone who is not a current
	// member of the connection's group.
	ErrNotMember = errors.New("bridge: not a member of the connection's group")
	// ErrConnectionDisabled is returned for linking through a connection
	// that is not enabled.
	ErrConnectionDisabled = errors.New("bridge: connection is not enabled")
)

// LinkEnv is what an [AccountLinker] sees: read-only, no kit, no writes.
type LinkEnv struct {
	Connection ConnectionID
	Group      syntax.DID
	Source     string
	Settings   Settings

	credentialsEnc []byte
	secretKey      []byte
}

// Credentials decrypts the connection's credentials into out, or returns
// [ErrNoCredentials].
func (e LinkEnv) Credentials(_ context.Context, out any) error {
	if len(e.credentialsEnc) == 0 {
		return ErrNoCredentials
	}
	if err := encrypt.DecryptCBOR(string(e.credentialsEnc), e.secretKey, out); err != nil {
		return fmt.Errorf("decrypt credentials: %w", err)
	}
	return nil
}

// LinkedAccount is the source account a member signed in as.
type LinkedAccount struct {
	ExternalID string
	Name       string
}

// AccountLinker is optional. A connector whose source can tell who signed in
// implements it, and members can then link their source accounts.
type AccountLinker interface {
	// LinkOAuth returns the OAuth client members sign in with. The host sets
	// RedirectURL, state and PKCE.
	LinkOAuth(ctx context.Context, env LinkEnv) (*oauth2.Config, error)
	// Whoami asks the source who the token belongs to. ExternalID must be the
	// same id the connector uses in account principals (qualified by tenant
	// where the source's ids are per tenant).
	Whoami(ctx context.Context, env LinkEnv, client *http.Client) (LinkedAccount, error)
}

// LinkFlowOptions configure account linking.
type LinkFlowOptions struct {
	// Flows holds the flows in progress, in its [LinkFlowsNamespace].
	Flows keyval.EncryptedStore
	// CallbackURL is where the source sends the member back: the host's
	// route that calls [Host.CompleteAccountLink].
	CallbackURL string
	// HTTPClient talks to the source's token endpoint and to Whoami. Nil is
	// a client with a timeout.
	HTTPClient *http.Client
}

// linkFlow is a flow in progress, stored under its state.
type linkFlow struct {
	Group      syntax.DID
	Member     syntax.DID
	Connection ConnectionID
	Verifier   string
	Expires    time.Time
}

// PendingLink is a finished source sign-in waiting for the person at the
// browser to confirm it. Nothing is linked until [Host.ConfirmAccountLink].
//
// Pear has no browser session at the callback, so whoever finishes a
// sign-in cannot be told from the member who started it: a member could
// send their sign-in URL to someone already signed in to the source, and
// link that person's account to themselves. Confirming shows the person at
// the browser which account is to be linked to whom, and asks.
type PendingLink struct {
	// Token is single-use and unguessable, and names this pending link.
	Token string
	Group syntax.DID
	// Member is who started the flow: the link would be written for them.
	Member     syntax.DID
	Connection ConnectionID
	Source     string
	// Account is the source's external account id, AccountName its display
	// name or handle if the connector gave one.
	Account     string
	AccountName string
	Expires     time.Time
}

// pendingLink is a [PendingLink] as stored, with the issuer of the sign-in.
type pendingLink struct {
	Link   PendingLink
	Issuer string
}

// WithAccountLinking lets members link source accounts through the host,
// keeping their flows in o.Flows, which it namespaces itself. Call it before
// the host serves.
func (h *Host) WithAccountLinking(o LinkFlowOptions) *Host {
	h.linking = o
	h.linkStates, h.linkPending = nil, nil
	if o.Flows != nil {
		h.linkStates = o.Flows.Namespace(LinkFlowsNamespace)
		h.linkPending = o.Flows.Namespace(LinkPendingNamespace)
	}
	if o.HTTPClient == nil {
		h.linking.HTTPClient = &http.Client{Timeout: linkHTTPTimeout}
	}
	return h
}

// StartAccountLink starts member's link of their account at conn's source
// and returns the URL the member signs in at. The connection must be
// group's and enabled, member a current member of group, and its connector
// an [AccountLinker]. A host without a flow store, a callback URL or a link
// store refuses with [ErrLinkingNotSupported].
func (h *Host) StartAccountLink(
	ctx context.Context, group, member syntax.DID, conn ConnectionID,
) (string, error) {
	switch {
	case h.linkStates == nil:
		return "", fmt.Errorf("%w: account linking is not configured", ErrLinkingNotSupported)
	case h.linking.CallbackURL == "":
		return "", fmt.Errorf("%w: no callback URL", ErrLinkingNotSupported)
	case h.deps.Links == nil:
		return "", fmt.Errorf("%w: the host has no link store", ErrLinkingNotSupported)
	}
	c, linker, env, err := h.linkTarget(ctx, group, member, conn)
	if err != nil {
		return "", err
	}
	cfg, err := h.linkConfig(ctx, linker, env)
	if err != nil {
		return "", err
	}
	state := rand.Text()
	flow := linkFlow{
		Group:      group,
		Member:     member,
		Connection: c.ID,
		Verifier:   oauth2.GenerateVerifier(),
		Expires:    h.now().Add(linkFlowTTL),
	}
	if err := h.linkStates.PutEncrypted(ctx, state, flow, linkFlowTTL); err != nil {
		return "", fmt.Errorf("store link flow: %w", err)
	}
	return cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(flow.Verifier)), nil
}

// CompleteAccountLink finishes the source sign-in of state with the
// source's code: it asks the connector who signed in and returns the link
// that would be written, pending [Host.ConfirmAccountLink]. It writes no
// link. The state is consumed first, so a flow completes at most once; the
// source's token is used for Whoami only and never stored.
func (h *Host) CompleteAccountLink(
	ctx context.Context, state, code string,
) (*PendingLink, error) {
	if h.linkStates == nil {
		return nil, ErrLinkFlowNotFound
	}
	var flow linkFlow
	if err := consume(ctx, h.linkStates, state, &flow); err != nil {
		return nil, err
	}
	if !h.now().Before(flow.Expires) {
		return nil, ErrLinkFlowNotFound
	}
	conn, linker, env, err := h.linkTarget(ctx, flow.Group, flow.Member, flow.Connection)
	if err != nil {
		return nil, err
	}
	cfg, err := h.linkConfig(ctx, linker, env)
	if err != nil {
		return nil, err
	}
	// oauth2 takes its HTTP client from the context only.
	ctx = context.WithValue(ctx, oauth2.HTTPClient, h.linking.HTTPClient)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return nil, fmt.Errorf("%w: exchange code: %w", ErrLinkFailed, err)
	}
	account, err := linker.Whoami(ctx, env, cfg.Client(ctx, token))
	if err != nil {
		return nil, fmt.Errorf("%w: whoami: %w", ErrLinkFailed, err)
	}
	if account.ExternalID == "" {
		return nil, fmt.Errorf("%w: the source named no account", ErrLinkFailed)
	}
	pending := PendingLink{
		Token:       rand.Text(),
		Group:       flow.Group,
		Member:      flow.Member,
		Connection:  conn.ID,
		Source:      conn.Source,
		Account:     account.ExternalID,
		AccountName: account.Name,
		Expires:     h.now().Add(linkFlowTTL),
	}
	stored := pendingLink{Link: pending, Issuer: origin(cfg.Endpoint.AuthURL)}
	if err := h.linkPending.PutEncrypted(ctx, pending.Token, stored, linkFlowTTL); err != nil {
		return nil, fmt.Errorf("store pending link: %w", err)
	}
	return &pending, nil
}

// ConfirmAccountLink writes the group's [MethodOAuth] link of the pending
// link's account to its member, replacing any earlier link of the account,
// whoever it named. The token is consumed first, so it is used once even if
// confirming fails; then every check of [Host.StartAccountLink] runs again.
// An unknown, used or expired token is [ErrLinkFlowNotFound].
func (h *Host) ConfirmAccountLink(ctx context.Context, token string) (LinkRow, error) {
	if h.linkPending == nil {
		return LinkRow{}, ErrLinkFlowNotFound
	}
	var stored pendingLink
	if err := consume(ctx, h.linkPending, token, &stored); err != nil {
		return LinkRow{}, err
	}
	pending := stored.Link
	if !h.now().Before(pending.Expires) {
		return LinkRow{}, ErrLinkFlowNotFound
	}
	if h.deps.Links == nil {
		return LinkRow{}, fmt.Errorf("%w: the host has no link store", ErrLinkingNotSupported)
	}
	if _, _, _, err := h.linkTarget(
		ctx, pending.Group, pending.Member, pending.Connection,
	); err != nil {
		return LinkRow{}, err
	}
	if h.confirmChecked != nil {
		h.confirmChecked()
	}
	p := Principal{Kind: PrincipalAccount, Source: pending.Source, Value: pending.Account}
	err := h.deps.Links.PutGuarded(ctx, Link{
		Group:     pending.Group,
		Principal: p,
		Subject:   pending.Member,
		Method:    MethodOAuth,
		Issuer:    stored.Issuer,
		At:        h.now(),
	}, func(ctx context.Context, tx *gorm.DB) error {
		return h.holdLinkTarget(ctx, tx, pending.Group, pending.Connection)
	})
	if err != nil {
		return LinkRow{}, err
	}
	row, ok, err := h.deps.Links.Lookup(ctx, pending.Group, p)
	if err != nil {
		return LinkRow{}, err
	}
	if !ok {
		return LinkRow{}, fmt.Errorf("link of %s was written but not indexed", p)
	}
	return row, nil
}

// CancelAccountLink drops the pending link of token, writing nothing. An
// unknown token is not an error.
func (h *Host) CancelAccountLink(ctx context.Context, token string) error {
	if h.linkPending == nil {
		return nil
	}
	var stored pendingLink
	err := consume(ctx, h.linkPending, token, &stored)
	if errors.Is(err, ErrLinkFlowNotFound) {
		return nil
	}
	return err
}

// consume reads and deletes key's value from store into dst, or returns
// [ErrLinkFlowNotFound].
func consume(ctx context.Context, store keyval.EncryptedStore, key string, dst any) error {
	err := store.ConsumeEncrypted(ctx, key, dst)
	if errors.Is(err, keyval.ErrNotFound) {
		return ErrLinkFlowNotFound
	} else if err != nil {
		return fmt.Errorf("read link flow: %w", err)
	}
	return nil
}

// UnlinkAccount deletes every link of an account at conn's source to
// member. Only the member's own links are deleted; [ErrNotLinked] if there
// is none. A former member may unlink, and through a disabled connection.
func (h *Host) UnlinkAccount(
	ctx context.Context, group, member syntax.DID, conn ConnectionID,
) error {
	if h.deps.Links == nil {
		return ErrNotLinked
	}
	c, err := h.groupConnection(ctx, group, conn)
	if err != nil {
		return err
	}
	rows, err := h.deps.Links.ForSubject(ctx, group, member)
	if err != nil {
		return err
	}
	unlinked := false
	for _, row := range rows {
		if row.Kind != PrincipalAccount || row.Source != c.Source {
			continue
		}
		deleted, err := h.deps.Links.DeleteIfSubject(ctx, group, row.Principal(), member)
		if err != nil {
			return err
		}
		unlinked = unlinked || deleted
	}
	if !unlinked {
		return ErrNotLinked
	}
	return nil
}

// AccountLinks returns the group's links of source accounts to member, by
// key.
func (h *Host) AccountLinks(ctx context.Context, group, member syntax.DID) ([]LinkRow, error) {
	if h.deps.Links == nil {
		return nil, nil
	}
	rows, err := h.deps.Links.ForSubject(ctx, group, member)
	if err != nil {
		return nil, err
	}
	accounts := rows[:0]
	for _, row := range rows {
		if row.Kind == PrincipalAccount {
			accounts = append(accounts, row)
		}
	}
	return accounts, nil
}

// groupConnection returns connection id if it is group's, and
// [ErrConnectionNotFound] otherwise.
func (h *Host) groupConnection(
	ctx context.Context, group syntax.DID, id ConnectionID,
) (Connection, error) {
	conn, err := h.deps.Store.GetConnection(ctx, id)
	if err != nil {
		return Connection{}, err
	}
	if conn.Group != group {
		return Connection{}, ErrConnectionNotFound
	}
	return conn, nil
}

// linkTarget checks that member may link an account through connection id
// of group now, and returns the connection, its linker and what the linker
// sees. The connection must be enabled, which one being removed never is
// ([Host.RemoveConnection] disables it); it may be suspended: a link is the
// group's evidence of who a member is, not a grant, and a suspended
// connection's spaces are shut whatever links exist.
func (h *Host) linkTarget(
	ctx context.Context, group, member syntax.DID, id ConnectionID,
) (Connection, AccountLinker, LinkEnv, error) {
	var env LinkEnv
	conn, err := h.groupConnection(ctx, group, id)
	if err != nil {
		return Connection{}, nil, env, err
	}
	if !conn.Enabled {
		return Connection{}, nil, env, ErrConnectionDisabled
	}
	ok, err := h.deps.Groups.IsMember(ctx, group, member)
	if err != nil {
		return Connection{}, nil, env, fmt.Errorf("check membership: %w", err)
	}
	if !ok {
		return Connection{}, nil, env, ErrNotMember
	}
	connector, err := h.registry.connector(conn)
	if err != nil {
		return Connection{}, nil, env, err
	}
	linker, ok := connector.(AccountLinker)
	if !ok {
		return Connection{}, nil, env, ErrLinkingNotSupported
	}
	env = LinkEnv{
		Connection:     conn.ID,
		Group:          conn.Group,
		Source:         conn.Source,
		Settings:       settingsOf(conn),
		credentialsEnc: conn.CredentialsEnc,
		secretKey:      h.deps.SecretKey,
	}
	return conn, linker, env, nil
}

// holdLinkTarget checks again, in tx, that connection id of group exists and
// is enabled, and holds its row to tx's commit: FOR SHARE on Postgres, so
// [Host.RemoveConnection] waits for the link write and its teardown then
// finds the link; on SQLite tx is the one writer already. The checks of
// [Host.linkTarget] ran outside the write's transaction, so a removal and
// teardown between them and the write would otherwise leave a link that the
// group's next connection to the source inherits.
func (h *Host) holdLinkTarget(
	ctx context.Context, tx *gorm.DB, group syntax.DID, id ConnectionID,
) error {
	var conn Connection
	err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "SHARE"}).
		Select("group", "enabled", "suspended", "suspend_reason").
		Where("id = ?", id).Take(&conn).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrConnectionNotFound
	} else if err != nil {
		return fmt.Errorf("hold connection: %w", err)
	}
	if conn.Group != group {
		return ErrConnectionNotFound
	}
	if !conn.Enabled || removed(conn) {
		return ErrConnectionDisabled
	}
	if h.confirmHeld != nil {
		h.confirmHeld()
	}
	return nil
}

// linkConfig returns linker's OAuth client, redirecting to the host.
func (h *Host) linkConfig(
	ctx context.Context, linker AccountLinker, env LinkEnv,
) (*oauth2.Config, error) {
	cfg, err := linker.LinkOAuth(ctx, env)
	if err != nil {
		return nil, fmt.Errorf("%w: oauth client: %w", ErrLinkFailed, err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("%w: the connector gave no oauth client", ErrLinkFailed)
	}
	c := *cfg
	c.RedirectURL = h.linking.CallbackURL
	return &c, nil
}

// origin returns the scheme and host of rawURL, or "" if it has none.
func origin(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
