#!/usr/bin/env bash
# M7 — packaging and setup.sh, run against a completely fresh HOME.
#
# The important part is DESIGN.md §14.2: setup.sh is the only thing that may
# touch ~/.claude/settings.json, and it must preserve every hook belonging to
# anything else, byte-for-byte, however many times it is run. This script
# proves that against a settings file full of other tools' hooks.
#
# Nothing here touches your real HOME: setup.sh runs with HOME pointed at a
# temp dir, and MCP registration is skipped so your Claude Code config is
# untouched.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M7 — packaging + setup.sh"
command -v jq >/dev/null 2>&1 || die "jq is required for the hook-merge checks"

FAKE_HOME="$WORK_DIR/home"
mkdir -p "$FAKE_HOME/.claude"

# A settings.json that already belongs to somebody else's tooling: two Stop
# hooks, a SessionStart hook, an unrelated event, and non-hook settings.
cat > "$FAKE_HOME/.claude/settings.json" <<'JSON'
{
  "model": "opus",
  "env": { "SOME_TOOL_DEBUG": "1" },
  "hooks": {
    "Stop": [
      { "hooks": [ { "type": "command", "command": "/opt/other-tool/capture --stop" } ] },
      { "matcher": "*", "hooks": [ { "type": "command", "command": "notify-send done" } ] }
    ],
    "SessionStart": [
      { "hooks": [ { "type": "command", "command": "/opt/other-tool/greet" } ] }
    ],
    "PreToolUse": [
      { "matcher": "Bash", "hooks": [ { "type": "command", "command": "/opt/other-tool/guard" } ] }
    ]
  }
}
JSON
ORIGINAL=$(cat "$FAKE_HOME/.claude/settings.json")

# The fake HOME must not drag the Go module cache along with it: point Go at
# the real one so setup.sh builds from cache instead of re-downloading.
export GOPATH="$(go env GOPATH)" GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)"

info "running setup.sh against a fresh HOME"
( cd "$REPO_ROOT" && HOME="$FAKE_HOME" ./setup.sh \
    --hub-url "http://127.0.0.1:9999" --token "test-token" --role backend --name tester \
    --no-mcp --yes ) > "$WORK_DIR/setup.log" 2>&1 \
  || { cat "$WORK_DIR/setup.log"; die "setup.sh failed"; }

info "it installs and configures"
assert_eq "$([[ -x "$FAKE_HOME/.local/bin/hestia" ]] && echo yes || echo no)" "yes" "the binary is installed to ~/.local/bin"
CONFIG="$FAKE_HOME/.hestia/config.json"
assert_eq "$([[ -f "$CONFIG" ]] && echo yes || echo no)" "yes" "config.json was created"
assert_eq "$(jq -r '.hub_url' "$CONFIG")" "http://127.0.0.1:9999" "hub_url is set"
assert_eq "$(jq -r '.auth_token' "$CONFIG")" "test-token" "auth_token is set"
assert_eq "$(jq -r '.default_role' "$CONFIG")" "backend" "default_role is set"
assert_eq "$(jq -r '.name' "$CONFIG")" "tester" "name is set"
assert_contains "$(cat "$WORK_DIR/setup.log")" "hestia" "setup reports status at the end"

info "embers stay free until you opt in"
DM=$(jq -r '.ember_mode // "echo"' "$CONFIG")
assert_eq "$DM" "echo" "ember_mode is still echo after a fresh install"

SETTINGS="$FAKE_HOME/.claude/settings.json"

info "hestia's own hooks are installed"
assert_eq "$(jq '[.hooks.Stop[].hooks[] | select(.command | test("hestia sync-hook"))] | length' "$SETTINGS")" "1" "one Stop hook for sync-hook"
assert_eq "$(jq -r '[.hooks.Stop[].hooks[] | select(.command | test("hestia sync-hook"))][0].command' "$SETTINGS" | grep -c "$FAKE_HOME/.local/bin/hestia")" "1" "it points at the installed binary by absolute path"
assert_eq "$(jq '[.hooks.Stop[] | select(.hooks[]?.command | test("hestia sync-hook"))][0].hooks[0].async' "$SETTINGS")" "true" "the Stop hook is async, so it never delays a session"
assert_eq "$(jq '[.hooks.SessionStart[].hooks[] | select(.command | test("hestia digest"))] | length' "$SETTINGS")" "1" "one SessionStart hook for the digest"

info "everyone else's hooks survive untouched"
assert_eq "$(jq '[.hooks.Stop[].hooks[] | select(.command == "/opt/other-tool/capture --stop")] | length' "$SETTINGS")" "1" "the other tool's Stop hook is still there"
assert_eq "$(jq '[.hooks.Stop[].hooks[] | select(.command == "notify-send done")] | length' "$SETTINGS")" "1" "the second Stop hook is still there"
assert_eq "$(jq -r '[.hooks.Stop[] | select(.matcher == "*")][0].matcher' "$SETTINGS")" "*" "its matcher was preserved"
assert_eq "$(jq '[.hooks.SessionStart[].hooks[] | select(.command == "/opt/other-tool/greet")] | length' "$SETTINGS")" "1" "the other tool's SessionStart hook is still there"
assert_eq "$(jq -c '.hooks.PreToolUse' "$SETTINGS")" "$(printf '%s' "$ORIGINAL" | jq -c '.hooks.PreToolUse')" "an event hestia does not use is byte-identical"
assert_eq "$(jq -r '.model' "$SETTINGS")" "opus" "unrelated settings are untouched"
assert_eq "$(jq -r '.env.SOME_TOOL_DEBUG' "$SETTINGS")" "1" "unrelated env settings are untouched"

info "a backup was written before touching anything"
BACKUPS=$(find "$FAKE_HOME/.claude" -name 'settings.json.bak.*' | wc -l | tr -d ' ')
if (( BACKUPS >= 1 )); then pass "settings.json was backed up"; else fail "no backup was written"; fi
assert_eq "$(find "$FAKE_HOME/.claude" -name 'settings.json.bak.*' -exec jq -c '.hooks.Stop' {} \; | head -1)" \
          "$(printf '%s' "$ORIGINAL" | jq -c '.hooks.Stop')" "the backup holds the original hooks"

info "re-running setup.sh is idempotent"
( cd "$REPO_ROOT" && HOME="$FAKE_HOME" ./setup.sh \
    --hub-url "http://127.0.0.1:9999" --token "test-token" --role backend --name tester \
    --no-mcp --yes ) > "$WORK_DIR/setup2.log" 2>&1 || die "second setup.sh run failed"

assert_eq "$(jq '[.hooks.Stop[].hooks[] | select(.command | test("hestia sync-hook"))] | length' "$SETTINGS")" "1" "hestia's Stop hook was not duplicated"
assert_eq "$(jq '[.hooks.SessionStart[].hooks[] | select(.command | test("hestia digest"))] | length' "$SETTINGS")" "1" "hestia's SessionStart hook was not duplicated"
assert_eq "$(jq '[.hooks.Stop[].hooks[] | select(.command == "/opt/other-tool/capture --stop")] | length' "$SETTINGS")" "1" "the other tool's hook still appears exactly once"
assert_eq "$(jq '.hooks.Stop | length' "$SETTINGS")" "3" "Stop has exactly three entries: two theirs, one ours"

info "status works on the fresh install"
STATUS=$(HOME="$FAKE_HOME" HESTIA_HOME="$FAKE_HOME/.hestia" "$FAKE_HOME/.local/bin/hestia" status 2>&1 || true)
assert_contains "$STATUS" "http://127.0.0.1:9999" "status reports the configured hub"
assert_contains "$STATUS" "backend" "status reports the role"

info "the shareable zip builds"
bash "$REPO_ROOT/scripts/package.sh" "$WORK_DIR/dist" > "$WORK_DIR/package.log" 2>&1 || { cat "$WORK_DIR/package.log"; die "package.sh failed"; }
ZIP=$(find "$WORK_DIR/dist" -name '*.zip' | head -1)
assert_eq "$([[ -f "$ZIP" ]] && echo yes || echo no)" "yes" "a zip was produced"
CONTENTS=$(unzip -Z1 "$ZIP")
for needed in setup.sh README.md go.mod cmd/hestia/main.go prompts/ember.md web/app.js scripts/verify.sh; do
  assert_contains "$CONTENTS" "$needed" "the zip contains $needed"
done
assert_not_contains "$CONTENTS" "/build/" "the zip has no build output in it"

summary
