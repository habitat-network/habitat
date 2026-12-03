import type { network } from "api";
import { MCP_CONNECTORS, mcpServerDisplay } from "@/lib/mcpConnectors";

type SearchBackend = network.habitat.mcp.search.Backend;
type SearchSource = network.habitat.mcp.search.Source;

// The records backend's source id (internal/search in Go).
const RECORDS_SOURCE = "records";

// SourceDisplay is how to show a search source (a datasource the group has
// configured): its name, its brand mark if it is a known connector, and the
// MCP server's id to link to its page.
export interface SourceDisplay {
  name: string;
  // An image URL, or null for none. Habitat's own records have none and
  // are drawn with the app's icon by the caller (isRecords).
  icon: string | null;
  isRecords: boolean;
  server: string | null;
  description: string | null;
}

// sourceDisplay formats a search source. pear reports the known connector
// a server is (matched by its URL), which picks the brand name and mark; any
// other server falls back to mcpServerDisplay's tidied name.
export function sourceDisplay(source: SearchSource): SourceDisplay {
  const description = source.description ?? null;
  if (source.id === RECORDS_SOURCE) {
    return {
      name: source.name,
      icon: null,
      isRecords: true,
      server: null,
      description,
    };
  }
  const server = source.server ?? null;
  const connector = source.connector
    ? MCP_CONNECTORS.find((c) => c.preset === source.connector)
    : undefined;
  if (connector) {
    return {
      name: connector.name,
      icon: `/connectors/${connector.icon}`,
      isRecords: false,
      server,
      description,
    };
  }
  const display = mcpServerDisplay({
    id: server ?? source.id,
    name: source.name,
  });
  return {
    name: display.name,
    icon: display.icon,
    isRecords: false,
    server,
    description,
  };
}

// SourceGroup is one source and the backends (one per search tool) that
// search it, in the order pear listed them.
export interface SourceGroup {
  source: SearchSource;
  display: SourceDisplay;
  backends: SearchBackend[];
}

// groupBySource groups backends by their source, keeping the order in which
// each source first appears.
export function groupBySource(backends: SearchBackend[]): SourceGroup[] {
  const groups = new Map<string, SourceGroup>();
  for (const b of backends) {
    // A pear older than sources reports none: treat each backend as its own.
    const source = b.source ?? { id: b.id, name: b.name };
    let group = groups.get(source.id);
    if (!group) {
      group = { source, display: sourceDisplay(source), backends: [] };
      groups.set(source.id, group);
    }
    group.backends.push(b);
  }
  return [...groups.values()];
}

// sourceStatus sums up a source's backends: pending while any is, failed
// (with the first failure) when none answered, otherwise ok.
export function sourceStatus(
  backends: SearchBackend[],
):
  | { status: "pending" }
  | { status: "ok"; count: number }
  | { status: "failed"; backend: SearchBackend } {
  if (backends.some((b) => b.status === "pending"))
    return { status: "pending" };
  const ok = backends.filter((b) => b.status === "ok");
  if (ok.length === 0 && backends.length > 0) {
    return { status: "failed", backend: backends[0] };
  }
  return { status: "ok", count: ok.reduce((n, b) => n + b.count, 0) };
}

// backendLabel is what a backend finds within its source ("Messages"),
// falling back to its name.
export function backendLabel(b: SearchBackend): string {
  return b.label ?? b.name;
}
