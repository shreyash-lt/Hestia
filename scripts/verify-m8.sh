#!/usr/bin/env bash
# reset — the two wipe modes, and the guarantee that neither one goes anywhere
# near your Claude Code setup (DESIGN.md §14: settings.json is setup.sh's alone,
# and runtime code must never touch it).
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "reset — hub wipe and session wipe"
build_binary

HOME_DIR=$(member_home operator)
HUB_DIR_A="$WORK_DIR/hub-a"

# A stand-in Claude Code setup that must survive both resets untouched.
mkdir -p "$HOME_DIR/.claude"
cat > "$HOME_DIR/.claude/settings.json" <<'JSON'
{ "model": "opus",
  "hooks": {
    "Stop": [ { "hooks": [ { "type": "command", "command": "/opt/other/tool --stop" } ] },
              { "hooks": [ { "type": "command", "command": "HESTIABIN sync-hook", "async": true } ] } ],
    "SessionStart": [ { "hooks": [ { "type": "command", "command": "HESTIABIN digest --if-active" } ] } ] } }
JSON
sed -i '' "s|HESTIABIN|$HESTIA_BIN|g" "$HOME_DIR/.claude/settings.json" 2>/dev/null \
  || sed -i "s|HESTIABIN|$HESTIA_BIN|g" "$HOME_DIR/.claude/settings.json"
SETTINGS_BEFORE=$(cat "$HOME_DIR/.claude/settings.json")

hh() { HESTIA_HOME="$HOME_DIR/.hestia" HOME="$HOME_DIR" "$HESTIA_BIN" "$@"; }

info "seed: a hub with sessions, and a member joined to one"
HESTIA_HUB_DIR="$HUB_DIR_A" "$HESTIA_BIN" hub start --port "$(free_port)" --tunnel none >"$WORK_DIR/hub-a.log" 2>&1 &
HUB_PID=$!
sleep 1
HUB_URL="http://127.0.0.1:$(grep -oE '127\.0\.0\.1:[0-9]+' "$WORK_DIR/hub-a.log" | head -1 | cut -d: -f2 | sed 's/^/127.0.0.1:/' | cut -d: -f2)"
HUB_URL="http://$(grep -oE '127\.0\.0\.1:[0-9]+' "$WORK_DIR/hub-a.log" | head -1)"
TOKEN="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["auth_token"])' "$HUB_DIR_A/hub.json")"
for _ in $(seq 1 50); do curl -fsS "$HUB_URL/healthz" >/dev/null 2>&1 && break; sleep 0.1; done

hh config set hub_url "$HUB_URL" >/dev/null
hh config set auth_token "$TOKEN" >/dev/null
hh config set default_role backend >/dev/null
S1=$(hh session new --name one 2>/dev/null | head -1)
S2=$(hh session new --name two 2>/dev/null | head -1)
hh config set active_session "$S1" >/dev/null
mkdir -p "$HOME_DIR/.hestia/state"; echo "msg-000005" > "$HOME_DIR/.hestia/state/cursor-$S1-be"
assert_eq "$(hh hub sessions --data-dir "$HUB_DIR_A" 2>/dev/null | wc -l | tr -d ' ')" "2" "the hub has two sessions"

info "reset --sessions: sessions go, hub and token stay"
hh reset --sessions --data-dir "$HUB_DIR_A" --yes > "$WORK_DIR/reset-sessions.log" 2>&1 || die "reset --sessions failed"
assert_eq "$(ls -1 "$HUB_DIR_A/sessions" 2>/dev/null | wc -l | tr -d ' ')" "0" "every session was removed from the hub"
assert_eq "$([[ -f "$HUB_DIR_A/hub.json" ]] && echo yes || echo no)" "yes" "hub.json survived"
assert_eq "$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["auth_token"])' "$HUB_DIR_A/hub.json")" "$TOKEN" "the auth token is unchanged, so teammates keep working"
assert_eq "$(hh config get active_session)" "" "the member is no longer joined to a session"
assert_eq "$(hh config get hub_url)" "$HUB_URL" "hub_url was kept so you can rejoin"
assert_eq "$(hh config get auth_token)" "$TOKEN" "auth_token was kept"
assert_eq "$(ls -1 "$HOME_DIR/.hestia/state" 2>/dev/null | wc -l | tr -d ' ')" "0" "local cursors were cleared"
assert_contains "$(cat "$WORK_DIR/reset-sessions.log")" "NOT touched" "it states that the Claude Code setup is untouched"

info "reset --hub: the whole hub goes"
hh reset --hub --data-dir "$HUB_DIR_A" --yes > "$WORK_DIR/reset-hub.log" 2>&1 || die "reset --hub failed"
assert_eq "$([[ -d "$HUB_DIR_A" ]] && echo yes || echo no)" "no" "the hub data dir is gone entirely"

info "neither reset touched the Claude Code setup"
assert_eq "$(cat "$HOME_DIR/.claude/settings.json")" "$SETTINGS_BEFORE" "settings.json is byte-for-byte identical"
assert_contains "$(cat "$HOME_DIR/.claude/settings.json")" "/opt/other/tool --stop" "another tool's hook survived"
assert_contains "$(cat "$HOME_DIR/.claude/settings.json")" "hestia sync-hook" "hestia's own hooks survived — reset is not uninstall"

info "safety rails"
OUT=$(hh reset 2>&1 || true)
assert_contains "$OUT" "choose what to reset" "with no flag it refuses and explains"
HUB_DIR_B="$WORK_DIR/hub-b"
HESTIA_HUB_DIR="$HUB_DIR_B" "$HESTIA_BIN" hub sessions >/dev/null 2>&1 || true
mkdir -p "$HUB_DIR_B/sessions/keep-me"
echo '{}' > "$HUB_DIR_B/hub.json"
hh reset --hub --data-dir "$HUB_DIR_B" < /dev/null > "$WORK_DIR/reset-noconfirm.log" 2>&1 || true
assert_eq "$([[ -d "$HUB_DIR_B" ]] && echo yes || echo no)" "yes" "without --yes and without a terminal it does NOT delete"
assert_contains "$(cat "$WORK_DIR/reset-noconfirm.log")" "pass --yes to confirm" "it says how to confirm"
OUT_NO=$(hh reset --hub --data-dir "$HUB_DIR_B" <<< "no" 2>&1 || true)
assert_eq "$([[ -d "$HUB_DIR_B" ]] && echo yes || echo no)" "yes" "answering anything but yes cancels"

summary
