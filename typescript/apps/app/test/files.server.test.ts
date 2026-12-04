import type { DidString, SpaceRefString } from "@atproto/syntax";
import { Effect, Layer } from "effect";
import { describe, expect, it, vi } from "vitest";
import { Xrpc } from "@/server/xrpc/client";
import { fakeTransport } from "./fakeTransport";

const { deleteRecordIndexed } = vi.hoisted(() => ({
  deleteRecordIndexed: vi.fn(),
}));
vi.mock("../src/server/index/writes", () => ({
  deleteRecordIndexed,
  putRecordIndexed: vi.fn(),
}));

import { deleteFileRecord } from "@/server/files/files.server";
import { FILE_COLLECTION } from "@/server/files/sink";

const ORG = "did:web:org.example" as DidString;

// The writes are made as the group: a client from the Xrpc service, which
// never reaches a transport here (the indexed writes are mocked).
const runWithXrpc = <A, E>(effect: Effect.Effect<A, E, Xrpc>) =>
  Effect.runPromise(
    effect.pipe(
      Effect.provide(
        Xrpc.layer.pipe(Layer.provide(fakeTransport(() => new Response()))),
      ),
    ),
  );
const SPACE = `at:space/${ORG}/network.habitat.drop/3kfile` as SpaceRefString;

describe("deleteFileRecord", () => {
  it("deletes the file record from the org's repo through the group's stream", async () => {
    deleteRecordIndexed.mockReturnValueOnce(Effect.succeed({ indexed: true }));
    await runWithXrpc(deleteFileRecord(ORG, SPACE));
    expect(deleteRecordIndexed).toHaveBeenCalledWith(
      ORG,
      expect.objectContaining({ did: ORG }),
      {
        space: SPACE,
        repo: ORG,
        collection: FILE_COLLECTION,
        rkey: "self",
      },
    );
  });

  it("surfaces a failed delete", async () => {
    deleteRecordIndexed.mockReturnValueOnce(
      Effect.fail(new Error("SpaceNotFound")),
    );
    await expect(runWithXrpc(deleteFileRecord(ORG, SPACE))).rejects.toThrow();
  });
});
