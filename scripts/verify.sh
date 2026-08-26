#!/usr/bin/env bash
# The one command that tells you whether hestia works.
#
#   ./scripts/verify.sh                # everything that is free and offline
#   ./scripts/verify.sh --with-claude  # also run the real-delegate tests (M5),
#                                      # which make a handful of `claude -p` calls
#
# Nothing here touches your real ~/.hestia or ~/.claude/settings.json.
set -uo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

WITH_CLAUDE=0
for arg in "$@"; do
  case "$arg" in
    --with-claude) WITH_CLAUDE=1 ;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown flag: $arg" >&2; exit 2 ;;
  esac
done

bold() { printf '\n\033[1m%s\033[0m\n' "$*"; }
ok()   { printf '\033[1;32m  ✓ %s\033[0m\n' "$*"; }
bad()  { printf '\033[1;31m  ✗ %s\033[0m\n' "$*"; }

FAILURES=()
step() {
  local name="$1"; shift
  bold "$name"
  if "$@"; then ok "$name"; else bad "$name"; FAILURES+=("$name"); fi
}

step "build"        go build ./...
step "vet"          go vet ./...
step "gofmt"        bash -c '[[ -z "$(gofmt -l ./cmd ./internal ./web ./prompts)" ]] || { gofmt -l ./cmd ./internal ./web ./prompts; false; }'
step "unit + e2e tests (race detector on)" go test ./... -count=1 -race
step "M1 hub + REST"    bash scripts/verify-m1.sh
step "M2 daemon + WS"   bash scripts/verify-m2.sh
step "M3 MCP server"    bash scripts/verify-m3.sh
step "M4 web UI"        bash scripts/verify-m4.sh
step "M6 hooks"         bash scripts/verify-m6.sh
step "M7 setup + packaging" bash scripts/verify-m7.sh
step "reset command"    bash scripts/verify-m8.sh
step "init command"     bash scripts/verify-m9.sh

if [[ "$WITH_CLAUDE" == "1" ]]; then
  step "M5 real delegates (uses claude)" bash scripts/verify-m5.sh
else
  bold "M5 real delegates"
  printf '  skipped — run with --with-claude to exercise real delegate turns\n'
fi

bold "summary"
if (( ${#FAILURES[@]} == 0 )); then
  printf '\033[1;32mhestia is working.\033[0m\n'
  exit 0
fi
printf '\033[1;31mfailed: %s\033[0m\n' "${FAILURES[*]}"
exit 1
