import { themes as prismThemes } from "prism-react-renderer";
import type { Config } from "@docusaurus/types";
import type * as Preset from "@docusaurus/preset-classic";

// Overridable for preview deployments served from a subpath; production
// serves the docs at the origin root.
const baseUrl = process.env.BASE_URL ?? "/";

const config: Config = {
  title: "Habitat Documentation",
  favicon: "img/habitat.ico",

  future: {
    v4: true,
  },

  url: "https://api.habitat.network",
  baseUrl: baseUrl,

  organizationName: "habitat",
  projectName: "habitat",

  onBrokenLinks: "throw",
  onBrokenAnchors: "throw",

  i18n: {
    defaultLocale: "en",
    locales: ["en"],
  },

  presets: [
    [
      "classic",
      {
        docs: {
          sidebarPath: "./sidebars.ts",
          docItemComponent: "@theme/ApiItem",
        },
        blog: false,
        theme: {
          customCss: "./src/css/custom.css",
        },
      } satisfies Preset.Options,
    ],
  ],

  plugins: [
    [
      "docusaurus-plugin-openapi-docs",
      {
        id: "openapi",
        docsPluginId: "classic",
        config: {
          habitat: {
            specPath: "../typescript/xrpc-openapi-gen/spec/api.json",
            outputDir: "docs/api",
            sidebarOptions: { groupPathsBy: "tag" },
          },
        },
      },
    ],
    [
      "@docusaurus/plugin-client-redirects",
      {
        // Pages moved in the docs reorganization. Each old path, and its old
        // `.mdx` form, redirects to the page's new home.
        redirects: [
          ...Object.entries({
            "/docs": "/docs/api",
            "/docs/start": "/docs/api",
            "/docs/getting-started": "/docs/quickstart",
            "/docs/space-proxy": "/docs/architecture",
            "/docs/space-proxy/overview": "/docs/architecture",
            "/docs/space-proxy/endpoints": "/docs/api",
            "/docs/arch/overview": "/docs/architecture",
            "/docs/arch/ods": "/docs/architecture",
            "/docs/arch/repositories": "/docs/architecture",
            "/docs/building/forwarding": "/docs/architecture",
            "/docs/building/orgs": "/docs/concepts/groups-and-roles",
            "/docs/building/pear": "/docs/concepts/permissions",
            "/docs/specs/pear": "/docs/concepts/permissions",
            "/docs/specs/cliques": "/docs/concepts/groups-and-roles",
            "/docs/space-proxy/getting-started": "/docs/quickstart",
            "/docs/rebac": "/docs/concepts/permissions",
            "/docs/rebac/getting-started": "/docs/concepts/permissions",
            "/docs/rebac/records": "/docs/concepts/permissions",
            "/docs/rebac/endpoints": "/docs/concepts/permissions",
            "/docs/rebac/compatibility": "/docs/concepts/permissions",
            "/docs/opensocial/intro": "/docs/concepts/groups-and-roles",
            "/docs/building/intro": "/docs/concepts",
            "/docs/building/auth": "/docs/concepts/identity",
            "/docs/building/data": "/docs/concepts/data-model",
            "/docs/building/sync": "/docs/concepts/sync",
            "/docs/building/permissions": "/docs/concepts/permissions",
            "/docs/building/agents": "/docs/coding-agents",
            "/docs/guides/developers": "/docs/build/collaborative-apps",
            "/docs/guides/organizations": "/docs/build/internal-tools",
            "/docs/guides/communities": "/docs/communities",
            "/docs/guides/self-hosting": "/docs/self-hosting",
          }).map(([from, to]) => ({ from: [from, `${from}.mdx`], to })),
          // API reference pages for endpoints that were renamed. Endpoints
          // that were removed outright are left to 404.
          ...Object.entries({
            "com-atproto-memberspace-put-member":
              "com-atproto-memberspace-put-members",
            "com-atproto-memberspace-remove-member":
              "com-atproto-memberspace-remove-members",
            ...Object.fromEntries(
              [
                "apply-writes",
                "create-space",
                "delete-record",
                "delete-space",
                "get-blob",
                "get-delegation-token",
                "get-latest-commit",
                "get-record",
                "get-repo",
                "list-records",
                "list-repo-ops",
                "list-spaces",
                "put-record",
              ].map((op) => [
                `network-habitat-space-${op}`,
                `com-atproto-space-${op}`,
              ]),
            ),
            ...Object.fromEntries(
              [
                "create-record",
                "delete-record",
                "get-blob",
                "get-record",
                "list-records",
                "put-record",
              ].map((op) => [
                `network-habitat-repo-${op}`,
                `com-atproto-space-${op}`,
              ]),
            ),
          }).map(([from, to]) => ({
            from: `/docs/api/${from}`,
            to: `/docs/api/${to}`,
          })),
        ],
        // Slugs used to carry a `.mdx` extension into the public URL. Anything
        // already linking to the old form — the blog, Discord, a crawler's
        // index — must keep working. Derived from the built routes rather than
        // listed by hand, so new pages are covered automatically.
        //
        // Scoped to hand-written pages: most routes are generated API
        // reference pages that never had a `.mdx` URL.
        createRedirects(existingPath: string) {
          if (
            existingPath.startsWith("/docs/") &&
            !existingPath.startsWith("/docs/api/")
          ) {
            return [`${existingPath}.mdx`];
          }
          return undefined;
        },
      },
    ],
    // Emits llms.txt and llms-full.txt into the build output, plus a .md
    // copy of every page so an agent can fetch a single page's markdown
    // (docs/foo -> foo.md) instead of always pulling the full-prose dump.
    [
      "docusaurus-plugin-llms",
      {
        // The generated API reference is covered by openapi.json instead.
        ignoreFiles: ["docs/api/**"],
        generateMarkdownFiles: true,
      },
    ],
    "./src/plugins/openapi-json",
  ],

  themes: ["docusaurus-theme-openapi-docs"],

  themeConfig: {
    colorMode: {
      respectPrefersColorScheme: true,
    },
    navbar: {
      title: "Habitat Documentation",
      logo: {
        alt: "Habitat Logo",
        src: "img/habitat.svg",
      },
      items: [
        {
          href: "https://github.com/habitat-network/habitat",
          label: "GitHub",
          position: "right",
        },
        {
          href: "https://habitat.leaflet.pub/",
          label: "Blog",
          position: "right",
        },
        {
          href: "https://discord.gg/6bhj73CSrr",
          label: "Discord",
          position: "right",
        },
      ],
    },
    footer: {
      style: "dark",
      links: [
        {
          title: "Docs",
          items: [
            {
              label: "API Reference",
              to: "/docs/api",
            },
          ],
        },
        {
          title: "More",
          items: [
            {
              label: "GitHub",
              href: "https://github.com/habitat-network/habitat",
            },
          ],
        },
      ],
      copyright: `Copyright © ${new Date().getFullYear()} Habitat. Built with Docusaurus.`,
    },
    prism: {
      theme: prismThemes.github,
      darkTheme: prismThemes.dracula,
    },
  } satisfies Preset.ThemeConfig,
};

export default config;
