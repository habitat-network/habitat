// FakePear: one group's spaces in memory, behind the SDK's PearApi, with the
// connector rules checked on every call. It models pear where connectors can
// tell the difference:
// - createClosedSpace returns `at:space/<group>/<type>/<skey>` and an
//   existing space is not an error;
// - a new memberspace lists its authority (the group) as a member, as pear
//   does, and setMembers never adds or removes it (the SDK skips it too);
// - putRecords creates or replaces; deleteRecords and deleteSpace of
//   something missing are not errors;
// - writes to, and member calls on, a missing space fail with SpaceNotFound;
// - createRelationSpace makes a relationspace: its readers are its read
//   relations, users directly and, through a space relation, every reader
//   of the subject space. Member calls on it, and relation calls on a
//   memberspace, are violations.
// Rule breaches are recorded in `violations`, not thrown, so a test sees
// every one; the call still takes effect, as it would on a real pear.

import {
  PearError,
  type Did,
  type Lane,
  type PearApi,
  type ReadRelations,
  type RecordKey,
  type RecordPut,
  type SpaceUri,
} from "@habitat-network/connector-sdk";

export interface FakeSpace {
  type: string;
  skey: string;
  /** Who decides the readers: members, or relations. */
  policy: "member" | "relation";
  /** A relationspace's read relations; empty on a memberspace. */
  relations: { users: Set<Did>; spaces: Set<SpaceUri> };
  /** Every member, the authority (the group) included, as pear lists them. */
  members: Set<Did>;
  /** Keyed `<collection>/<rkey>`. */
  records: Map<string, { collection: string; rkey: string; value: Record<string, unknown> }>;
}

export interface PearCall {
  lane?: Lane;
  method: keyof PearApi;
  space?: SpaceUri;
}

export interface FakePearOptions {
  /**
   * The DIDs a reader may be: anything else in a setMembers call is a
   * violation. Undefined means no check.
   */
  allowedReaders?: () => ReadonlySet<Did> | undefined;
}

const recordKey = (collection: string, rkey: string) => `${collection}/${rkey}`;

/** Atproto's record key syntax, as pear checks it. */
const isRecordKey = (rkey: string) =>
  rkey !== "." && rkey !== ".." && /^[A-Za-z0-9._~:-]{1,512}$/.test(rkey);

export class FakePear implements PearApi {
  readonly group: Did;
  readonly spaces = new Map<SpaceUri, FakeSpace>();
  readonly violations: string[] = [];
  readonly calls: PearCall[] = [];
  /**
   * Whether pear refuses the group's session: every call then fails 403
   * NotAuthorized and changes nothing. A function decides call by call.
   */
  refused: boolean | ((call: PearCall) => boolean) = false;
  private readonly allowedReaders?: () => ReadonlySet<Did> | undefined;

  constructor(group: Did, opts: FakePearOptions = {}) {
    this.group = group;
    this.allowedReaders = opts.allowedReaders;
  }

  /** Refuses the session at the first of each of these methods' calls on each space. */
  refuseOnce(...methods: (keyof PearApi)[]): void {
    const seen = new Set<string>();
    this.refused = ({ method, space }) => {
      const key = `${method} ${space}`;
      if (!methods.includes(method) || seen.has(key)) return false;
      seen.add(key);
      return true;
    };
  }

  /** The URI pear gives the group's space of this type and key. */
  spaceUri(spaceType: string, skey: string): SpaceUri {
    return `at:space/${this.group}/${spaceType}/${skey}`;
  }

  /** The space's readers: its members without the authority, sorted. */
  readers(space: SpaceUri): Did[] {
    const s = this.spaces.get(space);
    if (!s) return [];
    return [...s.members].filter((d) => d !== this.group).sort();
  }

  /**
   * Everyone who reads the space, the authority aside, sorted: a
   * memberspace's members, or a relationspace's related users plus the
   * readers of each related space.
   */
  effectiveReaders(space: SpaceUri, seen = new Set<SpaceUri>()): Did[] {
    const s = this.spaces.get(space);
    if (!s || seen.has(space)) return [];
    if (s.policy === "member") return this.readers(space);
    seen.add(space);
    const out = new Set<Did>(s.relations.users);
    for (const sub of s.relations.spaces) {
      for (const d of this.effectiveReaders(sub, seen)) out.add(d);
    }
    out.delete(this.group);
    return [...out].sort();
  }

  /** The space's records of one collection, by rkey. */
  records(space: SpaceUri, collection: string): Map<string, Record<string, unknown>> {
    const out = new Map<string, Record<string, unknown>>();
    for (const r of this.spaces.get(space)?.records.values() ?? []) {
      if (r.collection === collection) out.set(r.rkey, r.value);
    }
    return out;
  }

  /** The skeys of the group's spaces of one type. */
  spaceKeys(spaceType: string): string[] {
    return [...this.spaces.values()]
      .filter((s) => s.type === spaceType)
      .map((s) => s.skey)
      .sort();
  }

  /**
   * A PearApi that records which lane made each call and checks the lane
   * rules. It offers every method, the forbidden ones included, so a breach
   * shows up in `violations` rather than as a TypeError.
   */
  forLane(lane: Lane): PearApi {
    return this.api(lane);
  }

  // PearApi without a lane: calls are recorded, lane rules are not checked.
  createClosedSpace(spaceType: string, skey: string): Promise<SpaceUri> {
    return this.api().createClosedSpace(spaceType, skey);
  }
  createRelationSpace(spaceType: string, skey: string): Promise<SpaceUri> {
    return this.api().createRelationSpace(spaceType, skey);
  }
  deleteSpace(space: SpaceUri): Promise<void> {
    return this.api().deleteSpace(space);
  }
  putRecords(space: SpaceUri, records: RecordPut[]): Promise<void> {
    return this.api().putRecords(space, records);
  }
  deleteRecords(space: SpaceUri, keys: RecordKey[]): Promise<void> {
    return this.api().deleteRecords(space, keys);
  }
  listMembers(space: SpaceUri): Promise<Did[]> {
    return this.api().listMembers(space);
  }
  setMembers(space: SpaceUri, readers: Did[]): Promise<void> {
    return this.api().setMembers(space, readers);
  }
  setReadRelations(space: SpaceUri, readers: ReadRelations): Promise<void> {
    return this.api().setReadRelations(space, readers);
  }
  listRecords(space: SpaceUri, collection: string): Promise<{ rkey: string; value: unknown }[]> {
    return this.api().listRecords(space, collection);
  }

  private violation(lane: Lane | undefined, message: string): void {
    this.violations.push(lane ? `[${lane}] ${message}` : message);
  }

  private space(space: SpaceUri): FakeSpace {
    const s = this.spaces.get(space);
    if (!s) throw new PearError(400, "SpaceNotFound", space);
    return s;
  }

  // Plain own-property functions, so the SDK's pearForLane and
  // guardedAccessPear (which spread and destructure) can wrap the result.
  private api(lane?: Lane): PearApi {
    const record = (method: keyof PearApi, space?: SpaceUri) => {
      const call = { lane, method, space };
      this.calls.push(call);
      if (typeof this.refused === "function" ? this.refused(call) : this.refused) {
        throw new PearError(403, "NotAuthorized", "the group session is not allowed this");
      }
    };
    const create = (
      method: "createClosedSpace" | "createRelationSpace",
      policy: FakeSpace["policy"],
      spaceType: string,
      skey: string,
      extra: unknown[],
    ) => {
      record(method);
      // The typed API cannot pass readers; a cast or plain-JS caller can.
      if (extra.some((x) => x !== undefined)) {
        this.violation(lane, `space ${spaceType}/${skey} created with readers or a policy`);
      }
      const uri = this.spaceUri(spaceType, skey);
      const existing = this.spaces.get(uri);
      if (existing && existing.policy !== policy) {
        this.violation(lane, `space ${spaceType}/${skey} exists with a ${existing.policy} policy`);
      }
      if (!existing) {
        this.spaces.set(uri, {
          type: spaceType,
          skey,
          policy,
          relations: { users: new Set(), spaces: new Set() },
          members: new Set([this.group]),
          records: new Map(),
        });
      }
      return uri;
    };
    const checkReaders = (space: SpaceUri, readers: Iterable<Did>) => {
      const allowed = this.allowedReaders?.();
      if (!allowed) return;
      for (const d of readers) {
        if (!allowed.has(d)) this.violation(lane, `reader ${d} on ${space} is not a mapped identity`);
      }
    };
    return {
      createClosedSpace: async (spaceType: string, skey: string, ...extra: unknown[]) =>
        create("createClosedSpace", "member", spaceType, skey, extra),

      createRelationSpace: async (spaceType: string, skey: string, ...extra: unknown[]) =>
        create("createRelationSpace", "relation", spaceType, skey, extra),

      deleteSpace: async (space) => {
        record("deleteSpace", space);
        this.spaces.delete(space);
      },

      putRecords: async (space, records) => {
        record("putRecords", space);
        if (lane === "access") this.violation(lane, `putRecords on ${space} from the access lane`);
        const s = this.space(space);
        for (const r of records) {
          if (!r.collection || !r.rkey) throw new PearError(400, "InvalidRequest", "collection and rkey required");
          if (!isRecordKey(r.rkey)) throw new PearError(400, "InvalidRequest", `invalid rkey: ${r.rkey}`);
          s.records.set(recordKey(r.collection, r.rkey), {
            collection: r.collection,
            rkey: r.rkey,
            value: structuredClone(r.value),
          });
        }
      },

      deleteRecords: async (space, keys) => {
        record("deleteRecords", space);
        if (lane === "access") this.violation(lane, `deleteRecords on ${space} from the access lane`);
        const s = this.spaces.get(space);
        if (!s) return;
        for (const k of keys) s.records.delete(recordKey(k.collection, k.rkey));
      },

      listMembers: async (space) => {
        record("listMembers", space);
        const s = this.space(space);
        if (s.policy !== "member") this.violation(lane, `listMembers on relationspace ${space}`);
        return [...s.members];
      },

      setMembers: async (space, readers) => {
        record("setMembers", space);
        if (lane === "content") this.violation(lane, `setMembers on ${space} from the content lane`);
        const s = this.space(space);
        if (s.policy !== "member") this.violation(lane, `setMembers on relationspace ${space}`);
        const want = new Set(readers.filter((d) => d !== this.group));
        checkReaders(space, want);
        s.members = new Set([this.group, ...want]);
      },

      setReadRelations: async (space, readers) => {
        record("setReadRelations", space);
        if (lane === "content") {
          this.violation(lane, `setReadRelations on ${space} from the content lane`);
        }
        const s = this.space(space);
        if (s.policy !== "relation") this.violation(lane, `setReadRelations on memberspace ${space}`);
        checkReaders(space, readers.users);
        for (const sub of readers.spaces) {
          if (!this.spaces.has(sub)) this.violation(lane, `space relation on ${space} to missing ${sub}`);
        }
        s.relations = { users: new Set(readers.users), spaces: new Set(readers.spaces) };
      },

      listRecords: async (space, collection) => {
        record("listRecords", space);
        return [...this.records(space, collection)].map(([rkey, value]) => ({
          rkey,
          value: structuredClone(value),
        }));
      },
    };
  }
}
