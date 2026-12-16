#!/bin/bash
# Starts the Docker daemon in Claude Code cloud sessions. The environment cache
# keeps pulled images but not running processes, so dockerd must be started
# each session. Does nothing on local machines.
[ "$CLAUDE_CODE_REMOTE" = "true" ] || exit 0
command -v dockerd >/dev/null || exit 0
docker info >/dev/null 2>&1 && exit 0

nohup dockerd >/var/log/dockerd.log 2>&1 </dev/null &
for _ in $(seq 1 30); do
  docker info >/dev/null 2>&1 && exit 0
  sleep 1
done
echo "dockerd did not become ready; see /var/log/dockerd.log" >&2
exit 0
