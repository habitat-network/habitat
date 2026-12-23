import { afterEach, describe, expect, it, vi } from "vitest";

import { ConnectionUnavailable, PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { identitiesSet } from "../src/handlers.ts";
import { placeObject } from "../src/place.ts";
import type { Run } from "../src/run.ts";
import { placeSchemas, removeObject } from "../src/schemas.ts";
import { SessionRefused } from "../src/source.ts";
import { Bed, Crash, did, GROUP } from "./bed.ts";

const OPP = "Opportunity";
const NS = "network.habitat.connector.salesforce";

afterEach(() => void vi.restoreAllMocks());

/** Anna and Ben see everything; Cat is not shown Amount. All are connected but those not named. */
async function setup(...connected: string[]) {
  const bed = new Bed();
  bed.users("anna", "ben", "cat");
  bed.sf.hideField(OPP, "Amount", bed.user("cat"));
  bed.connect(...(connected.length ? connected : ["anna", "ben", "cat"]));
  return bed;
}

/** Lists, places and applies until there is nothing left to do. */
async function settle(bed: Bed, object = OPP) {
  await bed.listAll(object);
  for (let i = 0; i < 6; i++) {
    await bed.ask(object);
    const done = await placeObject(bed.run(), object, i === 0 ? undefined : "changed");
    await bed.drain();
    if (done) return;
  }
  throw new Error("does not settle");
}

const place = (bed: Bed, only?: "changed") => placeObject(bed.run(), OPP, only);
const owed = (bed: Bed) => bed.store.owedPlacings();
const amount = (bed: Bed, name: string, id: string) =>
  bed.reads(name, id).map((v) => v.Amount ?? null);
/** Pear's calls since the log was cleared, and the spaces they were about. */
const pearLog = (bed: Bed) => bed.log.filter((w) => w.startsWith("pear.")).map((w) => w.slice(5));
const boom = (what: string) => (now: string) => {
  if (now === what) throw new PearError(500, "InternalServerError", "refused by the test");
};
/** A failed fetch: 500 for a part of a Composite request. */
const failFetch = (bed: Bed, name: string, code?: string, status = 500) =>
  bed.sf.failNext(
    bed.user(name),
    `/composite/sobjects/${OPP}`,
    status,
    code && [{ errorCode: code, message: "by the test" }],
  );
/** Salesforce answers nothing that is asked through these connections, by name. */
const down = (bed: Bed, ...names: string[]) => through(bed, names, () => new Error("HTTP 500"));
/** A run whose calls through these connections throw what `error` makes of them, if anything. */
function through(
  bed: Bed,
  names: string[],
  error: (what: "fetch" | "describe", ids: string[]) => Error | undefined,
  more: Partial<Run> = {},
): Run {
  const slots = names.map((n) => bed.slotOf(n));
  return bed.run({
    client: (slot) => {
      const client = bed.client(slot);
      if (!slots.includes(slot)) return client;
      const run = client.run.bind(client);
      const describe = client.describe.bind(client);
      client.run = async (parts) => {
        const ids = parts.flatMap((p) => ("ids" in p ? p.ids : []));
        const err = error("fetch", ids);
        if (err) throw err;
        return run(parts);
      };
      client.describe = async (objects) => {
        const err = error("describe", []);
        if (err) throw err;
        return describe(objects);
      };
      return client;
    },
    ...more,
  });
}
const quiet = () => vi.spyOn(console, "warn").mockImplementation(() => {});

describe("a new record", () => {
  it("gives two members with different fields a copy each, of exactly their fields", async () => {
    const bed = await setup("anna", "cat");
    const id = bed.record(OPP, { Name: "Deal", Amount: 5000 }, "anna", "cat");
    await settle(bed);
    const [full, ...more] = bed.reads("anna", id);
    const [less, ...others] = bed.reads("cat", id);
    expect([more, others]).toEqual([[], []]);
    // A decimal is a string even when it is whole: the values come through recordValue.
    expect(full).toMatchObject({ $type: `${NS}.opportunity`, Name: "Deal", Amount: "5000" });
    expect(less).toMatchObject({ $type: `${NS}.opportunity`, Name: "Deal" });
    expect(less).not.toHaveProperty("Amount");
    expect(bed.h.violations).toEqual([]);
    expect(await place(bed)).toBe(true);
    expect(owed(bed)).toEqual([]);
  });

  it("is fetched for each copy through a connection that reads it", async () => {
    const bed = await setup();
    const all = bed.record(OPP, { Amount: 1 }, "ben", "cat");
    const own = bed.record(OPP, { Amount: 2 }, "anna");
    await bed.listAll(OPP);
    bed.sf.requests.length = 0;
    await place(bed);
    const fetches = bed.sf.requests.flatMap((r) => {
      const parts = (r.body as { compositeRequest: { body: { ids: string[] } }[] }).compositeRequest;
      return parts.map((p) => [bed.sf.users.get(r.user)!.name, ...p.body.ids]);
    });
    expect(fetches.sort()).toEqual([
      ["anna", own],
      ["ben", all],
      ["cat", all],
    ]);
  });

  it("is shown to nobody before its copy is there, and its space is made once", async () => {
    const bed = await setup("anna");
    for (let i = 0; i < 3; i++) bed.record(OPP, { Amount: i }, "anna");
    await settle(bed);
    expect(pearLog(bed).slice(0, 3)).toEqual(["createClosedSpace", "putRecords", "setMembers"]);
    expect(bed.h.pear.spaces.size).toBe(1);
    expect(bed.log.indexOf("store.setReaders")).toBeGreaterThan(bed.log.indexOf("store.placed"));
  });

  it("goes through more than one batch", async () => {
    const bed = await setup("anna");
    const ids = bed.sf.addRecords(OPP, Array.from({ length: 1100 }, (_, i) => ({ Amount: i })));
    for (const id of ids) bed.share(id, "anna");
    await settle(bed);
    expect(bed.copies().filter((c) => c.readers.includes(did("anna")))).toHaveLength(1100);
    expect(bed.store.spaces()).toMatchObject([{ records: 1100, settled: true }]);
  });
});

describe("a move", () => {
  /** Two records Anna and Ben read; Ben then loses the first. */
  async function losing() {
    const bed = await setup("anna", "ben");
    const [lost, kept] = [1, 2, 3].map((n) => bed.record(OPP, { Amount: n }, "anna", "ben"));
    await settle(bed);
    bed.share(lost!, "ben", false);
    await bed.list(bed.slotOf("ben"), OPP);
    bed.log.length = 0;
    return { bed, lost: lost!, kept: kept! };
  }

  it("deletes a record from the spaces it leaves before it puts it in others", async () => {
    const { bed, lost, kept } = await losing();
    await place(bed, "changed");
    expect(pearLog(bed)).toEqual(["deleteRecords", "createClosedSpace", "putRecords"]);
    // Before it is deleted, the store knows that its copies may be gone.
    expect(bed.log.indexOf("store.willWrite")).toBeLessThan(bed.log.indexOf("pear.deleteRecords"));
    await bed.drain();
    expect([amount(bed, "anna", lost), amount(bed, "ben", lost)]).toEqual([["1"], []]);
    expect([amount(bed, "anna", kept), amount(bed, "ben", kept)]).toEqual([["2"], ["2"]]);
  });

  it("takes a lost record away even when it cannot be fetched, or no calls are left", async () => {
    const warn = quiet();
    const { bed, lost } = await losing();
    expect(await placeObject(down(bed, "anna"), OPP, "changed")).toBe(false);
    expect(warn).toHaveBeenCalledTimes(1);
    expect(amount(bed, "ben", lost)).toEqual([]);

    const other = await losing();
    other.bed.sf.requests.length = 0;
    const run = other.bed.run({ more: () => false });
    expect(await placeObject(run, OPP, "changed")).toBe(false);
    expect(other.bed.sf.requests).toEqual([]);
    expect(amount(other.bed, "ben", other.lost)).toEqual([]);
    expect(await place(other.bed, "changed")).toBe(true);
    await other.bed.drain();
    expect(amount(other.bed, "anna", other.lost)).toEqual(["1"]);
  });

  it("takes a lost record away though pear refuses another space", async () => {
    const { bed, lost } = await losing();
    const extra = bed.record(OPP, { Amount: 9 }, "ben");
    await bed.listAll(OPP);
    // It answers nothing about the first space it is to write to.
    const spaces = new Set<unknown>();
    bed.before = (what, [space]) => {
      if (what === "pear.putRecords") spaces.add(space);
      if (space === [...spaces][0]) throw new PearError(500, "Oops");
    };
    await expect(place(bed, "changed")).rejects.toThrow("Oops");
    expect(spaces.size).toBe(2);
    expect(amount(bed, "ben", lost)).toEqual([]);
    bed.revive();
    // The space that took nothing has no readers: it is filled now, and opened by the next.
    expect(await place(bed, "changed")).toBe(false);
    await bed.drain();
    expect(await place(bed, "changed")).toBe(true);
    await bed.drain();
    expect([amount(bed, "anna", lost), amount(bed, "ben", extra)]).toEqual([["1"], ["9"]]);
  });

  it.each(["pear.deleteRecords", "store.left", "pear.putRecords", "store.placed"])(
    "finishes a move a crash interrupted after %s, leaving one copy",
    async (point) => {
      const { bed, lost } = await losing();
      bed.crashAfter = (what) => what === point;
      await expect(place(bed)).rejects.toThrow(Crash);
      bed.revive();
      expect(amount(bed, "ben", lost)).toEqual([]);
      for (let i = 0; i < 4; i++) {
        await place(bed, "changed");
        await bed.drain();
      }
      expect(bed.copies().filter((c) => c.rkey === lost)).toMatchObject([
        { readers: [did("anna")] },
      ]);
      expect(await place(bed, "changed")).toBe(true);
      expect(owed(bed)).toEqual([]);
    },
  );

  it("deletes an empty space", async () => {
    const bed = await setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    expect(bed.h.pear.spaces.size).toBe(1);
    bed.sf.remove(id);
    await settle(bed);
    expect(bed.h.pear.spaces.size).toBe(0);
    expect(bed.store.spaces()).toEqual([]);
  });

  it("writes only the copy that is new when another view joins", async () => {
    const bed = await setup("anna", "cat");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    bed.share(id, "cat");
    bed.log.length = 0;
    bed.sf.requests.length = 0;
    await settle(bed);
    expect(pearLog(bed).filter((m) => m === "putRecords")).toHaveLength(1);
    expect([bed.reads("anna", id).length, bed.reads("cat", id).length]).toEqual([1, 1]);
  });
});

describe("spaces whose readers change", () => {
  it("take nothing while their narrower readers are not applied yet", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await settle(bed);
    bed.share(id, "ben", false);
    bed.sf.edit(id, { Amount: 2 });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    bed.log.length = 0;
    // The space narrows in place, so its record stays: not a move, but it must wait all the same.
    expect(await place(bed, "changed")).toBe(false);
    expect(pearLog(bed)).toEqual([]);
    await bed.drain();
    expect(amount(bed, "ben", id)).toEqual([]);
    expect(await place(bed, "changed")).toBe(true);
    expect(amount(bed, "anna", id)).toEqual(["2"]);
  });

  /** S{anna} holds three records; Ben gains the first two, and the third leaves S for that. */
  async function widening() {
    const bed = await setup("anna", "ben");
    const ids = [1, 2, 3].map((n) => bed.record(OPP, { Amount: n }, "anna"));
    await settle(bed);
    bed.share(ids[0]!, "ben");
    bed.share(ids[1]!, "ben");
    await bed.listAll(OPP);
    bed.log.length = 0;
    const [space] = bed.store.spaces();
    const readers = () => bits.slots(bed.store.spaces().find((s) => s.id === space!.id)!.readers);
    return { bed, ids: ids as [string, string, string], readers };
  }

  it("are widened only after the records that leave have left", async () => {
    const { bed, ids, readers } = await widening();
    expect(await place(bed)).toBe(true);
    expect(readers()).toEqual([0, 1]);
    // First the new space is opened to who reads the third, then it is deleted, and only then.
    const first = bed.log.indexOf("store.setReaders");
    const last = bed.log.lastIndexOf("store.setReaders");
    const deleted = bed.log.indexOf("pear.deleteRecords");
    expect([first < deleted, deleted < last]).toEqual([true, true]);
    expect(bed.log.filter((w) => w === "store.setReaders")).toHaveLength(2);
    await bed.drain();
    expect(ids.map((id) => bed.reads("ben", id).length)).toEqual([1, 1, 0]);
    expect(ids.map((id) => bed.reads("anna", id).length)).toEqual([1, 1, 1]);
  });

  const reasons = [
    "a failed fetch",
    "a record sent to be checked",
    "a record its reader lost",
    "a refused deletion",
    "no calls left",
  ];
  it.each(reasons)(
    "are not widened over a record that is still there: %s",
    async (why) => {
      const { bed, ids, readers } = await widening();
      const warn = quiet();
      let run = bed.run();
      if (why === "a failed fetch") run = down(bed, "anna");
      if (why === "a record sent to be checked") bed.sf.edit(ids[2], { Amount: 30 });
      if (why === "a record its reader lost") bed.share(ids[2], "anna", false);
      if (why === "a refused deletion") bed.before = boom("pear.deleteRecords");
      if (why === "no calls left") run = bed.run({ more: () => false });
      const placing = placeObject(run, OPP);
      if (why === "a refused deletion") await expect(placing).rejects.toThrow("refused");
      else expect(await placing).toBe(false);
      expect(readers()).toEqual([0]);
      expect(owed(bed)).toEqual([OPP]);
      await bed.drain();
      expect(ids.map((id) => bed.reads("ben", id).length)).toEqual([0, 0, 0]);

      bed.revive();
      await settle(bed);
      expect(ids.map((id) => bed.reads("ben", id).length)).toEqual([1, 1, 0]);
      expect(warn).toHaveBeenCalledTimes(why === "a failed fetch" ? 1 : 0);
    },
  );

  it("are not widened over a copy that is not current, but once it is written again", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    // Ben is shown the new version, and never was the old.
    bed.sf.edit(id, { Amount: 2 });
    bed.share(id, "ben");
    await bed.listAll(OPP);
    await bed.ask(OPP);
    expect(await place(bed)).toBe(false);
    expect(amount(bed, "anna", id)).toEqual(["2"]);
    expect(amount(bed, "ben", id)).toEqual([]);
    expect(owed(bed)).toEqual([OPP]);
    expect(await place(bed, "changed")).toBe(true);
    await bed.drain();
    expect(amount(bed, "ben", id)).toEqual(["2"]);
  });

  it("are not widened while a record in them waits to be checked", async () => {
    const { bed, ids, readers } = await widening();
    // Ben is shown the third record too, but only the version that nobody was asked about yet.
    bed.sf.edit(ids[2], { Amount: 30 });
    bed.share(ids[2], "ben");
    await bed.listAll(OPP);
    expect(bed.store.toCheck(OPP, 10)).toHaveLength(1);
    expect(await place(bed)).toBe(false);
    expect(readers()).toEqual([0]);
    await bed.drain();
    expect(amount(bed, "ben", ids[2])).toEqual([]);
    await settle(bed);
    expect(ids.map((id) => amount(bed, "ben", id))).toEqual([["1"], ["2"], ["30"]]);
  });

  it("read the lots once a placement, and store readers once with all rows", async () => {
    const bed = await setup("anna", "ben");
    for (const who of [["anna"], ["ben"], ["anna", "ben"]]) bed.record(OPP, { Amount: 1 }, ...who);
    await bed.listAll(OPP);
    const lots = vi.spyOn(bed.store, "lots");
    const setReaders = vi.spyOn(bed.store, "setReaders");
    await place(bed);
    expect(lots).toHaveBeenCalledTimes(1);
    expect(setReaders).toHaveBeenCalledTimes(1);
    expect(setReaders.mock.calls[0]![0]).toHaveLength(3);
  });
});

describe("a record that waits to be checked", () => {
  it("is taken from who lost it before anything is asked of Salesforce", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    const other = bed.record(OPP, { Amount: 5 }, "anna", "ben");
    await settle(bed);
    bed.sf.edit(id, { Amount: 2 });
    bed.share(id, "ben", false);
    const fresh = bed.record(OPP, { Amount: 7 }, "anna");
    await bed.listAll(OPP);
    expect(bed.store.toCheck(OPP, 10)).toHaveLength(1);
    bed.log.length = 0;
    let readBen: unknown;
    const client = bed.run().client;
    const run = bed.run({
      client: (slot) => {
        readBen ??= amount(bed, "ben", id);
        return client(slot);
      },
    });
    await placeObject(run, OPP, "changed");
    expect(readBen).toEqual([]);
    const at = bed.log.indexOf("store.willWrite");
    expect(bed.log.slice(at, at + 3)).toEqual([
      "store.willWrite",
      "pear.deleteRecords",
      "store.left",
    ]);
    await bed.drain();
    expect(amount(bed, "ben", other)).toEqual(["5"]);
    expect(amount(bed, "anna", fresh)).toEqual(["7"]);
    await settle(bed);
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([["2"], []]);
  });

  it("is what one becomes that changed after it was listed, and it is not written", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await bed.listAll(OPP);
    bed.sf.edit(id, { Amount: 2 });
    bed.share(id, "ben", false);
    expect(await place(bed)).toBe(true);
    expect(bed.copies()).toEqual([]);
    expect(bed.store.toCheck(OPP, 10).map((r) => r.id)).toEqual([id]);
    await settle(bed);
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([["2"], []]);
  });
});

describe("a fetch that fails", () => {
  it("tries another reader when a connection cannot fetch", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await bed.listAll(OPP);
    failFetch(bed, "anna");
    expect(await place(bed)).toBe(true);
    await bed.drain();
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([["1"], ["1"]]);
  });

  it("asks every reader again about a record that one can no longer read, who gets none", async () => {
    const bed = await setup("anna", "ben", "cat");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben", "cat");
    const other = bed.record(OPP, { Amount: 2 }, "anna", "ben", "cat");
    await settle(bed);
    // Everyone's copy is to be written again, for which Anna is asked first.
    for (const x of [id, other]) bed.sf.edit(x, { Amount: 3 });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    for (const name of ["anna", "ben"]) bed.share(id, name, false);
    await place(bed, "changed");
    // At once, not by a later placement.
    expect(bed.reads("anna", id)).toEqual([]);
    expect(bed.store.toCheck(OPP, 10).map((r) => r.id)).toEqual([id]);
    expect(amount(bed, "anna", other)).toEqual(["3"]);
    // One question to each, and it is where it belongs: not one reader less a placement.
    await bed.ask(OPP);
    for (let i = 0; i < 2; i++) {
      await place(bed, "changed");
      await bed.drain();
    }
    expect(["anna", "ben", "cat"].map((n) => bed.reads(n, id).length)).toEqual([0, 0, 1]);
    expect(await place(bed, "changed")).toBe(true);
  });

  it("takes readers away only when a part of an answer says so, and a describe too", async () => {
    quiet();
    const part = `/composite/sobjects/${OPP}`;
    const whole = /^POST \/services\/data\/v64.0\/composite$/;
    for (const [code, status, where, hidden, reads] of [
      ["INVALID_TYPE", 400, part, true, 0],
      ["NOT_FOUND", 404, part, true, 0],
      ["INSUFFICIENT_ACCESS", 403, part, true, 0],
      // They still see the object.
      ["INVALID_TYPE", 400, part, false, 1],
      ["NOT_FOUND", 404, part, false, 1],
      // Not about the object: a wrong address, say.
      ["NOT_FOUND", 404, whole, false, 1],
      ["INSUFFICIENT_ACCESS", 403, whole, false, 1],
      ["INSUFFICIENT_ACCESS_OR_READONLY", 403, part, true, 1],
      ["INVALID_FIELD", 400, part, false, 1],
      ["UNKNOWN_EXCEPTION", 500, part, false, 1],
      ["QUERY_TIMEOUT", 400, part, false, 1],
    ] as const) {
      const bed = await setup("anna");
      const id = bed.record(OPP, { Amount: 1 }, "anna");
      await settle(bed);
      bed.record(OPP, { Amount: 2 }, "anna");
      await bed.listAll(OPP);
      if (hidden) bed.sf.hideObject(OPP, bed.user("anna"));
      const body = [{ errorCode: code, message: "by the test" }];
      for (let i = 0; i < 3; i++) bed.sf.failNext(bed.user("anna"), where, status, body);
      await place(bed, "changed");
      await bed.drain();
      expect(bed.reads("anna", id).length, `${code} ${where} ${hidden}`).toBe(reads);
    }
  });

  it("keeps the readers when the describe that is to confirm it fails", async () => {
    quiet();
    const bed = await setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    bed.record(OPP, { Amount: 2 }, "anna");
    await bed.listAll(OPP);
    bed.sf.hideObject(OPP, bed.user("anna"));
    const run = through(bed, ["anna"], (what) =>
      what === "describe" ? new Error("HTTP 500") : undefined,
    );
    expect(await placeObject(run, OPP, "changed")).toBe(false);
    await bed.drain();
    expect(bed.reads("anna", id)).toHaveLength(1);
  });

  it("starts the next call from another reader", async () => {
    quiet();
    const names = ["anna", "ben", "cat", "dan", "eve"];
    const bed = new Bed();
    bed.users(...names);
    bed.connect(...names);
    const id = bed.record(OPP, { Amount: 1 }, ...names);
    await bed.listAll(OPP);
    const run = down(bed, "anna", "ben", "cat");
    expect(await placeObject(run, OPP)).toBe(false);
    expect(await placeObject(run, OPP)).toBe(true);
    await bed.drain();
    expect(amount(bed, "anna", id)).toEqual(["1"]);
  });

  it("fetches through nobody else when a field is gone, as the first still reads the space", async () => {
    quiet();
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await settle(bed);
    bed.sf.edit(id, { Amount: 2 });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    bed.sf.hideField(OPP, "Amount", bed.user("anna"));
    expect(await place(bed, "changed")).toBe(false);
    expect(amount(bed, "anna", id)).toEqual(["1"]);
    await settle(bed);
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([[null], ["2"]]);
  });

  it("goes on for the others when one connection is told to wait", async () => {
    for (const waiting of ["anna", "ben"]) {
      const bed = await setup("anna", "ben");
      const [own, other] = [waiting, waiting === "anna" ? "ben" : "anna"].map((name) => ({
        name,
        id: bed.record(OPP, { Amount: 1 }, name),
      }));
      bed.calm();
      await bed.listAll(OPP);
      failFetch(bed, waiting, "REQUEST_LIMIT_EXCEEDED", 403);
      await place(bed);
      await bed.drain();
      expect(bed.reads(other!.name, other!.id)).toHaveLength(1);
      expect(bed.reads(own!.name, own!.id)).toEqual([]);
      expect(bed.store.progress.paused()).toEqual([]);
    }
  });

  it("stops at Salesforce's limit, keeps what is done and says so", async () => {
    const bed = await setup("anna", "ben");
    bed.record(OPP, { Amount: 1 }, "anna");
    bed.record(OPP, { Amount: 2 }, "ben");
    bed.calm();
    await bed.listAll(OPP);
    // The other was told so before.
    bed.store.progress.limited(bed.slotOf("anna"), 60);
    failFetch(bed, "ben", "REQUEST_LIMIT_EXCEEDED", 403);
    await expect(place(bed)).rejects.toMatchObject({ name: "RateLimited" });
    expect(owed(bed)).toEqual([OPP]);
    await bed.drain();
    const copies = bed.copies().map((c) => [c.readers, c.value.Amount]);
    // Whichever came first; one that is placed is readable.
    for (const [readers] of copies) expect(readers).toHaveLength(1);
    bed.clock += 15 * 60_000;
    await settle(bed);
    expect(bed.copies()).toHaveLength(2);
  });
});

describe("a connection that cannot be used", () => {
  const gone = () => new ConnectionUnavailable("signed out");

  it("stops reading, and is no reason to leave the record", async () => {
    const names = ["anna", "ben", "cat", "dan"];
    const bed = new Bed();
    bed.users(...names);
    bed.connect(...names);
    const old = bed.record(OPP, { Amount: 1 }, ...names);
    await settle(bed);
    const id = bed.record(OPP, { Amount: 2 }, ...names);
    await bed.listAll(OPP);
    const run = through(bed, ["anna", "ben", "cat"], gone);
    for (let i = 0; i < 2; i++) {
      await placeObject(run, OPP, "changed");
      await bed.h.drain();
    }
    expect(names.map((n) => amount(bed, n, old))).toEqual([[], [], [], ["1"]]);
    expect(names.map((n) => amount(bed, n, id))).toEqual([[], [], [], ["2"]]);
    expect(owed(bed)).toEqual([]);
  });

  it("holds up no other view, though it was its view's only reader", async () => {
    const bed = await setup("anna", "cat");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "cat");
    await settle(bed);
    bed.sf.edit(id, { Amount: 2 });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    expect(await placeObject(through(bed, ["cat"], gone), OPP, "changed")).toBe(true);
    await bed.drain();
    expect([amount(bed, "anna", id), bed.reads("cat", id)]).toEqual([["2"], []]);
    expect(bed.h.pear.spaces.size).toBe(1);
  });
});

describe("a record that fails by itself", () => {
  const MINUTE = 60_000;
  /** Anna reads n records, of which one cannot be fetched or written. */
  async function poisoned(n: number, how: "salesforce" | "pear") {
    const warn = quiet();
    const bed = await setup("anna");
    const ids = bed.sf.addRecords(OPP, Array.from({ length: n }, (_, i) => ({ Amount: i })));
    for (const id of ids) bed.share(id, "anna");
    await bed.listAll(OPP);
    const bad = ids[Math.floor(n / 3)]!;
    let calls = 0;
    const state = { failing: true };
    if (how === "pear") {
      bed.before = (what, args) => {
        if (what !== "pear.putRecords") return;
        calls++;
        const has = (args[1] as { rkey: string }[]).some((r) => r.rkey === bad);
        if (state.failing && has) throw new PearError(400, "InvalidRequest", "SECRET");
      };
    }
    const run = through(bed, ["anna"], (what, ids) => {
      if (how === "pear") return undefined;
      calls++;
      const has = what === "fetch" && state.failing && ids.includes(bad);
      return has ? new Error("salesforce: HTTP 500 UNKNOWN_EXCEPTION") : undefined;
    });
    const readable = () => bed.copies().filter((c) => c.readers.length > 0).length;
    return { bed, bad, run, readable, warn, state, calls: () => calls };
  }

  it.each([
    ["salesforce", 1200],
    ["pear", 1200],
    ["salesforce", 2],
  ] as const)("is left out alone, whether %s refuses it, of %i", async (how, n) => {
    const { bed, bad, run, readable, warn, state, calls } = await poisoned(n, how);
    expect(await placeObject(run, OPP)).toBe(true);
    await bed.drain();
    expect(readable()).toBe(n - 1);
    expect(calls()).toBeLessThan(40);
    expect(owed(bed)).toEqual([]);
    expect(bed.store.lots(OPP, "changed")).toEqual([]);
    expect(warn).toHaveBeenCalledTimes(1);
    const said = JSON.stringify(warn.mock.calls);
    for (const what of [OPP, bad]) expect(said).toContain(what);
    expect(said).not.toContain("SECRET");

    // Not asked for again before its time, then again, and less and less often.
    const before = calls();
    bed.clock += 14 * MINUTE;
    expect(await placeObject(run, OPP)).toBe(true);
    expect(calls()).toBe(before);
    bed.clock += MINUTE;
    expect(await placeObject(run, OPP, "changed")).toBe(true);
    expect(calls()).toBeGreaterThan(before);
    expect(bed.store.leftOut(OPP)).toMatchObject([{ id: bad, tries: 2 }]);
    state.failing = false;
    bed.clock += 30 * MINUTE;
    for (let i = 0; i < 2; i++) {
      await placeObject(run, OPP, "changed");
      await bed.drain();
    }
    expect(readable()).toBe(n);
    expect(bed.store.leftOut(OPP)).toEqual([]);
  });

  it.each(["salesforce", "pear"] as const)(
    "stays owed when there is no other that %s could be asked for, as it may not be its fault",
    async (how) => {
      const { bed, run, readable, state, calls } = await poisoned(1, how);
      for (let i = 0; i < 3; i++) await placeObject(run, OPP).catch(() => {});
      expect(calls()).toBeLessThan(10);
      expect(bed.store.leftOut(OPP)).toEqual([]);
      expect(owed(bed)).toEqual([OPP]);
      state.failing = false;
      // The space that pear put nothing in is there, without readers: it is filled, then opened.
      if (how === "pear") expect(await placeObject(run, OPP)).toBe(false);
      expect(await placeObject(run, OPP)).toBe(true);
      await bed.drain();
      expect(readable()).toBe(1);
    },
  );

  it("keeps its old copy where it fails, and holds up neither the others nor its own", async () => {
    quiet();
    const bed = await setup("anna", "cat");
    const [bad, fine] = [1, 2].map((n) =>
      bed.record(OPP, { Name: "Deal", Amount: n }, "anna", "cat"),
    );
    await settle(bed);
    for (const id of [bad!, fine!]) bed.sf.edit(id, { Amount: 5, Name: "New" });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    // Refused only in the second of its spaces.
    const spaces = new Set<unknown>();
    bed.before = (what, args) => {
      if (what !== "pear.putRecords") return;
      spaces.add(args[0]);
      const has = (args[1] as { rkey: string }[]).some((r) => r.rkey === bad);
      if (spaces.size === 2 && has) throw new PearError(400, "InvalidRequest");
    };
    expect(await place(bed, "changed")).toBe(true);
    expect(["anna", "cat"].map((n) => bed.reads(n, bad!)[0]!.Name).sort()).toEqual(["Deal", "New"]);
    expect(["anna", "cat"].map((n) => bed.reads(n, fine!)[0]!.Name)).toEqual(["New", "New"]);
  });

  const trouble: [string, number, () => Error][] = [
    ["no answers at all", 6, () => new Error("salesforce: HTTP 500")],
    ["a timeout of everything", 6, () => new DOMException("timed out", "TimeoutError")],
    ["a limit", 1, () => new PearError(429, "RateLimitExceeded")],
    ["a refused session", 1, () => new PearError(403, "NotAuthorized")],
  ];
  it.each(trouble)("is not what it is taken for when there is %s", async (_, most, error) => {
    quiet();
    const bed = await setup("anna");
    for (let n = 0; n < 9; n++) bed.record(OPP, { Amount: n }, "anna");
    await bed.listAll(OPP);
    let calls = 0;
    const run = through(bed, ["anna"], () => {
      calls++;
      return error();
    });
    await placeObject(run, OPP).catch(() => {});
    expect(calls).toBeLessThanOrEqual(most);
    expect(bed.store.leftOut(OPP)).toEqual([]);
    expect(owed(bed)).toEqual([OPP]);
    expect(await place(bed, "changed")).toBe(true);
    await bed.drain();
    expect(bed.copies().filter((c) => c.readers.length > 0)).toHaveLength(9);
  });

  it("is not blamed either when pear writes nothing at all", async () => {
    const bed = await setup("anna");
    for (let n = 0; n < 9; n++) bed.record(OPP, { Amount: n }, "anna");
    await bed.listAll(OPP);
    bed.before = (what) => {
      if (what !== "pear.createClosedSpace" && what.startsWith("pear.")) {
        throw new PearError(502, "BadGateway");
      }
    };
    await expect(place(bed)).rejects.toThrow("BadGateway");
    expect(bed.store.leftOut(OPP)).toEqual([]);
  });

  it("is not blamed when pear answers no reads either, only deletions", async () => {
    const bed = await setup("anna");
    const bad = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.listAll(OPP);
    bed.before = (what) => {
      if (/putRecords|listMembers/.test(what)) throw new PearError(502, "BadGateway");
    };
    await expect(place(bed)).rejects.toThrow("BadGateway");
    expect(bed.store.leftOut(OPP)).toEqual([]);
    // Now another one is taken: so it is that record, and a refusal that comes as a 500 is one too.
    const good = bed.record(OPP, { Amount: 2 }, "anna");
    await bed.listAll(OPP);
    bed.before = (what, args) => {
      const has = what === "pear.putRecords" && JSON.stringify(args[1]).includes(bad);
      if (has) throw new PearError(500, "InternalServerError");
    };
    quiet();
    // It comes first, when pear has taken nothing yet that could show whether its space works. That
    // holds up nobody: the other one has a space of its own.
    await expect(place(bed)).rejects.toThrow("InternalServerError");
    await bed.drain();
    expect(bed.reads("anna", good)).toHaveLength(1);
    expect(bed.store.leftOut(OPP)).toEqual([]);
    // Now it is known, and the next has nothing left to do but to delete its empty space.
    expect(await place(bed)).toBe(false);
    expect(bed.store.leftOut(OPP).map((x) => x.id)).toEqual([bad]);
    expect(await place(bed)).toBe(true);
  });

  it("does not bring back, by halves, a record that was just sent to be checked", async () => {
    quiet();
    const bed = await setup();
    const [lost, other] = [1, 2].map((n) => bed.record(OPP, { Amount: n }, "anna", "ben", "cat"));
    // For a view that comes after theirs.
    bed.sf.hideField(OPP, "Description", bed.user("cat"));
    await bed.listAll(OPP);
    expect(bits.slots(bed.store.views(OPP)[0]!.slots)).toEqual([0, 1]);
    bed.share(lost!, "anna", false);
    // Anna, asked first, does not read one. Then the other view fails, and Ben is asked for his.
    let asked = 0;
    const annas = through(bed, ["anna"], (what) =>
      what === "fetch" && asked++ > 0 ? new Error("HTTP 500") : undefined,
    );
    let failed = 0;
    const cats = through(bed, ["cat"], (_, ids) =>
      asked === 1 && ids.includes(other!) && ++failed ? new Error("HTTP 500") : undefined,
    );
    const run = bed.run({
      client: (slot) => (slot === bed.slotOf("anna") ? annas : cats).client(slot),
    });
    await placeObject(run, OPP);
    await bed.drain();
    expect(failed).toBeGreaterThan(0);
    expect(bed.reads("anna", lost!)).toEqual([]);
    expect(bed.store.toCheck(OPP, 10).map((x) => x.id)).toEqual([lost]);
    await settle(bed);
    expect(["anna", "ben", "cat"].map((n) => bed.reads(n, lost!).length)).toEqual([0, 1, 1]);
  });

  it("has few beside it: where all fail alone, the placement stops after some", async () => {
    quiet();
    const bed = await setup("anna");
    for (let n = 0; n < 100; n++) bed.record(OPP, { Amount: n }, "anna");
    await bed.listAll(OPP);
    let calls = 0;
    const run = through(bed, ["anna"], (what) => {
      calls++;
      return what === "fetch" ? new Error("salesforce: HTTP 500") : undefined;
    });
    expect(await placeObject(run, OPP)).toBe(false);
    expect(calls).toBeLessThan(40);
    expect(bed.store.leftOut(OPP).length).toBeLessThan(10);
  });

  it("has few beside it: where pear refuses all, in however many spaces, it stops too", async () => {
    quiet();
    const names = ["anna", "ben", "cat", "dan", "eve"];
    const bed = new Bed();
    bed.users(...names);
    bed.connect(...names);
    for (let n = 1; n < 32; n++) bed.record(OPP, {}, ...names.filter((_, i) => n & (1 << i)));
    await bed.listAll(OPP);
    bed.before = (what) => {
      if (what === "pear.putRecords") throw new PearError(400, "InvalidRequest");
    };
    await expect(place(bed)).rejects.toThrow("InvalidRequest");
    expect(bed.store.leftOut(OPP).length).toBeLessThan(10);
  });

  it("is looked for with records of other spaces in a few spaces only, where all fail", async () => {
    quiet();
    const names = ["anna", "ben", "cat", "dan", "eve"];
    const bed = new Bed();
    bed.users(...names);
    bed.connect(...names);
    for (let n = 0; n < 3; n++) bed.record(OPP, {}, ...names);
    await settle(bed);
    for (let n = 1; n < 31; n++) bed.record(OPP, {}, ...names.filter((_, i) => n & (1 << i)));
    await bed.listAll(OPP);
    let puts = 0;
    bed.before = (what) => {
      if (what !== "pear.putRecords") return;
      puts++;
      throw new PearError(400, "InvalidRequest");
    };
    await expect(place(bed)).rejects.toThrow("InvalidRequest");
    // Two for each of the 30 spaces, and three records of another one in three of them.
    expect(puts).toBe(69);
    expect(bed.store.leftOut(OPP)).toEqual([]);
  });
});

describe("the trouble of one", () => {
  const NAMES = ["anna", "ben", "cat", "dan"];
  const QUARTER = 15 * 60_000;

  /** Cat, and Dan, each have a view of their own. */
  async function org(...connected: string[]) {
    const bed = new Bed();
    bed.users(...NAMES);
    bed.sf.hideField(OPP, "Amount", bed.user("cat"));
    bed.sf.hideField(OPP, "Description", bed.user("dan"));
    bed.connect(...connected);
    return bed;
  }
  const records = (bed: Bed, n: number, ...names: string[]) =>
    Array.from({ length: n }, (_, i) => bed.record(OPP, { Amount: i }, ...names));
  const many = (bed: Bed, name: string, ids: string[]) =>
    ids.filter((id) => bed.reads(name, id).length === 1).length;
  /** Every fetch through it fails; a describe works, unless `all`. */
  const sick = (bed: Bed, name: string, all = false) =>
    through(bed, [name], (what) =>
      all || what === "fetch" ? new Error("salesforce: HTTP 500") : undefined,
    );
  /** One placement, whatever it throws, and its messages. */
  async function round(bed: Bed, run = bed.run()) {
    bed.clock += QUARTER;
    await placeObject(run, OPP, "changed").catch(() => {});
    await bed.drain();
  }
  async function edit(bed: Bed, ids: string[]) {
    for (const id of ids) bed.sf.edit(id, { Amount: 777, Name: "New" });
    await bed.listAll(OPP);
    await bed.ask(OPP);
  }
  /** Calls to Salesforce are left for one fetch. */
  const once = () => {
    let asked = 0;
    return () => asked++ < 1;
  };
  const isNew = (bed: Bed, name: string, ids: string[]) =>
    ids.filter((id) => bed.reads(name, id)[0]?.Name === "New").length;

  it("takes nobody's current copy when a new view cannot be fetched", async () => {
    quiet();
    const bed = await org("anna", "cat");
    const ids = records(bed, 40, "anna");
    await settle(bed);
    for (const id of ids) bed.share(id, "cat");
    await bed.listAll(OPP);
    for (let i = 0; i < 4; i++) {
      await round(bed, sick(bed, "cat"));
      expect(many(bed, "anna", ids)).toBe(40);
    }
    expect(bed.store.leftOut(OPP)).toEqual([]);
    for (let i = 0; i < 2; i++) await round(bed);
    expect([many(bed, "anna", ids), many(bed, "cat", ids)]).toEqual([40, 40]);
  });

  it("leaves the old copies in its view, and the others get the new ones", async () => {
    quiet();
    const bed = await org("anna", "cat");
    const both = records(bed, 40, "anna", "cat");
    const own = records(bed, 5, "anna");
    await settle(bed);
    await edit(bed, [...both, ...own]);
    for (let i = 0; i < 3; i++) await round(bed, sick(bed, "cat"));
    expect([isNew(bed, "anna", both), isNew(bed, "anna", own)]).toEqual([40, 5]);
    expect([many(bed, "cat", both), isNew(bed, "cat", both)]).toEqual([40, 0]);
    for (let i = 0; i < 2; i++) await round(bed);
    expect(isNew(bed, "cat", both)).toBe(40);
  });

  it.each([true, false])("holds up nobody's records (answers nothing at all: %s)", async (all) => {
    quiet();
    const bed = await org("dan", "anna", "ben", "cat");
    for (const who of [["dan"], ["dan", "anna"], ["dan", "ben"], ["dan", "cat"]]) {
      records(bed, 1, ...who);
    }
    const [good] = records(bed, 1, "anna", "ben");
    const [shared] = records(bed, 1, "dan", "anna", "ben");
    await bed.listAll(OPP);
    let calls = 0;
    const run = sick(bed, "dan", all);
    const { client } = run;
    run.client = (slot) => (slot === bed.slotOf("dan") && calls++, client(slot));
    await placeObject(run, OPP);
    await bed.drain();
    expect(["anna", "ben"].map((n) => many(bed, n, [good!, shared!]))).toEqual([2, 2]);
    // Asked again and again, it would use up the calls.
    expect(calls).toBeLessThan(6);
  });

  it("is one connection's, not its view's", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const [annas] = records(bed, 1, "anna");
    const [bens] = records(bed, 1, "ben");
    await bed.listAll(OPP);
    await round(bed, sick(bed, "anna"));
    expect([many(bed, "anna", [annas!]), many(bed, "ben", [bens!])]).toEqual([0, 1]);
  });

  it("is a space's when pear takes nothing for it", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const ids = records(bed, 40, "anna");
    const other = records(bed, 1, "anna", "ben");
    await settle(bed);
    const { key } = bed.store.spaces().find((s) => s.records === 40)!;
    await edit(bed, [...ids, ...other]);
    for (let i = 0; i < 3; i++) {
      bed.before = (what, [space]) => {
        if (what !== "pear.putRecords" || space !== bed.uri(key)) return;
        throw new PearError(400, "InvalidRequest");
      };
      await round(bed);
    }
    expect([many(bed, "anna", ids), isNew(bed, "anna", ids)]).toEqual([40, 0]);
    expect(isNew(bed, "ben", other)).toBe(1);
    expect(bed.store.leftOut(OPP)).toEqual([]);
    bed.revive();
    await round(bed);
    expect(isNew(bed, "anna", ids)).toBe(40);
  });

  it("takes no copy when pear refuses the space it is to move to", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const [id, ...rest] = records(bed, 3, "anna");
    await settle(bed);
    bed.share(id!, "ben");
    await bed.listAll(OPP);
    bed.before = (what) => {
      if (what === "pear.putRecords") throw new PearError(500, "Oops");
    };
    await expect(place(bed, "changed")).rejects.toThrow("Oops");
    await bed.drain();
    expect(many(bed, "anna", [id!, ...rest])).toBe(3);
    bed.revive();
    // Its new space is filled, then opened, and only then it leaves the old one.
    const copies: number[] = [];
    for (let i = 0; i < 3; i++) {
      await round(bed);
      copies.push(bed.reads("anna", id!).length);
    }
    expect(copies).toEqual([1, 2, 1]);
    expect([many(bed, "anna", [id!, ...rest]), many(bed, "ben", [id!])]).toEqual([3, 1]);
    expect(bed.copies().filter((c) => c.rkey === id)).toHaveLength(1);
  });

  /** Anna and Ben read ten records; the last cannot be fetched by anyone once it is edited. */
  async function oneBad(...names: string[]) {
    quiet();
    const bed = await org("anna", "ben");
    const ids = records(bed, 10, ...names);
    await settle(bed);
    const bad = ids.at(-1)!;
    const run = () =>
      through(bed, ["anna", "ben"], (what, some) =>
        what === "fetch" && some.includes(bad) ? new Error("salesforce: HTTP 500") : undefined,
      );
    return { bed, ids, bad, run };
  }

  it("is a record's when others are fetched, whose old copy stays until it is", async () => {
    const { bed, ids, bad, run } = await oneBad("anna", "ben");
    await edit(bed, ids);
    expect(await placeObject(run(), OPP, "changed")).toBe(true);
    expect(["anna", "ben"].map((n) => many(bed, n, ids))).toEqual([10, 10]);
    expect(isNew(bed, "anna", ids)).toBe(9);
    expect(bed.store.leftOut(OPP)).toMatchObject([{ id: bad, tries: 1 }]);
    expect(owed(bed)).toEqual([]);
    // It is known, but is not asked for until its time comes.
    bed.sf.requests.length = 0;
    expect(await place(bed, "changed")).toBe(true);
    expect(bed.sf.requests).toEqual([]);
    await round(bed);
    expect([isNew(bed, "anna", ids), bed.store.leftOut(OPP)]).toEqual([10, []]);
  });

  it("lets a copy that is left behind go from who loses it", async () => {
    const { bed, ids, bad, run } = await oneBad("anna", "ben");
    await edit(bed, ids);
    await placeObject(run(), OPP, "changed");
    bed.share(bad, "ben", false);
    await bed.list(bed.slotOf("ben"), OPP);
    await placeObject(run(), OPP, "changed");
    await bed.drain();
    expect(bed.reads("ben", bad)).toEqual([]);
    // Everyone else, once it can be fetched.
    await round(bed);
    await round(bed);
    expect([bed.reads("anna", bad)[0]?.Name, bed.reads("ben", bad).length]).toEqual(["New", 0]);
  });

  it("does not keep new readers from a space for one old copy in it", async () => {
    const { bed, ids, bad, run } = await oneBad("anna");
    for (const id of ids) bed.share(id, "ben");
    await edit(bed, ids);
    for (let i = 0; i < 3; i++) {
      bed.clock += 1000;
      await placeObject(run(), OPP, "changed");
      await bed.drain();
    }
    expect(isNew(bed, "ben", ids)).toBe(9);
    expect(bed.reads("ben", bad)).toEqual([]);
    for (let i = 0; i < 2; i++) await round(bed);
    expect([isNew(bed, "anna", ids), isNew(bed, "ben", ids)]).toEqual([10, 10]);
  });

  it("moves no other record when a space with one old copy gets a reader", async () => {
    const { bed, ids, bad, run } = await oneBad("anna");
    await edit(bed, ids);
    await placeObject(run(), OPP, "changed");
    for (const id of ids) bed.share(id, "ben");
    await bed.listAll(OPP);
    bed.log.length = 0;
    await placeObject(run(), OPP, "changed");
    await bed.drain();
    expect(isNew(bed, "ben", ids)).toBe(9);
    expect(bed.reads("ben", bad)).toEqual([]);
    expect(pearLog(bed).filter((w) => /Records/.test(w))).toEqual(["deleteRecords"]);
  });

  it("does not end a lot of several batches for the other views", async () => {
    quiet();
    const bed = await org("anna", "cat");
    const ids = records(bed, 7, "anna", "cat");
    await bed.listAll(OPP);
    await placeObject({ ...sick(bed, "cat"), batch: 2 }, OPP);
    await bed.drain();
    expect(many(bed, "anna", ids)).toBe(7);
  });

  it("opens no new space with a record that another view shows to have changed", async () => {
    const bed = await org("anna", "cat");
    const [id] = records(bed, 1, "anna", "cat");
    await bed.listAll(OPP);
    let fetches = 0;
    const run = through(bed, ["anna", "cat"], () => {
      if (++fetches === 2) bed.sf.edit(id!, { Name: "New" });
      return undefined;
    });
    expect(await placeObject(run, OPP)).toBe(false);
    await bed.drain();
    expect(fetches).toBe(2);
    expect(["anna", "cat"].flatMap((n) => bed.reads(n, id!))).toEqual([]);
    await settle(bed);
    expect(["anna", "cat"].map((n) => isNew(bed, n, [id!]))).toEqual([1, 1]);
  });

  it("deletes a copy only once its readers may read the other, also after a crash", async () => {
    const bed = await org("anna", "ben");
    const [id] = records(bed, 3, "anna");
    await settle(bed);
    // It moves to a new space. After the crash that one is there, and nobody reads it.
    bed.share(id!, "ben");
    await bed.listAll(OPP);
    bed.crashAfter = (what) => what === "pear.putRecords";
    await expect(place(bed, "changed")).rejects.toThrow(Crash);
    bed.revive();
    const seen: number[] = [];
    const reads: number[] = [];
    for (let i = 0; i < 4; i++) {
      bed.before = (what) => {
        if (what === "pear.deleteRecords") {
          const slot = bed.slotOf("anna");
          const spaces = bed.store.spaces().filter((s) => bits.has(s.readers, slot));
          const has = (key: string) => bed.h.pear.spaces.get(bed.uri(key))!.records;
          seen.push(
            spaces.filter((s) => [...has(s.key).values()].some((r) => r.rkey === id)).length,
          );
        }
      };
      await place(bed, "changed");
      await bed.drain();
      reads.push(bed.reads("anna", id!).length);
    }
    expect(seen).toEqual([2]);
    // The old one goes a placement later than the new one is opened: never none, and one at last.
    expect(reads).toEqual([1, 2, 1, 1]);
    expect(many(bed, "ben", [id!])).toBe(1);
  });

  it("is a view's when its copy is too large", async () => {
    quiet();
    const bed = await org("anna", "dan");
    const [id] = records(bed, 1, "anna", "dan");
    await settle(bed);
    bed.sf.edit(id!, { Description: "x".repeat(1_100_000), Name: "New" });
    await settle(bed);
    // Dan is not shown the description.
    expect([many(bed, "anna", [id!]), isNew(bed, "dan", [id!])]).toEqual([0, 1]);
    bed.sf.requests.length = 0;
    expect(await place(bed)).toBe(true);
    expect(bed.sf.requests).toEqual([]);
    bed.sf.edit(id!, { Description: "short" });
    await settle(bed);
    expect(isNew(bed, "anna", [id!])).toBe(1);
  });

  it("is not a connection's end at the first refused sign-in, but at one in a later tick", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const [id] = records(bed, 1, "anna", "ben");
    await settle(bed);
    const refused = () => through(bed, ["anna"], () => new SessionRefused("HTTP 401"));
    const next = async (run: Run) => {
      const [fresh] = records(bed, 1, "anna", "ben");
      // Also when Ben is asked first for theirs, she is for this one.
      records(bed, 1, "anna");
      await bed.listAll(OPP);
      await round(bed, run);
      return many(bed, "ben", [fresh!]);
    };
    expect(await next(refused())).toBe(1);
    expect(many(bed, "anna", [id!])).toBe(1);
    // It answers again, so the next refusal is a first one.
    records(bed, 1, "anna");
    await settle(bed);
    expect(await next(refused())).toBe(1);
    expect(many(bed, "anna", [id!])).toBe(1);
    await round(bed, refused());
    expect(["anna", "ben"].map((n) => many(bed, n, [id!]))).toEqual([0, 1]);
  });

  it("asks someone else next when a fetch does not show a record that a listing does", async () => {
    const bed = await org("anna", "ben");
    const [id] = records(bed, 1, "anna", "ben");
    await bed.listAll(OPP);
    const run = bed.run();
    const { client } = run;
    run.client = (slot) => {
      const c = client(slot);
      if (slot === bed.slotOf("anna")) c.run = async () => [{ records: [], tooLarge: [] }];
      return c;
    };
    for (let i = 0; i < 3; i++) {
      await placeObject(run, OPP, "changed");
      await bed.ask(OPP);
      await bed.drain();
    }
    expect(many(bed, "ben", [id!])).toBe(1);
  });

  /** Refuses what `is` says of the records in a put, by id. */
  const refuse = (bed: Bed, is: (ids: string[], space: unknown) => boolean) => {
    bed.before = (what, [space, puts]) => {
      if (what !== "pear.putRecords") return;
      if (is((puts as { rkey: string }[]).map((r) => r.rkey), space)) {
        throw new PearError(400, "InvalidRequest");
      }
    };
  };

  it.each([
    ["fetched", false],
    ["fetched", true],
    ["put", false],
    ["put", true],
  ])("shows a record that cannot be %s to no new reader (edited: %s)", async (how, edited) => {
    quiet();
    const bed = await org("anna", "ben", "dan");
    bed.sf.hideField(OPP, "Description", bed.user("dan"), false);
    const [id, ...others] = records(bed, 4, "anna");
    await settle(bed);
    // They part: Dan is to read the one, and Ben, who may not see that one, the others.
    bed.share(id!, "dan");
    if (edited) bed.sf.edit(id!, { Amount: 777 });
    for (const x of others) bed.share(x, "ben");
    records(bed, 2, "anna", "dan");
    await bed.listAll(OPP);
    await bed.ask(OPP);
    if (how === "put") refuse(bed, (ids) => ids.includes(id!));
    const run = () =>
      through(bed, how === "put" ? [] : NAMES.filter((n) => n !== "cat"), (what, ids) =>
        what === "fetch" && ids.includes(id!) ? new Error("HTTP 500") : undefined,
      );
    for (let i = 0; i < 4; i++) {
      await round(bed, run());
      expect(bed.reads("ben", id!)).toEqual([]);
    }
    expect(many(bed, "ben", others)).toBe(3);
  });

  it.each([1, 3])("is a record's too when only it is put in its space (%i of them)", async (n) => {
    quiet();
    const bed = await org("anna", "ben");
    const ids = records(bed, 20, "anna");
    await settle(bed);
    const bad = ids.slice(0, n);
    for (const id of ids) bed.share(id, "ben");
    await edit(bed, bad);
    refuse(bed, (some) => some.some((id) => bad.includes(id)));
    for (let i = 0; i < 3; i++) await round(bed);
    expect(many(bed, "ben", ids)).toBe(20 - n);
    expect(new Set(bed.store.leftOut(OPP).map((x) => x.id))).toEqual(new Set(bad));
  });

  it("is a record's too when its space is new, and the one it leaves gets readers", async () => {
    quiet();
    const bed = await org("anna", "ben", "cat");
    bed.sf.hideField(OPP, "Amount", bed.user("cat"), false);
    const [bad, ...others] = records(bed, 5, "anna");
    await settle(bed);
    bed.share(bad!, "cat");
    for (const x of others) bed.share(x, "ben");
    await bed.listAll(OPP);
    refuse(bed, (ids) => ids.includes(bad!));
    for (let i = 0; i < 3; i++) {
      await round(bed);
      // What was put in it to see whether it works is not for Cat, and was deleted again.
      expect(many(bed, "cat", others)).toBe(0);
      expect(bed.copies().filter((c) => others.includes(c.rkey))).toHaveLength(4);
    }
    expect(many(bed, "ben", others)).toBe(4);
    expect(bed.store.leftOut(OPP).map((x) => x.id)).toEqual([bad]);
  });

  it.each([
    "nothing else goes wrong",
    "calls run out",
    "time runs out",
    "a fetch fails",
    "a crash comes",
  ])("is a record's too when %s in the first placement", async (what) => {
    quiet();
    const bed = await org("anna", "ben", "cat");
    bed.sf.hideField(OPP, "Amount", bed.user("cat"), false);
    const [bad, ...others] = records(bed, 7, "anna", "ben");
    await settle(bed);
    for (const x of others) bed.share(x, "cat");
    await edit(bed, [bad!]);
    let fetches = 0;
    const first = through(bed, ["anna", "ben", "cat"], () =>
      ++fetches > 1 && what === "a fetch fails" ? new Error("HTTP 500") : undefined,
    );
    if (what === "calls run out") first.more = () => fetches < 1;
    first.until = bed.clock + QUARTER + 1000;
    const isBad = (ids: string[]) => ids.includes(bad!);
    refuse(bed, (ids) => {
      if (what === "time runs out") bed.clock += 1000;
      return isBad(ids);
    });
    bed.crashAfter = (call) => what === "a crash comes" && call === "store.willWrite";
    await round(bed, first);
    bed.revive();
    refuse(bed, isBad);
    for (let i = 0; i < 4; i++) await round(bed);
    expect(["anna", "ben", "cat"].map((n) => many(bed, n, others))).toEqual([6, 6, 6]);
    expect(bed.reads("cat", bad!)).toEqual([]);
    expect(bed.store.leftOut(OPP).map((x) => x.id)).toEqual([bad]);
  });

  it("is a record's too when it is new, and alone in a space of its own", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const others = records(bed, 3, "anna", "ben");
    await settle(bed);
    const [bad] = records(bed, 1, "anna");
    await bed.listAll(OPP);
    refuse(bed, (ids) => ids.includes(bad!));
    await round(bed);
    expect(bed.store.leftOut(OPP).map((x) => x.id)).toEqual([bad]);
    expect(await place(bed, "changed")).toBe(true);
    expect(["anna", "ben"].map((n) => many(bed, n, others))).toEqual([3, 3]);
    expect(bed.copies()).toHaveLength(3);
  });

  it("is found out though another one that is left out has its copy still", async () => {
    quiet();
    const bed = await org(...NAMES);
    for (const n of ["cat", "dan"]) {
      for (const field of ["Amount", "Description"]) {
        bed.sf.hideField(OPP, field, bed.user(n), false);
      }
    }
    const [unread, bad, ...others] = records(bed, 8, "anna", "ben");
    await settle(bed);
    bed.sf.hideField(OPP, "Amount", bed.user("anna"));
    await settle(bed);
    const run = () =>
      through(bed, NAMES, (what, ids) =>
        what === "fetch" && ids.includes(unread!) ? new Error("HTTP 500") : undefined,
      );
    refuse(bed, (ids) => ids.includes(bad!));
    // One cannot be fetched for the space it is to move to.
    for (const n of ["cat", "dan"]) bed.share(unread!, n);
    bed.share(unread!, "anna", false);
    await bed.listAll(OPP);
    for (let i = 0; i < 4; i++) await round(bed, run());
    expect(bed.store.leftOut(OPP).map((x) => x.id)).toEqual([unread]);
    for (const id of others) bed.share(id, "cat");
    await edit(bed, [bad!]);
    for (let i = 0; i < 6; i++) await round(bed, run());
    expect(many(bed, "cat", others)).toBe(6);
    expect(new Set(bed.store.leftOut(OPP).map((x) => x.id))).toEqual(new Set([unread, bad]));
  });

  it("is not a connection's for a fetch that failed long ago", async () => {
    quiet();
    const bed = await org("cat", "ben");
    bed.sf.hideField(OPP, "Amount", bed.user("cat"), false);
    const ids = records(bed, 20, "cat");
    await settle(bed);
    const [gone] = records(bed, 1, "cat");
    await bed.listAll(OPP);
    await round(bed, sick(bed, "cat"));
    bed.sf.remove(gone!);
    bed.clock += 7 * 24 * 60 * 60_000;
    for (const id of ids.slice(1)) bed.share(id, "ben");
    await bed.listAll(OPP);
    // Only a full placement sees that all the others change alike.
    bed.store.beginPlacing(OPP, true);
    let put = 0;
    refuse(bed, (some) => ((put += some.length), false));
    for (let i = 0; i < 3; i++) await round(bed);
    // The one that Ben does not see, and not all the others.
    expect([put, many(bed, "ben", ids)]).toEqual([1, 19]);
  });

  it("puts nothing in a space to see whether it works that is not for its readers", async () => {
    quiet();
    const bed = await org("anna", "ben");
    const own = records(bed, 5, "anna");
    const [shared] = records(bed, 1, "anna", "ben");
    await settle(bed);
    // Nothing in the space that Ben reads is current, and nothing can be put there.
    bed.share(own[0]!, "ben");
    await edit(bed, [shared!]);
    const bad = [own[0]!, shared!];
    refuse(bed, (ids) => ids.some((id) => bad.includes(id)));
    for (let i = 0; i < 3; i++) {
      await round(bed);
      expect(many(bed, "ben", own.slice(1))).toBe(0);
    }
    expect(bed.store.leftOut(OPP)).toEqual([]);
    expect(many(bed, "anna", [...own, shared!])).toBe(6);
  });

  it.each([false, true])(
    "is nobody else's when a connection fetches nothing for an hour (one edited: %s)",
    async (edited) => {
      quiet();
      const bed = await org("cat", "dan");
      bed.sf.hideField(OPP, "Amount", bed.user("cat"), false);
      bed.sf.hideField(OPP, "Description", bed.user("dan"), false);
      const [own, ...others] = records(bed, 20, "cat");
      await settle(bed);
      for (const x of others) bed.share(x, "dan");
      if (edited) bed.sf.edit(own!, { Amount: 777, Name: "New" });
      const seen: number[] = [];
      for (let i = 0; i < 9; i++) {
        await bed.listAll(OPP);
        await bed.ask(OPP);
        bed.store.beginPlacing(OPP, true);
        await round(bed, sick(bed, "cat"));
        expect(many(bed, "cat", [own!, ...others])).toBe(20);
        seen.push(many(bed, "dan", others));
      }
      // Till then it may pass, and the space is to get Dan.
      expect(seen[2]).toBe(0);
      expect(seen.at(-1)).toBe(19);
      for (let i = 0; i < 3; i++) await round(bed);
      expect(await place(bed)).toBe(true);
      expect(isNew(bed, "cat", [own!])).toBe(edited ? 1 : 0);
      // Without the edit nothing had to be fetched through Cat since.
      expect(bed.store.silent(OPP).length).toBe(edited ? 0 : 1);
      expect(bed.copies()).toHaveLength(20);
    },
  );

  it("takes no more time than there is, when many fail by themselves", async () => {
    quiet();
    const bed = await org("anna");
    const ids = records(bed, 300, "anna");
    await bed.listAll(OPP);
    const bad = new Set(ids.filter((_, i) => i % 5 === 1));
    const until = bed.clock + 5000;
    let late = 0;
    refuse(bed, (some) => some.some((id) => bad.has(id)));
    const { before } = bed;
    bed.before = (what, args) => {
      if (!what.startsWith("pear.")) return;
      if (bed.clock >= until) late++;
      bed.clock += 100;
      before(what, args);
    };
    expect(await placeObject(bed.run({ until }), OPP)).toBe(false);
    expect(late).toBeLessThan(3);
  });

  it("forgets a refused sign-in when a fetch is answered", async () => {
    quiet();
    const bed = await org("anna");
    const [id] = records(bed, 1, "anna");
    await settle(bed);
    const refused = () => through(bed, ["anna"], () => new SessionRefused("HTTP 401"));
    const own = records(bed, 2, "anna");
    await bed.listAll(OPP);
    await round(bed, refused());
    // The other one is refused with it, so it is still to be fetched.
    await round(bed, bed.run({ batch: 1, more: once() }));
    expect(many(bed, "anna", own)).toBe(1);
    await round(bed, refused());
    expect(many(bed, "anna", [id!])).toBe(1);
  });

  it("forgets a refused sign-in when anything else is answered", async () => {
    quiet();
    const bed = await org("anna");
    const [id] = records(bed, 1, "anna");
    await settle(bed);
    const refused = () => through(bed, ["anna"], () => new SessionRefused("HTTP 401"));
    records(bed, 1, "anna");
    await bed.listAll(OPP);
    await round(bed, refused());
    await bed.listAll(OPP);
    bed.clock += 7 * 24 * 60 * 60_000;
    await round(bed, refused());
    expect(many(bed, "anna", [id!])).toBe(1);
  });

  it("does not bring back a record that was deleted, to see whether the space works", async () => {
    quiet();
    const bed = await org("anna");
    const [a, , , d] = records(bed, 4, "anna");
    await bed.listAll(OPP);
    // It is taken, refused twice, and taken again, so it is blamed, and deleted.
    let puts = 0;
    refuse(bed, (ids) => {
      if (ids.length > 1 || (ids[0] !== a && ids[0] !== d)) return true;
      return ids[0] === a && [2, 3].includes(++puts);
    });
    await placeObject(bed.run({ batch: 2 }), OPP).catch(() => {});
    await bed.drain();
    bed.revive();
    bed.share(a!, "anna", false);
    await bed.listAll(OPP);
    for (let i = 0; i < 4; i++) {
      await bed.ask(OPP);
      await placeObject(bed.run(), OPP, "changed");
      await bed.drain();
    }
    expect(bed.copies().filter((c) => c.rkey === a)).toEqual([]);
  });
});

describe("taking much away", () => {
  /** Anna reads n records. */
  async function many(n: number, ...names: string[]) {
    const bed = await setup("anna", ...names);
    const ids = bed.sf.addRecords(OPP, Array.from({ length: n }, () => ({ Amount: 1 })));
    for (const id of ids) for (const name of ["anna", ...names]) bed.share(id, name);
    const rows = ids.map((id) => ({ id, stamp: bed.sf.stampOf(id) }));
    for (const slot of bed.slots()) {
      await bed.refresh(slot, OPP);
      bed.store.page(slot, OPP, {}, rows);
    }
    bed.store.gains(OPP);
    await place(bed);
    await bed.drain();
    bed.log.length = 0;
    return { bed, ids };
  }

  it("deletes a space in which nothing stays as one, not record by record", async () => {
    const { bed } = await many(3000);
    bed.connect();
    expect(await placeObject(bed.run({ more: () => false }), OPP)).toBe(true);
    expect(pearLog(bed)).toEqual(["deleteSpace"]);
    expect(bed.log.length).toBeLessThan(20);
    expect(bed.h.pear.spaces.size).toBe(0);
    expect(bed.store.spaces()).toEqual([]);
    expect(bed.sql.exec("SELECT id FROM sf_records LIMIT 1")).toEqual([]);
  });

  it("keeps a space that nobody was let into yet, as records belong in it", async () => {
    const bed = await setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.listAll(OPP);
    bed.crashAfter = (what) => what === "store.placed";
    await expect(place(bed)).rejects.toThrow(Crash);
    bed.revive();
    bed.log.length = 0;
    expect(await place(bed)).toBe(true);
    await bed.h.drain();
    expect(pearLog(bed)).toEqual(["setMembers"]);
    expect(amount(bed, "anna", id)).toEqual(["1"]);
  });

  it("does so too when its readers lost each of its records", async () => {
    const { bed, ids } = await many(30);
    for (const id of ids) bed.share(id, "anna", false);
    await bed.list(bed.slotOf("anna"), OPP);
    bed.log.length = 0;
    expect(await place(bed, "changed")).toBe(true);
    expect(pearLog(bed)).toEqual(["deleteSpace"]);
    expect(bed.copies()).toEqual([]);
  });

  it("goes on after a crash, once pear deleted the space and in between", async () => {
    for (const point of ["store.removeSpaces", "pear.deleteSpace", "store.dropSpace"]) {
      const { bed, ids } = await many(30);
      for (const id of ids) bed.share(id, "anna", false);
      await bed.list(bed.slotOf("anna"), OPP);
      bed.crashAfter = (what) => what === point;
      await expect(placeObject(bed.run({ batch: 7 }), OPP, "changed")).rejects.toThrow(Crash);
      bed.revive();
      // They get some back: nothing may be taken for being there still.
      for (const id of ids.slice(0, 20)) bed.share(id, "anna");
      await bed.listAll(OPP);
      for (let i = 0; i < 4; i++) {
        await place(bed, "changed");
        await bed.drain();
      }
      expect(bed.copies().filter((c) => c.readers.includes(did("anna")))).toHaveLength(20);
      expect(bed.store.dyingSpaces()).toEqual([]);
    }
  });

  it("stops when its time is over, and first does what somebody still reads", async () => {
    const { bed, ids } = await many(40, "ben");
    bed.connect("anna", "ben", "cat");
    const cats = [...Array(11)].map(() => bed.record(OPP, { Amount: 2 }, "cat"));
    await bed.listAll(OPP);
    // Cat's space is filled, and nobody let in yet, when it stops.
    bed.crashAfter = (what) => what === "store.placed";
    await expect(place(bed)).rejects.toThrow(Crash);
    bed.revive();
    // Nobody reads ten of Cat's now; one stays, so the space cannot go. Ben loses some he reads.
    const lost = ids.slice(-10);
    for (const id of lost) bed.share(id, "ben", false);
    for (const id of cats.slice(1)) bed.share(id, "cat", false);
    await bed.listAll(OPP);
    const until = bed.clock + 10;
    const at: string[] = [];
    bed.before = (what) => {
      if (what.startsWith("pear.delete")) at.push(what);
      if (what === "pear.deleteRecords") bed.clock += 5;
    };
    const done = await placeObject(bed.run({ until, batch: 4 }), OPP, "changed");
    expect(done).toBe(false);
    expect(at.filter((w) => w === "pear.deleteRecords")).toHaveLength(2);
    expect(lost.filter((id) => bed.reads("ben", id).length === 0)).toHaveLength(8);
    bed.revive();
    for (let i = 0; i < 4; i++) {
      await place(bed, "changed");
      await bed.drain();
    }
    expect(lost.filter((id) => bed.reads("ben", id).length > 0)).toEqual([]);
    expect(ids.filter((id) => bed.reads("anna", id).length !== 1)).toEqual([]);
    expect(cats.map((id) => bed.reads("cat", id).length)).toEqual([1, ...Array(10).fill(0)]);
  });

  it("looks at the time between spaces, whatever is done with them", async () => {
    const names = ["anna", "ben", "cat"];
    const bed = await setup(...names);
    for (let n = 1; n < 8; n++) bed.record(OPP, {}, ...names.filter((_, i) => n & (1 << i)));
    await settle(bed);
    await placeSchemas(bed.run(), OPP);
    await bed.drain();
    const over = () => bed.run({ until: bed.clock - 1 });
    const count = async (work: () => Promise<unknown>) => {
      bed.log.length = 0;
      await work();
      return pearLog(bed).length;
    };
    for (const s of bed.store.spaces()) bed.store.missing(s.key);
    expect(await count(() => placeObject(over(), OPP))).toBe(0);
    await place(bed);
    await bed.drain();
    bed.connect();
    expect(await count(() => placeObject(over(), OPP))).toBe(0);
    expect(await count(() => placeSchemas(over(), OPP))).toBe(0);
    let calls = 0;
    const some = bed.run({ until: 1, now: () => (calls++ < 3 ? 0 : 1) });
    const n = await count(() => placeObject(some, OPP));
    expect(n).toBeGreaterThan(0);
    expect(n).toBeLessThan(4);
    for (let i = 0; i < 2; i++) await place(bed);
    await placeSchemas(bed.run(), OPP);
    expect(bed.h.pear.spaces.size).toBe(0);
  });

  it("stays owed when pear refuses the session, however it was to be deleted", async () => {
    for (const whole of [false, true]) {
      const { bed, ids } = await many(6, "ben");
      const lost = whole ? ids : ids.slice(0, 2);
      for (const id of lost) for (const n of ["anna", "ben"]) bed.share(id, n, false);
      await bed.listAll(OPP);
      bed.h.pear.refused = ({ method }) => method === "deleteRecords" || method === "deleteSpace";
      for (let i = 0; i < 2; i++) {
        await expect(place(bed, "changed")).rejects.toMatchObject({ error: "NotAuthorized" });
      }
      expect(bed.copies()).toHaveLength(6);
      bed.h.pear.refused = false;
      expect(await place(bed, "changed")).toBe(true);
      expect(bed.copies()).toHaveLength(6 - lost.length);
    }
  });

  it("stays owed too when it is an object that is to be removed", async () => {
    const { bed } = await many(3);
    bed.store.setObjects(["Account"]);
    bed.h.pear.refused = true;
    await expect(removeObject(bed.run(), OPP)).rejects.toMatchObject({ error: "NotAuthorized" });
    bed.h.pear.refused = false;
    expect(bed.store.spaces()).toHaveLength(1);
    expect(await removeObject(bed.run(), OPP)).toBe(true);
    expect(bed.h.pear.spaces.size).toBe(0);
  });
});

describe("a full placement that did not finish", () => {
  /** Ben's view changes, which flags no record: only a full placement gives him copies. */
  async function viewChanged() {
    const bed = await setup("anna", "ben");
    const ids = [1, 2].map((n) => bed.record(OPP, { Amount: n }, "anna", "ben"));
    await settle(bed);
    bed.sf.hideField(OPP, "Amount", bed.user("ben"));
    await bed.listAll(OPP);
    expect(bed.store.lots(OPP, "changed")).toEqual([]);
    return { bed, ids };
  }

  async function finishes(bed: Bed, ids: string[]) {
    expect(owed(bed)).toEqual([OPP]);
    bed.revive();
    for (let i = 0; i < 4; i++) {
      await place(bed, "changed");
      await bed.drain();
    }
    expect(ids.map((id) => amount(bed, "ben", id))).toEqual(ids.map(() => [null]));
    expect(ids.map((id) => bed.reads("anna", id).length)).toEqual(ids.map(() => 1));
    expect(owed(bed)).toEqual([]);
  }

  it.each(["store.beginPlacing", "store.addSpace", "store.willWrite", "pear.putRecords"])(
    "is owed as one after a crash at %s",
    async (point) => {
      const { bed, ids } = await viewChanged();
      bed.crashAfter = (what) => what === point;
      await expect(place(bed)).rejects.toThrow(Crash);
      await finishes(bed, ids);
    },
  );

  it("is owed as one after a failed fetch", async () => {
    quiet();
    const { bed, ids } = await viewChanged();
    expect(await placeObject(down(bed, "ben"), OPP)).toBe(false);
    await finishes(bed, ids);
  });

  it("is owed as one while a home is held", async () => {
    const bed = await setup("anna", "cat");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    const own = bed.record(OPP, { Amount: 9 }, "cat");
    await settle(bed);
    // Cat's space gets its readers again, and pear does not have them yet.
    const space = bed.store.spaces(OPP).find((s) => bits.has(s.readers, bed.slotOf("cat")))!;
    for (const readers of ["", space.readers]) {
      bed.store.setReaders([{ space: space.id, readers }]);
    }
    bed.share(id, "cat");
    await bed.listAll(OPP);
    expect(await place(bed)).toBe(false);
    expect(owed(bed)).toEqual([OPP]);
    expect(bed.reads("cat", id)).toEqual([]);
    await bed.drain();
    expect(await place(bed, "changed")).toBe(true);
    expect(owed(bed)).toEqual([]);
    expect([amount(bed, "cat", id), amount(bed, "cat", own)]).toEqual([[null], [null]]);
    expect(bed.store.spaces(OPP)).toHaveLength(2);
  });

  it("is owed as one while a home is unsettled", async () => {
    const { bed, ids } = await viewChanged();
    const [, second] = ids;
    // Anna's copies are to be written again, in a space whose readers are not applied.
    bed.sf.edit(second!, { Amount: 20 });
    await bed.listAll(OPP);
    await bed.ask(OPP);
    expect(bed.store.spaces(OPP)).toMatchObject([{ settled: false }]);
    expect(await place(bed)).toBe(false);
    await finishes(bed, ids);
    expect(amount(bed, "anna", second!)).toEqual(["20"]);
  });
});

describe("a space pear says is missing", () => {
  async function placed() {
    const bed = await setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    const [space] = bed.store.spaces();
    return { bed, id, space: space! };
  }

  it("is made again, and written once its readers are applied", async () => {
    const { bed, id, space } = await placed();
    bed.h.pear.spaces.delete(bed.uri(space.key));
    const next = bed.record(OPP, { Amount: 2 }, "anna");
    await bed.listAll(OPP);
    await expect(place(bed, "changed")).rejects.toMatchObject({ error: "SpaceNotFound" });
    bed.log.length = 0;
    // It may have been there all along, with readers we do not know of.
    expect(await place(bed, "changed")).toBe(false);
    expect(pearLog(bed)).toEqual(["createClosedSpace"]);
    await bed.drain();
    expect(await place(bed, "changed")).toBe(true);
    expect([amount(bed, "anna", id), amount(bed, "anna", next)]).toEqual([["1"], ["2"]]);
  });

  it("is resolved whatever object is placed, and a schema space's record written again", async () => {
    const { bed } = await placed();
    await placeSchemas(bed.run(), OPP);
    await bed.drain();
    const [schema] = bed.store.schemaSpaces(OPP);
    bed.h.pear.spaces.delete(bed.uri(schema!.key));
    bed.store.missing(schema!.key);
    await placeObject(bed.run(), "Account", "changed");
    expect(bed.store.missingSpaces(10)).toEqual([]);
    await placeSchemas(bed.run(), OPP);
    expect(bed.reads("anna", OPP)).toEqual([]);
    await bed.drain();
    await placeSchemas(bed.run(), OPP);
    expect(bed.reads("anna", OPP)).toHaveLength(1);
  });

  it("does not hold up the other spaces when pear refuses to make it", async () => {
    const { bed, space } = await placed();
    bed.store.missing(space.key);
    bed.users("dan");
    bed.connect("anna", "dan");
    const id = bed.record(OPP, { Amount: 3 }, "dan");
    await bed.listAll(OPP);
    let refused = false;
    bed.before = (what) => {
      if (what !== "pear.createClosedSpace" || refused) return;
      refused = true;
      throw new PearError(500, "Oops");
    };
    await expect(place(bed)).rejects.toThrow("Oops");
    await bed.drain();
    expect(amount(bed, "dan", id)).toEqual(["3"]);
  });
});

describe("a record too large for pear", () => {
  it("is left out with a warning, and does not come back", async () => {
    const warn = quiet();
    const bed = await setup("anna", "cat");
    const id = bed.record(OPP, { Name: "Small", Amount: 1 }, "anna", "cat");
    const fine = bed.record(OPP, { Name: "Other" }, "anna", "cat");
    await settle(bed);
    const secret = "s€cret".repeat(150_000);
    bed.sf.edit(id, { Description: secret });
    await settle(bed);
    // Not the old copy either.
    expect([bed.reads("anna", id), bed.reads("cat", id)]).toEqual([[], []]);
    expect(bed.reads("anna", fine)).toHaveLength(1);
    expect(warn).toHaveBeenCalledTimes(1);
    const said = JSON.stringify(warn.mock.calls);
    expect(said).toContain(OPP);
    expect(said).toContain(id);
    expect(said).toMatch(/"bytes":1[2-3]\d{5}\b/);
    expect(said).not.toContain("cret");

    bed.sf.requests.length = 0;
    expect(await place(bed, "changed")).toBe(true);
    expect(await place(bed)).toBe(true);
    expect(bed.sf.requests).toEqual([]);
    // Nor when it has other readers.
    bed.share(id, "cat", false);
    await settle(bed);
    expect(bed.store.lots(OPP, "changed")).toEqual([]);
    bed.sf.edit(id, { Description: "short" });
    await settle(bed);
    expect(bed.reads("anna", id)).toHaveLength(1);
  });
});

describe("object records", () => {
  const INVOICE = "Invoice__c";
  const NAMES = ["Amount__c", "Secret__c", "Tax__c"];

  /** Tax__c is a formula, so dropped; Cat sees neither it nor Secret__c. */
  async function custom() {
    const bed = await setup();
    bed.sf.addObject({
      name: INVOICE,
      fields: [
        { name: "Amount__c", type: "currency" },
        { name: "Secret__c", type: "string" },
        { name: "Tax__c", type: "currency", calculated: true },
      ],
    });
    bed.sf.hideField(INVOICE, "Secret__c", bed.user("cat"));
    bed.sf.hideField(INVOICE, "Tax__c", bed.user("cat"));
    bed.store.setObjects([INVOICE]);
    return bed;
  }
  const fields = (bed: Bed, name: string) =>
    bed.reads(name, INVOICE).map((r) =>
      (r.fields as { name: string }[]).map((f) => f.name).filter((f) => NAMES.includes(f)),
    );
  const schemas = async (bed: Bed) => {
    await placeSchemas(bed.run(), INVOICE);
    await bed.drain();
  };

  it("come with a custom object's records, one that each view can read", async () => {
    const bed = await custom();
    const id = bed.record(INVOICE, { Amount__c: 12.5, Secret__c: "x" }, "anna", "cat");
    await settle(bed, INVOICE);
    await schemas(bed);
    const [mine] = bed.reads("anna", id);
    expect(mine).toMatchObject({
      $type: `${NS}.record`,
      attributes: { type: INVOICE },
      Amount__c: "12.5",
      Secret__c: "x",
    });
    expect(bed.reads("cat", id)[0]).not.toHaveProperty("Secret__c");
    expect(bed.reads("cat", INVOICE)[0]).toMatchObject({ $type: `${NS}.object`, name: INVOICE });
    expect(fields(bed, "anna")).toEqual([NAMES]);
    expect(fields(bed, "ben")).toEqual([NAMES]);
    expect(fields(bed, "cat")).toEqual([["Amount__c"]]);
    // Nothing more to write.
    bed.log.length = 0;
    await schemas(bed);
    expect(bed.log).toEqual([]);
  });

  it("name a dropped field only if everyone of the view drops it", async () => {
    const bed = await custom();
    bed.connect("anna");
    await bed.listAll(INVOICE);
    await schemas(bed);
    expect(fields(bed, "anna")).toEqual([NAMES]);
    // Ben has Anna's view, but does not see Tax__c: he reads the record once it is gone from it.
    bed.sf.hideField(INVOICE, "Tax__c", bed.user("ben"));
    bed.connect("anna", "ben");
    await bed.listAll(INVOICE);
    expect(bed.store.views(INVOICE)).toHaveLength(1);
    bed.before = boom("pear.putRecords");
    await expect(placeSchemas(bed.run(), INVOICE)).rejects.toThrow("refused");
    await bed.drain();
    expect(fields(bed, "ben")).toEqual([]);
    bed.revive();
    await schemas(bed);
    expect(fields(bed, "anna")).toEqual([["Amount__c", "Secret__c"]]);
    expect(fields(bed, "ben")).toEqual([["Amount__c", "Secret__c"]]);
  });

  it("go when no connection has their view any more", async () => {
    const bed = await custom();
    await bed.listAll(INVOICE);
    await schemas(bed);
    expect(bed.h.pear.spaces.size).toBe(2);
    bed.connect("anna");
    await schemas(bed);
    expect(bed.h.pear.spaces.size).toBe(1);
    expect(fields(bed, "anna")).toEqual([NAMES]);
  });

  it("are found missing, and get their readers again, when their space is gone", async () => {
    const bed = await custom();
    bed.connect("anna");
    await bed.listAll(INVOICE);
    await schemas(bed);
    const [space] = bed.store.schemaSpaces();
    // Another write is due, and the space is not there.
    bed.store.setHolds(space!.id, "");
    bed.h.pear.spaces.delete(bed.uri(space!.key));
    await expect(schemas(bed)).rejects.toMatchObject({ error: "SpaceNotFound" });
    for (let i = 0; i < 3; i++) await schemas(bed);
    expect(fields(bed, "anna")).toEqual([NAMES]);
  });

  it("are made by a later call when a crash came before pear had the space", async () => {
    const bed = await custom();
    await bed.listAll(INVOICE);
    bed.crashAfter = (what) => what === "store.addSpace";
    await expect(placeSchemas(bed.run(), INVOICE)).rejects.toThrow(Crash);
    bed.revive();
    await expect(schemas(bed)).rejects.toMatchObject({ error: "SpaceNotFound" });
    for (let i = 0; i < 2; i++) await schemas(bed);
    expect(fields(bed, "cat")).toEqual([["Amount__c"]]);
    expect(bed.store.schemaSpaces()).toHaveLength(2);
  });
});

describe("a placement that is cut short while no calls are left", () => {
  it("is gone on with, so that records everyone lost are deleted", async () => {
    const bed = await setup("anna", "ben");
    const ids = [1, 2, 3, 4].map((n) => bed.record(OPP, { Amount: n }, "anna", "ben"));
    await settle(bed);
    for (const id of ids.slice(0, 2)) for (const name of ["anna", "ben"]) bed.share(id, name, false);
    await bed.listAll(OPP);
    const bens = () => ids.filter((id) => bed.reads("ben", id).length > 0);
    const more = () => false;
    expect(await placeObject(bed.run({ more, until: bed.clock - 1 }), OPP, "changed")).toBe(false);
    await bed.drain();
    // Its time was over before it came to them.
    expect(bens()).toEqual(ids);
    await placeObject(bed.run({ more }), OPP, "changed");
    await bed.drain();
    expect(bens()).toEqual(ids.slice(2));
  });
});

describe("an object no longer chosen", () => {
  it("is removed, spaces and all, and no other object", async () => {
    const bed = await setup("anna");
    const gone = bed.record(OPP, { Amount: 1 }, "anna");
    const stays = bed.record("Account", { Name: "Acme" }, "anna");
    await settle(bed);
    await settle(bed, "Account");
    await placeSchemas(bed.run(), OPP);
    bed.store.setObjects(["Account"]);
    // It asks nothing of Salesforce, so only its time is a bound.
    const run = bed.run({ more: () => false, until: bed.clock });
    expect(await removeObject(run, OPP)).toBe(false);
    bed.crashAfter = (what) => what === "pear.deleteSpace";
    await expect(removeObject(bed.run(), OPP)).rejects.toThrow(Crash);
    bed.revive();
    expect(await removeObject(bed.run(), OPP)).toBe(true);
    expect(bed.copies().map((c) => c.rkey)).toEqual([stays]);
    expect(bed.reads("anna", gone)).toEqual([]);
    expect(bed.store.spaces().map((s) => s.object)).toEqual(["Account"]);
    expect(bed.store.schemaSpaces()).toEqual([]);
  });

  it("comes back whole when chosen again before it was all removed", async () => {
    const bed = await setup("anna");
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await settle(bed);
    bed.store.setObjects(["Account"]);
    bed.crashAfter = (what) => what === "pear.deleteSpace";
    await expect(removeObject(bed.run(), OPP)).rejects.toThrow(Crash);
    bed.revive();
    bed.store.setObjects([OPP]);
    await bed.listAll(OPP);
    for (let i = 0; i < 4; i++) {
      await place(bed).catch(() => {});
      await bed.drain();
    }
    expect(amount(bed, "anna", id)).toEqual(["1"]);
  });
});

describe("applying readers", () => {
  async function unapplied() {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    await bed.listAll(OPP);
    await place(bed);
    const [space] = bed.store.spaces();
    return { bed, id, space: space! };
  }

  it("ignores a space deleted meanwhile", async () => {
    const { bed } = await unapplied();
    bed.h.enqueue("access", { t: "apply", keys: ["gone"] });
    await bed.h.drain();
    expect(bed.h.failures).toEqual([]);
    expect(bed.h.pear.calls.filter((c) => c.method === "setMembers")).toHaveLength(1);
  });

  /** A promise, and what fulfils it. */
  function gate() {
    let open!: () => void;
    const opened = new Promise<void>((done) => (open = done));
    return { open, opened };
  }

  it.each(["leaves", "loses the record"])(
    "never leaves older readers for good, whichever message lands last: a member %s",
    async (how) => {
      const { bed, id, space } = await unapplied();
      bed.h.queues.access.length = 0;
      const { handleAccess } = bed.connector;
      const body = { t: "apply" as const, keys: [space.key] };
      const base = bed.hooked(bed.h.context("access"));
      const [first, second] = [gate(), gate()];
      const nap = () => new Promise((done) => setImmediate(done));
      // One waits right after it got its generation, or else before it writes.
      const slow: typeof base = {
        ...base,
        state: {
          ...base.state,
          nextGeneration: async (key) => {
            const gen = await base.state.nextGeneration(key);
            await first.opened;
            return gen;
          },
        },
        pear: {
          ...base.pear,
          setMembers: async (...args) => (await first.opened, base.pear.setMembers(...args)),
        },
      };
      const one = handleAccess(slow, body);
      await nap();
      // The other read the readers, and is slow to write them.
      const late: typeof base = {
        ...base,
        pear: {
          ...base.pear,
          setMembers: async (...args) => (await second.opened, base.pear.setMembers(...args)),
        },
      };
      const two = handleAccess(late, body);
      await nap();
      if (how === "leaves") {
        bed.connect("anna");
      } else {
        bed.share(id, "ben", false);
        await bed.list(bed.slotOf("ben"), OPP);
        await place(bed, "changed");
      }
      first.open();
      await one;
      second.open();
      await two;
      const [now] = bed.store.spaces();
      const extra = amount(bed, "ben", id).length > 0;
      expect({ extra, settled: now!.settled }).not.toEqual({ extra: true, settled: true });
      await bed.drain();
      bed.sf.edit(id, { Amount: 777 });
      await settle(bed);
      expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([["777"], []]);
    },
  );

  it("marks a space pear does not have, and goes on with the others", async () => {
    const { bed, space } = await unapplied();
    const other = bed.record(OPP, { Amount: 2 }, "anna");
    await bed.listAll(OPP);
    await place(bed);
    bed.h.pear.spaces.delete(bed.uri(space.key));
    await bed.drain();
    expect(bed.h.failures).toEqual([]);
    expect(bed.store.missingSpaces(10).map((s) => s.key)).toEqual([space.key]);
    expect(amount(bed, "anna", other)).toEqual(["2"]);
  });

  it("does at most 25 spaces a message, the rest though one fails", async () => {
    const bed = await setup();
    const names = Array.from({ length: 27 }, (_, i) => `u${i}`);
    bed.users(...names);
    bed.connect(...names);
    for (const n of names) bed.record(OPP, { Amount: 1 }, n);
    await bed.listAll(OPP);
    await place(bed);
    const sizes = bed.h.queues.access.map((m) => (m.body as { keys: string[] }).keys.length);
    expect(sizes).toEqual([25, 2]);
    let refused = false;
    bed.before = (what) => {
      if (what !== "pear.setMembers" || refused) return;
      refused = true;
      throw new PearError(500, "Oops");
    };
    await bed.h.drain(1);
    expect(bed.h.failures).toHaveLength(1);
    const { keys } = bed.h.failures[0]!.body as { keys: string[] };
    expect(bed.copies().filter((c) => c.readers.length === 1)).toHaveLength(keys.length - 1);
    await bed.h.drain();
    expect(bed.copies().filter((c) => c.readers.length === 1)).toHaveLength(27);
  });
});

describe("the handlers", () => {
  it("place what is owed and apply readers a crash left, by tick", async () => {
    const bed = await setup("anna");
    bed.store.setObjects([OPP]);
    const id = bed.record(OPP, { Amount: 1 }, "anna");
    await bed.listAll(OPP);
    bed.calm();
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain();
    expect(amount(bed, "anna", id)).toEqual(["1"]);
    expect(bed.reads("anna", OPP)).toHaveLength(1);
    bed.store.setReaders([{ space: bed.store.spaces()[0]!.id, readers: "" }]);
    bed.store.setObjects(["Account"]);
    bed.calm();
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain();
    expect(bed.h.pear.spaces.size).toBe(0);
    expect([bed.h.failures, bed.h.violations]).toEqual([[], []]);
  });

  it("takes lost records away in every object when Salesforce's limit is reached", async () => {
    const bed = await setup("anna", "ben");
    bed.store.setObjects([OPP, "Account"]);
    const [one, two] = [OPP, "Account"].map((object) => {
      bed.record(object, { Name: "stays" }, "anna", "ben");
      return bed.record(object, { Name: "goes" }, "anna", "ben");
    });
    for (const object of [OPP, "Account"]) await settle(bed, object);
    for (const id of [one!, two!]) bed.share(id, "ben", false);
    for (const object of [OPP, "Account"]) await bed.listAll(object);
    bed.calm();
    bed.store.progress.limited(bed.slotOf("ben"), 60);
    failFetch(bed, "anna", "REQUEST_LIMIT_EXCEEDED", 403);
    bed.sf.requests.length = 0;
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain(1);
    expect(bed.h.failures).toEqual([]);
    expect(bed.store.progress.paused()).toEqual(["limit"]);
    expect(bed.sf.requests).toHaveLength(1);
    expect([bed.reads("ben", one!), bed.reads("ben", two!)]).toEqual([[], []]);
    // The cron's next one goes on.
    bed.clock += 15 * 60_000;
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain();
    expect([bed.reads("anna", one!).length, bed.reads("anna", two!).length]).toEqual([1, 1]);
  });

  it("says when a map of identities was made", () => {
    vi.spyOn(Date, "now").mockReturnValue(1234);
    const map = { u1: did("anna") };
    expect(identitiesSet(map)).toEqual([
      { lane: "access", body: { t: "identities.set", map, at: 1234 } },
    ]);
  });

  it("publish identities, and restage in as few requests as can be", async () => {
    const bed = await setup("anna");
    for (let i = 0; i < 60; i++) bed.h.state.stageReaders(`space-${i}`, ["u1"]);
    const sends = bed.h.sends;
    for (const { lane, body } of identitiesSet({ u1: did("anna") })) bed.h.enqueue(lane, body);
    await bed.h.drain(1);
    expect(bed.h.queues.access.map((m) => (m.body as { keys: string[] }).keys.length)).toEqual([
      25, 25, 10,
    ]);
    // One for the restage, one for the publishing.
    expect(bed.h.sends - sends).toBe(2);
    await bed.h.drain();
    const uri = `at:space/${GROUP}/${NS}.identities/self`;
    expect(bed.h.pear.records(uri, `${NS}.identity`).get("u1")).toMatchObject({
      did: did("anna"),
    });
    expect(bed.h.failures).toEqual([]);
  });
});
