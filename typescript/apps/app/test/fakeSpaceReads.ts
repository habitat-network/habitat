import { Effect, Layer } from "effect";
import { SpaceReads, type SpaceReadsService } from "@/server/spaceReads";

// fakeSpaceReads stands in for reads of space repos at their own hosts
// (src/server/spaceReads.ts): every repo is empty unless a test says
// otherwise.
export function fakeSpaceReads(reads: Partial<SpaceReadsService> = {}) {
  return Layer.succeed(
    SpaceReads,
    SpaceReads.of({
      getRecord: () => Effect.succeed(undefined),
      listRecords: () => Effect.succeed([]),
      listWriters: () => Effect.succeed([]),
      getBlob: () => Effect.die(new Error("fakeSpaceReads: no blobs")),
      ...reads,
    }),
  );
}
