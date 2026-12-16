#!/bin/sh
# Pear-only test bed for connector e2e (findings 10): pear on SQLite with its
# .test passthrough login, behind a TLS front for habitat-e2e.dev that uses
# e2e/certs. No Docker. Needs root for port 443 and /etc/hosts.
#
#   PEAR_BINARY=/path/to/pear DIR=/tmp/tb typescript/connectors/e2e/testbed.sh
#   . "$DIR/env.sh" && node typescript/connectors/e2e/run.mjs
#
# Build the binary first:
#   (cd typescript/apps/pear-pages && pnpm exec vite build --outDir ../../../internal/webui/dist)
#   (cd cmd/pear && go build -o /path/to/pear .)
set -eu
: "${PEAR_BINARY:?set PEAR_BINARY to a built pear}"
DIR=${DIR:-$(mktemp -d)}
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
mkdir -p "$DIR"

grep -q " habitat-e2e.dev" /etc/hosts || echo "127.0.0.1 habitat-e2e.dev" >> /etc/hosts
# Trust the test certificate alongside whatever this machine already trusts.
cat "${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}" "$REPO/e2e/certs/cert.pem" > "$DIR/ca.pem"

cat > "$DIR/env.sh" <<EOF
export HABITAT_DOMAIN=habitat-e2e.dev HABITAT_PORT=8000
export HABITAT_SPACE_SIGNING_KEY=z42txZeYVsanuqfQUQ4eDQEaKC2X21LjDgVc3MPk9k32BVzd
export HABITAT_PDS_CRED_ENCRYPT_KEY=WRlpsucNQl8AVO1qNN+T+hzbVtYjdoF21QfF+0uDJSM=
export HABITAT_OAUTH_SERVER_SECRET=KFLA79A/GPPsxz+y5kk7dLX2Nxxe7RM9Ik96rD2tO4c=
export HABITAT_OAUTH_CLIENT_SECRET=RL4fcDJiumyAEMJ5US0WWu/QKDallQAZ/2GJHz99d4Y=
export HABITAT_ALLOW_PRIVATE_NETWORKS=true HABITAT_DEBUG=true
export SSL_CERT_FILE=$DIR/ca.pem NODE_EXTRA_CA_CERTS=$DIR/ca.pem
export NO_PROXY="\${NO_PROXY:-},habitat-e2e.dev,.habitat-e2e.dev"
export no_proxy="\${no_proxy:-},habitat-e2e.dev,.habitat-e2e.dev"
EOF
. "$DIR/env.sh"

cd "$DIR"
"$PEAR_BINARY" migrate > migrate.log 2>&1
"$PEAR_BINARY" serve > pear.log 2>&1 &
echo $! > pear.pid
PEAR_PORT=8000 TLS_PORT=443 node "$HERE/tls-front.mjs" > tls.log 2>&1 &
echo $! > tls.pid

i=0
until curl -sf --cacert "$DIR/ca.pem" https://habitat-e2e.dev/health > /dev/null; do
  i=$((i + 1)); [ $i -gt 60 ] && { echo "pear did not come up; see $DIR/pear.log"; exit 1; }
  sleep 0.5
done
echo "test bed up in $DIR (stop: kill \$(cat $DIR/pear.pid $DIR/tls.pid))"
# FOREGROUND=1 keeps the script running with pear and the front until killed.
[ "${FOREGROUND:-}" = 1 ] && wait
