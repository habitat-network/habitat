import type { LexMap } from "@atproto/lex";
import type { DidString, NsidString, SpaceRefString } from "@atproto/syntax";
import { com } from "api";
import { Effect } from "effect";
import { GroupHosts } from "@/server/hosts/groupHosts";
import type { XrpcClient } from "@/server/xrpc/client";
import { spaceRecords } from "@/server/xrpc/records";

// Writes that return once the group's stream has indexed them, so D1
// reflects them with no optimistic update. The write is made with whichever
// client the caller names (the group, or a member); the wait is on the
// group's stream (GroupHost.awaitRecord). `indexed: false` means the write
// was made but not seen in time, or there was no stream: never an error.

// What identifies the record a write is made to.
export interface RecordTarget {
  space: SpaceRefString;
  repo: DidString;
  collection: NsidString;
  rkey: string;
}

// putRecordIndexed writes a record with writer and waits for it to be
// indexed.
export const putRecordIndexed = Effect.fn("index.putRecord")(function* (
  org: DidString,
  writer: XrpcClient,
  input: RecordTarget & { record: LexMap },
) {
  const { record, repo, collection, ...at } = input;
  const { uri, cid } = yield* spaceRecords(writer, repo).putRaw(
    collection,
    at,
    record,
  );
  const hosts = yield* GroupHosts;
  return { uri, cid, indexed: yield* hosts.awaitRecord(org, uri, cid) };
});

// deleteRecordIndexed deletes a record with writer and waits for the delete
// to be indexed. Deleting a record that isn't there is not an error, and
// produces no event to wait for.
export const deleteRecordIndexed = Effect.fn("index.deleteRecord")(function* (
  org: DidString,
  writer: XrpcClient,
  target: RecordTarget,
) {
  const found = yield* writer
    .call(com.atproto.space.getRecord.main, { params: target })
    .pipe(
      Effect.map(({ uri }) => uri),
      Effect.catchTag("HabitatError", (e) =>
        e.status === 404 || e.error === "RecordNotFound"
          ? Effect.succeed(undefined)
          : Effect.fail(e),
      ),
    );
  yield* writer.call(com.atproto.space.deleteRecord.main, { body: target });
  if (!found) return { indexed: true };
  const hosts = yield* GroupHosts;
  return { indexed: yield* hosts.awaitRecord(org, found, null) };
});
