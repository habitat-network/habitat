import type { Service } from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { Cache, Context, Duration, Effect, Exit, Layer, Schema } from "effect";
import { AppEnv, OAuth } from "@/server/effect/services";
import { HabitatError, messageOf } from "./errors";

// AtgrpHosts finds where a group's org.atgrp methods are served: the
// `#atgrp` service of the group's host. A member reaches it through their own
// PDS, which signs the call as them (service auth) and forwards it there
// (Atproto-Proxy), as the Atmosphere Groups spec has personal actions such
// as requestJoin and leaveGroup do.
//
// The group's host is the PDS its DID document names (`#atproto_pds`), and
// the host's own DID is what that host says it is (describeServer), as
// group-host's join-a-group example finds it. A group the Habitat instance
// hosts is answered without asking: pear names itself as its groups' PDS and
// serves no describeServer.
export class AtgrpHosts extends Context.Service<
  AtgrpHosts,
  {
    readonly serviceOf: (
      org: DidString,
    ) => Effect.Effect<Service, HabitatError>;
  }
>()("app/AtgrpHosts") {
  static readonly layer = Layer.effect(
    AtgrpHosts,
    Effect.gen(function* () {
      const env = yield* AppEnv;
      const oauth = yield* OAuth;
      const habitat = new URL(env.APP_HABITAT_URL);
      const instance = `did:web:${habitat.host}#atgrp` as Service;

      const fail = (org: DidString, message: string, status = 0) =>
        new HabitatError({
          nsid: "com.atproto.server.describeServer",
          status,
          message: `could not find the group host of ${org}: ${message}`,
        });

      const lookup = Effect.fn("AtgrpHosts.lookup")(function* (org: DidString) {
        const identity = yield* Effect.tryPromise({
          try: () => oauth.identityResolver.resolve(org),
          catch: (cause) => fail(org, messageOf(cause)),
        });
        const pds = pdsOf(org, identity.didDoc);
        if (!pds) return yield* fail(org, "its DID document names no PDS");
        if (pds.origin === habitat.origin) return instance;
        const res = yield* Effect.tryPromise({
          try: () =>
            fetch(new URL("/xrpc/com.atproto.server.describeServer", pds), {
              headers: { accept: "application/json" },
              redirect: "manual",
            }),
          catch: (cause) => fail(org, messageOf(cause)),
        });
        if (!res.ok)
          return yield* fail(
            org,
            `describeServer answered ${res.status}`,
            res.status,
          );
        const body = yield* Effect.tryPromise({
          try: () => res.json(),
          catch: (cause) => fail(org, messageOf(cause), res.status),
        });
        const described = yield* Schema.decodeUnknownEffect(Described)(
          body,
        ).pipe(
          Effect.mapError(() =>
            fail(org, "describeServer named no DID", res.status),
          ),
        );
        return `${described.did}#atgrp` as Service;
      });

      // A group rarely moves host: remember the answer for a while, never a
      // failure.
      const cache = yield* Cache.makeWith(lookup, {
        capacity: 1_000,
        timeToLive: (exit) =>
          Exit.isSuccess(exit) ? Duration.minutes(10) : Duration.zero,
      });
      return AtgrpHosts.of({
        serviceOf: (org) => Cache.get(cache, org),
      });
    }),
  );
}

const Described = Schema.Struct({ did: Schema.String });

// pdsOf is the `#atproto_pds` endpoint of a DID document, as a URL.
function pdsOf(did: string, doc: unknown): URL | undefined {
  const services = (doc as { service?: unknown } | undefined)?.service;
  if (!Array.isArray(services)) return undefined;
  const pds = services.find(
    (s): s is { serviceEndpoint: unknown } =>
      typeof s === "object" &&
      s !== null &&
      ((s as { id?: unknown }).id === "#atproto_pds" ||
        (s as { id?: unknown }).id === `${did}#atproto_pds`),
  );
  if (typeof pds?.serviceEndpoint !== "string") return undefined;
  try {
    return new URL(pds.serviceEndpoint);
  } catch {
    return undefined;
  }
}
