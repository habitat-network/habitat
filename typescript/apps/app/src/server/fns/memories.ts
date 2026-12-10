import { createServerFn } from "@tanstack/react-start";
import { memoriesFor, memoryAudiences, type MemoryAudience } from "@/db";
import { orgFn, orgInput, type OrgContext } from "@/server/effect/orgFn";
import { query } from "@/server/effect/services";
import { getProfiles } from "@/server/group/profile";

// Memories: notes that assistants connected over MCP save for the org. Each
// lives in a memory space shared with everyone in the org or with some of
// its members, and the list is the viewer's own: memoriesFor only returns
// what they can read. That query trusts its caller to have checked the
// viewer belongs to the org, which orgFn's gate does before the body runs;
// the viewer is the signed-in member, never an input.

export interface MemoryView {
  uri: string;
  title: string | null;
  content: string;
  client: string | null;
  createdAt: number;
  author: { did: string; handle?: string; displayName?: string };
  audience: MemoryAudience;
}

// memoryViews is the body of listMemories: the memories ctx.did can read in
// ctx.org, newest first, each with its author's profile and who can see it.
export function* memoryViews({ did, org }: OrgContext) {
  const rows = yield* query((db) => memoriesFor(db, did, org));
  const audiences = yield* query((db) =>
    memoryAudiences(db, [...new Set(rows.map((r) => r.spaceUri))]),
  );
  const profiles = yield* getProfiles(
    did,
    rows.map((r) => r.authorDid),
    org,
  );
  return rows.map((r): MemoryView => {
    const p = profiles.get(r.authorDid);
    return {
      uri: r.uri,
      title: r.title,
      content: r.content,
      client: r.client,
      createdAt: r.createdAt,
      author: {
        did: r.authorDid,
        handle: p?.handle,
        displayName: p?.displayName,
      },
      audience: audiences.get(r.spaceUri) ?? { kind: "private" },
    };
  });
}

// listMemories returns the memories the signed-in member can read in the
// group.
export const listMemories = createServerFn({ method: "GET" })
  .validator(orgInput())
  .handler(
    orgFn("memories.list", function* (ctx) {
      return { memories: yield* memoryViews(ctx) };
    }),
  );
