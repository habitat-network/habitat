import { and, eq, lt } from "drizzle-orm";
import { JoseKey } from "@atproto/jwk-jose";
import type {
  InternalStateData,
  Key,
  Session,
  SessionStore,
  StateStore,
} from "@atproto/oauth-client";
import type { BaseSQLiteDatabase } from "drizzle-orm/sqlite-core";
import { oauthSessions, oauthStates } from "./schema";
import { seal, unseal } from "./seal";

// Drizzle-backed stores for @atproto/oauth-client. The client keeps a live
// `Key` object (the DPoP keypair) in both a session and a pending state, which
// can't be JSON-serialized directly — so each value is stored with the key's
// private JWK in its place and rebuilt with JoseKey.fromJWK on the way out
// (the same approach @atproto/oauth-client-node takes).

type WithJwk<T extends { dpopKey: Key }> = Omit<T, "dpopKey"> & {
  dpopJwk: NonNullable<Key["privateJwk"]>;
};

function toStored<T extends { dpopKey: Key }>(value: T): WithJwk<T> {
  const { dpopKey, ...rest } = value;
  const dpopJwk = dpopKey.privateJwk;
  if (!dpopJwk) throw new Error("DPoP key is not a private key");
  return { ...rest, dpopJwk };
}

async function fromStored<T extends { dpopKey: Key }>(
  stored: WithJwk<T>,
): Promise<T> {
  const { dpopJwk, ...rest } = stored;
  return { ...rest, dpopKey: await JoseKey.fromJWK(dpopJwk) } as unknown as T;
}

// Any async (D1) drizzle database; the stores only touch the oauth tables.
type Db = BaseSQLiteDatabase<"async", any, any>;

// An authorization request that's never completed (the user closes the tab
// at the PDS) leaves its state row behind; anything older than this is swept.
const STATE_TTL_MS = 60 * 60 * 1000;

export class DrizzleStateStore implements StateStore {
  constructor(
    private db: Db,
    private secret: string,
  ) {}

  async get(key: string): Promise<InternalStateData | undefined> {
    const [row] = await this.db
      .select()
      .from(oauthStates)
      .where(eq(oauthStates.key, key))
      .limit(1);
    if (!row || row.expiresAt < Date.now()) return undefined;
    return fromStored(
      await unseal<WithJwk<InternalStateData>>(this.secret, row.value),
    );
  }

  async set(key: string, value: InternalStateData): Promise<void> {
    const now = Date.now();
    await this.db.delete(oauthStates).where(lt(oauthStates.expiresAt, now));
    const row = {
      key,
      value: await seal(this.secret, toStored(value)),
      expiresAt: now + STATE_TTL_MS,
    };
    await this.db
      .insert(oauthStates)
      .values(row)
      .onConflictDoUpdate({
        target: oauthStates.key,
        set: { value: row.value, expiresAt: row.expiresAt },
      });
  }

  async del(key: string): Promise<void> {
    await this.db.delete(oauthStates).where(eq(oauthStates.key, key));
  }
}

// DrizzleSessionStore keeps one session per DID. A namespace keeps a
// separate set beside the default one, for sessions the same DID holds more
// than once: a group's session authorized by each of its members, say.
export class DrizzleSessionStore implements SessionStore {
  constructor(
    private db: Db,
    private secret: string,
    private namespace?: string,
  ) {}

  private key(did: string): string {
    return this.namespace ? `${this.namespace}|${did}` : did;
  }

  async get(did: string): Promise<Session | undefined> {
    const sealed = await this.sealed(did);
    return sealed && this.open(sealed);
  }

  // sealed is did's session as stored. No two writes store the same bytes,
  // so they also tell this session from any stored later (see replaceSealed
  // and delSealed).
  async sealed(did: string): Promise<Uint8Array | undefined> {
    const [row] = await this.db
      .select()
      .from(oauthSessions)
      .where(eq(oauthSessions.did, this.key(did)))
      .limit(1);
    return row?.value;
  }

  // open is the session that sealed answered.
  async open(sealed: Uint8Array): Promise<Session> {
    return fromStored(await unseal<WithJwk<Session>>(this.secret, sealed));
  }

  async set(did: string, value: Session): Promise<void> {
    const row = {
      did: this.key(did),
      value: await seal(this.secret, toStored(value)),
      updatedAt: Date.now(),
    };
    await this.db
      .insert(oauthSessions)
      .values(row)
      .onConflictDoUpdate({
        target: oauthSessions.did,
        set: { value: row.value, updatedAt: row.updatedAt },
      });
  }

  async del(did: string): Promise<void> {
    await this.db
      .delete(oauthSessions)
      .where(eq(oauthSessions.did, this.key(did)));
  }

  // replaceSealed stores value if did's session is still the one sealed
  // answered, and returns it as stored. Undefined if it isn't.
  async replaceSealed(
    did: string,
    sealed: Uint8Array,
    value: Session,
  ): Promise<Uint8Array | undefined> {
    const next = await seal(this.secret, toStored(value));
    const replaced = await this.db
      .update(oauthSessions)
      .set({ value: next, updatedAt: Date.now() })
      .where(this.stillSealed(did, sealed))
      .returning({ did: oauthSessions.did });
    return replaced.length > 0 ? next : undefined;
  }

  // delSealed deletes did's session if it is still the one sealed answered.
  async delSealed(did: string, sealed: Uint8Array): Promise<void> {
    await this.db.delete(oauthSessions).where(this.stillSealed(did, sealed));
  }

  private stillSealed(did: string, sealed: Uint8Array) {
    return and(
      eq(oauthSessions.did, this.key(did)),
      eq(oauthSessions.value, sealed),
    );
  }
}
