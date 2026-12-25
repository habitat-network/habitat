import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { deleteConnectedOrg, isConnectedOrg } from "@/db";
import { OrgNotConnected } from "@/server/effect/errors";
import { query, OAuth } from "@/server/effect/services";
import { requireGroupAdmin } from "./access";

// Whether the app holds a group's own OAuth session: an admin connects it,
// and docs, files, apps and every write as the group need it.

// requireConnected fails with OrgNotConnected unless an admin has connected
// the group, i.e. the app holds the group's own OAuth session.
export const requireConnected = Effect.fn("requireConnected")(function* (
  org: string,
) {
  const connected = yield* query((db) => isConnectedOrg(db, org));
  if (!connected) return yield* new OrgNotConnected({ org });
});

// disconnectGroup takes org out of this app: it revokes the app's own session
// for the group and forgets the group as connected. The connectors' sessions
// (connectorSessions) are separate, and stay. Only an admin may, since the
// connection serves every member; any admin may, so the group can be
// reconnected when the one who connected it has left or lost the role.
export const disconnectGroup = Effect.fn("disconnectGroup")(function* (
  did: DidString,
  org: DidString,
) {
  const oauth = yield* OAuth;
  yield* requireGroupAdmin(
    did,
    org,
    "Only an admin of this group can disconnect it.",
  );
  yield* Effect.tryPromise(() => oauth.revoke(org)).pipe(
    // A session that's already gone is what was asked for.
    Effect.catch((e) => Effect.logWarning("revoking group session failed", e)),
  );
  yield* query((db) => deleteConnectedOrg(db, org));
  yield* Effect.logInfo("group disconnected", { org, by: did });
});
