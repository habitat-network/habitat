import { DateTime, Effect } from "effect";
import type { LexValue } from "@atproto/lex";
import type { DidString, SpaceRefString } from "@atproto/syntax";
import type { AppBundle } from "@/lib/apps";
import { deleteRecordIndexed, putRecordIndexed } from "../index/writes";
import { Xrpc } from "../xrpc/client";
import { APP_COLLECTION } from "./sink";

// Calls the app makes against the Habitat instance to deploy Apps, each
// with the group's own session: an app belongs to the group, like a file.

// APP_SPACE_TYPE is the type of the space each deployed app lives in (see
// createGroupSpace).
export const APP_SPACE_TYPE = "network.habitat.apps";

// encodeBundle is the bytes a bundle is stored as. Keys are sorted so the
// same upload always makes the same blob (and so the same CID).
export function encodeBundle(bundle: AppBundle): Uint8Array {
  const modules: Record<string, string> = {};
  for (const path of Object.keys(bundle.modules).sort()) {
    modules[path] = bundle.modules[path];
  }
  return new TextEncoder().encode(JSON.stringify({ modules }));
}

// decodeBundle reads a stored bundle back.
export function decodeBundle(bytes: Uint8Array): AppBundle {
  const parsed = JSON.parse(new TextDecoder().decode(bytes)) as unknown;
  const modules = (parsed as { modules?: unknown })?.modules;
  if (!modules || typeof modules !== "object" || Array.isArray(modules)) {
    throw new Error("app bundle has no modules");
  }
  for (const value of Object.values(modules)) {
    if (typeof value !== "string") throw new Error("app bundle is malformed");
  }
  return { modules: modules as Record<string, string> };
}

export interface AppRecordInput {
  name: string;
  slug: string;
  description?: string;
  entrypoint: string;
  code: LexValue;
  version: number;
  compatibilityDate: string;
  createdBy?: string;
  updatedBy: DidString;
  createdAt?: string;
}

// putAppRecord writes an app's network.habitat.apps.app record into the
// org's repo in the app's space, and returns once the group's stream has
// indexed it into the apps table, so the runner serves the new version as
// soon as this returns.
export const putAppRecord = Effect.fn("putAppRecord")(function* (
  orgDid: DidString,
  space: SpaceRefString,
  app: AppRecordInput,
) {
  const xrpc = yield* Xrpc;
  const now = DateTime.formatIso(yield* DateTime.now);
  return yield* putRecordIndexed(orgDid, xrpc.asGroup(orgDid), {
    space,
    repo: orgDid,
    collection: APP_COLLECTION,
    rkey: "self",
    record: {
      $type: APP_COLLECTION,
      name: app.name,
      slug: app.slug,
      ...(app.description ? { description: app.description } : {}),
      entrypoint: app.entrypoint,
      code: app.code,
      version: app.version,
      compatibilityDate: app.compatibilityDate,
      createdBy: app.createdBy ?? app.updatedBy,
      updatedBy: app.updatedBy,
      createdAt: app.createdAt ?? now,
      updatedAt: now,
    },
  });
});

// deleteAppRecord removes an app's record, which takes it offline: the
// runner no longer finds it, and pear collects the unreferenced code blob.
export function deleteAppRecord(orgDid: DidString, space: SpaceRefString) {
  return Xrpc.use((xrpc) =>
    deleteRecordIndexed(orgDid, xrpc.asGroup(orgDid), {
      space,
      repo: orgDid,
      collection: APP_COLLECTION,
      rkey: "self",
    }),
  );
}
