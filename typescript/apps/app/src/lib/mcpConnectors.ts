import type { network } from "api";

// Known MCP connectors: servers Habitat knows how to configure, so admins
// only name them rather than fill in the generic custom server form. pear holds
// each connector's URL and OAuth client (see credentials.Provider in Go).
// To add a connector, add a provider with an MCP server in Go and the lexicon, then append an entry
// to MCP_CONNECTORS; the picker and form are rendered from this list.

export interface McpConnector {
  // Stable identifier for the connector, used as a React key.
  id: string;
  // Brand mark, an SVG file in public/connectors served at
  // /connectors/<file>; shown in the add-server picker.
  icon: string;
  // Display name in the picker and form.
  name: string;
  description: string;
  // Default server name, which doubles as the server's ID and tool namespace
  // (see SERVER_NAME_PATTERN in McpServersEditor). Editable by the admin.
  defaultName: string;
  // The ID of the credential provider pear adds this connector from. pear
  // owns the connector's URL, auth type and OAuth client, which is shared by
  // all orgs, so none of them are sent from here.
  preset: network.habitat.mcp.addServer.$InputBody["preset"];
  // How each member connects afterward: signing in with OAuth, or adding their
  // own access token (mcpgateway.AuthType in Go).
  memberAuth: "oauth" | "token";
  // Link to the provider's own documentation.
  docsUrl: string;
  // The connector's search tools that pear searches, by their provider id
  // (mcpsearch.ProviderID in Go, the part after the "/" in a search
  // backend's id), with what each finds.
  searchTools?: Record<string, string>;
}

export const MCP_CONNECTORS: McpConnector[] = [
  {
    id: "google-drive",
    icon: "google-drive.svg",
    preset: "drive.google.com",
    searchTools: { "google-drive-files": "Files" },
    memberAuth: "oauth",
    name: "Google Drive",
    description: "Search and read files in each member's Google Drive.",
    defaultName: "google-drive",
    docsUrl:
      "https://developers.google.com/workspace/drive/api/guides/configure-mcp-server",
  },
  {
    id: "google-cloud",
    icon: "google-cloud.svg",
    preset: "cloud.google.com",
    memberAuth: "oauth",
    name: "Google Cloud",
    description:
      "Run gcloud commands against each member's Google Cloud projects.",
    defaultName: "google-cloud",
    docsUrl: "https://docs.cloud.google.com/sdk/use-gcloud-mcp",
  },
  {
    id: "google-calendar",
    icon: "google-calendar.svg",
    preset: "calendar.google.com",
    searchTools: { "google-calendar-events": "Events" },
    memberAuth: "oauth",
    name: "Google Calendar",
    description: "Search and read events in each member's Google Calendar.",
    defaultName: "google-calendar",
    docsUrl:
      "https://developers.google.com/workspace/calendar/api/guides/configure-mcp-server",
  },
  {
    id: "gmail",
    icon: "gmail.svg",
    preset: "mail.google.com",
    searchTools: { "gmail-threads": "Emails" },
    memberAuth: "oauth",
    name: "Gmail",
    description: "Search and read email in each member's Gmail.",
    defaultName: "gmail",
    docsUrl: "https://developers.google.com/workspace/gmail/api/reference/mcp",
  },
  {
    id: "slack",
    icon: "slack.svg",
    preset: "slack.com",
    searchTools: { "slack-messages": "Messages" },
    memberAuth: "oauth",
    name: "Slack",
    description: "Search and read messages, channels, and files in Slack.",
    defaultName: "slack",
    docsUrl: "https://docs.slack.dev/ai/slack-mcp-server/",
  },
  {
    id: "github",
    icon: "github.svg",
    preset: "github.com",
    memberAuth: "token",
    name: "GitHub",
    description: "Work with repositories, issues, and pull requests on GitHub.",
    defaultName: "github",
    docsUrl: "https://github.com/github/github-mcp-server",
  },
];

// McpServerDisplay is how to show a server: a formatted name, and the
// connector's brand mark when the server is a known one.
export interface McpServerDisplay {
  name: string;
  icon: string | null;
  connector: McpConnector | null;
}

// mcpServerDisplay formats a server for display. A server added from a known
// connector (its id or name is the connector's) takes the connector's name
// and icon; any other server gets its id tidied up ("my-server" becomes "My
// Server") and no icon.
export function mcpServerDisplay(server: {
  id: string;
  name: string;
}): McpServerDisplay {
  const keys = [server.id, server.name].map((k) => k.toLowerCase());
  const connector =
    MCP_CONNECTORS.find(
      (c) => keys.includes(c.id) || keys.includes(c.defaultName),
    ) ?? null;
  if (connector) {
    return {
      name: connector.name,
      icon: `/connectors/${connector.icon}`,
      connector,
    };
  }
  const name = server.name
    .split(/[-_\s]+/)
    .filter(Boolean)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(" ");
  return { name: name || server.id, icon: null, connector: null };
}

// providerConnectionName names the credential connection that disconnecting
// server removes, or null for a custom server, whose disconnect only drops
// its own tokens. The server's provider decides this, not its name: a Slack
// server called "team-chat" still holds the member's Slack connection. A
// provider with no connector here is named by its ID.
export function providerConnectionName(server: {
  provider?: string;
}): string | null {
  if (!server.provider) return null;
  return (
    MCP_CONNECTORS.find((c) => c.preset === server.provider)?.name ??
    server.provider
  );
}

// sortMcpServers puts servers the member hasn't connected first, keeping the
// given order otherwise.
export function sortMcpServers<T extends { connected: boolean }>(
  servers: T[],
): T[] {
  return [...servers].sort((a, b) => Number(a.connected) - Number(b.connected));
}

// How members sign in to a server, by its authType.
export const AUTH_LABELS: Record<string, string> = {
  oauth: "Each member signs in",
  token: "Each member adds a token",
  manual: "No sign-in needed",
};

// serverUrlError says why url can't be a custom server's endpoint, or null if
// it can: pear only takes an absolute http or https URL.
export function serverUrlError(url: string): string | null {
  let parsed: URL;
  try {
    parsed = new URL(url.trim());
  } catch {
    return "Enter a full URL, like https://example.com/mcp.";
  }
  if (
    (parsed.protocol !== "https:" && parsed.protocol !== "http:") ||
    !parsed.hostname
  ) {
    return "The URL must start with https:// or http://.";
  }
  return null;
}
