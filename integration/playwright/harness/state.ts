import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import type { PdsAccountName } from "testbed/accounts";
import type { Org } from "./fixtures";

/**
 * What the setup projects (setup/*.setup.ts, see playwright.config.ts) leave
 * for the tests: each account's signed-in browser state, and the org every
 * test that only needs one shares. Written fresh on every run, so a test bed
 * that is kept running never sees state from an earlier one.
 */
export const STATE_DIR = path.join(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
  ".auth",
);

/**
 * The browser storage state (the app's session cookie) of `name` signed in to
 * the app, for `test.use({ storageState: storageStateFor("olive") })` or a new
 * browser context. Every test that uses it shares the one session the setup
 * project made, so none of them may sign in as that account again: a second
 * sign-in ends the first session.
 */
export function storageStateFor(name: PdsAccountName) {
  return path.join(STATE_DIR, `${name}.json`);
}

export const SHARED_ORG_FILE = path.join(STATE_DIR, "shared-org.json");

/** The org setup/org.setup.ts created as olive, shared by tests. */
export function readSharedOrg(): Org {
  if (!existsSync(SHARED_ORG_FILE))
    throw new Error(
      `no shared org at ${SHARED_ORG_FILE}: run through the "e2e" project, which depends on the setup projects`,
    );
  return JSON.parse(readFileSync(SHARED_ORG_FILE, "utf8")) as Org;
}
