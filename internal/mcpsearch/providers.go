package mcpsearch

import (
	"strings"

	"github.com/habitat-network/habitat/internal/credentials/providers/google"
	"github.com/habitat-network/habitat/internal/credentials/providers/slack"
)

// DefaultProviders are the search tools pear knows how to call, for the
// MCP servers of the credential providers. To support another search tool, add a
// ToolProvider here (or a custom Provider for a result ToolProvider can't
// read) and a test of its Normalize against a sample of the tool's output.
func DefaultProviders() []Provider {
	return []Provider{
		// https://developers.google.com/workspace/drive/api/reference/mcp/tools_list/search_files
		&ToolProvider{
			Name: "google-drive-files",
			URL:  google.DriveMCPURL,
			Tool: "search_files",
			Args: func(q Query) map[string]any {
				return map[string]any{
					"query":    "fullText contains " + driveQuote(q.Text),
					"pageSize": q.Limit,
				}
			},
			ItemsPath:    "files",
			TitlePaths:   []string{"title"},
			URLPaths:     []string{"viewUrl"},
			SnippetPaths: []string{"contentSnippet", "description"},
		},
		// https://docs.slack.dev/ai/slack-mcp-server/. Slack answers with a
		// markdown report, which slackProvider splits into messages.
		&slackProvider{&ToolProvider{
			Name: "slack-messages",
			URL:  slack.MCPURL,
			Tool: "slack_search_public_and_private",
			Args: func(q Query) map[string]any {
				return map[string]any{"query": q.Text}
			},
		}},
		// https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server
		newCalendarProvider(google.CalendarMCPURL),
		// https://developers.google.com/workspace/gmail/api/reference/mcp
		newGmailProvider(google.MailMCPURL),
	}
}

// driveQuote quotes s as a string value in a Drive search query, which is
// single-quoted with backslash escapes.
func driveQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return "'" + s + "'"
}
