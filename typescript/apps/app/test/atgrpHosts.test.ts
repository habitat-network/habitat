import { env } from "cloudflare:workers";
import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll } from "vitest";
import { AppEnv, OAuth, type OAuthService } from "@/server/effect/services";
import { AtgrpHosts } from "@/server/xrpc/atgrpHosts";

// Where a group's org.atgrp methods are proxied: the #atgrp service of the
// host its DID document names as its PDS.

const PEAR_GROUP = "did:plc:peargroup" as DidString;
const OUTSIDE_GROUP = "did:plc:outsidegroup" as DidString;
const NO_PDS_GROUP = "did:plc:nopds" as DidString;
const GROUP_HOST = "https://groups.example";

const docs: Record<string, unknown> = {
  [PEAR_GROUP]: docFor(PEAR_GROUP, env.APP_HABITAT_URL),
  [OUTSIDE_GROUP]: docFor(OUTSIDE_GROUP, GROUP_HOST),
  [NO_PDS_GROUP]: { id: NO_PDS_GROUP, service: [] },
};

function docFor(did: string, pds: string) {
  return {
    id: did,
    service: [
      {
        id: "#atproto_pds",
        type: "AtprotoPersonalDataServer",
        serviceEndpoint: pds,
      },
    ],
  };
}

let described = 0;
const server = setupServer(
  http.get(`${GROUP_HOST}/xrpc/com.atproto.server.describeServer`, () => {
    described++;
    return HttpResponse.json({
      did: "did:web:groups.example",
      availableUserDomains: [],
    });
  }),
);
beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterEach(() => {
  server.resetHandlers();
  described = 0;
});
afterAll(() => server.close());

const oauth = Layer.succeed(
  OAuth,
  OAuth.of({
    identityResolver: {
      resolve: async (did: string) => ({ did, didDoc: docs[did] }),
    },
  } as unknown as OAuthService),
);

const layer = AtgrpHosts.layer.pipe(
  Layer.provide(oauth),
  Layer.provide(Layer.succeed(AppEnv, env as Env)),
);

describe("AtgrpHosts", () => {
  it.effect("names the instance for a group it hosts, without asking", () =>
    Effect.gen(function* () {
      const service = yield* (yield* AtgrpHosts).serviceOf(PEAR_GROUP);
      assert.strictEqual(
        service,
        `did:web:${new URL(env.APP_HABITAT_URL).host}#atgrp`,
      );
      assert.strictEqual(described, 0);
    }).pipe(Effect.provide(layer)),
  );

  it.effect("names an outside group's own host, as it describes itself", () =>
    Effect.gen(function* () {
      const hosts = yield* AtgrpHosts;
      assert.strictEqual(
        yield* hosts.serviceOf(OUTSIDE_GROUP),
        "did:web:groups.example#atgrp",
      );
      // Remembered: a second join doesn't ask again.
      yield* hosts.serviceOf(OUTSIDE_GROUP);
      assert.strictEqual(described, 1);
    }).pipe(Effect.provide(layer)),
  );

  it.effect("fails when the group names no PDS", () =>
    Effect.gen(function* () {
      const error = yield* (yield* AtgrpHosts)
        .serviceOf(NO_PDS_GROUP)
        .pipe(Effect.flip);
      assert.strictEqual(error._tag, "HabitatError");
      assert.match(error.message, /names no PDS/);
    }).pipe(Effect.provide(layer)),
  );
});
