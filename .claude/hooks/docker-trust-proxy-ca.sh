#!/bin/bash
# Claude Code cloud sessions reach the internet through a TLS-intercepting
# proxy. Containers, docker build steps included, get there too, but they
# fail TLS because they don't trust the proxy's CA. This rebuilds each base
# image the repo's Dockerfiles use under its own tag with the CA baked in,
# so any Dockerfile (upstream ones too) builds and runs unchanged. Builds use
# the local image, so this holds until the tag is pulled again.
#
# Usage: docker-trust-proxy-ca.sh [repo-dir]. Needs a running dockerd.
set -u
CA=/root/.ccr/ca-bundle.crt
[ -f "$CA" ] || exit 0
REPO=${1:-${CLAUDE_PROJECT_DIR:-$(cd "$(dirname "$0")/../.." && pwd)}}
cd "$REPO" || exit 0

# Base images built from outside this repo (e2e/compose.yaml builds the PLC
# directory from the upstream repository).
EXTRA_IMAGES="node:24.22-alpine3.23"

images=$( { git ls-files | grep -iE 'Dockerfile' | xargs -r grep -hiE '^FROM ' \
  | awk '{print $2}' | grep ':' | grep -v '\$'; tr ' ' '\n' <<<"$EXTRA_IMAGES"; } | sort -u)

ca_hash=$(sha256sum "$CA" | cut -c1-16)
ctx=$(mktemp -d)
trap 'rm -rf "$ctx"' EXIT
cp "$CA" "$ctx/ca-bundle.crt"
cat >"$ctx/Dockerfile" <<'DOCKERFILE'
ARG BASE
FROM ${BASE}
ARG CA_HASH
COPY ca-bundle.crt /etc/ssl/certs/ca-certificates.crt
ENV NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt \
    SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
LABEL dev.claude.proxy-ca=${CA_HASH}
DOCKERFILE

patch() {
  local img=$1
  if [ "$(docker image inspect -f '{{ index .Config.Labels "dev.claude.proxy-ca" }}' "$img" 2>/dev/null)" = "$ca_hash" ]; then
    return 0
  fi
  docker image inspect "$img" >/dev/null 2>&1 || docker pull -q "$img" >/dev/null || return 1
  docker build -q --build-arg BASE="$img" --build-arg CA_HASH="$ca_hash" -t "$img" "$ctx" >/dev/null \
    || { echo "could not add the proxy CA to $img" >&2; return 1; }
}

pids=()
for img in $images; do patch "$img" & pids+=($!); done
for p in "${pids[@]}"; do wait "$p"; done
exit 0
