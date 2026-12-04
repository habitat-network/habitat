import { queryOptions } from "@tanstack/react-query";
import {
  FIVE_MINUTES_MS,
  ONE_HOUR_MS,
} from "@/integrations/tanstack-query/root-provider";
import {
  getOrgMcpUrl,
  listConnectedApps,
  listMcpServers,
  listMcpTools,
} from "@/server/fns/mcp";
import { serverFnQueryOptions } from "./serverFn";

// MCP: the group's servers and the apps a member has authorized.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const mcpServersQuery = serverFnQueryOptions(listMcpServers, {
  queryKey: ({ org }) => ["mcp", org],
});

export const orgMcpUrlQuery = serverFnQueryOptions(getOrgMcpUrl, {
  queryKey: ({ org }) => ["mcp", org, "url"],
  staleTime: ONE_HOUR_MS,
});

export const connectedAppsQuery = queryOptions({
  queryKey: ["connectedApps"],
  staleTime: FIVE_MINUTES_MS,
  queryFn: () => listConnectedApps(),
});

export const mcpToolsQuery = serverFnQueryOptions(listMcpTools, {
  queryKey: ({ org, id }) => ["mcp", org, id, "tools"],
  staleTime: FIVE_MINUTES_MS,
});
