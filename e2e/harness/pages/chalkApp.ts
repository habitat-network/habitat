import { expect, type Page } from "@playwright/test";
import { CHALK_ORIGIN, PDS_ORIGIN, PEAR_ORIGIN } from "../pear";
import type { PdsAccount } from "../pds";
import { PageErrors } from "../pageErrors";

/**
 * The Habitat app (typescript/apps/app: docs, files and group management, the
 * successor of chalk) served by the compose test bed, signed in with an
 * account on the test bed's alpha PDS. `expectClean()` is the check a step
 * ends with: no console errors, failed or 4xx/5xx requests, or error UI since
 * the last call.
 */
export class ChalkApp {
  private readonly errors: PageErrors;

  constructor(private readonly page: Page) {
    this.errors = new PageErrors(page);
  }

  /**
   * Signs in as a PDS account. The app is an atproto OAuth client of the
   * account's PDS: the PDS's sign-in and consent pages, then back to the app.
   */
  async signIn(account: PdsAccount) {
    const { page } = this;
    await page.goto(`${CHALK_ORIGIN}/login`);
    await page.getByPlaceholder(/alice\.bsky\.social/).fill(account.handle);
    await page.getByRole("button", { name: "Sign In" }).click();
    await this.pdsSignIn(account);
    await this.landed();
  }

  /**
   * Creates an org.atgrp group with a unique handle, with `creator` as its
   * admin, and lands on its files. Create on the Organizations page asks
   * pear to create it (prompt=create): pear's create-group page takes the
   * group's name and handle and the creator's own handle, the creator signs
   * in at their PDS and approves the app, and the app comes back holding the
   * group's own session, so the group is linked from the start.
   */
  async createGroup(name: string, creator: PdsAccount) {
    const { page } = this;
    await page.goto(`${CHALK_ORIGIN}/organizations`);
    await page.getByRole("button", { name: "Create", exact: true }).click();
    await page.waitForURL(`${PEAR_ORIGIN}/**`);
    await page.getByLabel("Group name").fill(name);
    await page.getByLabel("Group handle").fill(`g${Date.now().toString(36)}`);
    await page.getByLabel("Your handle").fill(creator.handle);
    await page.getByRole("button", { name: "Create group" }).click();
    await this.pdsSignIn(creator);
    await page.getByRole("button", { name: "Authorize" }).click();
    await page.waitForURL(/chalk\.[^/]+\/g\/[^/]+\/?$/);
    await this.landed();
  }

  /** The DID of the group whose page the browser is on. */
  groupDid() {
    const m = new URL(this.page.url()).pathname.match(/^\/g\/([^/]+)/);
    if (!m) throw new Error(`not on a group page: ${this.page.url()}`);
    return decodeURIComponent(m[1]);
  }

  /** Opens one of a group's pages: files, members, settings, apps. */
  async openGroup(org: string, section: string) {
    await this.page.goto(
      `${CHALK_ORIGIN}/g/${encodeURIComponent(org)}/${section}`,
    );
    await this.page.waitForLoadState("networkidle");
  }

  /**
   * Opens every page of the group (and the app's own pages, which are not
   * about one group) and expects each to load with its title and without
   * errors, as the signed-in member. A member may not be able to change
   * things on a page, but they can see it.
   */
  async visitEveryPage(org: string) {
    const { page } = this;
    const pages: [section: string, title: string][] = [
      ["", "Home"],
      ["files", "Files"],
      ["search", "Search"],
      ["apps", "Apps"],
      ["members", "Members"],
      ["roles", "Roles & access"],
      ["mcp", "MCP servers"],
      ["settings", "Group settings"],
    ];
    for (const [section, title] of pages) {
      await this.openGroup(org, section);
      await expect(
        page.getByRole("heading", { level: 1, name: title }),
        `the ${title} page`,
      ).toBeVisible({ timeout: 15_000 });
      await expect(page.getByText("Couldn't open this group")).toHaveCount(0);
      await this.expectClean();
    }
    await page.goto(`${CHALK_ORIGIN}/organizations`);
    await page.waitForLoadState("networkidle");
    await expect(
      page.getByRole("heading", { level: 1, name: "Organizations" }),
      "the Organizations page",
    ).toBeVisible({ timeout: 15_000 });
    await this.expectClean();
  }

  /** Invites someone to the group whose Members page is open. */
  async invite(who: string) {
    const { page } = this;
    await page.getByRole("button", { name: "Invite" }).click();
    const field = page.getByLabel("Handle or DID");
    await field.fill(who);
    // Submit from the field, as a keyboard user would: the field suggests
    // Bluesky accounts, and while suggestions are open they cover the
    // dialog's buttons and hide them from the accessibility tree.
    await field.press("Enter");
    await expect(page.getByText(`Invited ${who}`)).toBeVisible();
  }

  /**
   * Has the member approve the app to manage the group (the "Manage group"
   * banner): pear's group sign-in, then the member's PDS. Members who created
   * the group already hold such a session and never see the banner.
   */
  async manageGroup(account: PdsAccount) {
    const { page } = this;
    await page.getByRole("button", { name: "Manage group" }).click();
    // pear's group sign-in asks which admin is signing in.
    await page.waitForURL(`${PEAR_ORIGIN}/**`);
    await page.getByLabel("Handle").fill(account.handle);
    await page.getByRole("button", { name: "Continue" }).click();
    await this.pdsSignIn(account);
    await page.getByRole("button", { name: "Authorize" }).click();
    await this.landed();
  }

  /** The doc editor (tiptap). */
  editor() {
    return this.page.locator(".ProseMirror");
  }

  /**
   * The PDS's own sign-in and consent pages. A browser already signed in to
   * the PDS skips the password and goes straight to consent.
   */
  private async pdsSignIn(account: PdsAccount) {
    const { page } = this;
    await page.waitForURL(`${PDS_ORIGIN}/**`);
    const password = page.locator('input[type="password"]');
    const authorize = page.getByRole("button", {
      name: /^(authorize|accept|allow)$/i,
    });
    await expect(password.or(authorize).first()).toBeVisible();
    if (await password.isVisible()) {
      await password.fill(account.password);
      await page
        .getByRole("button", { name: /^(sign in|next|continue)$/i })
        .click();
    }
    await expect(authorize).toBeVisible();
    // The official PDS asks for an extra confirmation when an app requests
    // every space ("I understand this app can access all of my private space
    // data"), and leaves Authorize disabled until it is ticked.
    const understand = page.getByRole("checkbox", { name: /I understand/i });
    if (await understand.count()) await understand.check();
    await authorize.click();
  }

  /** Back on the app, signed in. */
  private async landed() {
    // Errors from pear's or the PDS's own pages (e.g. their missing favicon)
    // are not what the tests are about.
    await this.page.waitForURL(`${CHALK_ORIGIN}/**`);
    await this.page.waitForLoadState("networkidle");
    await this.errors.reset();
  }

  /**
   * Forgets the errors seen so far, after a step that was expected to fail
   * (being refused a group one isn't in).
   */
  async forgetErrors() {
    await this.page.waitForLoadState("networkidle");
    await this.errors.reset();
  }

  /** Waits for the page to settle, then asserts nothing has gone wrong. */
  async expectClean() {
    await this.page.waitForLoadState("networkidle");
    await this.errors.expectNone();
    await expect(this.page.getByText(/something went wrong/i)).toHaveCount(0);
  }
}
