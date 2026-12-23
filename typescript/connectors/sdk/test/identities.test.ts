// matchByEmail, and changes of links interrupted or overlapping. The rest of the
// identities module's handlers are tested against the fake pear in
// typescript/connectors/testkit/test/identities.test.ts (the testkit depends
// on the SDK, so the SDK cannot import it).

import { DatabaseSync } from "node:sqlite";

import { describe, expect, it } from "vitest";

import type { GroupContext } from "../src/context.ts";
import { createIdentities, matchByEmail, type SourceUser } from "../src/identities.ts";
import type { Did } from "../src/pear.ts";
import { asyncGroupState, GroupState, type AsyncGroupState, type Sql } from "../src/state.ts";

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

function memorySql(): Sql {
  const db = new DatabaseSync(":memory:");
  return {
    exec<T>(query: string, ...params: unknown[]): T[] {
      const stmt = db.prepare(query);
      if (stmt.columns().length === 0) {
        stmt.run(...(params as never[]));
        return [];
      }
      return stmt.all(...(params as never[])) as T[];
    },
  };
}

describe("a change of links that is interrupted or overlaps another", () => {
  const PUBLISH = { t: "identities.publish" };

  /**
   * Identities on a real GroupState. `restaged` has every restage that had
   * work, failed ones too; the on... functions run inside their step, and may
   * throw.
   */
  function setup(opts: { users?: SourceUser[]; emails?: Record<Did, string> } = {}) {
    const state = new GroupState(memorySql());
    const t = {
      state,
      restaged: [] as string[][],
      enqueued: [] as unknown[],
      onRestage: async (_changed: string[]) => {},
      onEnqueue: async () => {},
      onMembers: async () => {},
      onUsers: async () => {},
      /** Just before a mapping is stored: after all that its caller read. */
      onStore: async () => {},
      set: (map: Record<string, Did>, at?: number) => handle({ t: "identities.set", map, at }),
      match: () => handle({ t: "identities.match" }),
    };
    const identities = createIdentities({
      spaceType: "network.habitat.connector.toy.identities",
      collection: "network.habitat.connector.toy.identity",
      users: async () => {
        await t.onUsers();
        return opts.users ?? [];
      },
      restage: async (_ctx, changed) => {
        if (changed.length) t.restaged.push(changed);
        await t.onRestage(changed);
      },
    });
    const stored = asyncGroupState(state);
    const ctx = {
      group: "did:plc:group",
      lane: "access",
      state: {
        ...stored,
        setIdentities: async (map, at) => {
          await t.onStore();
          return stored.setIdentities(map, at);
        },
        addIdentities: async (map) => {
          await t.onStore();
          return stored.addIdentities(map);
        },
      } satisfies AsyncGroupState,
      pear: {
        listRecords: async () => {
          await t.onMembers();
          return Object.entries(opts.emails ?? {}).map(([rkey, email]) => ({
            rkey,
            value: { email },
          }));
        },
      },
      enqueue: async (_lane: string, body: unknown) => {
        await t.onEnqueue();
        t.enqueued.push(body);
      },
      enqueueAll: async (_lane: string, bodies: unknown[]) => {
        await t.onEnqueue();
        t.enqueued.push(...bodies);
      },
    } as unknown as GroupContext<"access">;
    const handle = (body: { t: string; map?: Record<string, Did>; at?: number }) =>
      identities.handleAccess(ctx, body);
    return t;
  }

  /** Throws the first time only. */
  const failOnce = () => {
    let failed = false;
    return async () => {
      if (failed) return;
      failed = true;
      throw new Error("interrupted");
    };
  };

  it("a retry restages the same ids when restage failed", async () => {
    const t = setup();
    await t.set({ U1: ALICE, U2: BOB });
    t.restaged.length = t.enqueued.length = 0;
    t.onRestage = failOnce();
    await expect(t.set({ U2: BOB })).rejects.toThrow("interrupted");
    expect(t.enqueued).toEqual([]);
    await t.set({ U2: BOB });
    expect(t.restaged).toEqual([["U1"], ["U1"]]);
    expect(t.enqueued).toEqual([PUBLISH]);
    expect(t.state.owedRestage().ids).toEqual([]);
  });

  it("a retry restages the same ids when the enqueue of publish failed", async () => {
    const t = setup();
    t.onEnqueue = failOnce();
    await expect(t.set({ U1: ALICE })).rejects.toThrow("interrupted");
    await t.set({ U1: ALICE });
    expect(t.restaged).toEqual([["U1"], ["U1"]]);
    expect(t.enqueued).toEqual([PUBLISH]);
  });

  it("a different set after a failed one restages what both changed", async () => {
    const t = setup();
    t.onRestage = failOnce();
    await expect(t.set({ U1: ALICE })).rejects.toThrow("interrupted");
    await t.set({ U1: ALICE, U2: BOB });
    expect(t.restaged).toEqual([["U1"], ["U1", "U2"]]);
  });

  it("a second change of an id during its restage is still owed after the first clears", async () => {
    const t = setup();
    // The second set stores its change while the first restages, then dies.
    t.onRestage = async () => {
      t.onRestage = async () => {
        throw new Error("interrupted");
      };
      await expect(t.set({})).rejects.toThrow("interrupted");
      t.onRestage = async () => {};
    };
    await t.set({ U1: ALICE });
    expect(t.state.owedRestage().ids).toEqual(["U1"]);
    t.restaged.length = 0;
    await t.set({});
    expect(t.restaged).toEqual([["U1"]]);
    expect(t.state.owedRestage().ids).toEqual([]);
  });

  it("match finishes an owed restage when it has nothing new to link", async () => {
    const t = setup({
      users: [{ id: "U1", email: "alice@example.com" }],
      emails: { [ALICE]: "alice@example.com" },
    });
    t.onRestage = failOnce();
    await expect(t.match()).rejects.toThrow("interrupted");
    await t.match();
    expect(t.restaged).toEqual([["U1"], ["U1"]]);
    expect(t.enqueued).toEqual([PUBLISH]);
    // Nothing owed any more: match does nothing.
    await t.match();
    expect(t.restaged).toHaveLength(2);
    expect(t.enqueued).toHaveLength(1);
  });

  it("match finishes an owed restage when no member has an email", async () => {
    const t = setup();
    await t.set({ U1: ALICE });
    t.onRestage = failOnce();
    await expect(t.set({})).rejects.toThrow("interrupted");
    t.restaged.length = 0;
    await t.match();
    expect(t.restaged).toEqual([["U1"]]);
    expect(t.state.identities()).toEqual({});
  });

  it.each(["onMembers", "onUsers", "onStore"] as const)(
    "match undoes nothing an identities.set changed meanwhile (%s)",
    async (step) => {
      const t = setup({
        users: [
          { id: "U1", email: "alice@example.com" },
          { id: "U2", email: "bob@example.com" },
        ],
        emails: { [ALICE]: "alice@example.com", [BOB]: "bob@example.com" },
      });
      // U3 is linked by hand: no email says so.
      await t.set({ U3: ALICE });
      // Meanwhile U3 is unlinked, and U1 linked to someone other than its email says.
      t[step] = async () => {
        t[step] = async () => {};
        await t.set({ U1: BOB });
      };
      await t.match();
      expect(t.state.identities()).toEqual({ U1: BOB, U2: BOB });
      expect(t.restaged).toEqual([["U3"], ["U1", "U3"], ["U2"]]);
      expect(t.state.owedRestage().ids).toEqual([]);
    },
  );

  it("a retried older set does not undo a newer one", async () => {
    const t = setup();
    t.state.stageReaders("C1", ["U1"]);
    t.onEnqueue = failOnce();
    await expect(t.set({ U1: ALICE }, 1_000)).rejects.toThrow("interrupted");
    await t.set({}, 2_000);
    await t.set({ U1: ALICE }, 1_000);
    expect(t.state.identities()).toEqual({});
    expect(t.state.stagedReaders("C1")).toEqual([]);
    expect(t.state.owedRestage().ids).toEqual([]);
  });

  it("a retried older set finishes the restage a newer one still owes", async () => {
    const t = setup();
    await t.set({ U1: ALICE }, 1_000);
    t.onRestage = failOnce();
    await expect(t.set({}, 2_000)).rejects.toThrow("interrupted");
    t.restaged.length = 0;
    await t.set({ U1: ALICE }, 1_000);
    expect(t.restaged).toEqual([["U1"]]);
    expect(t.state.identities()).toEqual({});
  });

  it("an id whose restage always fails does not keep match from linking others", async () => {
    const t = setup({
      users: [{ id: "U2", email: "bob@example.com" }],
      emails: { [BOB]: "bob@example.com" },
    });
    t.onRestage = async (changed) => {
      if (changed.includes("U1")) throw new Error("stuck");
    };
    await expect(t.set({ U1: ALICE })).rejects.toThrow("stuck");
    t.restaged.length = 0;
    await expect(t.match()).rejects.toThrow("stuck");
    // U2 is linked, restaged and published; only U1 is still owed.
    expect(t.state.identities()).toEqual({ U1: ALICE, U2: BOB });
    expect(t.restaged).toEqual([["U2"], ["U1"]]);
    expect(t.enqueued).toEqual([PUBLISH]);
    expect(t.state.owedRestage().ids).toEqual(["U1"]);
  });

  it("match finishes an owed restage when the source cannot be read", async () => {
    const t = setup({ emails: { [ALICE]: "alice@example.com" } });
    await t.set({ U1: ALICE });
    t.onRestage = failOnce();
    await expect(t.set({})).rejects.toThrow("interrupted");
    t.restaged.length = 0;
    t.onUsers = async () => {
      throw new Error("source down");
    };
    await expect(t.match()).rejects.toThrow("source down");
    expect(t.restaged).toEqual([["U1"]]);
    expect(t.state.owedRestage().ids).toEqual([]);
  });

  it("the same map again, with nothing owed, publishes but restages nothing", async () => {
    const t = setup();
    await t.set({ U1: ALICE });
    await t.set({ U1: ALICE });
    expect(t.restaged).toEqual([["U1"]]);
    expect(t.enqueued).toEqual([PUBLISH, PUBLISH]);
  });
});
