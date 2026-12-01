import { Effect } from "effect";
import { describe, expect, it } from "vitest";
import { docRole, hasDocAccess } from "@/server/docs/docs.server";
import { HabitatError, SessionExpired } from "@/server/effect/errors";
import { type HabitatService, promiseClient } from "@/server/effect/services";

const MEMBER = "did:plc:alice";
const DOC = "at:space/did:web:org.example/network.habitat.docs/abc";

// A Habitat whose relation checks all answer with `answer`: a failure, or
// whether the relation is held.
function client(answer: HabitatError | SessionExpired | boolean) {
  const habitat = {
    call: () =>
      typeof answer === "boolean"
        ? Effect.succeed({ allowed: answer })
        : Effect.fail(answer),
  } as unknown as HabitatService;
  return promiseClient(habitat, MEMBER);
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
    await expect(hasDocAccess(client(true), MEMBER, DOC)).resolves.toBe(true);
    await expect(hasDocAccess(client(false), MEMBER, DOC)).resolves.toBe(false);
  });

  it("reads pear refusing the check, or not knowing the doc, as no access", async () => {
    await expect(hasDocAccess(client(refused), MEMBER, DOC)).resolves.toBe(
      false,
    );
    await expect(hasDocAccess(client(missing), MEMBER, DOC)).resolves.toBe(
      false,
    );
  });

  it("reports an expired session, so the member is signed out", async () => {
    await expect(hasDocAccess(client(expired), MEMBER, DOC)).rejects.toBe(
      expired,
    );
  });

  it("reports pear failing, rather than calling it no access", async () => {
    await expect(hasDocAccess(client(serverError), MEMBER, DOC)).rejects.toBe(
      serverError,
    );
  });
});

describe("docRole", () => {
  it("is no role when pear refuses every check", async () => {
    await expect(docRole(client(refused), MEMBER, DOC)).resolves.toBeNull();
  });

  it("reports an expired session, so the member is signed out", async () => {
    await expect(docRole(client(expired), MEMBER, DOC)).rejects.toBe(expired);
  });

  it("reports pear failing, rather than calling it no access", async () => {
    await expect(docRole(client(serverError), MEMBER, DOC)).rejects.toBe(
      serverError,
    );
  });
});
