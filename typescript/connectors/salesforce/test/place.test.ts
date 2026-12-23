import { afterEach, describe, expect, it, vi } from "vitest";

import { PearError } from "@habitat-network/connector-sdk";

import { bits } from "../src/bits.ts";
import { identitiesSet } from "../src/handlers.ts";
import { placeObject, placeSchemas, removeObject } from "../src/place.ts";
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
    failFetch(bed, "anna");
    expect(await place(bed, "changed")).toBe(false);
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
    let refused = 0;
    bed.before = (what) => {
      if (what === "pear.putRecords" && refused++ === 0) throw new PearError(500, "Oops");
    };
    await expect(place(bed, "changed")).rejects.toThrow("Oops");
    expect(refused).toBe(2);
    expect(amount(bed, "ben", lost)).toEqual([]);
    bed.revive();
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
    const last = bed.log.lastIndexOf("store.setReaders");
    expect(bed.log.indexOf("pear.deleteRecords")).toBeLessThan(last);
    expect(bed.log.filter((w) => w === "store.setReaders")).toHaveLength(1);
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
      if (why === "a failed fetch") failFetch(bed, "anna");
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

  it("tries another reader when the first can no longer read the record, who gets none", async () => {
    const bed = await setup("anna", "ben");
    const id = bed.record(OPP, { Amount: 1 }, "anna", "ben");
    const other = bed.record(OPP, { Amount: 2 }, "anna", "ben");
    await bed.listAll(OPP);
    bed.share(id, "anna", false);
    expect(await place(bed)).toBe(false);
    expect(bed.copies().map((c) => c.rkey)).toEqual([other]);
    expect(await place(bed, "changed")).toBe(true);
    await bed.drain();
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([[], ["1"]]);
    expect([amount(bed, "anna", other), amount(bed, "ben", other)]).toEqual([["2"], ["2"]]);
  });

  it("takes readers away only when Salesforce says they have no access", async () => {
    const warn = quiet();
    for (const [code, status, reads] of [
      ["INVALID_TYPE", 400, 0],
      ["NOT_FOUND", 404, 0],
      ["INSUFFICIENT_ACCESS", 403, 0],
      ["INVALID_FIELD", 400, 1],
      ["UNKNOWN_EXCEPTION", 500, 1],
      ["QUERY_TIMEOUT", 400, 1],
    ] as const) {
      const bed = await setup("anna");
      const id = bed.record(OPP, { Amount: 1 }, "anna");
      await settle(bed);
      bed.record(OPP, { Amount: 2 }, "anna");
      await bed.listAll(OPP);
      failFetch(bed, "anna", code, status);
      expect(await place(bed, "changed"), code).toBe(false);
      await bed.drain();
      expect(bed.reads("anna", id).length, code).toBe(reads);
    }
    expect(warn).toHaveBeenCalledTimes(3);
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

  it("stops at Salesforce's limit, keeps what is done and says so", async () => {
    const bed = await setup("anna", "ben");
    bed.record(OPP, { Amount: 1 }, "anna");
    bed.record(OPP, { Amount: 2 }, "ben");
    await bed.listAll(OPP);
    failFetch(bed, "ben", "REQUEST_LIMIT_EXCEEDED", 403);
    await expect(place(bed)).rejects.toMatchObject({ name: "RateLimited" });
    expect(owed(bed)).toEqual([OPP]);
    await bed.drain();
    const copies = bed.copies().map((c) => [c.readers, c.value.Amount]);
    // Whichever came first; one that is placed is readable.
    for (const [readers] of copies) expect(readers).toHaveLength(1);
    await settle(bed);
    expect(bed.copies()).toHaveLength(2);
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
    failFetch(bed, "ben");
    expect(await place(bed)).toBe(false);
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

describe("an object no longer chosen", () => {
  it("is removed, spaces and all, and no other object", async () => {
    const bed = await setup("anna");
    const gone = bed.record(OPP, { Amount: 1 }, "anna");
    const stays = bed.record("Account", { Name: "Acme" }, "anna");
    await settle(bed);
    await settle(bed, "Account");
    await placeSchemas(bed.run(), OPP);
    bed.store.setObjects(["Account"]);
    expect(await removeObject(bed.run({ more: () => false }), OPP)).toBe(false);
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

  it("reads the readers again when they changed since they were read", async () => {
    const { bed, id, space } = await unapplied();
    const readers = bed.store.readers.bind(bed.store);
    let reads = 0;
    vi.spyOn(bed.store, "readers").mockImplementation((key) => {
      const now = readers(key);
      if (reads++ === 0) bed.store.setReaders([{ space: space.id, readers: bits.of([0]) }]);
      return now;
    });
    const given: unknown[] = [];
    bed.before = (what, args) => {
      if (what === "pear.setMembers") given.push(args[1]);
    };
    await bed.h.drain();
    // Never those of the first reading.
    expect(given).toEqual([[did("anna")]]);
    expect([amount(bed, "anna", id), amount(bed, "ben", id)]).toEqual([["1"], []]);
    expect(bed.store.spaces()).toMatchObject([{ settled: true }]);
  });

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
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain();
    expect(amount(bed, "anna", id)).toEqual(["1"]);
    expect(bed.reads("anna", OPP)).toHaveLength(1);
    bed.store.setReaders([{ space: bed.store.spaces()[0]!.id, readers: "" }]);
    bed.store.setObjects(["Account"]);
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
    failFetch(bed, "anna", "REQUEST_LIMIT_EXCEEDED", 403);
    bed.sf.requests.length = 0;
    bed.h.enqueue("content", { t: "tick" });
    await bed.h.drain(1);
    expect(bed.h.failures).toMatchObject([{ error: { name: "RateLimited" } }]);
    expect(bed.sf.requests).toHaveLength(1);
    expect([bed.reads("ben", one!), bed.reads("ben", two!)]).toEqual([[], []]);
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
