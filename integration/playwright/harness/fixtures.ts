import {
  test as base,
  expect,
  type Browser,
  type BrowserContext,
  type Page,
} from "@playwright/test";
import { PearApi } from "./api";
import { PEAR_ORIGIN, hostResolverRule } from "testbed/pear";
import { registerMcpClient, type McpClient } from "./oauth";
import type { PdsAccount, PdsAccountName, PdsAccounts } from "testbed/accounts";
import { MemberLoginPage } from "./pages/memberLogin";
import { ChalkApp } from "./pages/chalkApp";
import { readSharedOrg, storageStateFor } from "./state";

let orgCounter = 0;

/** An org.atgrp group made with the `createOrg` fixture. */
export interface Org {
  /** The org's DID, e.g. did:web:abc123.habitat-e2e.dev */
  did: string;
  /** The handle label typed into the create-group form, e.g. "t1a2b3". */
  handle: string;
  name: string;
  /** The account that created it, and so its admin. */
  creator: PdsAccountName;
}

export interface CreateOrgOptions {
  /** Who creates it (signed in to the app as them). Defaults to olive. */
  as?: PdsAccountName;
  name?: string;
  handle?: string;
}

/** One account's browser, signed in to the Habitat app. */
export interface Actor {
  name: PdsAccountName;
  account: PdsAccount;
  page: Page;
  app: ChalkApp;
}

/**
 * The accounts of a multi-account test. `as(name)` is that account's browser,
 * signed in to the app with the session the `accounts` setup project saved
 * (harness/state.ts); every account has a browser context of its own, so they
 * stay signed in side by side and a test switches between them by naming one.
 * They last for the whole worker, which is what a serial spec that builds up
 * state across its tests needs.
 */
export interface Accounts {
  as(name: PdsAccountName): Promise<Actor>;
  /** Attaches a screenshot of every open account's page to the test. */
  attachScreenshots(): Promise<void>;
}

async function openAccounts(browser: Browser): Promise<{
  accounts: Accounts;
  close(): Promise<void>;
}> {
  const pds = JSON.parse(process.env.E2E_PDS_ACCOUNTS ?? "{}") as PdsAccounts;
  const actors = new Map<PdsAccountName, Promise<Actor>>();
  const contexts: BrowserContext[] = [];
  const failed = new Map<PdsAccountName, Page>();
  return {
    accounts: {
      as(name) {
        let actor = actors.get(name);
        if (!actor) {
          actor = (async () => {
            const account = pds[name];
            if (!account) throw new Error(`no PDS account ${name}`);
            const context = await browser.newContext({
              ignoreHTTPSErrors: true,
              baseURL: PEAR_ORIGIN,
              storageState: storageStateFor(name),
            });
            contexts.push(context);
            const page = await context.newPage();
            failed.set(name, page);
            const app = new ChalkApp(page);
            await app.openOrganizations();
            return { name, account, page, app };
          })();
          actors.set(name, actor);
        }
        return actor;
      },
      async attachScreenshots() {
        for (const [name, signedIn] of actors) {
          const actor = await signedIn.catch(() => undefined);
          // A sign-in that failed leaves its page behind in `contexts` only.
          const page = actor?.page ?? failed.get(name);
          if (!page) continue;
          await test.info().attach(`${name}.png`, {
            body: await page
              .screenshot({ timeout: 5_000 })
              .catch(() => Buffer.alloc(0)),
            contentType: "image/png",
          });
        }
      },
    },
    close: async () => {
      await Promise.all(contexts.map((c) => c.close()));
    },
  };
}

interface Fixtures {
  /** Client for the pear under test. */
  api: PearApi;
  /**
   * The alpha PDS's seeded accounts (testbed/accounts.ts), the identities to sign in
   * with. Compose test bed only: tests check E2E_PDS_ACCOUNTS first.
   */
  pdsAccounts: PdsAccounts;
  /**
   * The org the `org` setup project created as olive (setup/org.setup.ts),
   * shared by every test that only needs an org to work in. Sign in as olive
   * to work in it: `test.use({ storageState: storageStateFor("olive") })`.
   * Tests share it, so they must not change who is in it or count on being
   * the only one writing to it. Compose test bed only.
   */
  org: Org;
  /**
   * Creates an org.atgrp group of the test's own through the Habitat app, the
   * way a member does: signed in as `as` (olive by default), Create on the
   * Organizations page, pear's create-group form, then consent at the PDS.
   * For a test that changes its org in a way others must not see; the rest
   * use `org`. Compose test bed only.
   */
  createOrg: (options?: CreateOrgOptions) => Promise<Org>;
  /** A freshly registered OAuth client for driving member sign-in. */
  mcpClient: McpClient;
  memberLogin: MemberLoginPage;
  /** The Habitat app, for docs and files (compose test bed only); see harness/pages/chalkApp.ts. */
  chalk: ChalkApp;
}

interface WorkerFixtures {
  /** Several signed-in accounts at once; see Accounts. */
  accounts: Accounts;
}

/**
 * Import `test` and `expect` from here, not from @playwright/test. Add new
 * fixtures (page objects, helpers, pre-authenticated pages) to this file.
 */
export const test = base.extend<Fixtures, WorkerFixtures>({
  accounts: [
    async ({ browser }, use) => {
      const { accounts, close } = await openAccounts(browser);
      await use(accounts);
      await close();
    },
    { scope: "worker" },
  ],
  // Browsers reach the pear started in global setup at its domain (PEAR_ORIGIN);
  // the host resolver rule maps that to wherever it is really listening.
  baseURL: PEAR_ORIGIN,
  launchOptions: [
    async ({ launchOptions }, use) => {
      const args = [
        ...(launchOptions.args ?? []),
        hostResolverRule({ tlsAddress: process.env.E2E_PEAR_TLS_ADDRESS! }),
      ];
      await use({ ...launchOptions, args });
    },
    { scope: "worker" },
  ],
  api: async ({}, use) => {
    await use(new PearApi(process.env.E2E_PEAR_ADDRESS!));
  },
  pdsAccounts: async ({}, use) => {
    const accounts = process.env.E2E_PDS_ACCOUNTS;
    if (!accounts)
      throw new Error("no PDS in this test bed (E2E_PDS_ACCOUNTS)");
    await use(JSON.parse(accounts) as PdsAccounts);
  },
  org: async ({}, use) => {
    await use(readSharedOrg());
  },
  createOrg: async ({ accounts }, use) => {
    await use(async ({ as = "olive", name, handle } = {}) => {
      // Handles must be unique across the run; worker index + counter + time
      // keeps parallel tests apart.
      handle ??= `t${Date.now().toString(36)}${test.info().parallelIndex}${orgCounter++}`;
      name ??= `E2E Org ${handle}`;
      const { account, app } = await accounts.as(as);
      await app.createGroup(name, account, handle);
      return { did: app.groupDid(), handle, name, creator: as };
    });
  },
  mcpClient: async ({ api, baseURL }, use) => {
    await use(await registerMcpClient(api, baseURL!));
  },
  memberLogin: async ({ page }, use) => {
    await use(new MemberLoginPage(page));
  },
  chalk: async ({ page }, use) => {
    await use(new ChalkApp(page));
  },
});

export { expect };
