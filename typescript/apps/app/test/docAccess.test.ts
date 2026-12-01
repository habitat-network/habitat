import { Effect, Layer } from "effect";
import { describe, expect, it } from "vitest";
import { docRole, hasDocAccess } from "@/server/docs/docs.server";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import { Habitat, type HabitatService } from "@/server/effect/services";

const MEMBER = "did:plc:alice";
const DOC = "at:space/did:web:org.example/network.habitat.docs/abc";

// run runs effect with a Habitat whose relation checks all answer with
// `answer`: a failure, or whether the relation is held. It resolves with
// the Effect's value, or rejects with its typed failure.
function run<A>(
  effect: Effect.Effect<A, HabitatError | SessionExpired, Habitat>,
  answer: HabitatError | SessionExpired | boolean,
) {
  const habitat = Habitat.of({
    xrpc: () =>
      typeof answer === "boolean"
        ? Effect.succeed({ allowed: answer })
        : Effect.fail(answer),
  } as unknown as HabitatService);
  return Effect.runPromise(
    effect.pipe(Effect.provide(Layer.succeed(Habitat, habitat))),
  );
}

const expired = new SessionExpired({ did: MEMBER, message: "no session" });
const serverError = new HabitatError({
  nsid: "network.habitat.relationship.checkUserRelation",
  status: 500,
  message: "internal error",
});
const refused = new HabitatError({
  nsid: "network.habitat.relationship.checkUserRelation",
  status: 403,
  error: "Forbidden",
  message: "caller holds no relation on the space",
});
const missing = new HabitatError({
  nsid: "network.habitat.relationship.checkUserRelation",
  status: 404,
  error: "SpaceNotFound",
  message: "no such space",
});

describe("hasDocAccess", () => {
  it("answers what pear answers", async () => {
    await expect(run(hasDocAccess(MEMBER, DOC), true)).resolves.toBe(true);
    await expect(run(hasDocAccess(MEMBER, DOC), false)).resolves.toBe(false);
  });

  it("reads pear refusing the check, or not knowing the doc, as no access", async () => {
    await expect(run(hasDocAccess(MEMBER, DOC), refused)).resolves.toBe(false);
    await expect(run(hasDocAccess(MEMBER, DOC), missing)).resolves.toBe(false);
  });

  it("reads a doc id that isn't a space as no access, without asking", async () => {
    await expect(run(hasDocAccess(MEMBER, "not-a-uri"), expired)).resolves.toBe(
      false,
    );
  });

  it("reports an expired session, so the member is signed out", async () => {
    await expect(run(hasDocAccess(MEMBER, DOC), expired)).rejects.toBe(expired);
  });

  it("reports pear failing, rather than calling it no access", async () => {
    await expect(run(hasDocAccess(MEMBER, DOC), serverError)).rejects.toBe(
      serverError,
    );
  });
});

describe("docRole", () => {
  it("is the highest tier pear grants", async () => {
    await expect(run(docRole(MEMBER, DOC), true)).resolves.toBe("editor");
  });

  it("is no role when pear refuses every check", async () => {
    await expect(run(docRole(MEMBER, DOC), refused)).resolves.toBeNull();
  });

  it("reports an expired session, so the member is signed out", async () => {
    await expect(run(docRole(MEMBER, DOC), expired)).rejects.toBe(expired);
  });

  it("reports pear failing, rather than calling it no access", async () => {
    await expect(run(docRole(MEMBER, DOC), serverError)).rejects.toBe(
      serverError,
    );
  });
});
