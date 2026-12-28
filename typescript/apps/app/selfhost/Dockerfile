# syntax=docker/dockerfile:1

# The Habitat app for customers to run themselves: its production build on
# plain workerd, the runtime behind Cloudflare Workers, with no Cloudflare
# account. See README.md for how to run it. The e2e test bed runs this image
# too (e2e/compose.yaml). Build context is the repo root:
#
#   docker build -f typescript/apps/app/selfhost/Dockerfile -t habitat-app .
#
# The root tsconfig.json is deliberately not copied: it references every
# workspace package, and the build would need them all installed.

FROM node:26-slim AS build
WORKDIR /app
RUN npm install -g pnpm@11.5.1

# Manifests first so the install layer stays cached when sources change.
COPY --parents pnpm-lock.yaml pnpm-workspace.yaml package.json \
	typescript/apps/app/package.json \
	typescript/internal/package.json \
	typescript/api/package.json \
	typescript/habitat/package.json \
	typescript/jetstream/package.json ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
	pnpm install --frozen-lockfile --filter app...

COPY --parents tsconfig.options.json typescript/globals.d.ts \
	typescript/apps/app typescript/internal typescript/api typescript/habitat \
	typescript/jetstream ./

WORKDIR /app/typescript/apps/app
# Vite inlines these. VITE_HABITAT_DOMAIN is the pear the browser asks about
# people Bluesky's public API doesn't know; pear.habitat.network if unset.
ARG VITE_HABITAT_DOMAIN=
ENV VITE_HABITAT_DOMAIN=$VITE_HABITAT_DOMAIN VITE_APPS_ENABLED=true
ENV WRANGLER_SEND_METRICS=false CI=1
RUN pnpm exec vite build && node selfhost/build.mjs /selfhost

# Pinned: the services the app needs besides Durable Objects are experimental
# in self-hosted workerd and may change between releases. The e2e tests run on
# this image, so they check an upgrade.
FROM cloudflare/workerd:1.20261223.1
COPY --from=build /selfhost /app
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/workerd", "serve", "--experimental", "/app/config.capnp"]
# What the app may reach: "public" or "private" (see README.md).
CMD ["public"]
