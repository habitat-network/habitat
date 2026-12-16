// PearApi: the calls a connector makes to pear, over XRPC with the group's
// OAuth session. Every helper is idempotent, so a queue message handled twice
// gives the same result.

export type Did = `did:${string}`;
export type SpaceUri = string;

export interface RecordPut {
  collection: string;
  rkey: string;
  value: Record<string, unknown>;
}

export interface RecordKey {
  collection: string;
  rkey: string;
}

export interface PearApi {
  /** Creates a memberspace with no members; an existing one is not an error. */
  createClosedSpace(spaceType: string, skey: string): Promise<SpaceUri>;
  /** Deletes a space; one that does not exist is not an error. */
  deleteSpace(space: SpaceUri): Promise<void>;
  /** Creates or replaces each record, in applyWrites batches of PUT_BATCH. */
  putRecords(space: SpaceUri, records: RecordPut[]): Promise<void>;
  /** Deletes each record; one that does not exist is not an error. */
  deleteRecords(space: SpaceUri, keys: RecordKey[]): Promise<void>;
  /** The space's members (every member, whatever its access). */
  listMembers(space: SpaceUri): Promise<Did[]>;
  /** Makes the space's readers exactly `readers` (the authority aside). */
  setMembers(space: SpaceUri, readers: Did[]): Promise<void>;
  /** The group's records of one collection in the space, every page. */
  listRecords(
    space: SpaceUri,
    collection: string,
  ): Promise<{ rkey: string; value: unknown }[]>;
}

/** The shape of @atproto/oauth-client's OAuthSession.fetchHandler. */
export type FetchHandler = (path: string, init: RequestInit) => Promise<Response>;

/** An XRPC error answered by pear. `error` is the XRPC error name. */
export class PearError extends Error {
  readonly status: number;
  readonly error: string;
  constructor(status: number, error: string, message?: string) {
    super(message ? `${error}: ${message}` : error);
    this.name = "PearError";
    this.status = status;
    this.error = error;
  }
}

export const MEMBERSPACE_POLICY = "com.atproto.memberspace.policy";

/**
 * Writes per applyWrites call. Pear sets no limit of its own
 * (internal/pearserver/space_apply_writes.go); 200 is atproto's
 * com.atproto.repo.applyWrites limit, which keeps a batch to a size every
 * host accepts.
 */
export const PUT_BATCH = 200;

/** putMembers and removeMembers take at most this many entries per call. */
export const MEMBER_BATCH = 100;

/** listRecords page size (the lexicon's maximum). */
const LIST_LIMIT = 1000;

const APPLY_WRITES = "com.atproto.space.applyWrites";

function chunks<T>(items: T[], size: number): T[][] {
  const out: T[][] = [];
  for (let i = 0; i < items.length; i += size) out.push(items.slice(i, i + size));
  return out;
}

/** The authority DID of an `at:space/<did>/<type>/<skey>` URI. */
function spaceAuthority(space: SpaceUri): string | undefined {
  const rest = space.startsWith("at:space/")
    ? space.slice("at:space/".length)
    : space.startsWith("ats://")
      ? space.slice("ats://".length)
      : undefined;
  return rest?.split("/")[0];
}

export function createPearApi(fetchHandler: FetchHandler, group: Did): PearApi {
  async function call<T>(
    method: string,
    opts: { query?: Record<string, string | undefined>; body?: unknown },
  ): Promise<T> {
    let path = `/xrpc/${method}`;
    const init: RequestInit = {};
    if (opts.body !== undefined) {
      init.method = "POST";
      init.headers = { "content-type": "application/json" };
      init.body = JSON.stringify(opts.body);
    } else {
      init.method = "GET";
      const params = new URLSearchParams();
      for (const [k, v] of Object.entries(opts.query ?? {})) {
        if (v !== undefined) params.set(k, v);
      }
      const qs = params.toString();
      if (qs) path += `?${qs}`;
    }
    const res = await fetchHandler(path, init);
    const text = await res.text();
    let json: unknown = undefined;
    if (text) {
      try {
        json = JSON.parse(text);
      } catch {
        json = undefined;
      }
    }
    if (!res.ok) {
      const body = (json ?? {}) as { error?: unknown; message?: unknown };
      throw new PearError(
        res.status,
        typeof body.error === "string" ? body.error : `HTTP${res.status}`,
        typeof body.message === "string" && body.message ? body.message : undefined,
      );
    }
    return json as T;
  }

  const isError = (err: unknown, name: string) =>
    err instanceof PearError && err.error === name;

  async function applyWrites(space: SpaceUri, writes: unknown[]): Promise<void> {
    await call(APPLY_WRITES, { body: { space, repo: group, writes } });
  }

  // Pear's applyWrites offers create, update and delete, not put: a create
  // of an existing record and an update of a missing one fail the whole
  // batch. A batch is tried as creates (a first crawl), then as updates (a
  // later crawl); a batch that mixes both falls back to putRecord, which
  // creates or replaces, one record at a time.
  async function putBatch(space: SpaceUri, batch: RecordPut[]): Promise<void> {
    const ops = (kind: "create" | "update") =>
      batch.map((r) => ({
        $type: `${APPLY_WRITES}#${kind}`,
        collection: r.collection,
        rkey: r.rkey,
        value: r.value,
      }));
    try {
      await applyWrites(space, ops("create"));
      return;
    } catch (err) {
      if (!isError(err, "RecordAlreadyExists")) throw err;
    }
    try {
      await applyWrites(space, ops("update"));
      return;
    } catch (err) {
      if (!isError(err, "RecordNotFound")) throw err;
    }
    for (const r of batch) {
      await call("com.atproto.space.putRecord", {
        body: {
          space,
          repo: group,
          collection: r.collection,
          rkey: r.rkey,
          record: r.value,
        },
      });
    }
  }

  // A delete of a missing record fails the whole applyWrites batch, so such
  // a batch falls back to deleteRecord, which ensures each record is gone.
  async function deleteBatch(space: SpaceUri, batch: RecordKey[]): Promise<void> {
    try {
      await applyWrites(
        space,
        batch.map((k) => ({
          $type: `${APPLY_WRITES}#delete`,
          collection: k.collection,
          rkey: k.rkey,
        })),
      );
      return;
    } catch (err) {
      // No space, no records.
      if (isError(err, "SpaceNotFound")) return;
      if (!isError(err, "RecordNotFound")) throw err;
    }
    for (const k of batch) {
      await call("com.atproto.space.deleteRecord", {
        body: { space, repo: group, collection: k.collection, rkey: k.rkey },
      });
    }
  }

  async function members(
    space: SpaceUri,
  ): Promise<{ did: Did; read: boolean; write: boolean }[]> {
    const out: { did: Did; read: boolean; write: boolean }[] = [];
    let cursor: string | undefined;
    do {
      const page = await call<{
        members: { did: Did; read: boolean; write: boolean }[];
        cursor?: string;
      }>("com.atproto.memberspace.listMembers", {
        query: { space, limit: "1000", cursor },
      });
      out.push(...page.members);
      cursor = page.cursor || undefined;
    } while (cursor);
    return out;
  }

  return {
    async createClosedSpace(spaceType, skey) {
      try {
        const out = await call<{ space: SpaceUri }>("com.atproto.space.createSpace", {
          body: { spaceType, skey, policy: { $type: MEMBERSPACE_POLICY } },
        });
        return out.space;
      } catch (err) {
        if (isError(err, "SpaceAlreadyExists")) {
          return `at:space/${group}/${spaceType}/${skey}`;
        }
        throw err;
      }
    },

    async deleteSpace(space) {
      try {
        await call("com.atproto.space.deleteSpace", { body: { space } });
      } catch (err) {
        if (!isError(err, "SpaceNotFound")) throw err;
      }
    },

    async putRecords(space, records) {
      for (const batch of chunks(records, PUT_BATCH)) await putBatch(space, batch);
    },

    async deleteRecords(space, keys) {
      for (const batch of chunks(keys, PUT_BATCH)) await deleteBatch(space, batch);
    },

    async listMembers(space) {
      return (await members(space)).map((m) => m.did);
    },

    async setMembers(space, readers) {
      // The authority needs no entry and cannot be removed.
      const authority = spaceAuthority(space);
      const want = new Set<string>(readers.filter((d) => d !== authority));
      const current = await members(space);
      const have = new Map(current.map((m) => [m.did as string, m]));
      const add = [...want].filter((d) => !have.get(d)?.read);
      const remove = current
        .map((m) => m.did as string)
        .filter((d) => !want.has(d) && d !== authority);
      for (const batch of chunks(add, MEMBER_BATCH)) {
        await call("com.atproto.memberspace.putMembers", {
          body: {
            space,
            members: batch.map((did) => ({ did, read: true, write: false })),
          },
        });
      }
      for (const batch of chunks(remove, MEMBER_BATCH)) {
        await call("com.atproto.memberspace.removeMembers", {
          body: { space, dids: batch },
        });
      }
    },

    async listRecords(space, collection) {
      const out: { rkey: string; value: unknown }[] = [];
      let cursor: string | undefined;
      do {
        const page = await call<{
          records: { rkey: string; value?: unknown }[];
          cursor?: string;
        }>("com.atproto.space.listRecords", {
          query: { space, repo: group, collection, limit: String(LIST_LIMIT), cursor },
        });
        for (const r of page.records) out.push({ rkey: r.rkey, value: r.value });
        cursor = page.cursor || undefined;
      } while (cursor);
      return out;
    },
  };
}
