package mcpgateway

import (
	"errors"

	"github.com/habitat-network/habitat/internal/credentials"
)

// Preset names a known MCP connector. Adding one uses the connector's fixed
// URL and auth type, and for an OAuth connector the client pear holds for it,
// which is shared by every org, so the admin supplies none of them.
type Preset string

const (
	PresetGoogleDrive    Preset = "google-drive"
	PresetGoogleCloud    Preset = "google-cloud"
	PresetGoogleCalendar Preset = "google-calendar"
	PresetGmail          Preset = "gmail"
	PresetSlack          Preset = "slack"
	PresetGitHub         Preset = "github"
)

// The credentials store apps OAuth presets use: one Google client serves every
// Google preset.
const (
	AppGoogle credentials.PresetID = "google"
	AppSlack  credentials.PresetID = "slack"
)

// CredentialsApp is the credentials store app p's integration names, or "" for
// a preset with none (a token preset, or an unknown one).
func (p Preset) CredentialsApp() credentials.PresetID {
	return presetServers[p].App
}

// presetServers are the fixed parts of each preset. None of these providers
// support Dynamic Client Registration, so each OAuth preset needs a client
// that pear's operator pre-registers (see PresetClient).
var presetServers = map[Preset]struct {
	URL      string
	AuthType AuthType
	// App is pear's app in the credentials store (credentials.PresetID) that
	// an OAuth preset's integration names; "" for a token preset.
	App credentials.PresetID
}{
	// https://developers.google.com/workspace/drive/api/guides/configure-mcp-server
	PresetGoogleDrive: {
		URL:      "https://drivemcp.googleapis.com/mcp/v1",
		AuthType: AuthTypeOAuth,
		App:      AppGoogle,
	},
	// https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server
	PresetGoogleCalendar: {
		URL:      "https://calendarmcp.googleapis.com/mcp/v1",
		AuthType: AuthTypeOAuth,
		App:      AppGoogle,
	},
	// https://developers.google.com/workspace/gmail/api/reference/mcp
	PresetGmail: {
		URL:      "https://gmailmcp.googleapis.com/mcp/v1",
		AuthType: AuthTypeOAuth,
		App:      AppGoogle,
	},
	// https://docs.slack.dev/ai/slack-mcp-server/
	// https://docs.cloud.google.com/sdk/use-gcloud-mcp. Its authorization
	// server is Google's, so pear uses the same OAuth client as Google Drive.
	PresetGoogleCloud: {
		URL:      "https://cloudcli.googleapis.com/mcp",
		AuthType: AuthTypeOAuth,
		App:      AppGoogle,
	},
	// https://docs.slack.dev/ai/slack-mcp-server/
	PresetSlack: {URL: "https://mcp.slack.com/mcp", AuthType: AuthTypeOAuth, App: AppSlack},
	// https://github.com/github/github-mcp-server. Each host app needs its
	// own OAuth or GitHub App, so members use personal access tokens instead.
	PresetGitHub: {URL: "https://api.githubcopilot.com/mcp/", AuthType: AuthTypeToken},
}

// PresetClient is the OAuth client pear holds for a Preset, pre-registered
// with the provider with pear's MCP OAuth callback as its redirect URI.
type PresetClient struct {
	ID     string
	Secret string
}

// WithPresetClients gives the store the OAuth clients for its presets. A
// preset with no client (or an empty ID) can't be added.
func WithPresetClients(clients map[Preset]PresetClient) Option {
	return func(s *store) { s.presetClients = clients }
}

// Option configures optional behavior of a Store.
type Option func(*store)

var (
	// ErrUnknownPreset is returned when adding a server with a preset that
	// pear doesn't know.
	ErrUnknownPreset = errors.New("unknown mcp preset")
	// ErrPresetNotConfigured is returned when adding a known preset that
	// this pear has no OAuth client for.
	ErrPresetNotConfigured = errors.New("this mcp preset isn't configured on this server")
	// ErrPresetConflict is returned when a preset is combined with fields it
	// sets itself.
	ErrPresetConflict = errors.New(
		"a preset can't be combined with url, auth type, client id or client secret",
	)
)

// applyPreset fills ns's URL, auth type and client from its preset, if it
// has one, and returns the credentials store app the preset's integration
// names ("" for none).
func (s *store) applyPreset(ns *NewServer) (credentials.PresetID, error) {
	if ns.Preset == "" {
		return "", nil
	}
	if ns.URL != "" || ns.AuthType != "" || ns.ClientID != "" || ns.ClientSecret != "" {
		return "", ErrPresetConflict
	}
	fixed, ok := presetServers[ns.Preset]
	if !ok {
		return "", ErrUnknownPreset
	}
	ns.URL, ns.AuthType = fixed.URL, fixed.AuthType
	if fixed.AuthType != AuthTypeOAuth {
		return "", nil
	}
	client := s.presetClients[ns.Preset]
	if client.ID == "" {
		return "", ErrPresetNotConfigured
	}
	ns.ClientID, ns.ClientSecret = client.ID, client.Secret
	return fixed.App, nil
}

// PresetURL returns the fixed URL of a known preset's server, or "" for an
// unknown preset.
func PresetURL(p Preset) string {
	return presetServers[p].URL
}
