import { defineConfig } from "@playwright/test";

// Pear is started once per run by globalSetup (see harness/global-setup.ts) and
// every test shares it. The work every test would otherwise repeat happens
// once, in setup projects the tests depend on
// (https://playwright.dev/docs/test-projects#dependencies):
//
//   accounts  signs every PDS account in to the app and saves its browser
//             state (setup/accounts.setup.ts)
//   org       creates the shared org as olive (setup/org.setup.ts)
//   e2e       the tests (tests/), which reuse both: harness/state.ts
//
// Running a single spec still runs the setup projects first. A test that needs
// an org of its own makes one with the `createOrg` fixture.
export default defineConfig({
  globalSetup: "./harness/global-setup.ts",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["html", { open: "never" }]] : "list",
  // First start may build the pear image, which dwarfs the per-test timeouts.
  globalTimeout: 20 * 60_000,
  use: {
    ignoreHTTPSErrors: true,
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    // Optional: use a system Chromium instead of the one `playwright install` fetches.
    launchOptions: { executablePath: process.env.CHROMIUM_PATH || undefined },
  },
  projects: [
    { name: "accounts", testDir: "./setup", testMatch: "accounts.setup.ts" },
    {
      name: "org",
      testDir: "./setup",
      testMatch: "org.setup.ts",
      dependencies: ["accounts"],
    },
    { name: "e2e", testDir: "./tests", dependencies: ["org"] },
  ],
});
