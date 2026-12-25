import type { DidString } from "@atproto/syntax";
import { Effect } from "effect";
import { deleteConnectedOrg, isConnectedOrg } from "@/db";
import { OrgNotConnected } from "@/server/effect/errors";
import { ALL_CONNECTORS } from "@/server/connectors/catalog";
import { HOSTED } from "@/server/connectors/host";
import { AppEnv, messageOf, query, OAuth } from "@/server/effect/services";
import { connectorSessions, createConnectorOAuthClient } from "@/server/oauth";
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

// endConnectors ends every connector's session for org, those the deployment no
// longer runs among them, and stops the connectors there. What they mirrored
// stays, with its readers. A session that can't be revoked is forgotten all the
// same, and a connector that can't be stopped is left without a session.
export const endConnectors = Effect.fn("endConnectors")(function* (
  org: DidString,
) {
  const env = yield* AppEnv;
  yield* Effect.forEach(
    ALL_CONNECTORS,
    ({ id }) => {
      const attempt = (what: string, call: () => Promise<unknown>) =>
        Effect.tryPromise(call).pipe(
          Effect.catch((e) =>
            Effect.logWarning(`${what} failed`, {
              org,
              connector: id,
              error: messageOf(e.cause),
            }),
          ),
        );
      return Effect.all(
        [
          attempt("stopping a connector", async () =>
            (await HOSTED[id]()).stop(env, org),
          ),
          attempt("revoking a connector's session", () =>
            createConnectorOAuthClient(env, id).revoke(org),
          ),
        ],
        { concurrency: "unbounded", discard: true },
      );
    },
    { concurrency: "unbounded", discard: true },
  );
  yield* query(() =>
    Promise.all(
      ALL_CONNECTORS.map(({ id }) => connectorSessions(env, id).del(org)),
    ),
  );
});

// disconnectGroup takes org out of this app: it revokes the app's own session
// for the group and each connector's, and forgets the group as connected. Only
// an admin may, since the connection serves every member; any admin may, so the
// group can be reconnected when the one who connected it has left or lost the
// role.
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
  yield* endConnectors(org);
  yield* query((db) => deleteConnectedOrg(db, org));
  yield* Effect.logInfo("group disconnected", { org, by: did });
});
