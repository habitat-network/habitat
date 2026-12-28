import type { DidString } from "@atproto/syntax";
import { network } from "api";
import { Effect } from "effect";
import { deleteConnectedOrg, isConnectedOrg } from "@/db";
import { NOT_STOPPED } from "@/lib/connectors";
import {
  callConnectors,
  connectorsError,
  connectorsUrl,
} from "@/server/connectors";
import { OrgNotConnected } from "@/server/effect/errors";
import { AppEnv, query, OAuth } from "@/server/effect/services";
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

// stopConnectors stops every connector of org. What they mirrored stays, with
// its readers.
const stopConnectors = Effect.fn("stopConnectors")(function* (
  did: DidString,
  org: DidString,
) {
  if (!(yield* AppEnv).APP_CONNECTORS_URL) return;
  // Named, but by no web address: connectors may well run there.
  if (!(yield* connectorsUrl)) {
    return yield* connectorsError("unreachable", NOT_STOPPED);
  }
  yield* callConnectors(did, network.habitat.connector.stop.main, {
    body: { org },
  }).pipe(
    Effect.catchTag("ConnectorsError", (e) =>
      Effect.fail(
        // Trying again helps with anything but that.
        e.reason === "signIn" ? e : connectorsError(e.reason, NOT_STOPPED),
      ),
    ),
  );
});

// disconnectGroup takes org out of this app: it stops the group's connectors,
// revokes the group's one session and forgets the group as connected. The
// connectors come first, and if they can't be stopped nothing has changed: they
// would go on for a group that nobody can reach here. Only an admin may, since
// the connection serves every member; any admin may, so the group can be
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
  yield* stopConnectors(did, org);
  yield* Effect.tryPromise(() => oauth.revoke(org)).pipe(
    // A session that's already gone is what was asked for.
    Effect.catch((e) => Effect.logWarning("revoking group session failed", e)),
  );
  yield* query((db) => deleteConnectedOrg(db, org));
  yield* Effect.logInfo("group disconnected", { org, by: did });
});
