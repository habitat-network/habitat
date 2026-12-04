import { listApps } from "@/server/fns/apps";
import { serverFnQueryOptions } from "./serverFn";

// Apps: code a group has deployed.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const appsQuery = serverFnQueryOptions(listApps, {
  queryKey: ({ org }) => ["apps", org],
});
