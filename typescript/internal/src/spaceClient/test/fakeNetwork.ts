import { TID } from "@atproto/common-web";
import { P256Keypair, Secp256k1Keypair } from "@atproto/crypto";
import { type Cid, type LexMap, type LexValue, lexToJson } from "@atproto/lex";
import {
  RepoCommit,
  type SerializedRecord,
  createDelegationToken,
  createSpaceCredential,
  parseSpaceToken,
  serializeRecord,
  spaceHostAud,
  isP256DidKey,
  verifyCredentialSig,
  verifySpaceToken,
} from "@atproto/space";
import {
  SpaceRef,
  type DidString,
  type NsidString,
  type RecordKeyString,
  type SpaceRefString,
} from "@atproto/syntax";
import { type HttpHandler, HttpResponse, http } from "msw";

// In-memory stand-in for a PLC directory, a space host and repo hosts. Every
// signature and credential uses the real @atproto/space code, so tests
// exercise real verification.

export const PLC_URL = "https://plc.test";
export const SPACE_TYPE = "com.example.board";

export interface FakeAccount {
  readonly did: DidString;
  readonly keypair: Secp256k1Keypair;
  /** `#atproto_kem` keypair; its host MACs responses about its repos with it. */
  kem: P256Keypair;
  /** Set to publish a different `#atproto_kem` than the host keys MACs with. */
  publishedKem?: P256Keypair;
  readonly pds: string;
}

interface StoredRecord extends SerializedRecord {
  readonly cid: Cid;
  readonly record: LexMap;
}

class FakeRepo {
  readonly records = new Map<string, StoredRecord>();
  rev = "";
  spaceRev = "";
  readonly commit = new RepoCommit();
}

const xrpcError = (status: number, error: string, message = error) =>
  HttpResponse.json({ error, message }, { status });

const json = (value: unknown) =>
  HttpResponse.json(lexToJson(value as LexValue) as never);

export class FakeSpace {
  readonly ref: SpaceRef;
  /** `ref` as a string, for store rows, sink views and wire bodies. */
  readonly id: SpaceRefString;
  readonly repos = new Map<string, FakeRepo>();
  readonly delisted = new Set<string>();
  readonly failingRepos = new Set<string>();
  /** Repo DID → error code its host answers repo reads with. */
  readonly repoHostErrors = new Map<string, string>();
  readonly deniedUsers = new Set<string>();
  readonly credentialJtis: string[] = [];
  readonly revokedJtis = new Set<string>();
  deleted = false;
  unorderedListRepos = false;
  listReposPageSize = 1000;
  /** Runs after each listRepos page is computed, before it is returned (simulates writes mid-walk). */
  onListRepos: (() => Promise<void>) | undefined = undefined;
  credentialLifetimeSec = 600;
  listReposCalls = 0;
  listRecordsCalls = 0;

  constructor(
    readonly authority: FakeAccount,
    readonly skey: string,
  ) {
    // Build through the syntax package so the fake only ever holds a real SpaceRefString.
    this.ref = new SpaceRef(
      authority.did,
      SPACE_TYPE as NsidString,
      skey as RecordKeyString,
    );
    this.id = this.ref.toString();
  }

  async write(
    author: FakeAccount,
    collection: string,
    rkey: string,
    record: LexMap | null,
  ) {
    let repo = this.repos.get(author.did);
    if (!repo) {
      repo = new FakeRepo();
      this.repos.set(author.did, repo);
    }
    const path = `${collection}/${rkey}`;
    const prev = repo.records.get(path);
    if (prev) repo.commit.remove(prev.collection, prev.rkey, prev.cid);
    if (record) {
      const serialized = await serializeRecord(
        collection as NsidString,
        rkey as RecordKeyString,
        record,
      );
      repo.records.set(path, { ...serialized, record });
      repo.commit.add(serialized.collection, serialized.rkey, serialized.cid);
    } else {
      repo.records.delete(path);
    }
    repo.rev = TID.nextStr(repo.rev || undefined);
    repo.spaceRev = TID.nextStr(repo.rev);
    return { repoRev: repo.rev, spaceRev: repo.spaceRev };
  }

  revokeAllCredentials(): void {
    for (const jti of this.credentialJtis) this.revokedJtis.add(jti);
  }

  repoRevOf(did: string): string {
    return this.repos.get(did)!.rev;
  }

  spaceRevOf(did: string): string {
    return this.repos.get(did)!.spaceRev;
  }
}

export class FakeNetwork {
  readonly accounts = new Map<string, FakeAccount>();
  readonly spaces = new Map<string, FakeSpace>();

  async createAccount(name: string): Promise<FakeAccount> {
    const keypair = await Secp256k1Keypair.create();
    const kem = await P256Keypair.create();
    const id = (
      name.toLowerCase().replace(/[^a-z]/g, "") + "a".repeat(24)
    ).slice(0, 24);
    const account = {
      did: `did:plc:${id}` as DidString,
      keypair,
      kem,
      pds: `https://${name.toLowerCase()}.pds.test`,
    } as FakeAccount;
    this.accounts.set(account.did, account);
    return account;
  }

  createSpace(authority: FakeAccount, skey = "main"): FakeSpace {
    const space = new FakeSpace(authority, skey);
    this.spaces.set(space.id, space);
    return space;
  }

  /** What getDelegationToken on `user`'s PDS would return. */
  delegationToken(user: FakeAccount, space: string): Promise<string> {
    const authority = SpaceRef.parse(space).spaceDid;
    return createDelegationToken({
      iss: user.did as DidString,
      sub: space as SpaceRefString,
      aud: spaceHostAud(authority as DidString),
      keypair: user.keypair,
    });
  }

  /** Delegation from the space authority's own session. */
  delegationTokenFor(space: string): Promise<string> {
    const fake = this.spaces.get(space);
    if (!fake)
      return Promise.reject(new Error(`no session can reach ${space}`));
    return this.delegationToken(fake.authority, space);
  }

  private didDoc(account: FakeAccount) {
    return {
      "@context": ["https://www.w3.org/ns/did/v1"],
      id: account.did,
      alsoKnownAs: [],
      verificationMethod: [
        {
          id: `${account.did}#atproto`,
          type: "Multikey",
          controller: account.did,
          publicKeyMultibase: account.keypair.did().slice("did:key:".length),
        },
        {
          id: `${account.did}#atproto_kem`,
          type: "Multikey",
          controller: account.did,
          publicKeyMultibase: (account.publishedKem ?? account.kem)
            .did()
            .slice("did:key:".length),
        },
      ],
      service: [
        {
          id: "#atproto_pds",
          type: "AtprotoPersonalDataServer",
          serviceEndpoint: account.pds,
        },
      ],
    };
  }

  /** Verifies `Atproto-Space-Credential` credential + HTTP signature. Returns an error response, or undefined if authorized. */
  private async authorize(
    request: Request,
    space: FakeSpace,
    audience: string,
  ): Promise<Response | undefined> {
    const headers = Object.fromEntries(request.headers);
    const token = headers.authorization?.match(
      /^Atproto-Space-Credential (.+)$/i,
    )?.[1];
    if (!token) return xrpcError(401, "AuthMissing");
    if (headers["atproto-space-audience"] !== audience)
      return xrpcError(401, "BadAudience");
    let jti: string;
    let kid: DidString;
    try {
      const parsed = await verifySpaceToken("credential", token, {
        getSigningKey: () => space.authority.keypair.did(),
        sub: space.id,
      });
      jti = parsed.payload.jti;
      kid = parsed.payload.cnf!.kid;
    } catch (error) {
      const code = (error as { code?: string }).code;
      return xrpcError(
        401,
        code === "JwtExpired" ? "JwtExpired" : "InvalidToken",
      );
    }
    if (space.revokedJtis.has(jti)) return xrpcError(401, "CredentialRevoked");
    try {
      await verifyCredentialSig(headers, kid);
    } catch {
      return xrpcError(401, "BadSignature");
    }
    return undefined;
  }

  private spaceFor(param: string | null): FakeSpace | Response {
    const space = this.spaces.get(param ?? "");
    if (!space) return xrpcError(400, "SpaceNotFound");
    if (space.deleted) return xrpcError(400, "SpaceDeleted");
    return space;
  }

  get handlers(): HttpHandler[] {
    return [
      http.get(`${PLC_URL}/:did`, ({ params }) => {
        const account = this.accounts.get(
          decodeURIComponent(String(params.did)),
        );
        return account
          ? HttpResponse.json(this.didDoc(account))
          : new HttpResponse(null, { status: 404 });
      }),

      http.post(
        "*/xrpc/com.atproto.space.authorizeSpaceSync",
        async ({ request }) => {
          const body = (await request.json()) as {
            space?: string;
            credentialKey?: string;
            delegationToken?: string;
          };
          const space = this.spaceFor(body.space ?? null);
          if (space instanceof Response) return space;
          if (new URL(request.url).origin !== space.authority.pds)
            return xrpcError(400, "WrongHost");
          const keyId = body.credentialKey;
          if (!keyId || !isP256DidKey(keyId))
            return xrpcError(400, "InvalidRequest");
          // No fake space is public: without a delegation token, answer as
          // if the space didn't exist.
          const delegation = body.delegationToken;
          if (!delegation) return xrpcError(400, "SpaceNotFound");
          try {
            const token = await verifySpaceToken("delegation", delegation, {
              getSigningKey: (iss) => this.accounts.get(iss)!.keypair.did(),
              aud: spaceHostAud(space.authority.did),
              sub: space.id,
            });
            if (space.deniedUsers.has(token.payload.iss))
              return xrpcError(403, "AccountNotAuthorized");
          } catch {
            return xrpcError(400, "InvalidDelegationToken");
          }
          const credential = await createSpaceCredential({
            iss: space.authority.did as DidString,
            sub: space.id as SpaceRefString,
            keyId: keyId as DidString,
            expiresInSec: space.credentialLifetimeSec,
            keypair: space.authority.keypair,
          });
          space.credentialJtis.push(
            parseSpaceToken("credential", credential).payload.jti,
          );
          return HttpResponse.json({ credential });
        },
      ),

      http.get("*/xrpc/com.atproto.space.listWriters", async ({ request }) => {
        const url = new URL(request.url);
        const space = this.spaceFor(url.searchParams.get("space"));
        if (space instanceof Response) return space;
        space.listReposCalls++;
        const denied = await this.authorize(
          request,
          space,
          space.authority.did,
        );
        if (denied) return denied;
        const cursor = url.searchParams.get("cursor") ?? "";
        const limit = Math.min(
          Number(url.searchParams.get("limit") ?? 100),
          space.listReposPageSize,
        );
        const rows = [...space.repos.entries()]
          .filter(
            ([did, repo]) => !space.delisted.has(did) && repo.spaceRev > cursor,
          )
          .sort((a, b) => (a[1].spaceRev < b[1].spaceRev ? -1 : 1))
          .slice(0, limit);
        if (space.unorderedListRepos) rows.reverse();
        if (rows.length === 0) return HttpResponse.json({ repos: [] });
        const response = {
          repos: rows.map(([did, repo]) => ({
            $type: "com.atproto.space.defs#repoWrite",
            repo: did,
            repoRev: repo.rev,
            spaceRev: repo.spaceRev,
            data: repo.commit.setHash.digest(),
          })),
          cursor: rows.at(-1)![1].spaceRev,
        };
        await space.onListRepos?.();
        return json(response);
      }),

      http.get("*/xrpc/com.atproto.space.listRecords", async ({ request }) => {
        const url = new URL(request.url);
        const space = this.spaceFor(url.searchParams.get("space"));
        if (space instanceof Response) return space;
        space.listRecordsCalls++;
        const did = url.searchParams.get("repo") ?? "";
        const repo = space.repos.get(did);
        if (!repo) return xrpcError(400, "RepoNotFound");
        if (url.origin !== this.accounts.get(did)?.pds)
          return xrpcError(400, "WrongHost");
        const denied = await this.authorize(request, space, did);
        if (denied) return denied;
        if (space.failingRepos.has(did))
          return xrpcError(500, "InternalServerError");
        const hostError = space.repoHostErrors.get(did);
        if (hostError) return xrpcError(400, hostError);
        const collection = url.searchParams.get("collection") ?? "";
        return json({
          records: [...repo.records.values()]
            .filter((r) => r.collection === collection)
            .map((r) => ({
              collection: r.collection,
              rkey: r.rkey,
              cid: r.cid,
              value: r.record,
            })),
        });
      }),
    ];
  }
}
