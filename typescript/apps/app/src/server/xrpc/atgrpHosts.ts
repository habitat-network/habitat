import type { Service } from "@atproto/lex";
import type { DidString } from "@atproto/syntax";
import { Clock, Context, Duration, Effect, Layer, Schema } from "effect";
import { OAuth } from "@/server/effect/services";
import type { XrpcClient } from "./client";
import { HabitatError, messageOf } from "./errors";

// GroupServer is where a group is hosted.
export interface GroupServer {
  // The host's origin, which serves the group's MCP endpoint and pages.
  readonly origin: string;
  // The host's `#atgrp` service, which serves org.atgrp.* and
  // network.habitat.* for the group. A session reaches it through its own
  // PDS, which signs the call (service auth) and forwards it there
  // (Atproto-Proxy).
  readonly service: Service;
}

// AtgrpHosts finds the server that hosts a group. Any host may: the app is
// not tied to one Habitat instance.
//
// The group's host is the PDS its DID document names (`#atproto_pds`), and
// the host's own DID is what that host says it is (describeServer), as
// group-host's join-a-group example finds it. pear serves no
// describeServer: a host without one is the did:web of its hostname.
export class AtgrpHosts extends Context.Service<
  AtgrpHosts,
  {
    readonly hostOf: (
      org: DidString,
    ) => Effect.Effect<GroupServer, HabitatError>;
  }
>()("app/AtgrpHosts") {
  static readonly layer = Layer.effect(
    AtgrpHosts,
    Effect.gen(function* () {
      const oauth = yield* OAuth;

      // Status 0 (unavailable) whatever went wrong: a 4xx here would read as
      // the host refusing the call that needed it.
      const fail = (org: DidString, message: string) =>
        new HabitatError({
          nsid: "com.atproto.server.describeServer",
          status: 0,
          message: `could not find the group host of ${org}: ${message}`,
        });

      const lookup = Effect.fn("AtgrpHosts.lookup")(function* (org: DidString) {
        const identity = yield* Effect.tryPromise({
          try: () => oauth.identityResolver.resolve(org),
          catch: (cause) => fail(org, messageOf(cause)),
        });
        const pds = pdsOf(org, identity.didDoc);
        if (!pds) return yield* fail(org, "its DID document names no PDS");
        const { origin } = pds;
        const res = yield* Effect.tryPromise({
          try: () =>
            fetch(new URL("/xrpc/com.atproto.server.describeServer", pds), {
              headers: { accept: "application/json" },
              redirect: "manual",
            }),
          catch: (cause) => fail(org, messageOf(cause)),
        });
        if (res.status === 404) {
          const did = `did:web:${encodeURIComponent(pds.host)}`;
          return { origin, service: `${did}#atgrp` as Service };
        }
        if (!res.ok)
          return yield* fail(org, `describeServer answered ${res.status}`);
        const body = yield* Effect.tryPromise({
          try: () => res.json(),
          catch: (cause) => fail(org, messageOf(cause)),
        });
        const { did } = yield* Schema.decodeUnknownEffect(Described)(body).pipe(
          Effect.mapError(() => fail(org, "describeServer named no DID")),
        );
        return { origin, service: `${did}#atgrp` as Service };
      });

      return AtgrpHosts.of({
        hostOf: Effect.fn("AtgrpHosts.hostOf")(function* (org) {
          const now = yield* Clock.currentTimeMillis;
          const known = hosts.get(org);
          if (known && known.until > now) return known.host;
          const host = yield* lookup(org);
          hosts.set(org, { host, until: now + REMEMBER });
          return host;
        }),
      });
    }),
  );
}

// A group rarely moves host, and most calls need it: found hosts are
// remembered for the isolate. Only answers are kept, never a lookup in
// flight, which one request can't wait on for another (see RequestLayer).
const REMEMBER = Duration.toMillis("10 minutes");
const hosts = new Map<string, { host: GroupServer; until: number }>();

// atHost is client with its calls forwarded to org's host, which serves
// network.habitat.* and org.atgrp.*. A call names its group in its params or
// body too.
export const atHost = Effect.fn("atHost")(function* (
  client: XrpcClient,
  org: DidString,
) {
  const { service } = yield* (yield* AtgrpHosts).hostOf(org);
  return client.via(service);
});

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
