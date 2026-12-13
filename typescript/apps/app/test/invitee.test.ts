import type { DidString } from "@atproto/syntax";
import { assert, describe, it } from "@effect/vitest";
import { Effect, Layer } from "effect";
import { OAuth, type OAuthService } from "@/server/effect/services";
import { resolveInvitee } from "@/server/group/invitee";
import { bodyOf, FakePear, nsidOf } from "./fakeGroup";
import { fakeXrpc } from "./fakeXrpc";

// Who an invite is for: an email's identity comes from the group's host, and
// a handle or DID from the resolver sign-in uses.

const ORG = "did:web:org.example" as DidString;
const SAM = "did:web:sam.org.example" as DidString;
const ALICE = "did:plc:alice" as DidString;
const PROVISION = "network.habitat.emaildomain.provisionMember";

// invite resolves typed, with provisionMember answered by answer.
const invite = Effect.fn(function* (
  typed: string,
  answer: () => Response = () => Response.json({ did: SAM }),
) {
  const pear = new FakePear();
  pear.other = (_req, nsid) => (nsid === PROVISION ? answer() : undefined);
  const resolved: string[] = [];
  const unused = () => Promise.reject(new Error("unused"));
  const oauth: OAuthService = {
    authorize: unused,
    callback: unused,
    revoke: unused,
    identityResolver: {
      resolve: async (who: string) => {
        resolved.push(who);
        return { did: ALICE, handle: "alice.test" };
      },
    } as unknown as OAuthService["identityResolver"],
  };
  const result = yield* resolveInvitee(ORG, typed).pipe(
    Effect.result,
    Effect.provide(
      Layer.merge(fakeXrpc(pear.handle), Layer.succeed(OAuth, oauth)),
    ),
  );
  return { result, resolved, requests: pear.requests };
});

describe("resolveInvitee", () => {
  it.effect("asks the group's host for an email's identity", () =>
    Effect.gen(function* () {
      const { result, resolved, requests } = yield* invite(" Sam@Gmail.com ");
      assert.strictEqual(result._tag, "Success");
      if (result._tag === "Success") assert.strictEqual(result.success, SAM);
      assert.deepStrictEqual(
        requests.map((r) => [nsidOf(r), r.as, r.did, bodyOf(r)]),
        [[PROVISION, "group", ORG, { email: "sam@gmail.com" }]],
      );
      assert.deepStrictEqual(resolved, []);
    }),
  );

  it.effect("resolves a handle or DID as sign-in does", () =>
    Effect.gen(function* () {
      for (const [typed, who] of [
        ["@alice.test", "alice.test"],
        ["did:plc:alice", "did:plc:alice"],
      ] as const) {
        const { result, resolved, requests } = yield* invite(typed);
        assert.strictEqual(result._tag, "Success");
        if (result._tag === "Success") {
          assert.strictEqual(result.success, ALICE);
        }
        assert.deepStrictEqual(resolved, [who]);
        assert.deepStrictEqual(requests, []);
      }
    }),
  );

  const notHosted =
    "This group isn't hosted on Habitat, so it can't invite by email. Use their handle.";
  for (const [error, status, message] of [
    [
      "NotAuthorized",
      403,
      "Your roles don't let you invite people to this group.",
    ],
    ["InvalidEmail", 400, "Enter a valid email address."],
    ["MethodNotImplemented", 501, notHosted],
    ["NotFound", 404, notHosted],
  ] as const) {
    it.effect(`explains ${error}`, () =>
      Effect.gen(function* () {
        const { result } = yield* invite("sam@gmail.com", () =>
          Response.json({ error, message: "raw" }, { status }),
        );
        assert.strictEqual(result._tag, "Failure");
        if (result._tag === "Failure") {
          assert.strictEqual(result.failure._tag, "BadRequest");
          assert.strictEqual(result.failure.message, message);
        }
      }),
    );
  }
});
