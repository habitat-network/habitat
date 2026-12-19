// matchByEmail alone; the identities module's handlers are tested against the
// fake pear in typescript/connectors/testkit/test/identities.test.ts (the
// testkit depends on the SDK, so the SDK cannot import it).

import { describe, expect, it } from "vitest";

import { matchByEmail } from "../src/identities.ts";
import type { Did } from "../src/pear.ts";

const ALICE = "did:plc:alice" as Did;
const BOB = "did:plc:bob" as Did;

describe("matchByEmail", () => {
  it("maps a user to the one member with that email, ignoring case and spaces", () => {
    expect(
      matchByEmail(
        [{ id: "U1", email: " Alice@Example.com" }, { id: "U2", email: "bob@example.com" }],
        [{ did: ALICE, email: "alice@example.COM " }, { did: BOB }],
      ),
    ).toEqual({ U1: ALICE });
  });

  it("maps neither of two users who share an email", () => {
    expect(
      matchByEmail(
        [{ id: "U1", email: "alice@example.com" }, { id: "U2", email: "ALICE@example.com" }],
        [{ did: ALICE, email: "alice@example.com" }],
      ),
    ).toEqual({});
  });

  it("maps nobody to an email two members share", () => {
    expect(
      matchByEmail(
        [{ id: "U1", email: "alice@example.com" }],
        [{ did: ALICE, email: "alice@example.com" }, { did: BOB, email: "Alice@example.com" }],
      ),
    ).toEqual({});
  });

  it("maps a user whose email one member has twice", () => {
    expect(
      matchByEmail(
        [{ id: "U1", email: "alice@example.com" }],
        [{ did: ALICE, email: "alice@example.com" }, { did: ALICE, email: "alice@example.com" }],
      ),
    ).toEqual({ U1: ALICE });
  });

  it("maps a user with no email, or an empty one, to nobody", () => {
    expect(
      matchByEmail([{ id: "U1" }, { id: "U2", email: " " }], [{ did: ALICE, email: "" }]),
    ).toEqual({});
  });
});
