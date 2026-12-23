import path from "node:path";
import { defineConfig } from "vitest/config";
import {
  cloudflareTest,
  readD1Migrations,
} from "@cloudflare/vitest-pool-workers";
import { tanstackStart } from "@tanstack/react-start/plugin/vite";

// `tanstackStart()` is required here too, not just in vite.config.ts: the
// worker entry (src/server/entry.ts) re-exports
// `@tanstack/react-start/server-entry`, whose module graph imports Start's
// virtual `#tanstack-router-entry` / `#tanstack-start-entry` subpaths. Those
// only resolve when the tanstackStart Vite plugin is present, so any test
// file that pulls in the worker entry needs it in this config too.
//
// D1 starts empty in the workers runtime for every test file. This config
// file runs in Node (it has filesystem access), so it reads the drizzle
// migrations here and threads them into the worker as a TEST_MIGRATIONS
// binding; test/applyMigrations.ts (a setupFile, so it runs inside the
// worker before each test file) applies them via `applyD1Migrations`.
const migrations = await readD1Migrations(
  path.join(import.meta.dirname, "drizzle"),
);

// @habitat-network/habitat resolves to its source, as tsconfig.json's paths
// does for the build. An explicit alias rather than `tsconfigPaths: true`,
// which changes how the tests' own relative imports resolve and stops their
// vi.mock() calls from matching.
const alias = {
  "@habitat-network/habitat": path.join(
    import.meta.dirname,
    "../../habitat/src/index.ts",
  ),
  "@": path.join(import.meta.dirname, "src"),
};

// Two kinds of test: *.test.ts run in the workers runtime, as the app does,
// and *.test.tsx render pages in jsdom, with their server functions mocked.
export default defineConfig({
  test: {
    projects: [
      {
        resolve: { alias },
        test: {
          name: "worker",
          include: ["{src,test}/**/*.test.ts"],
          setupFiles: ["./test/applyMigrations.ts"],
        },
        plugins: [
          tanstackStart(),
          cloudflareTest({
            wrangler: { configPath: "./wrangler.jsonc" },
            miniflare: {
              bindings: {
                TEST_MIGRATIONS: migrations,
                // Test-only stand-in for the wrangler secret deployed
                // environments configure (see internal/oauthClient/seal.ts).
                APP_CREDENTIALS_KEY:
                  "dGVzdC1vbmx5LWNyZWRlbnRpYWxzLWtleS0zMmJ5dGU=",
              },
            },
          }),
        ],
      },
      {
        resolve: { alias },
        test: {
          name: "dom",
          include: ["test/**/*.test.tsx"],
          environment: "jsdom",
        },
      },
    ],
  },
});
