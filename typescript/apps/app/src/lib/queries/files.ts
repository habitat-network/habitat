import { listFiles } from "@/server/fns/files";
import { serverFnQueryOptions } from "./serverFn";

// Files: a group's uploads.
// Query options are shared between route loaders (which ensure them) and
// the components that read them, so both use the same cache entries.

export const filesQuery = serverFnQueryOptions(listFiles, {
  queryKey: ({ org }) => ["files", org],
});
