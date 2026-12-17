/// <reference types="vitest/config" />
import { defineConfig } from "vite";
import viteReact from "@vitejs/plugin-react";
import viteTsConfigPaths from "vite-tsconfig-paths";
import tailwindcss from "@tailwindcss/vite";

// pear-pages is the Inertia client for pear's sign-in pages. pear renders
// each page's root view itself (internal/webui) and finds the built assets
// through Vite's manifest, so there is no index.html: the entry is
// src/main.tsx. moon's build writes into internal/webui/public/ui, which
// pear serves from disk under /ui/ (it is not embedded in the binary; pear
// reads it from --ui_public_dir and fails at startup without the manifest).
// In development pear runs with --ui_dev_proxy pointing at this dev server,
// reverse-proxies /ui/ to it and writes a hot file ("/ui") so the Vite client
// loads through pear and HMR works.
export default defineConfig({
  base: "/ui/",
  server: {
    port: 6010,
    host: true,
    allowedHosts: [".ts.net", ".local.habitat.network"],
  },
  plugins: [
    viteTsConfigPaths({ projects: ["./tsconfig.json"] }),
    tailwindcss(),
    viteReact(),
  ],
  build: {
    manifest: true,
    // The build goes outside this project (moon.yml's --outDir), which Vite
    // won't empty unless told; a dedicated, git-ignored directory is safe to
    // empty, and stale hashed assets would otherwise pile up in the image.
    emptyOutDir: true,
    rollupOptions: { input: "src/main.tsx" },
  },
  test: {
    environment: "jsdom",
  },
});
