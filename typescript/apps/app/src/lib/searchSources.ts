import type { network } from "api";
import {
  MCP_CONNECTORS,
  type McpConnector,
  mcpServerDisplay,
} from "@/lib/mcpConnectors";

type SearchBackend = network.habitat.mcp.search.Backend;
type McpServer = network.habitat.mcp.defs.Server;

// pear's search backends are Habitat's records ("records") or one search
// tool of one of the group's MCP servers ("mcp:<server id>/<provider id>",
// see mcpsearch in Go). The app maps each tool's provider id to the
// connector it belongs to (MCP_CONNECTORS[].searchTools), so results and
// filters can show the datasource they come from.

const RECORDS_BACKEND = "records";

// SourceDisplay is how to show a datasource: its name, its brand mark if it
// is a known connector, and the MCP server's id to link to its page.
export interface SourceDisplay {
  name: string;
  // An image URL, or null for none. Habitat's own records have none and
  // are drawn with a records icon by the caller (isRecords).
  icon: string | null;
  isRecords: boolean;
  server: string | null;
  description: string | null;
}

// SourceGroup is one datasource and the backends (one per search tool) that
// search it, in the order pear listed them.
export interface SourceGroup {
  id: string;
  display: SourceDisplay;
  backends: SearchBackend[];
}

// parseBackendId splits an MCP backend id into its server and provider ids,
// or returns null for any other backend.
export function parseBackendId(
  id: string,
): { server: string; provider: string } | null {
  const m = /^mcp:([^/]+)\/(.+)$/.exec(id);
  return m ? { server: m[1], provider: m[2] } : null;
}

// connectorForTool is the known connector whose search tool has this
// provider id.
export function connectorForTool(provider: string): McpConnector | null {
  return MCP_CONNECTORS.find((c) => c.searchTools?.[provider]) ?? null;
}

// backendLabel says what a backend finds within its datasource ("Messages"),
// falling back to the provider id for a tool the app doesn't know.
export function backendLabel(b: SearchBackend): string {
  if (b.id === RECORDS_BACKEND) return "Records";
  const parsed = parseBackendId(b.id);
  if (!parsed) return b.name;
  return (
    connectorForTool(parsed.provider)?.searchTools?.[parsed.provider] ??
    parsed.provider
  );
}

// groupBySource groups backends by their datasource, keeping the order in
// which each first appears. servers is the group's configured MCP servers,
// for their descriptions and the names of custom servers; it may be empty
// while they load.
export function groupBySource(
  backends: SearchBackend[],
  servers: McpServer[],
): SourceGroup[] {
  const groups = new Map<string, SourceGroup>();
  for (const b of backends) {
    const id = parseBackendId(b.id)?.server ?? b.id;
    let group = groups.get(id);
    if (!group) {
      group = { id, display: sourceDisplay(b, servers), backends: [] };
      groups.set(id, group);
    }
    group.backends.push(b);
  }
  return [...groups.values()];
}

function sourceDisplay(b: SearchBackend, servers: McpServer[]): SourceDisplay {
  const parsed = parseBackendId(b.id);
  if (!parsed) {
    return {
      name: b.id === RECORDS_BACKEND ? "Habitat" : b.name,
      icon: null,
      isRecords: b.id === RECORDS_BACKEND,
      server: null,
      description: null,
    };
  }
  const server = servers.find((s) => s.id === parsed.server);
  const description = server?.description || null;
  const connector = connectorForTool(parsed.provider);
  if (connector) {
    return {
      name: connector.name,
      icon: `/connectors/${connector.icon}`,
      isRecords: false,
      server: parsed.server,
      description,
    };
  }
  const display = mcpServerDisplay(
    server ?? { id: parsed.server, name: parsed.server },
  );
  return {
    name: display.name,
    icon: display.icon,
    isRecords: false,
    server: parsed.server,
    description,
  };
}

// sourceStatus sums up a datasource's backends: pending while any is,
// failed (with the first failure) when none answered, otherwise ok.
export function sourceStatus(
  backends: SearchBackend[],
):
  | { status: "pending" }
  | { status: "ok"; count: number }
  | { status: "failed"; backend: SearchBackend } {
  if (backends.some((b) => b.status === "pending")) {
    return { status: "pending" };
  }
  const ok = backends.filter((b) => b.status === "ok");
  if (ok.length === 0 && backends.length > 0) {
    return { status: "failed", backend: backends[0] };
  }
  return { status: "ok", count: ok.reduce((n, b) => n + b.count, 0) };
}
