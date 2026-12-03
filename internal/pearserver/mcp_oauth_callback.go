package pearserver

import (
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/habitat-network/habitat/internal/mcpgateway"
)

// MCPOAuthCallbackPath is where MCP servers' authorization servers redirect a
// member's browser once they've authorized pear (see
// network.habitat.mcp.startAuthorization). pear registers its absolute URL as
// its OAuth redirect URI.
const MCPOAuthCallbackPath = "/mcp-oauth/callback"

// mcpOAuthCallbackMessageType is the type of the message the callback page
// posts to the window that opened it, so the management frontend can refresh
// the server's connected status.
const mcpOAuthCallbackMessageType = "habitat-mcp-oauth"

// habitatLogoSVG is the Habitat mark (typescript/internal/src/images/habitat.svg)
// reduced to its two shapes, inlined so the page needs no other request.
const habitatLogoSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="32" height="32" viewBox="0 0 96 96" aria-label="Habitat" role="img">` +
	`<g fill="#008000" transform="matrix(0.99494725,0,0,0.99494725,-555.51253,84.26704) translate(-36.017743,-161.67615)">` +
	`<path d="m654.23686 106.70414c-4.69052 0-8.46666 3.77614-8.46666 8.46666v25.4h16.93333c14.07159 0 25.4-11.32841 25.4-25.4v-8.46666z"/>` +
	`<path d="m603.43665 85.537454v33.866656c0 4.69052 3.77615 8.46667 8.46667 8.46667h8.46667c4.69052 0 8.46666 3.77614 8.46666 8.46667v33.86666h8.46667v-42.33333-16.93333c0-14.071576-11.32842-25.399996-25.4-25.399996z"/>` +
	`</g></svg>`

// The mark is a constant, so the template may trust it as markup and as a URL.
var (
	habitatLogoHTML = template.HTML(habitatLogoSVG) //nolint:gosec // a constant
	// habitatLogoFavicon is the mark as a data: URL for the page's icon.
	habitatLogoFavicon = template.URL( //nolint:gosec // a constant
		"data:image/svg+xml," + url.PathEscape(habitatLogoSVG),
	)
)

var mcpOAuthCallbackPage = template.Must(template.New("callback").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{if .OK}}Connected{{else}}Couldn't connect{{end}} · Habitat</title>
<link rel="icon" type="image/svg+xml" href="{{.Favicon}}">
<style>
  /* Habitat's design tokens (typescript/internal/src/styles.css), so this
     page matches pear-pages and the app. */
  :root { color-scheme: light dark; --background: #fafafa; --foreground: #0a0a0a;
    --muted-foreground: #737373; }
  @media (prefers-color-scheme: dark) {
    :root { --background: #0a0a0a; --foreground: #fafafa; --muted-foreground: #a1a1a1; }
  }
  body { font-family: ui-sans-serif, system-ui, sans-serif; margin: 0; min-height: 100vh;
    display: flex; flex-direction: column; align-items: center;
    background: var(--background); color: var(--foreground);
    -webkit-font-smoothing: antialiased; }
  header { display: flex; align-items: center; gap: 0.5rem; margin: 6rem 0 2.5rem;
    font-size: 1.25rem; font-weight: 600; letter-spacing: -0.025em; }
  main { max-width: 28rem; padding: 0 1rem; text-align: center; }
  h1 { font-size: 1.5rem; font-weight: 600; margin: 0 0 1rem; }
  p { font-size: 0.875rem; line-height: 1.5; color: var(--muted-foreground); margin: 0 0 0.5rem; }
</style>
</head>
<body>
<header>{{.LogoSVG}}<span>Habitat</span></header>
<main>
  <h1>{{if .OK}}Connected{{else}}Couldn't connect{{end}}</h1>
  <p>{{.Message}}</p>
  <p>You can close this window.</p>
</main>
<script>
  if (window.opener) {
    window.opener.postMessage({ type: {{.MessageType}}, ok: {{.OK}} }, "*");
    {{if .OK}}window.close();{{end}}
  }
</script>
</body>
</html>
`))

// McpOAuthCallback finishes a member's authorization with an MCP server: the
// authorization server redirects their browser here with the authorization
// response, and pear exchanges it for the member's tokens. The member is
// identified by the state they started with, so no session is needed.
func (p *PearServer) McpOAuthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	status, message := http.StatusOK, "Habitat can now use this server on your behalf."
	if oauthErr := q.Get("error"); oauthErr != "" {
		// The member declined, or the authorization server refused. The state
		// is left to expire.
		status, message = http.StatusBadRequest, "The server didn't grant access ("+oauthErr+")."
	} else if err := p.mcpGatewayStore.CompleteAuthorization(
		ctx, q.Get("state"), q.Get("code"), q.Get("iss"),
	); errors.Is(err, mcpgateway.ErrAuthorizationNotFound) {
		status, message = http.StatusBadRequest,
			"This sign-in link has expired or was already used. Try connecting again."
	} else if errors.Is(err, mcpgateway.ErrServerNotFound) {
		status, message = http.StatusNotFound, "This server was removed from your organization."
	} else if errors.Is(err, mcpgateway.ErrAuthorizationFailed) {
		slog.WarnContext(ctx, "mcp oauth callback", "err", err)
		status, message = http.StatusBadRequest, "The server's response couldn't be verified."
	} else if err != nil {
		slog.ErrorContext(ctx, "mcp oauth callback", "err", err)
		status, message = http.StatusInternalServerError, "Something went wrong. Try again."
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(status)
	if err := mcpOAuthCallbackPage.Execute(w, struct {
		OK          bool
		Message     string
		MessageType string
		LogoSVG     template.HTML
		Favicon     template.URL
	}{
		status == http.StatusOK, message, mcpOAuthCallbackMessageType,
		habitatLogoHTML, habitatLogoFavicon,
	}); err != nil {
		slog.ErrorContext(ctx, "render mcp oauth callback", "err", err)
	}
}
