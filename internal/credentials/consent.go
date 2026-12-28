package credentials

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"gorm.io/gorm"
)

// ConnectKind is how a connection can be made.
type ConnectKind string

const (
	ConnectForm     ConnectKind = "form"
	ConnectRedirect ConnectKind = "redirect"
)

// ConnectOption says how a connection of a provider can be made now.
type ConnectOption struct {
	Kind   ConnectKind
	Fields []Field // ConnectForm only
}

// ConnectOptionFor reports how an org connection of provider can be made. A
// provider with a redirect connector is ConnectRedirect even if it has a
// form too, and needs a client for its app, the org's or Habitat's, or it
// returns ErrNoClient. It returns ErrNotFound for an unregistered provider.
func (s *Store) ConnectOptionFor(
	ctx context.Context,
	org syntax.DID,
	provider ProviderID,
) (ConnectOption, error) {
	return s.connectOption(ctx, org, provider, false)
}

// MemberConnectOptionFor reports how a member's connection of provider can
// be made. A provider with a form connects a member through it even if it
// has a redirect connector too: GitHub installs an app for an org, and takes
// a member's token. A form needs no client; a redirect does, as for
// ConnectOptionFor.
func (s *Store) MemberConnectOptionFor(
	ctx context.Context,
	org syntax.DID,
	provider ProviderID,
) (ConnectOption, error) {
	return s.connectOption(ctx, org, provider, true)
}

func (s *Store) connectOption(
	ctx context.Context,
	org syntax.DID,
	provider ProviderID,
	member bool,
) (ConnectOption, error) {
	p, ok := s.reg.Get(provider)
	if !ok {
		return ConnectOption{}, ErrNotFound
	}
	if p.Redirect == nil || (member && p.Form != nil) {
		return ConnectOption{Kind: ConnectForm, Fields: p.Form.Fields()}, nil
	}
	if _, _, err := s.connectClient(ctx, org, p, ""); err != nil {
		return ConnectOption{}, err
	}
	return ConnectOption{Kind: ConnectRedirect}, nil
}

// Provider returns the registered provider named id.
func (s *Store) Provider(id ProviderID) (Provider, bool) {
	return s.reg.Get(id)
}

// AppProviders returns the providers that sign in through app and that apps
// may request, in ID order. There are none for "".
func (s *Store) AppProviders(app AppID) []Provider {
	if app == "" {
		return nil
	}
	return slices.DeleteFunc(s.reg.All(), func(p Provider) bool {
		return p.App != app || p.Private
	})
}

// OrgClientFor returns the org's own client for app, the one its connections
// use in place of Habitat's, and whether it has one.
func (s *Store) OrgClientFor(
	ctx context.Context,
	org syntax.DID,
	app AppID,
) (OrgClient, bool, error) {
	var row clientRow
	err := s.db.WithContext(ctx).
		Where("org_did = ? AND app = ? AND name = ''", org, app).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return OrgClient{}, false, nil
	}
	if err != nil {
		return OrgClient{}, false, fmt.Errorf("credentials: find client: %w", err)
	}
	c, err := row.orgClient()
	if err != nil {
		return OrgClient{}, false, err
	}
	return c, true, nil
}

// ProviderName is provider's display name, or "" when it is not registered.
func (s *Store) ProviderName(provider ProviderID) string {
	p, ok := s.reg.Get(provider)
	if !ok {
		return ""
	}
	return p.Name
}

// WebhookRoute is how an app routes the source's webhooks to c: the
// source's ID for c's account, as its webhooks name it ("" when they name
// none), and whether c signed in through Habitat's own app, whose webhooks
// every org's connections share.
func (s *Store) WebhookRoute(c Connection) (account SourceAccountID, habitatApp bool) {
	p, ok := s.reg.Get(c.Provider)
	if !ok {
		return "", false
	}
	if p.WebhookAccount != nil {
		account = p.WebhookAccount(c.Params)
	}
	return account, p.App != "" && c.Client == ""
}

// Supports reports whether provider can serve action: token needs a
// TokenExporter, verify a WebhookVerifier, proxy any provider.
func (s *Store) Supports(provider ProviderID, action Action) bool {
	p, ok := s.reg.Get(provider)
	if !ok {
		return false
	}
	switch action {
	case ActionProxy:
		return true
	case ActionToken:
		return p.Exporter != nil
	case ActionVerify:
		return p.Verifier != nil
	}
	return false
}
