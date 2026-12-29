/**
 * The test bed's lexicon authority: one account on the alpha PDS that
 * publishes every lexicon in the repository's lexicons/ folder, so the PDS
 * resolves the space types and permission sets the app names in its OAuth
 * scopes (org.atgrp.authParticipate, network.habitat.authMember, ...) from
 * this checkout rather than from the network.
 *
 * compose.yaml points the PDS at it with PDS_LEXICON_AUTHORITY_DID, which
 * replaces the DNS (`_lexicon.<authority>`) step for every NSID, and the PDS
 * reads lexicons of an account it hosts straight from its own store. That
 * makes the test bed work offline, and tests lexicons before they are
 * published.
 *
 * The DID has to be known before the PDS starts, so it is not one the PDS
 * mints: the harness writes its genesis operation to the local PLC directory
 * from a fixed key (the DID is the hash of that operation, so it never
 * changes), then brings the account to the PDS the way an account migration
 * does: createAccount with the DID and a service-auth token signed by its
 * key, a PLC update that hands the DID to the keys the PDS made for it, and
 * activateAccount.
 */

import { createHash } from "node:crypto";
import { readdir, readFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { Secp256k1Keypair } from "@atproto/crypto";
import { cborEncode } from "@atproto/lex-cbor";

/** Must match PDS_LEXICON_AUTHORITY_DID in compose.yaml. */
export const LEXICON_AUTHORITY_DID = "did:plc:zxl3d3wqblzzfduckntf6eoa";

// Throwaway key for the test bed only: the authority DID's rotation and
// signing key.
const LEXICON_AUTHORITY_KEY =
  "5c8d0a2e3c1f4b6a7d9e8f0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e";

const HANDLE = "lexicons.pds.habitat-e2e.dev";
const PASSWORD = "lexicons-e2e-password";
const PDS_ENDPOINT = "https://pds.habitat-e2e.dev";

const lexiconsDir = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "../../lexicons",
);

/** The authority's genesis operation, signed, and the DID it makes. */
export async function lexiconAuthorityGenesis() {
  const key = await Secp256k1Keypair.import(LEXICON_AUTHORITY_KEY);
  const op = {
    type: "plc_operation",
    rotationKeys: [key.did()],
    verificationMethods: { atproto: key.did() },
    alsoKnownAs: [`at://${HANDLE}`],
    services: {
      atproto_pds: {
        type: "AtprotoPersonalDataServer",
        endpoint: PDS_ENDPOINT,
      },
    },
    prev: null,
  };
  const sig = base64url(await key.sign(cborEncode(op)));
  const signed = { ...op, sig };
  const hash = createHash("sha256").update(cborEncode(signed)).digest();
  const did = `did:plc:${base32(hash).slice(0, 24)}`;
  return { key, op: signed, did };
}

/**
 * Creates (or signs in to) the lexicon authority's account on the PDS at
 * host:port `pdsAddress` and publishes every lexicon in lexicons/ to it.
 * Idempotent: a kept-running test bed gets its lexicons rewritten.
 */
export async function seedLexiconAuthority(
  plcAddress: string,
  pdsAddress: string,
) {
  const { key, op, did } = await lexiconAuthorityGenesis();
  if (did !== LEXICON_AUTHORITY_DID)
    throw new Error(
      `the lexicon authority's DID is ${did}: set LEXICON_AUTHORITY_DID and PDS_LEXICON_AUTHORITY_DID in compose.yaml to it`,
    );
  const pds = `http://${pdsAddress}`;

  const known = await fetch(`http://${plcAddress}/${did}`);
  if (!known.ok) {
    const res = await fetch(`http://${plcAddress}/${did}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(op),
    });
    if (!res.ok)
      throw new Error(
        `registering the lexicon authority in the PLC directory ${res.status}: ${await res.text()}`,
      );
  }

  let accessJwt = await signIn(pds);
  if (!accessJwt) {
    const describe = await fetch(
      `${pds}/xrpc/com.atproto.server.describeServer`,
    );
    if (!describe.ok) throw new Error(`describeServer ${describe.status}`);
    const { did: pdsDid } = (await describe.json()) as { did: string };
    const auth = await serviceAuth(
      key,
      did,
      pdsDid,
      "com.atproto.server.createAccount",
    );
    // The PDS reports healthy before the PLC directory has finished
    // migrating, so retry server errors for a while.
    const deadline = Date.now() + 60_000;
    let res: Response;
    for (;;) {
      res = await xrpc(
        pds,
        "com.atproto.server.createAccount",
        {
          did,
          handle: HANDLE,
          password: PASSWORD,
          email: "lexicons@example.com",
        },
        auth,
      );
      if (res.status < 500 || Date.now() > deadline) break;
      await new Promise((r) => setTimeout(r, 1_000));
    }
    if (!res.ok)
      throw new Error(
        `createAccount (lexicon authority) ${res.status}: ${await res.text()}`,
      );
    accessJwt = ((await res.json()) as { accessJwt: string }).accessJwt;
  }
  // An account brought with its own DID starts deactivated, and the PDS only
  // serves lexicons from an active account. Activating checks that the DID
  // names the keys the PDS holds for it, so first point the DID at them with
  // an update signed by the authority's own rotation key.
  const status = await xrpcGet(
    pds,
    "com.atproto.server.checkAccountStatus",
    accessJwt,
  );
  if (!(status as { activated: boolean }).activated) {
    const creds = (await xrpcGet(
      pds,
      "com.atproto.identity.getRecommendedDidCredentials",
      accessJwt,
    )) as {
      rotationKeys: string[];
      verificationMethods: Record<string, string>;
      services: Record<string, { type: string; endpoint: string }>;
      alsoKnownAs: string[];
    };
    const update = {
      type: "plc_operation",
      rotationKeys: [key.did(), ...creds.rotationKeys],
      verificationMethods: creds.verificationMethods,
      alsoKnownAs: creds.alsoKnownAs,
      services: creds.services,
      prev: await lastOperationCid(plcAddress, did),
    };
    const sig = base64url(await key.sign(cborEncode(update)));
    const res = await fetch(`http://${plcAddress}/${did}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ ...update, sig }),
    });
    if (!res.ok)
      throw new Error(
        `updating the lexicon authority's DID ${res.status}: ${await res.text()}`,
      );
  }
  const activated = await xrpc(
    pds,
    "com.atproto.server.activateAccount",
    undefined,
    accessJwt,
  );
  if (!activated.ok)
    throw new Error(
      `activateAccount (lexicon authority) ${activated.status}: ${await activated.text()}`,
    );

  const writes = [];
  for (const file of await lexiconFiles(lexiconsDir)) {
    const doc = JSON.parse(await readFile(file, "utf8")) as { id: string };
    writes.push({
      $type: "com.atproto.repo.applyWrites#create",
      collection: "com.atproto.lexicon.schema",
      rkey: doc.id,
      value: { $type: "com.atproto.lexicon.schema", ...doc },
    });
  }
  // Rewrite every schema: delete what is there, then create it again, in
  // batches under the PDS's limit on writes per call.
  const existing = await listRkeys(pds, did);
  const deletes = [...existing].map((rkey) => ({
    $type: "com.atproto.repo.applyWrites#delete",
    collection: "com.atproto.lexicon.schema",
    rkey,
  }));
  for (const batch of chunks([...deletes, ...writes], 100)) {
    const res = await xrpc(
      pds,
      "com.atproto.repo.applyWrites",
      { repo: did, validate: false, writes: batch },
      accessJwt,
    );
    if (!res.ok)
      throw new Error(`publishing lexicons ${res.status}: ${await res.text()}`);
  }
}

async function lexiconFiles(dir: string): Promise<string[]> {
  const out: string[] = [];
  for (const entry of await readdir(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...(await lexiconFiles(full)));
    else if (entry.name.endsWith(".json")) out.push(full);
  }
  return out.sort();
}

async function listRkeys(pds: string, did: string): Promise<Set<string>> {
  const rkeys = new Set<string>();
  let cursor: string | undefined;
  do {
    const url = new URL(`${pds}/xrpc/com.atproto.repo.listRecords`);
    url.searchParams.set("repo", did);
    url.searchParams.set("collection", "com.atproto.lexicon.schema");
    url.searchParams.set("limit", "100");
    if (cursor) url.searchParams.set("cursor", cursor);
    const res = await fetch(url);
    if (!res.ok)
      throw new Error(`listRecords ${res.status}: ${await res.text()}`);
    const page = (await res.json()) as {
      records: { uri: string }[];
      cursor?: string;
    };
    for (const r of page.records) rkeys.add(r.uri.split("/").pop()!);
    cursor = page.records.length ? page.cursor : undefined;
  } while (cursor);
  return rkeys;
}

async function signIn(pds: string): Promise<string | undefined> {
  const res = await xrpc(pds, "com.atproto.server.createSession", {
    identifier: HANDLE,
    password: PASSWORD,
  });
  if (res.ok) return ((await res.json()) as { accessJwt: string }).accessJwt;
  if (res.status !== 401)
    throw new Error(`createSession ${res.status}: ${await res.text()}`);
  return undefined;
}

/** A service-auth token from `iss`, signed with its atproto key. */
async function serviceAuth(
  key: Secp256k1Keypair,
  iss: string,
  aud: string,
  lxm: string,
) {
  const now = Math.floor(Date.now() / 1000);
  const header = { typ: "JWT", alg: "ES256K" };
  const payload = {
    iss,
    aud,
    lxm,
    iat: now,
    exp: now + 60,
    jti: base64url(crypto.getRandomValues(new Uint8Array(16))),
  };
  const body = `${base64url(Buffer.from(JSON.stringify(header)))}.${base64url(Buffer.from(JSON.stringify(payload)))}`;
  const sig = await key.sign(new TextEncoder().encode(body));
  return `${body}.${base64url(sig)}`;
}

async function xrpcGet(base: string, nsid: string, token: string) {
  const res = await fetch(`${base}/xrpc/${nsid}`, {
    headers: { authorization: `Bearer ${token}` },
  });
  if (!res.ok) throw new Error(`${nsid} ${res.status}: ${await res.text()}`);
  return (await res.json()) as unknown;
}

async function lastOperationCid(plcAddress: string, did: string) {
  const res = await fetch(`http://${plcAddress}/${did}/log/audit`);
  if (!res.ok)
    throw new Error(`PLC audit log ${res.status}: ${await res.text()}`);
  const log = (await res.json()) as { cid: string }[];
  return log[log.length - 1].cid;
}

function xrpc(base: string, nsid: string, body: unknown, token?: string) {
  return fetch(`${base}/xrpc/${nsid}`, {
    method: "POST",
    headers: {
      ...(body === undefined ? {} : { "content-type": "application/json" }),
      ...(token ? { authorization: `Bearer ${token}` } : {}),
    },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

function* chunks<T>(items: T[], size: number) {
  for (let i = 0; i < items.length; i += size) yield items.slice(i, i + size);
}

function base64url(bytes: Uint8Array) {
  return Buffer.from(bytes).toString("base64url");
}

// RFC 4648 base32, lowercase and unpadded, as did:plc uses it.
function base32(bytes: Uint8Array) {
  const alphabet = "abcdefghijklmnopqrstuvwxyz234567";
  let bits = 0;
  let value = 0;
  let out = "";
  for (const byte of bytes) {
    value = (value << 8) | byte;
    bits += 8;
    while (bits >= 5) {
      out += alphabet[(value >>> (bits - 5)) & 31];
      bits -= 5;
    }
  }
  if (bits > 0) out += alphabet[(value << (5 - bits)) & 31];
  return out;
}
