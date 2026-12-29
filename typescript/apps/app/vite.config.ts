import { defineConfig } from "vite";
import { devtools } from "@tanstack/devtools-vite";

import { tanstackStart } from "@tanstack/react-start/plugin/vite";

import viteReact from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { cloudflare } from "@cloudflare/vite-plugin";

const config = defineConfig({
  resolve: { tsconfigPaths: true },
  server: {
    host: true,
    // The ngrok hosts are for signing in with real atproto accounts in local
    // dev (see dev.env.example).
    allowedHosts: [
      ".ts.net",
      ".local.habitat.network",
      ".ngrok.app",
      ".ngrok.dev",
      ".ngrok-free.app",
    ],
  },
  // The integration test bed (integration/testbed/compose.yaml) serves the build at chalk.habitat-e2e.dev.
  preview: {
    allowedHosts: [".ts.net", ".local.habitat.network", ".habitat-e2e.dev"],
  },
  plugins: [
    devtools(),
    cloudflare({ viteEnvironment: { name: "ssr" } }),
    tailwindcss(),
    tanstackStart(),
    viteReact(),
  ],
});

export default config;
