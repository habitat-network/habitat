# syntax=docker/dockerfile:1

#### UI BUILD STAGE
#### Builds the pear-pages Inertia client (browser sign-in pages) and its Vite
#### manifest. The output lands in /app/public/ui, which the runtime image
#### carries so pear (--ui_public_dir, default /app/public) serves it from disk
#### under /ui/ and reads /app/public/ui/.vite/manifest.json. It is not embedded.

FROM node:26-slim AS ui
WORKDIR /app

# pnpm is the workspace package manager (see root package.json packageManager).
# Install it directly rather than via corepack, which is no longer bundled with
# recent Node releases.
RUN npm install -g pnpm@11.5.1

# Copy the lockfile and manifests before any source so the install layer stays
# cached when unrelated files change. --frozen-lockfile only validates the
# projects the filter selects, so this needs the workspace root plus pear-pages
# and its workspace deps (internal -> api, habitat), not all 12 members.
COPY --parents pnpm-lock.yaml pnpm-workspace.yaml package.json \
	typescript/apps/pear-pages/package.json \
	typescript/internal/package.json \
	typescript/api/package.json \
	typescript/habitat/package.json ./

# The cache mount keeps pnpm's content-addressable store across builds, so a
# lockfile change re-links packages instead of re-downloading them.
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
	pnpm install --frozen-lockfile --filter pear-pages...

# Only the sources the build actually reads, so Go-only changes leave this whole
# stage cached. Copying the full context here would also re-expand the workspace
# back to 12 projects, and pnpm would silently redo the install unfiltered
# before running vite (it verifies node_modules against the workspace first).
COPY --parents tsconfig.options.json typescript/globals.d.ts \
	typescript/apps/pear-pages typescript/internal typescript/api \
	typescript/habitat ./

# pear-pages consumes `internal` (and transitively `api` and `habitat`) from source, so those
# do not need to be pre-built.
RUN pnpm --filter pear-pages exec vite build --outDir /app/public/ui

#### BUILD STAGE
#### Builds the Go binary.

FROM golang:1.27-alpine AS build
WORKDIR /app

# Copy go module files first for better layer caching
COPY --parents go.work go.work.sum \
		 go.mod go.sum \
		 */go.mod */go.sum integration/*/go.mod integration/*/go.sum \
		 cmd/*/go.mod cmd/*/go.sum ./


# Download dependencies
WORKDIR /app/cmd/pear
RUN go mod download

COPY . /app/

# Build the binary
RUN go build -o /app/bin/pear .

FROM alpine:latest

WORKDIR /app

# Copy the binary from build stage
COPY --from=build /app/bin/pear /app/pear

# The pear-pages build, read from disk at startup (Vite manifest included).
COPY --from=ui /app/public/ui /app/public/ui

# Run the binary
CMD ["/app/pear", "serve"]
