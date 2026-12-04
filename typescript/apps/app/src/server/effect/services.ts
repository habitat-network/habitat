import { env as workerEnv } from "cloudflare:workers";
import type { OAuthClient } from "@atproto/oauth-client";
import type { DidString } from "@atproto/syntax";
import { Context, Effect, Layer } from "effect";
import { getDb, type Db } from "@/db";
import { createOAuthClient } from "@/server/oauth";
import type { AppSessionData } from "@/server/session";
import { DatabaseError, messageOf, NotSignedIn } from "./errors";

export { messageOf };

// The services every server-side Effect in the app can ask for. AppEnv and
// Database are built once per isolate from the Worker's bindings; OAuth once
// per request, as is anything else request-scoped (the session cookie, the
// signed-in member). Calls to PDSes go through Xrpc (../xrpc/client.ts).
// ./layers.ts composes them.

// AppEnv is the Worker's bindings and vars.
export class AppEnv extends Context.Service<AppEnv, Env>()("app/AppEnv") {
  static readonly layer = Layer.succeed(AppEnv, workerEnv);
}

// Database is the app's D1 database through drizzle.
export class Database extends Context.Service<Database, Db>()("app/Database") {
  static readonly layer = Layer.effect(
    Database,
    Effect.gen(function* () {
      return getDb(yield* AppEnv);
    }),
  );
}

// query runs a query against the app's D1 database. A query that fails
// fails with DatabaseError.
export const query = <A>(run: (db: Db) => Promise<A>) =>
  Database.use((db) =>
    Effect.tryPromise({
      try: () => run(db),
      catch: (cause) => new DatabaseError({ message: messageOf(cause), cause }),
    }),
  );

// OAuth is the app's atproto OAuth client of the Habitat instance, for
// signing in and out and for resolving identities the way sign-in does.
// Calls made as a signed-in session go through its UserHost or GroupHost
// instead (see Xrpc). It is request-scoped (see RequestLayer in
// ./layers.ts), and its client is only built when something uses it.
export interface OAuthService {
  readonly authorize: OAuthClient["authorize"];
  readonly callback: OAuthClient["callback"];
  readonly revoke: OAuthClient["revoke"];
  // identityResolver resolves a handle or DID the way sign-in does, so the
  // test bed's direct resolution (APP_HANDLE_RESOLVER) applies everywhere.
  readonly identityResolver: OAuthClient["identityResolver"];
}

export class OAuth extends Context.Service<OAuth, OAuthService>()("app/OAuth") {
  static readonly layer = Layer.effect(
    OAuth,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      let client: OAuthClient | undefined;
      const get = () => (client ??= createOAuthClient(env));
      return OAuth.of({
        authorize: (...args) => get().authorize(...args),
        callback: (...args) => get().callback(...args),
        revoke: (...args) => get().revoke(...args),
        get identityResolver() {
          return get().identityResolver;
        },
      });
    }),
  );
}

// CurrentSession is the request's session cookie: what runEffect (./run.ts)
// reads off the request before running a server function's Effect.
export class CurrentSession extends Context.Service<
  CurrentSession,
  {
    readonly data: AppSessionData;
    readonly update: (patch: Partial<AppSessionData>) => Effect.Effect<void>;
    readonly clear: Effect.Effect<void>;
  }
>()("app/CurrentSession") {}

// currentMember is the signed-in member's DID, failing with NotSignedIn when
// the request has no session.
export const currentMember = Effect.gen(function* () {
  const session = yield* CurrentSession;
  if (!session.data.did) return yield* new NotSignedIn();
  return session.data.did as DidString;
});
