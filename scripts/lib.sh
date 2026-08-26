#!/usr/bin/env bash
# Shared helpers for the verify-*.sh scripts. Sourced, never run directly.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HESTIA_BIN="${HESTIA_BIN:-$REPO_ROOT/build/hestia}"

# Every script gets its own scratch dir; nothing touches the developer's real
# ~/.hestia. This is what makes the whole suite safe to run at any time.
WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/hestia-verify.XXXXXX")"
HUB_DIR="$WORK_DIR/hub"
HUB_LOG="$WORK_DIR/hub.log"
HUB_PID=""

PASSED=0
FAILED=0

bold()  { printf '\033[1m%s\033[0m\n' "$*"; }
info()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
pass()  { PASSED=$((PASSED+1)); printf '  \033[1;32m✓\033[0m %s\n' "$*"; }
fail()  { FAILED=$((FAILED+1)); printf '  \033[1;31m✗\033[0m %s\n' "$*"; }
die()   { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

cleanup() {
  local code=$?
  if [[ -n "$HUB_PID" ]] && kill -0 "$HUB_PID" 2>/dev/null; then
    kill "$HUB_PID" 2>/dev/null || true
    wait "$HUB_PID" 2>/dev/null || true
  fi
  # Any daemons started with start_daemon.
  if [[ -n "${DAEMON_PIDS:-}" ]]; then
    for pid in $DAEMON_PIDS; do kill "$pid" 2>/dev/null || true; done
  fi
  if [[ "${KEEP_WORK_DIR:-0}" == "1" ]]; then
    echo "work dir kept: $WORK_DIR"
  else
    # A Go module cache can end up in here read-only; make it removable first.
    chmod -R u+w "$WORK_DIR" 2>/dev/null || true
    rm -rf "$WORK_DIR"
  fi
  exit $code
}
trap cleanup EXIT INT TERM

# build_binary compiles hestia once per run.
build_binary() {
  if [[ -x "$HESTIA_BIN" && "${SKIP_BUILD:-0}" == "1" ]]; then return; fi
  info "building hestia"
  mkdir -p "$(dirname "$HESTIA_BIN")"
  (cd "$REPO_ROOT" && go build -o "$HESTIA_BIN" ./cmd/hestia) || die "build failed"
}

# free_port finds an unused TCP port so parallel runs never collide.
free_port() {
  python3 - <<'PY'
import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()
PY
}

# start_hub launches a hub on a free port and exports HUB_PORT, HUB_URL, TOKEN.
start_hub() {
  HUB_PORT="$(free_port)"
  HUB_URL="http://127.0.0.1:$HUB_PORT"
  info "starting hub on $HUB_URL (data: $HUB_DIR)"
  HESTIA_HUB_DIR="$HUB_DIR" "$HESTIA_BIN" hub start --port "$HUB_PORT" --tunnel none >"$HUB_LOG" 2>&1 &
  HUB_PID=$!

  for _ in $(seq 1 100); do
    if curl -fsS "$HUB_URL/healthz" >/dev/null 2>&1; then break; fi
    kill -0 "$HUB_PID" 2>/dev/null || { cat "$HUB_LOG"; die "hub exited on startup"; }
    sleep 0.1
  done
  curl -fsS "$HUB_URL/healthz" >/dev/null 2>&1 || { cat "$HUB_LOG"; die "hub never became healthy"; }

  # The token is in the hub's own config file — more robust than scraping the
  # startup banner.
  TOKEN="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["auth_token"])' "$HUB_DIR/hub.json")"
  export HUB_PORT HUB_URL TOKEN
}

# api METHOD PATH [curl args...] — authenticated call against the hub.
api() {
  local method="$1" path="$2"; shift 2
  curl -fsS -X "$method" -H "Authorization: Bearer $TOKEN" "$HUB_URL/api/v1$path" "$@"
}

# api_status METHOD PATH [curl args...] — prints only the HTTP status code.
api_status() {
  local method="$1" path="$2"; shift 2
  curl -s -o /dev/null -w '%{http_code}' -X "$method" -H "Authorization: Bearer $TOKEN" "$HUB_URL/api/v1$path" "$@"
}

# member_home NAME — a private HESTIA_HOME, the standard way to simulate a
# teammate on this machine (DESIGN.md §13).
member_home() {
  local home="$WORK_DIR/home-$1"
  mkdir -p "$home"
  echo "$home"
}

# hestia_as HOME ARGS... — run the CLI as one member.
hestia_as() {
  local home="$1"; shift
  HESTIA_HOME="$home" "$HESTIA_BIN" "$@"
}

# start_daemon HOME ROLE SESSION — join in the background, wait until the hub
# reports the role online.
DAEMON_PIDS=""
start_daemon() {
  local home="$1" role="$2" session="$3"
  HESTIA_HOME="$home" "$HESTIA_BIN" join "$session" --role "$role" --no-bootstrap \
    >"$WORK_DIR/daemon-$role.log" 2>&1 &
  DAEMON_PIDS="$DAEMON_PIDS $!"

  for _ in $(seq 1 100); do
    if api GET "/sessions/$session" | grep -q "\"$role\""; then
      if api GET "/sessions/$session" | python3 -c "import json,sys;print('$role' in json.load(sys.stdin)['online'])" | grep -q True; then
        return 0
      fi
    fi
    sleep 0.1
  done
  cat "$WORK_DIR/daemon-$role.log"
  die "daemon for $role never came online"
}

# assert_eq ACTUAL EXPECTED MESSAGE
assert_eq() {
  if [[ "$1" == "$2" ]]; then pass "$3"; else fail "$3 (got '$1', want '$2')"; fi
}

# assert_contains HAYSTACK NEEDLE MESSAGE
assert_contains() {
  if [[ "$1" == *"$2"* ]]; then pass "$3"; else fail "$3 (looked for '$2' in: $(echo "$1" | head -c 300))"; fi
}

# assert_not_contains HAYSTACK NEEDLE MESSAGE
assert_not_contains() {
  if [[ "$1" != *"$2"* ]]; then pass "$3"; else fail "$3 (unexpectedly found '$2')"; fi
}

# wait_for SECONDS DESCRIPTION COMMAND... — poll until the command succeeds.
wait_for() {
  local limit="$1" what="$2"; shift 2
  local deadline=$(( $(date +%s) + limit ))
  while (( $(date +%s) < deadline )); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 0.2
  done
  fail "timed out after ${limit}s waiting for $what"
  return 1
}

# json FIELD_PATH — read a field from JSON on stdin, e.g. json "['id']".
json() { python3 -c "import json,sys;d=json.load(sys.stdin);print(eval('d'+sys.argv[1]))" "$1"; }

# count — length of a JSON array on stdin.
count() { python3 -c 'import json,sys;print(len(json.load(sys.stdin)))'; }

summary() {
  echo
  if (( FAILED == 0 )); then
    printf '\033[1;32m%s\033[0m\n' "PASS — $PASSED check(s)"
  else
    printf '\033[1;31m%s\033[0m\n' "FAIL — $FAILED of $((PASSED+FAILED)) check(s) failed"
    echo "hub log: $HUB_LOG"
    KEEP_WORK_DIR=1
    exit 1
  fi
}
