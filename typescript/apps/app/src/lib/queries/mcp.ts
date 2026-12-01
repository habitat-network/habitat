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

// MCP: the group's servers and the apps a member has authorized.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const mcpServersQuery = (org: string) =>
  queryOptions({
    queryKey: ["mcp", org],
    queryFn: () => listMcpServers({ data: { org } }),
  });

export const orgMcpUrlQuery = (org: string) =>
  queryOptions({
    queryKey: ["mcp", org, "url"],
    staleTime: ONE_HOUR_MS,
    queryFn: () => getOrgMcpUrl({ data: { org } }),
  });

export const connectedAppsQuery = queryOptions({
  queryKey: ["connectedApps"],
  staleTime: FIVE_MINUTES_MS,
  queryFn: () => listConnectedApps(),
});

export const mcpToolsQuery = (org: string, id: string) =>
  queryOptions({
    queryKey: ["mcp", org, id, "tools"],
    staleTime: FIVE_MINUTES_MS,
    queryFn: () => listMcpTools({ data: { org, id } }),
  });
