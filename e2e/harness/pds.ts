/**
 * Accounts on the test bed's alpha PDS (compose.yaml `pds`, the spaces alpha
 * image), used as the identities in tests that sign in for real: they are
 * did:plc identities in the local PLC directory with handles under
 * pds.habitat-e2e.dev, so pear treats them like any member on an external PDS.
 *
 * Seeding is idempotent: an account that already exists (a test bed that is
 * kept running, see PDS_ADDRESS in harness/pear.ts) is signed in to instead of
 * created again. Creating one takes well under a second, so a fresh bed simply
 * seeds them on every run; see harness/global-setup.ts for why there is no data
 * snapshot.
 */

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
  // tests/jetstream-spaces.spec.ts: creates a group and lends jetstream-spaces
  // read access to it.
  ivy: { handle: `ivy.${PDS_HANDLE_DOMAIN}`, password: "ivy-e2e-password" },
  // tests/mcp-scopes.spec.ts: creates a group, adds an MCP server to it and
  // authorizes MCP clients with different consents.
  judy: { handle: `judy.${PDS_HANDLE_DOMAIN}`, password: "judy-e2e-password" },
  // tests/memories.spec.ts: nora creates a group with omar and pia in it,
  // saves a memory over MCP and shares it with omar only.
  nora: { handle: `nora.${PDS_HANDLE_DOMAIN}`, password: "nora-e2e-password" },
  // The `createOrg` fixture's default creator (harness/fixtures.ts): creates
  // orgs through the app for tests that only need one to exist.
  olive: {
    handle: `olive.${PDS_HANDLE_DOMAIN}`,
    password: "olive-e2e-password",
  },
  omar: { handle: `omar.${PDS_HANDLE_DOMAIN}`, password: "omar-e2e-password" },
  pia: { handle: `pia.${PDS_HANDLE_DOMAIN}`, password: "pia-e2e-password" },
} as const;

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

/**
 * A delegation token from the account's PDS
 * (com.atproto.space.getDelegationToken): its statement that a syncer may
 * read `space` on its behalf, which the space's host exchanges for a space
 * credential. Signs in with the account's password, as an app would with
 * its saved session.
 */
export async function pdsDelegationToken(
  address: string,
  account: Pick<PdsAccount, "handle" | "password">,
  space: string,
): Promise<string> {
  const base = `http://${address}`;
  const session = await xrpc(base, "com.atproto.server.createSession", {
    identifier: account.handle,
    password: account.password,
  });
  if (!session.ok)
    throw new Error(`createSession ${session.status}: ${await session.text()}`);
  const { accessJwt } = (await session.json()) as { accessJwt: string };
  const res = await fetch(
    `${base}/xrpc/com.atproto.space.getDelegationToken?${new URLSearchParams({ space })}`,
    { headers: { authorization: `Bearer ${accessJwt}` } },
  );
  if (!res.ok)
    throw new Error(`getDelegationToken ${res.status}: ${await res.text()}`);
  return ((await res.json()) as { token: string }).token;
}
