#!/bin/bash
# Starts the Docker daemon in Claude Code cloud sessions. The environment cache
# keeps pulled images but not running processes, so dockerd must be started
# each session. Does nothing on local machines.
[ "$CLAUDE_CODE_REMOTE" = "true" ] || exit 0
command -v dockerd >/dev/null || exit 0

if ! docker info >/dev/null 2>&1; then
  nohup dockerd >/var/log/dockerd.log 2>&1 </dev/null &
  for _ in $(seq 1 30); do
    docker info >/dev/null 2>&1 && break
    sleep 1
  done
fi
if ! docker info >/dev/null 2>&1; then
  echo "dockerd did not become ready; see /var/log/dockerd.log" >&2
  exit 0
fi

# Let containers and docker builds trust the session proxy's CA.
"$(dirname "$0")"/docker-trust-proxy-ca.sh
exit 0
