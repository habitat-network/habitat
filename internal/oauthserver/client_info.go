package oauthserver

import (
	"context"
	"fmt"

	"github.com/habitat-network/habitat/internal/authn"
)

// ClientInfo is how a client presents itself, for pages that name it.
type ClientInfo struct {
	ID      authn.ClientID
	Name    string
	URI     string
	LogoURI string
}

// ClientInfo looks up how the client id presents itself.
func (o *OAuthServer) ClientInfo(ctx context.Context, id authn.ClientID) (ClientInfo, error) {
	c, err := o.storage.GetClient(ctx, string(id))
	if err != nil {
		return ClientInfo{}, fmt.Errorf("get client %s: %w", id, err)
	}
	info := ClientInfo{ID: id}
	if d, ok := c.(clientDisplay); ok {
		info.Name, info.URI, info.LogoURI = d.displayName(), d.displayURI(), d.logoURI()
	}
	return info, nil
}
