package pearserver

import (
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
)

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

// callbackPage is a page pear shows a member's browser on its way back from
// another site's sign-in. Every field is text, escaped by the template.
type callbackPage struct {
	// OK says the step succeeded: it is posted to the opener, and a final
	// OK page closes itself.
	OK bool
	// Heading is the page's title and heading.
	Heading string
	// Paragraphs are the page's body, in order.
	Paragraphs []string
	// MessageType, when set, is the type of the message the page posts to
	// the window that opened it, so the app can refresh what it shows.
	MessageType string
	// Confirm, when set, asks the person at the browser to confirm or
	// cancel, by a POST form to Action carrying Token.
	Confirm *callbackConfirm
}

// callbackConfirm is the form of a page that asks to confirm.
type callbackConfirm struct {
	Action string
	Token  string
}

var callbackPageTemplate = template.Must(template.New("callback").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Heading}} · Habitat</title>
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
  form { display: flex; gap: 0.5rem; justify-content: center; margin-top: 1.5rem; }
  button { font: inherit; font-size: 0.875rem; padding: 0.5rem 1rem; border-radius: 0.375rem;
    border: 1px solid var(--muted-foreground); background: transparent; color: inherit;
    cursor: pointer; }
  button[value=confirm] { background: var(--foreground); color: var(--background); }
</style>
</head>
<body>
<header>{{.LogoSVG}}<span>Habitat</span></header>
<main>
  <h1>{{.Heading}}</h1>
  {{range .Paragraphs}}<p>{{.}}</p>
  {{end}}
  {{- with .Confirm}}
  <form method="post" action="{{.Action}}">
    <input type="hidden" name="token" value="{{.Token}}">
    <button type="submit" name="action" value="cancel">Cancel</button>
    <button type="submit" name="action" value="confirm">Confirm</button>
  </form>
  {{- else}}
  <p>You can close this tab.</p>
  {{- end}}
</main>
{{- if and .MessageType (not .Confirm)}}
<script>
  if (window.opener) {
    window.opener.postMessage({ type: {{.MessageType}}, ok: {{.OK}} }, "*");
    {{if .OK}}window.close();{{end}}
  }
</script>
{{- end}}
</body>
</html>
`))

// writeCallbackPage answers with page and status. The page is never cached,
// leaks no referrer, and cannot be framed: a page that asks to confirm must
// not be clickjacked into a confirmation.
func writeCallbackPage(ctx context.Context, w http.ResponseWriter, status int, page callbackPage) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.WriteHeader(status)
	if err := callbackPageTemplate.Execute(w, struct {
		callbackPage
		LogoSVG template.HTML
		Favicon template.URL
	}{page, habitatLogoHTML, habitatLogoFavicon}); err != nil {
		slog.ErrorContext(ctx, "render callback page", "err", err)
	}
}
