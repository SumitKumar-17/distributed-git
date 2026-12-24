#!/usr/bin/env bash
# Halyard end to end demo, using plain git against the gateway:
#   1. start the stack  2. push commits  3. kill a node via the admin API
#   4. keep pushing     5. wipe and restart the node, show it rebuilt from object storage
#
# Usage: scripts/demo.sh [--keep]     (--keep leaves the stack running afterwards)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# The demo tokens are the public example values from docker-compose.yml.
# Override them (and the compose variables of the same names) for anything real.
READ_TOKEN=${HALYARD_READ_TOKEN:-demo-read-token-CHANGE-ME}
WRITE_TOKEN=${HALYARD_WRITE_TOKEN:-demo-write-token-CHANGE-ME}
ADMIN_TOKEN=${HALYARD_ADMIN_TOKEN:-demo-admin-token-CHANGE-ME}
export HALYARD_READ_TOKEN=$READ_TOKEN HALYARD_WRITE_TOKEN=$WRITE_TOKEN HALYARD_ADMIN_TOKEN=$ADMIN_TOKEN
GATEWAY=${GATEWAY:-http://localhost:8000}
COORD=${COORD:-http://localhost:7000}
REPO=${REPO:-demo/hello}
VICTIM=${VICTIM:-n1}
KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1

say() { printf '\n== %s\n' "$*"; }
need() { command -v "$1" >/dev/null || { echo "missing dependency: $1" >&2; exit 1; }; }
need docker; need git; need curl

WORK="$(mktemp -d)"
cleanup() {
  [ "$KEEP" = 1 ] || (cd "$ROOT" && docker compose down -v >/dev/null 2>&1) || true
  rm -r "$WORK"
}
trap cleanup EXIT

# Node host ports (see docker-compose.yml).
node_port() { case "$1" in n1) echo 18081 ;; n2) echo 18082 ;; n3) echo 18083 ;; esac; }

# Admin calls carry the admin token; git calls put a token in the URL.
admin() { curl -sf -H "Authorization: Bearer $ADMIN_TOKEN" "$@"; }
with_token() { # url token -> url with credentials (user name is ignored)
  printf '%s' "$1" | sed "s#^http://#http://demo:$2@#"
}
export GIT_TERMINAL_PROMPT=0

wait_for() { # url, tries
  for _ in $(seq "${2:-60}"); do curl -sf "$1" >/dev/null 2>&1 && return 0; sleep 1; done
  echo "timeout waiting for $1" >&2; return 1
}

repo_status() { # node -> applied_seq for $REPO, or "absent"
  admin "http://localhost:$(node_port "$1")/admin/status" |
    python3 -c 'import json,sys
repo=sys.argv[1]
d=json.load(sys.stdin)
r=[x for x in (d.get("repos") or []) if x["repo"]==repo or x["repo"]==repo+".git"]
print("applied_seq=%s" % r[0]["applied_seq"] if r else "absent")' "$REPO"
}

push_commits() { # label, count
  for i in $(seq "$2"); do
    echo "$1 $i" >>"$WORK/work/log.txt"
    git -C "$WORK/work" add log.txt
    git -C "$WORK/work" commit -q -m "$1 commit $i"
    git -C "$WORK/work" push -q origin main
  done
  echo "pushed $2 commits ($1), head=$(git -C "$WORK/work" rev-parse --short HEAD)"
}

say "1. Starting the stack (minio, coordinator, n1 n2 n3, gateway)"
(cd "$ROOT" && docker compose up -d --build)
wait_for "$GATEWAY/healthz" 120
wait_for "$COORD/api/nodes" 30
for _ in $(seq 30); do
  healthy=$(curl -sf "$COORD/api/nodes" | grep -o '"healthy":true' | wc -l)
  [ "$healthy" -ge 3 ] && break
  sleep 1
done
echo "healthy nodes: $healthy"

say "2. Create repo $REPO and push commits through the gateway with plain git"
export GIT_AUTHOR_NAME=demo GIT_AUTHOR_EMAIL=demo@example.com
export GIT_COMMITTER_NAME=demo GIT_COMMITTER_EMAIL=demo@example.com
git init -q -b main "$WORK/work"
git -C "$WORK/work" remote add origin "$(with_token "$GATEWAY" "$WRITE_TOKEN")/$REPO.git"
push_commits before-failure 5
sleep 2
curl -sf "$COORD/api/placement?repo=$REPO&n=3"; echo

say "2b. Authentication: anonymous access and a read-only token are refused"
if git ls-remote "$GATEWAY/$REPO.git" >/dev/null 2>&1; then echo "FAIL: anonymous ls-remote worked" >&2; exit 1; fi
echo "anonymous ls-remote: refused"
git ls-remote "$(with_token "$GATEWAY" "$READ_TOKEN")/$REPO.git" >/dev/null
echo "read token ls-remote: ok"
if git -C "$WORK/work" push -q "$(with_token "$GATEWAY" "$READ_TOKEN")/$REPO.git" main 2>/dev/null; then echo "FAIL: read token pushed" >&2; exit 1; fi
echo "read token push: refused"
if curl -sf -X POST "$COORD/api/fault/$VICTIM/kill" >/dev/null; then echo "FAIL: anonymous fault call worked" >&2; exit 1; fi
echo "anonymous admin call: refused"

say "3. Kill $VICTIM through the admin API"
admin -X POST "$COORD/api/fault/$VICTIM/kill"; echo
sleep 4 # let the coordinator TTL (3s) mark it unhealthy
curl -sf "$COORD/api/nodes"; echo

say "4. Keep pushing while $VICTIM is down"
push_commits during-failure 5

say "5. Wipe $VICTIM's disk and restart it"
admin -X POST "$COORD/api/fault/$VICTIM/wipe"; echo
echo "$VICTIM repo state after wipe: $(repo_status "$VICTIM")"
admin -X POST "$COORD/api/fault/$VICTIM/restart"; echo

say "6. Show $VICTIM rebuilt from object storage"
want=$(git -C "$WORK/work" rev-parse HEAD)
for _ in $(seq 30); do
  s=$(repo_status "$VICTIM")
  [ "$s" != absent ] && break
  # Reading the repo from the node itself triggers materialization if gossip has not yet.
  git ls-remote "$(with_token "http://localhost:$(node_port "$VICTIM")" "$READ_TOKEN")/$REPO.git" >/dev/null 2>&1 || true
  sleep 1
done
echo "$VICTIM repo state: $(repo_status "$VICTIM")"
got=$(git ls-remote "$(with_token "http://localhost:$(node_port "$VICTIM")" "$READ_TOKEN")/$REPO.git" refs/heads/main | cut -f1)
echo "pushed head:     $want"
echo "$VICTIM serves head: $got"
[ "$want" = "$got" ] || { echo "FAIL: $VICTIM does not serve the latest head" >&2; exit 1; }
git clone -q "$(with_token "http://localhost:$(node_port "$VICTIM")" "$READ_TOKEN")/$REPO.git" "$WORK/from-$VICTIM"
echo "clone from $VICTIM has $(git -C "$WORK/from-$VICTIM" rev-list --count HEAD) commits (expected 10)"
echo
echo "OK: $VICTIM was killed, wiped, restarted and rebuilt from object storage with no lost pushes."
