package credentials

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ClientID names an org's client row.
type ClientID string

// Client is the credentials of an App at its vendor.
type Client struct {
	ID string // the OAuth client ID
	// Secrets are provider-defined, keyed by name (for example
	// "client_secret" or "signing_secret"). The store seals them.
	Secrets map[string]string
	Config  Params // non-secret, provider-defined
}

// OrgClient is an org's own client for an app. The secret is never returned:
// HasSecret says whether one is stored.
type OrgClient struct {
	ID        ClientID
	Org       syntax.DID
	App       AppID
	Name      string
	ClientID  string
	Config    Params
	HasSecret bool
}

// NewClient is an org's client to create, or to update by (App, Name).
type NewClient struct {
	App      AppID
	Name     string // "" for a vendor app's one client
	ClientID string
	// Secrets are laid over the stored ones on update: a secret that is absent
	// or empty here keeps its stored value, but only while ClientID is
	// unchanged. A new ID drops the stored secrets.
	Secrets map[string]string
	Config  Params
	// Actor is who makes the change, for the audit event.
	Actor syntax.DID
}

var (
	ErrNoClient    = errors.New("credentials: no client for this provider's app")
	ErrClientInUse = errors.New("credentials: client is in use by a connection")
	// ErrSecretUnreadable: a client's stored secrets cannot be opened.
	ErrSecretUnreadable = errors.New("credentials: open client secret")
)

// WithClients sets Habitat's own client for each app, used by an org that
// has registered none of its own.
func WithClients(m map[AppID]Client) Option {
	return func(s *Store) { s.clients = m }
}

func clientAAD(id string) string { return "credential_clients|" + id + "|secret_enc" }

func (r clientRow) orgClient() (OrgClient, error) {
	c := OrgClient{
		ID:        ClientID(r.ID),
		Org:       syntax.DID(r.OrgDID),
		App:       AppID(r.App),
		Name:      r.Name,
		ClientID:  r.ClientID,
		HasSecret: r.SecretEnc != "",
	}
	if err := unmarshalJSON(r.Config, &c.Config); err != nil {
		return OrgClient{}, err
	}
	return c, nil
}

// PutClient creates the org's client for (in.App, in.Name), or updates it in
// place. Changing the client ID of a client a connection uses fails with
// ErrClientInUse: its refresh tokens belong to the old ID. A new client ID
// is another app at the vendor, so no stored secret is kept. Rotating a
// secret is always allowed, and keeps the others.
func (s *Store) PutClient(ctx context.Context, org syntax.DID, in NewClient) (OrgClient, error) {
	if in.App == "" {
		return OrgClient{}, errors.New("credentials: a client needs an app")
	}
	config, err := marshalJSON(in.Config)
	if err != nil {
		return OrgClient{}, err
	}
	var out clientRow
	created := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row clientRow
		err := tx.Where("org_did = ? AND app = ? AND name = ?", org, in.App, in.Name).
			Take(&row).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			created = true
			row = clientRow{
				ID:        uuid.NewString(),
				OrgDID:    string(org),
				App:       string(in.App),
				Name:      in.Name,
				CreatedAt: s.now(),
			}
		case err != nil:
			return err
		case row.ClientID != in.ClientID:
			inUse, err := clientInUse(tx, ClientID(row.ID))
			if err != nil {
				return err
			}
			if inUse {
				return ErrClientInUse
			}
			row.SecretEnc = ""
		}
		row.ClientID = in.ClientID
		row.Config = config
		row.UpdatedAt = s.now()
		if err := s.overlaySecrets(ctx, &row, in.Secrets); err != nil {
			return err
		}
		if err := tx.Save(&row).Error; err != nil {
			return err
		}
		out = row
		return nil
	})
	if err != nil {
		return OrgClient{}, err
	}
	action := actionClientUpdate
	if created {
		action = actionClientCreate
	}
	s.record(ctx, Event{
		Org: org, Actor: in.Actor, Action: action, Outcome: outcomeOK, Detail: out.ID,
	})
	return out.orgClient()
}

// overlaySecrets seals into row its stored secrets with each non-empty one of
// secrets laid over them. Stored secrets that cannot be opened are replaced,
// so that a client can be repaired.
func (s *Store) overlaySecrets(
	ctx context.Context, row *clientRow, secrets map[string]string,
) error {
	added := maps.Clone(secrets)
	maps.DeleteFunc(added, func(_, v string) bool { return v == "" })
	if len(added) == 0 {
		return nil
	}
	c, err := s.openClient(*row)
	switch {
	case errors.Is(err, ErrSecretUnreadable):
		slog.ErrorContext(ctx, "credentials: replacing unreadable client secrets",
			"client", row.ID, "error", err)
		c.Secrets = nil
	case err != nil:
		return err
	}
	if c.Secrets == nil {
		c.Secrets = map[string]string{}
	}
	maps.Copy(c.Secrets, added)
	enc, err := s.sealer.Seal(clientAAD(row.ID), c.Secrets)
	if err != nil {
		return fmt.Errorf("credentials: seal client secret: %w", err)
	}
	row.SecretEnc = enc
	return nil
}

func clientInUse(tx *gorm.DB, id ClientID) (bool, error) {
	var n int64
	if err := tx.Model(&connectionRow{}).Where("client_id = ?", id).Count(&n).Error; err != nil {
		return false, err
	}
	return n > 0, nil
}

// DeleteClient deletes the org's client id, failing with ErrClientInUse while
// a connection uses it. by is who deletes it, for the audit event.
func (s *Store) DeleteClient(
	ctx context.Context,
	org syntax.DID,
	id ClientID,
	by syntax.DID,
) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row clientRow
		if err := tx.Where("org_did = ? AND id = ?", org, id).Take(&row).Error; err != nil {
			return notFound(err)
		}
		inUse, err := clientInUse(tx, id)
		if err != nil {
			return err
		}
		if inUse {
			return ErrClientInUse
		}
		return tx.Delete(&row).Error
	})
	if err != nil {
		return err
	}
	s.record(ctx, Event{
		Org: org, Actor: by, Action: actionClientDelete, Outcome: outcomeOK, Detail: string(id),
	})
	return nil
}

// ListClients lists every client of the org, ordered by app then name.
func (s *Store) ListClients(ctx context.Context, org syntax.DID) ([]OrgClient, error) {
	var rows []clientRow
	if err := s.db.WithContext(ctx).Where("org_did = ?", org).
		Order("app, name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]OrgClient, 0, len(rows))
	for _, r := range rows {
		c, err := r.orgClient()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// ListClientConnections lists every connection, the org's and its members',
// recorded with the org's client id ("" for those with Habitat's client or
// none), ordered by member then name.
func (s *Store) ListClientConnections(
	ctx context.Context,
	org syntax.DID,
	id ClientID,
) ([]Connection, error) {
	var rows []connectionRow
	if err := s.db.WithContext(ctx).
		Where("org_did = ? AND client_id = ?", org, id).
		Order("member_did, name").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Connection, 0, len(rows))
	for _, r := range rows {
		c, err := r.connection()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// OrgClientSecretNames names, in order, the secrets stored with the org's
// client id, never their values.
func (s *Store) OrgClientSecretNames(
	ctx context.Context,
	org syntax.DID,
	id ClientID,
) ([]string, error) {
	c, err := s.loadClient(ctx, org, id, "")
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(c.Secrets)), nil
}

// connectClient resolves the client a new connection of p uses, and the ID
// recorded on it. A named client must be the org's row of p's app (any app
// for a provider with none). Otherwise a provider with no app gets the zero
// Client; one with an app gets the org's client for it, else Habitat's, else
// ErrNoClient.
func (s *Store) connectClient(
	ctx context.Context,
	org syntax.DID,
	p Provider,
	named ClientID,
) (Client, ClientID, error) {
	if named != "" {
		c, err := s.loadClient(ctx, org, named, p.App)
		return c, named, err
	}
	if p.App == "" {
		return Client{}, "", nil
	}
	var row clientRow
	err := s.db.WithContext(ctx).
		Where("org_did = ? AND app = ? AND name = ''", org, p.App).Take(&row).Error
	switch {
	case err == nil:
		c, err := s.openClient(row)
		return c, ClientID(row.ID), err
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return Client{}, "", fmt.Errorf("credentials: find client: %w", err)
	}
	if c, ok := s.clients[p.App]; ok {
		return c, "", nil
	}
	return Client{}, "", ErrNoClient
}

// usedClient is the client a connection of p recorded with id uses: the
// org's row, or for "" Habitat's client for p's app (the zero Client for a
// provider with no app). A recorded row that no longer exists is ErrNotFound.
func (s *Store) usedClient(
	ctx context.Context,
	org syntax.DID,
	p Provider,
	id ClientID,
) (Client, error) {
	if id == "" {
		return s.clients[p.App], nil
	}
	return s.loadClient(ctx, org, id, p.App)
}

// loadClient opens the org's client id. app, unless empty, must be its app.
func (s *Store) loadClient(
	ctx context.Context,
	org syntax.DID,
	id ClientID,
	app AppID,
) (Client, error) {
	var row clientRow
	if err := s.db.WithContext(ctx).Where("org_did = ? AND id = ?", org, id).
		Take(&row).Error; err != nil {
		return Client{}, notFound(err)
	}
	if app != "" && AppID(row.App) != app {
		return Client{}, ErrNotFound
	}
	return s.openClient(row)
}

func (s *Store) openClient(row clientRow) (Client, error) {
	c := Client{ID: row.ClientID}
	if err := unmarshalJSON(row.Config, &c.Config); err != nil {
		return Client{}, err
	}
	if row.SecretEnc != "" {
		if err := s.sealer.Open(clientAAD(row.ID), row.SecretEnc, &c.Secrets); err != nil {
			return Client{}, fmt.Errorf("%w: %w", ErrSecretUnreadable, err)
		}
	}
	return c, nil
}
