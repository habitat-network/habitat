import { createServerFn } from "@tanstack/react-start";
import { orgFn, orgInput } from "@/server/effect/orgFn";
import { memoryViews } from "@/server/memories/views";

// memoryViews lives in a server-only module: an export of this file stays in
// the client bundle, and it would pull the Worker-only services module in.
export type { MemoryView } from "@/server/memories/views";

// listMemories returns the memories the signed-in member can read in the
// group.
export const listMemories = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("memories.list", function* (ctx) {
      return { memories: yield* memoryViews(ctx) };
    }),
  );
