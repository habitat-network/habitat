# api-docs

The Habitat documentation site, built with [Docusaurus](https://docusaurus.io/) and deployed to Cloudflare (`wrangler.jsonc`).

## Layout

- `docs/evaluate/`: plain-language pages for people deciding whether to adopt Habitat. No AT Protocol vocabulary.
- `docs/concepts/`: one page per concept. Each has a plain summary, then **Build** and **Protocol** tabs that share one choice across pages.
- `docs/guides/`, `docs/build/`: how-tos and use cases for developers.
- `docs/protocol/`: how Habitat maps onto AT Protocol and Atmosphere Groups.
- `docs/api/`: the HTTP reference, generated from the lexicons. Not checked in.
- `sidebars.ts`: the single sidebar.

`test/audiences.test.js` checks the structural rules above. Every page in `docs/concepts/` except the overview must follow the tab pattern.

## Commands

Run from the repository root with [moon](https://moonrepo.dev):

```bash
moon run api-docs:dev
```

Starts a local server with live reload.

```bash
moon run api-docs:build
```

Regenerates the HTTP reference and builds the static site. The build fails on broken links and anchors. To build against the checked-in API spec without regenerating it, run `pnpm build` in this directory.

```bash
moon run api-docs:test
```

Runs the structure tests.

```bash
moon run api-docs:generate
```

Regenerates the HTTP reference only.
