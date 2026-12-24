# syntax=docker/dockerfile:1

# The Habitat app (typescript/apps/app, the unified chalk/drop/frontend app) for
# the e2e test bed (see compose.yaml). It is a Cloudflare Worker, so the image
# builds it and serves the build with `vite preview`, which runs the worker in
# workerd with local D1 and Durable Objects. Build context is the repo root.
# The root tsconfig.json is deliberately not copied: it references every
# workspace package, and the build would need them all installed.

FROM node:26-slim
WORKDIR /app
RUN npm install -g pnpm@11.5.1

# Manifests first so the install layer stays cached when sources change.
COPY --parents pnpm-lock.yaml pnpm-workspace.yaml package.json \
	typescript/apps/app/package.json \
	typescript/internal/package.json \
	typescript/api/package.json \
	typescript/habitat/package.json \
	typescript/jetstream/package.json \
	typescript/connectors/sdk/package.json \
	typescript/connectors/reference/package.json \
	typescript/connectors/slack/package.json \
	typescript/connectors/github/package.json \
	typescript/connectors/drive/package.json \
	typescript/connectors/notion/package.json \
	typescript/connectors/gong/package.json \
	typescript/connectors/salesforce/package.json \
	typescript/connectors/fake-source/package.json \
	typescript/connectors/testkit/package.json ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
	pnpm install --frozen-lockfile --filter app...

COPY --parents tsconfig.options.json typescript/globals.d.ts \
	typescript/apps/app typescript/internal typescript/api typescript/habitat \
	typescript/jetstream typescript/connectors/sdk \
	typescript/connectors/reference typescript/connectors/slack \
	typescript/connectors/github typescript/connectors/drive typescript/connectors/notion \
	typescript/connectors/gong typescript/connectors/salesforce ./

WORKDIR /app/typescript/apps/app
# The browser resolves handles of DIDs bsky doesn't know through this pear.
ARG HABITAT_DOMAIN=habitat-e2e.dev
ENV VITE_HABITAT_DOMAIN=$HABITAT_DOMAIN
# import.meta.env.DEV must be true: the app shows dev-only sections (such as
# Apps in the sidebar) that the e2e tests drive. vite build --mode development
# alone leaves NODE_ENV=production, which keeps DEV false, so set both.
RUN NODE_ENV=development pnpm exec vite build --mode development

ENV WRANGLER_SEND_METRICS=false CI=1
COPY e2e/chalk-entrypoint.sh /usr/local/bin/chalk-entrypoint
ENTRYPOINT ["chalk-entrypoint"]
