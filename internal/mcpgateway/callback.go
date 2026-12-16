package mcpgateway

// OAuthCallbackPath is where MCP servers' authorization servers redirect a
// member's browser once they've authorized pear (see
// network.habitat.mcp.startAuthorization). pear registers its absolute URL as
// its OAuth redirect URI.
const OAuthCallbackPath = "/mcp-oauth/callback"
