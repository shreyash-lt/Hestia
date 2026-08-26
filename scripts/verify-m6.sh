#!/usr/bin/env bash
# M6 — Claude Code hooks: the Stop-hook sync and the SessionStart digest.
#
# Feeds a captured hook JSON plus a synthetic transcript into the real binary
# and checks the observable results on the hub. No AI calls: the sync is driven
# in echo mode, and the AI-dependent half is covered by internal/hooks tests.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M6 — hooks"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")
BE_HOME=$(member_home be)
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set hub_url "$HUB_URL" >/dev/null
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set auth_token "$TOKEN" >/dev/null
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set default_role be >/dev/null
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set active_session "$SESSION" >/dev/null

# A synthetic Claude Code transcript, in the real JSONL shape.
TRANSCRIPT="$WORK_DIR/transcript.jsonl"
python3 - "$TRANSCRIPT" <<'PY'
import json, sys
with open(sys.argv[1], "w") as f:
    for i in range(14):
        if i % 2:
            rec = {"type": "assistant", "uuid": "uuid-%03d" % i, "message": {"role": "assistant", "content": [
                {"type": "text", "text": "done — /users now returns {items, next_cursor}"},
                {"type": "tool_use", "name": "Edit"}]}}
        else:
            rec = {"type": "user", "uuid": "uuid-%03d" % i, "message": {"role": "user",
                "content": "switch /users to cursor pagination"}}
        f.write(json.dumps(rec) + "\n")
PY
HOOK_JSON=$(python3 -c 'import json,sys;print(json.dumps({"session_id":"claude-abc","transcript_path":sys.argv[1],"cwd":"/tmp/project","hook_event_name":"Stop"}))' "$TRANSCRIPT")

info "the Stop hook exits fast when hestia is not in use"
EMPTY_HOME=$(member_home nobody)
START=$(python3 -c 'import time;print(time.time())')
echo "$HOOK_JSON" | HESTIA_HOME="$EMPTY_HOME" "$HESTIA_BIN" sync-hook
ELAPSED_MS=$(python3 -c 'import sys,time;print(int((time.time()-float(sys.argv[1]))*1000))' "$START")
if (( ELAPSED_MS < 300 )); then
  pass "no active session: exited in ${ELAPSED_MS}ms"
else
  fail "no active session: took ${ELAPSED_MS}ms — the hook must not slow the outer session"
fi

info "the Stop hook never fails the outer session"
echo 'not json at all' | HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" sync-hook
assert_eq "$?" "0" "garbage on stdin still exits 0"
echo "$HOOK_JSON" | HESTIA_HOME="$BE_HOME" HESTIA_INTERNAL=1 "$HESTIA_BIN" sync-hook -v 2>"$WORK_DIR/guard.log"
assert_contains "$(cat "$WORK_DIR/guard.log")" "invoked by hestia itself" "the recursion guard stops a delegate turn from triggering a sync"

info "echo mode does no AI work"
OUT=$(echo "$HOOK_JSON" | HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" sync-hook -v 2>&1)
assert_contains "$OUT" "delegate_mode is echo" "with delegate_mode=echo the sync is skipped rather than faked"

info "a session in ANOTHER project never pollutes your role file"
# The Stop hook fires for every Claude Code session on the machine. Work on an
# unrelated repo must not be distilled into this member's context.
PROJECT_DIR="$WORK_DIR/checkout-service"; mkdir -p "$PROJECT_DIR"
OTHER_DIR="$WORK_DIR/some-other-repo";    mkdir -p "$OTHER_DIR"
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set project_dir "$PROJECT_DIR" >/dev/null
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set delegate_mode claude >/dev/null

OTHER_HOOK=$(python3 -c 'import json,sys;print(json.dumps({"session_id":"other-repo","transcript_path":sys.argv[1],"cwd":sys.argv[2],"hook_event_name":"Stop"}))' "$TRANSCRIPT" "$OTHER_DIR")
OUT=$(echo "$OTHER_HOOK" | HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" sync-hook -v 2>&1)
assert_contains "$OUT" "outside the joined project" "a session from another repo is skipped"
assert_eq "$(api GET "/sessions/$SESSION/chat" | count)" "0" "nothing was posted to the team about unrelated work"
assert_eq "$(api GET "/sessions/$SESSION/roles/be" | wc -c | tr -d ' ')" "0" "the role file is still empty"

# A subdirectory of the joined project is still in scope.
SUB="$PROJECT_DIR/internal/handlers"; mkdir -p "$SUB"
SUB_HOOK=$(python3 -c 'import json,sys;print(json.dumps({"session_id":"sub","transcript_path":sys.argv[1],"cwd":sys.argv[2],"hook_event_name":"Stop"}))' "$TRANSCRIPT" "$SUB")
OUT=$(echo "$SUB_HOOK" | HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" sync-hook -v 2>&1)
assert_not_contains "$OUT" "outside the joined project" "a subdirectory of the project is in scope"

HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set delegate_mode echo >/dev/null
HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" config set project_dir "" >/dev/null

info "the SessionStart digest"
api POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' \
  -d '{"from":"fe","to":"be","type":"needs_real_session","body":"only the real BE session can confirm the retry count"}' >/dev/null
DIGEST=$(HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" digest --if-active --max-lines 15)
assert_contains "$DIGEST" "retry count" "the digest surfaces the item waiting for the real session"
assert_contains "$DIGEST" "need YOUR session" "the digest says plainly that a human must act"

SECOND=$(HESTIA_HOME="$BE_HOME" "$HESTIA_BIN" digest --if-active --max-lines 15)
assert_eq "${SECOND:-<empty>}" "<empty>" "a second digest prints nothing (the cursor advanced)"

info "the digest is silent when hestia is not in use"
QUIET=$(HESTIA_HOME="$EMPTY_HOME" "$HESTIA_BIN" digest --if-active --max-lines 15)
assert_eq "${QUIET:-<empty>}" "<empty>" "no active session: SessionStart output is empty"

info "hestia never opens ~/.claude/settings.json at runtime"
# What matters is file ACCESS, not the string: `hestia reset` legitimately
# prints "settings.json is not touched" to reassure the user. So look for the
# path, and for any filesystem call anywhere near the name.
HITS=$(grep -rnE '\.claude/settings|(os\.(Open|Create|OpenFile|ReadFile|WriteFile|Remove|RemoveAll|Rename)|filepath\.Join)[^)]*settings' \
  "$REPO_ROOT/internal" "$REPO_ROOT/cmd" --include='*.go' \
  | grep -v '_test.go' \
  | grep -vE ':[0-9]+:[[:space:]]*(//|\*)' || true)
if [[ -z "$HITS" ]]; then
  pass "no runtime code path opens settings.json"
else
  fail "runtime code touches settings.json (only setup.sh may): $HITS"
fi
# And the one place that IS allowed to must still be doing it.
assert_contains "$(cat "$REPO_ROOT/setup.sh")" 'SETTINGS="$HOME/.claude/settings.json"' "setup.sh remains the only writer"

summary
