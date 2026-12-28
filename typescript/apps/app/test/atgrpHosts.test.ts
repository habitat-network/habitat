import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { TestClock } from "effect/testing";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { afterAll, afterEach, beforeAll } from "vitest";
import { OAuth, type OAuthService } from "@/server/effect/services";
import { AtgrpHosts } from "@/server/xrpc/atgrpHosts";
import { isRefusal } from "@/server/xrpc/errors";

// Where a group is hosted: the PDS its DID document names, whichever pear or
// other group host that is.

const PEAR_GROUP = "did:plc:peargroup" as DidString;
const OUTSIDE_GROUP = "did:plc:outsidegroup" as DidString;
const NO_PDS_GROUP = "did:plc:nopds" as DidString;
const BROKEN_GROUP = "did:plc:brokenhost" as DidString;
const PEAR = "https://pear.customer.example";
const GROUP_HOST = "https://groups.example";
const BROKEN_HOST = "https://broken.example";

const docs: Record<string, unknown> = {
  [PEAR_GROUP]: docFor(PEAR_GROUP, PEAR),
  [OUTSIDE_GROUP]: docFor(OUTSIDE_GROUP, GROUP_HOST),
  [BROKEN_GROUP]: docFor(BROKEN_GROUP, BROKEN_HOST),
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
  // pear serves no describeServer.
  http.get(
    `${PEAR}/xrpc/com.atproto.server.describeServer`,
    () => new HttpResponse("404 page not found", { status: 404 }),
  ),
  http.get(
    `${BROKEN_HOST}/xrpc/com.atproto.server.describeServer`,
    () => new HttpResponse(null, { status: 403 }),
  ),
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

// Built afresh for each run, as a request's services are.
const run = <A, E>(effect: Effect.Effect<A, E, AtgrpHosts>) =>
  effect.pipe(
    Effect.provide(Layer.fresh(AtgrpHosts.layer.pipe(Layer.provide(oauth)))),
  );
const hostOf = (org: DidString) => run(AtgrpHosts.use((h) => h.hostOf(org)));

describe("AtgrpHosts", () => {
  it.effect("names a pear other than the instance by its hostname", () =>
    Effect.gen(function* () {
      assert.deepStrictEqual(yield* hostOf(PEAR_GROUP), {
        origin: PEAR,
        service: "did:web:pear.customer.example#atgrp",
      });
    }),
  );

  it.effect("names a group host as it describes itself, and remembers it", () =>
    Effect.gen(function* () {
      const host = {
        origin: GROUP_HOST,
        service: "did:web:groups.example#atgrp",
      } as const;
      assert.deepStrictEqual(yield* hostOf(OUTSIDE_GROUP), host);
      // Another request doesn't ask again, until the answer is old.
      assert.deepStrictEqual(yield* hostOf(OUTSIDE_GROUP), host);
      assert.strictEqual(described, 1);
      yield* TestClock.adjust("11 minutes");
      yield* hostOf(OUTSIDE_GROUP);
      assert.strictEqual(described, 2);
    }),
  );

  it.effect("fails when the group names no PDS", () =>
    Effect.gen(function* () {
      const error = yield* Effect.flip(hostOf(NO_PDS_GROUP));
      assert.strictEqual(error._tag, "HabitatError");
      assert.match(error.message, /names no PDS/);
    }),
  );

  // Callers read a 4xx as the host refusing the call: no access.
  it.effect("reports a host that won't describe itself as unavailable", () =>
    Effect.gen(function* () {
      const error = yield* Effect.flip(hostOf(BROKEN_GROUP));
      assert.strictEqual(error.status, 0);
      assert.isFalse(isRefusal(error));
    }),
  );
});
