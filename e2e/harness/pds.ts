/**
 * Accounts on the test bed's alpha PDS (compose.yaml `pds`, the spaces alpha
 * image), used as the identities in tests that sign in for real: they are
 * did:plc identities in the local PLC directory with handles under
 * pds.habitat-e2e.dev, so pear treats them like any member on an external PDS.
 *
 * Seeding is idempotent: an account that already exists (a test bed that is
 * kept running, see PDS_ADDRESS in harness/pear.ts) is signed in to instead of
 * created again. Creating one takes well under a second, so a fresh bed simply
 * seeds them on every run; see harness/seed.ts for why there is no data snapshot.
 */

import { readFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const PDS_HANDLE_DOMAIN = "pds.habitat-e2e.dev";

/**
 * Every account here needs its handle listed in the caddy network aliases in
 * compose.yaml, since Docker DNS has no wildcards.
 */
export const PDS_ACCOUNTS = {
  alice: {
    handle: `alice.${PDS_HANDLE_DOMAIN}`,
    password: "alice-e2e-password",
  },
  bob: { handle: `bob.${PDS_HANDLE_DOMAIN}`, password: "bob-e2e-password" },
  // The Habitat app's tests sign in as carol (chalk-docs) and grace
  // (apps-deploy) and put them in groups; the web client's tests expect alice
  // and bob in none, since their sign-in lands on the first group they belong
  // to. Each test has its own account: the two run in parallel, and a second
  // sign-in as the same account deletes the first one's session.
  carol: {
    handle: `carol.${PDS_HANDLE_DOMAIN}`,
    password: "carol-e2e-password",
  },
  grace: {
    handle: `grace.${PDS_HANDLE_DOMAIN}`,
    password: "grace-e2e-password",
  },
  // The group tests (tests/groups.spec.ts) switch between these: dave creates
  // a group and invites erin and frank. They are their own accounts so that
  // the group membership the tests build up stays out of the other specs.
  dave: {
    handle: `dave.${PDS_HANDLE_DOMAIN}`,
    password: "dave-e2e-password",
  },
  erin: {
    handle: `erin.${PDS_HANDLE_DOMAIN}`,
    password: "erin-e2e-password",
  },
  frank: {
    handle: `frank.${PDS_HANDLE_DOMAIN}`,
    password: "frank-e2e-password",
  },
} as const;

/**
 * The DIDs that publish the lexicons whose space types the app names in its
 * OAuth scopes: org.atgrp's (lex.atgrp.org, found through `_lexicon.atgrp.org`)
 * and Habitat's own network.habitat space types (`_lexicon.habitat.network`
 * and `_lexicon.docs.habitat.network`). The PDS resolves a space type named in
 * a scope by fetching its lexicon from the publishing DID's repo, and it
 * resolves the DID in the test bed's local PLC directory, which has never
 * heard of it. Replaying each DID's operation log (a copy of
 * https://plc.directory/<did>/log, signed by its own keys) into the local
 * directory makes it resolve there: the DID is the hash of the first
 * operation, so the same DID comes out. Idempotent: an operation the directory
 * already has is skipped.
 */
export const LEXICON_AUTHORITIES = {
  "did:plc:4pt2cnpyvfgn5b7uxwn2shwv": "atgrp-lexicon-authority-plc-log.json",
  "did:plc:v3amhno5wvyfams6aioqqj66": "habitat-lexicon-authority-plc-log.json",
} as const;

export async function seedLexiconAuthorities(plcAddress: string) {
  for (const [did, file] of Object.entries(LEXICON_AUTHORITIES)) {
    await seedPlcLog(plcAddress, did, file);
  }
}

async function seedPlcLog(plcAddress: string, did: string, file: string) {
  const base = `http://${plcAddress}`;
  const log = JSON.parse(
    await readFile(
      path.join(path.dirname(fileURLToPath(import.meta.url)), "../pds", file),
      "utf8",
    ),
  ) as unknown[];
  // Only the operations the directory is missing, in order.
  const have = await fetch(`${base}/${did}/log`);
  const known = have.ok ? ((await have.json()) as unknown[]).length : 0;
  for (const op of log.slice(known)) {
    const res = await fetch(`${base}/${did}`, {
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify(op),
    });
    if (!res.ok)
      throw new Error(
        `seeding ${did} in the PLC directory ${res.status}: ${await res.text()}`,
      );
  }
}

export type PdsAccountName = keyof typeof PDS_ACCOUNTS;

export interface PdsAccount {
  handle: string;
  password: string;
  did: string;
  /** The name on the account's public profile. */
  displayName: string;
}

export type PdsAccounts = Record<PdsAccountName, PdsAccount>;

/** Creates (or finds) every account in PDS_ACCOUNTS on the PDS at host:port `address`. */
export async function seedPdsAccounts(address: string): Promise<PdsAccounts> {
  const base = `http://${address}`;
  const entries = await Promise.all(
    (Object.keys(PDS_ACCOUNTS) as PdsAccountName[]).map(async (name) => {
      const { handle, password } = PDS_ACCOUNTS[name];
      const did =
        (await signIn(base, handle, password)) ??
        (await createAccount(base, handle, password, `${name}@example.com`));
      const displayName = `${name[0].toUpperCase()}${name.slice(1)} E2E`;
      await putPublicProfile(base, handle, password, did, displayName);
      return [name, { handle, password, did, displayName }] as const;
    }),
  );
  return Object.fromEntries(entries) as PdsAccounts;
}

/**
 * Gives the account a public atproto profile (app.bsky.actor.profile), the
 * way a member shows in an org.atgrp group: their own identity, not a record
 * the group keeps.
 */
async function putPublicProfile(
  base: string,
  handle: string,
  password: string,
  did: string,
  displayName: string,
) {
  const session = await xrpc(base, "com.atproto.server.createSession", {
    identifier: handle,
    password,
  });
  if (!session.ok)
    throw new Error(`createSession ${session.status}: ${await session.text()}`);
  const { accessJwt } = (await session.json()) as { accessJwt: string };
  const res = await xrpc(
    base,
    "com.atproto.repo.putRecord",
    {
      repo: did,
      collection: "app.bsky.actor.profile",
      rkey: "self",
      record: { $type: "app.bsky.actor.profile", displayName },
    },
    accessJwt,
  );
  if (!res.ok)
    throw new Error(
      `putRecord profile ${handle} ${res.status}: ${await res.text()}`,
    );
}

async function signIn(
  base: string,
  identifier: string,
  password: string,
): Promise<string | undefined> {
  const res = await xrpc(base, "com.atproto.server.createSession", {
    identifier,
    password,
  });
  if (res.ok) return ((await res.json()) as { did: string }).did;
  // An unknown account is a 401 AuthenticationRequired; anything else is a
  // PDS that is not working.
  if (res.status !== 401)
    throw new Error(`createSession ${res.status}: ${await res.text()}`);
  return undefined;
}

async function createAccount(
  base: string,
  handle: string,
  password: string,
  email: string,
): Promise<string> {
  // The PDS reports healthy before the PLC directory (which account creation
  // writes to) has finished migrating, so retry server errors for a while.
  const deadline = Date.now() + 60_000;
  let res: Response;
  for (;;) {
    res = await xrpc(base, "com.atproto.server.createAccount", {
      handle,
      password,
      email,
    });
    if (res.status < 500 || Date.now() > deadline) break;
    await new Promise((r) => setTimeout(r, 1_000));
  }
  if (!res.ok)
    throw new Error(
      `createAccount ${handle} ${res.status}: ${await res.text()}`,
    );
  return ((await res.json()) as { did: string }).did;
}

function xrpc(base: string, nsid: string, body: unknown, token?: string) {
  return fetch(`${base}/xrpc/${nsid}`, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      ...(token ? { authorization: `Bearer ${token}` } : {}),
    },
    body: JSON.stringify(body),
  });
}
