import { listMemories } from "@/server/fns/memories";
import { serverFnQueryOptions } from "./serverFn";

// Memories: what assistants have saved for the group, as the member can see.

export const memoriesQuery = serverFnQueryOptions(listMemories, {
  queryKey: ({ org }) => ["memories", org],
});
