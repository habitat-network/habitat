package oauthserver

import (
	"context"
	"log/slog"
	"strings"

	"github.com/bluesky-social/indigo/atproto/syntax"
	"github.com/go-jose/go-jose/v3/jwt"
	"github.com/habitat-network/habitat/internal/scope"
	"github.com/ory/fosite"
)

// canonicalResource returns the audience a token for resource gets, and
// whether resource names an MCP endpoint of this server: the base one, or an
// org's beneath it. An org's audience holds its DID, never its handle, which can
// change while the token's session lasts.
func (o *OAuthServer) canonicalResource(ctx context.Context, resource string) (string, bool) {
	base := o.mcpResource()
	resource = strings.TrimSuffix(resource, "/")
	if resource == base {
		return base, true
	}
	raw, ok := strings.CutPrefix(resource, base+"/")
	if !ok {
		return "", false
	}
	org, err := syntax.ParseAtIdentifier(raw)
	if err != nil {
		return "", false
	}
	did := org.DID()
	if did == "" {
		id, err := o.directory.Lookup(ctx, org)
		if err != nil {
			// Logged because the client is only told its resource is wrong, also
			// when the directory is down.
			slog.WarnContext(ctx, "mcp: resolving resource's org", "handle", raw, "err", err)
			return "", false
		}
		did = id.DID
	}
	return base + "/" + did.String(), true
}

// grantedAudience returns the audience of client's tokens. A client registered
// with pear is an MCP client, and so is one whose granted scopes hold an MCP
// scope: it gets the MCP endpoints it requested, or base, which covers them
// all, when it named none. Any other client gets no audience, whatever it
// requested.
func grantedAudience(client fosite.Client, requested, scopes []string, base string) []string {
	return audienceAt(doorOf(client, ATProto), requested, scopes, base)
}

// audienceAt is grantedAudience for a request that came through door.
func audienceAt(door Door, requested, scopes []string, base string) []string {
	if door != MCP && !scope.HasMCP(scopes) {
		return nil
	}
	if len(requested) > 0 {
		return requested
	}
	return []string{base}
}

// audienceStrategy allows any client the MCP endpoint at base and those
// beneath it. fosite checks a session's audience with it on every refresh, and
// its own strategy would want each client to list the audiences it may have.
func audienceStrategy(base string) fosite.AudienceMatchingStrategy {
	return func(_, audience []string) error {
		for _, aud := range audience {
			if aud != base && !strings.HasPrefix(aud, base+"/") {
				return fosite.ErrInvalidRequest.WithHintf(
					"The audience '%s' does not identify this MCP server.", aud,
				)
			}
		}
		return nil
	}
}

// TokenAudience returns the audience of a token [OAuthServer.VerifyToken]
// accepted, or nil if it can't be read. It doesn't check the signature. fosite
// can't say: it reads the list in a verified token back as no audience.
func (o *OAuthServer) TokenAudience(token string) []string {
	parsed, err := jwt.ParseSigned(token)
	if err != nil {
		return nil
	}
	var claims jwt.Claims
	if err := parsed.UnsafeClaimsWithoutVerification(&claims); err != nil {
		return nil
	}
	return claims.Audience
}
