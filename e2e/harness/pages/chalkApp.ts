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
   * Opens the Organizations page as the account whose saved session the
   * browser holds (see harness/state.ts), and expects to be signed in.
   */
  async openOrganizations() {
    const { page } = this;
    await page.goto(`${CHALK_ORIGIN}/organizations`);
    await expect(
      page.getByRole("heading", { level: 1, name: "Organizations" }),
      "the Organizations page, signed in",
    ).toBeVisible({ timeout: 15_000 });
    await this.landed();
  }

  /**
   * Creates an org.atgrp group with a unique handle (or `handle`), with
   * `creator` as its admin, and lands on its files. Create on the
   * Organizations page asks pear to create it (prompt=create): pear's
   * create-group page takes the group's name and handle, with the creator
   * already filled in (the app names them, so it can't be changed), the
   * creator signs in at their PDS and approves the app, and the app comes
   * back holding the group's own session, so the group is linked from the
   * start.
   */
  async createGroup(name: string, creator: PdsAccount, handle?: string) {
    await this.openCreateGroupForm(creator);
    await this.submitCreateGroupForm(name, handle);
    await this.pdsSignIn(creator);
    await this.page.getByRole("button", { name: "Authorize" }).click();
    await this.page.waitForURL(/chalk\.[^/]+\/g\/[^/]+\/?$/);
    await this.landed();
  }

  /**
   * Starts creating a group from the Organizations page, up to pear's
   * create-group form, and expects the form to name `creator` as the one
   * creating it, without letting them change it.
   */
  async openCreateGroupForm(creator: PdsAccount) {
    const { page } = this;
    await page.goto(`${CHALK_ORIGIN}/organizations`);
    await page.getByRole("button", { name: "Create", exact: true }).click();
    await page.waitForURL(`${PEAR_ORIGIN}/**`);
    const you = page.getByLabel("Your handle");
    await expect(you).toHaveValue(creator.handle);
    await expect(you).not.toBeEditable();
  }

  /** Fills in and submits pear's create-group form. */
  async submitCreateGroupForm(name: string, handle?: string) {
    const { page } = this;
    await page.getByLabel("Group name").fill(name);
    await page
      .getByLabel("Group handle")
      .fill(handle ?? `g${Date.now().toString(36)}`);
    await page.getByRole("button", { name: "Create group" }).click();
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
   * Accepts the invite to the group called `name` from the member's
   * Organizations page. The group's host tells the member's PDS of an invite
   * in the background (pear's repoupdate sender, every 10s), so the page is
   * reloaded until it is there. Tests running at the same time may have
   * invited the same account to other groups.
   */
  async acceptInvite(name: string) {
    const accept = this.page
      .locator('[data-slot="item"]')
      .filter({ hasText: name })
      .getByRole("button", { name: "Accept" });
    await this.page.goto(`${CHALK_ORIGIN}/organizations`);
    await expect(async () => {
      await this.page.reload();
      await expect(accept).toBeVisible({ timeout: 2_000 });
    }).toPass({ timeout: 45_000, intervals: [3_000] });
    await accept.click();
  }

  /**
   * Authorizes the group's connectors from its Connectors page as `admin`:
   * the app signs in as the group again, asking for the connectors'
   * credential scopes. The admin signs in at their PDS when asked (a browser
   * signed in there goes straight on), then on pear's consent page
   * `atConsent` connects or picks the sources (`consent.provider(id)` is one
   * provider's row), and Authorize brings the browser back to the
   * Connectors page.
   */
  async authorizeConnectors(
    admin: PdsAccount,
    atConsent: (consent: {
      page: Page;
      /** A provider's entry at consent, by the name consent shows. */
      provider: (name: string) => ReturnType<Page["locator"]>;
    }) => Promise<void>,
  ) {
    const { page } = this;
    await page.getByRole("button", { name: "Authorize connectors" }).click();
    // Pear's group sign-in names the admin and sends them to their PDS.
    await page.waitForURL(`${PEAR_ORIGIN}/**`);
    await expect(page.getByLabel("Handle")).toHaveValue(admin.handle);
    await page.getByRole("button", { name: "Continue" }).click();
    await this.pdsSignIn(admin);
    await page.waitForURL(`${PEAR_ORIGIN}/**`);
    await expect(
      page.getByRole("heading", { name: "Connected accounts" }),
    ).toBeVisible();
    await atConsent({
      page,
      provider: (name) =>
        page
          .getByRole("listitem")
          .filter({ has: page.getByText(name, { exact: true }) }),
    });
    await page.getByRole("button", { name: "Authorize", exact: true }).click();
    await page.waitForURL(/\/connectors(\?.*)?$/, { timeout: 30_000 });
    await this.landed();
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

  /** The doc editor (tiptap). */
  editor() {
    return this.page.locator(".ProseMirror");
  }

  /**
   * The PDS's own sign-in and consent pages. A browser already signed in to
   * the PDS skips the password and goes straight to consent.
   */
  async pdsSignIn(account: PdsAccount) {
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
