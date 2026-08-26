#!/usr/bin/env bash
# M3 — the stdio MCP server, exercised the way Claude Code drives it: raw
# JSON-RPC on stdin, responses on stdout. No Claude Code needed.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M3 — MCP server (echo mode)"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")

# The MCP server acts for the FRONTEND member; a BACKEND daemon answers its questions.
FRONTEND_HOME=$(member_home frontend)
BACKEND_HOME=$(member_home backend)
for home in "$FRONTEND_HOME" "$BACKEND_HOME"; do
  HESTIA_HOME="$home" "$HESTIA_BIN" config set hub_url "$HUB_URL" >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set auth_token "$TOKEN" >/dev/null
done
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set default_role frontend >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set name priya >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set active_session "$SESSION" >/dev/null

# The MCP server acts for whichever Claude Code session launched it, and only
# if that session was bound. Give this run a stable pretend session id.
export CLAUDE_CODE_SESSION_ID="verify-m3-claude-session"
HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config set default_role backend >/dev/null

start_daemon "$BACKEND_HOME" backend "$SESSION"
info "backend daemon is online to answer"

# mcp_call NAME ARGS_JSON — one JSON-RPC conversation against `hestia mcp`.
# Each call is its own process, exactly as a stdio MCP client would run it.
mcp_call() {
  local name="$1" args="$2"
  {
    echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"verify","version":"1"}}}'
    echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'
    printf '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"%s","arguments":%s}}\n' "$name" "$args"
  } | HESTIA_HOME="$FRONTEND_HOME" CLAUDE_CODE_SESSION_ID="$CLAUDE_CODE_SESSION_ID" "$HESTIA_BIN" mcp 2>"$WORK_DIR/mcp-stderr.log"
}

# mcp_text — pull the text of the tools/call result (id 2) out of the stream.
mcp_text() {
  python3 -c '
import json, sys
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    try:
        m = json.loads(line)
    except json.JSONDecodeError:
        print("NON-JSON ON STDOUT: " + line[:200]); sys.exit(0)
    if m.get("id") == 2:
        r = m.get("result") or {}
        if "error" in m:
            print("RPC-ERROR: " + json.dumps(m["error"])); sys.exit(0)
        print("".join(c.get("text", "") for c in r.get("content", [])))
        sys.exit(0)
print("NO RESULT")
'
}

info "handshake and tool discovery"
HANDSHAKE=$({
  echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"verify","version":"1"}}}'
  echo '{"jsonrpc":"2.0","method":"notifications/initialized"}'
  echo '{"jsonrpc":"2.0","id":3,"method":"tools/list"}'
} | HESTIA_HOME="$FRONTEND_HOME" CLAUDE_CODE_SESSION_ID="$CLAUDE_CODE_SESSION_ID" "$HESTIA_BIN" mcp 2>/dev/null)

assert_contains "$HANDSHAKE" '"serverInfo"' "initialize returns serverInfo"
assert_contains "$HANDSHAKE" '"hestia"' "the server identifies itself as hestia"
for tool in ask_team notify_team get_digest share_artifact read_artifact bind; do
  assert_contains "$HANDSHAKE" "\"$tool\"" "tools/list advertises $tool"
done
RESPONSES=$(echo "$HANDSHAKE" | grep -c '"id"' || true)
assert_eq "$RESPONSES" "2" "the notification got no response (2 responses for 3 messages)"

info "every line on stdout is valid JSON-RPC"
BAD=$(echo "$HANDSHAKE" | python3 -c '
import json, sys
bad = [l for l in sys.stdin if l.strip() and not l.strip().startswith("{")]
print(len(bad))
')
assert_eq "$BAD" "0" "no stray output corrupts the protocol stream"

info "an unbound session is refused, and can bind itself"
UNBOUND=$(mcp_call get_digest '{}' | mcp_text)
assert_contains "$UNBOUND" "not part of a hestia team" "tools refuse until the session is bound"
assert_not_contains "$UNBOUND" "panic" "refusing is graceful"

BOUND=$(mcp_call bind "{\"session\":\"$SESSION\",\"role\":\"frontend\"}" | mcp_text)
assert_contains "$BOUND" "Bound this session" "the bind tool binds the calling session"
assert_contains "$(HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" bindings)" "$CLAUDE_CODE_SESSION_ID" "the binding was recorded"
BADBIND=$(mcp_call bind '{"session":"no-such-session","role":"frontend"}' | mcp_text)
assert_contains "$BADBIND" "no session" "binding to a missing session is refused with the real options"

info "ask_team reaches the backend ember and returns just the answer"
ANSWER=$(mcp_call ask_team '{"role":"backend","question":"what is the /users contract?","timeout_s":20}' | mcp_text)
assert_contains "$ANSWER" "[echo from backend]" "ask_team returned the ember's answer"
assert_contains "$ANSWER" "/users contract" "the answer is about the question asked"
assert_not_contains "$ANSWER" "msg-000001] [from" "the raw transcript was NOT dumped into the tool result"
LINES=$(printf '%s' "$ANSWER" | wc -l | tr -d ' ')
if (( LINES < 12 )); then pass "the result is compact ($LINES lines) — the contamination firewall holds"; else fail "ask_team returned $LINES lines"; fi

info "ask_team when nobody is home returns immediately"
START=$(python3 -c 'import time;print(time.time())')
OFFLINE=$(mcp_call ask_team '{"role":"qa","question":"anyone there?","timeout_s":60}' | mcp_text)
ELAPSED=$(python3 -c 'import sys,time;print(int(time.time()-float(sys.argv[1])))' "$START")
assert_contains "$OFFLINE" "offline" "it says the qa ember is offline"
if (( ELAPSED < 15 )); then pass "it returned in ${ELAPSED}s instead of waiting out the timeout"; else fail "it took ${ELAPSED}s"; fi

info "notify_team"
ACK=$(mcp_call notify_team '{"summary":"FRONTEND switched to the new pagination shape"}' | mcp_text)
assert_contains "$ACK" "msg-" "notify_team acknowledges with a message id"
assert_contains "$(api GET "/sessions/$SESSION/chat")" "new pagination shape" "the notice reached the hub"

info "share_artifact and read_artifact"
printf 'openapi: 3.1.0\npaths:\n  /users:\n    get: {}\n' > "$WORK_DIR/openapi.yaml"
SHARED=$(mcp_call share_artifact "{\"path\":\"$WORK_DIR/openapi.yaml\",\"description\":\"the API contract\"}" | mcp_text)
assert_contains "$SHARED" "openapi.yaml" "share_artifact uploaded the file"
assert_contains "$(api GET "/sessions/$SESSION/artifacts")" "the API contract" "the artifact index has it"
READ=$(mcp_call read_artifact '{"name":"openapi.yaml","full":true}' | mcp_text)
assert_contains "$READ" "openapi: 3.1.0" "read_artifact returns the content"
MISSING=$(mcp_call read_artifact '{"name":"nope.yaml"}' | mcp_text)
assert_contains "$MISSING" "nope.yaml" "a missing artifact gives a clear message, not a crash"

info "get_digest"
DIGEST=$(mcp_call get_digest '{"max_lines":10}' | mcp_text)
assert_contains "$DIGEST" "echo from backend" "get_digest reports what the team said"

info "an unconfigured member gets guidance, not a crash"
BLANK_HOME=$(member_home blank)
BLANK=$({
  echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}'
  echo '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_digest","arguments":{}}}'
} | HESTIA_HOME="$BLANK_HOME" CLAUDE_CODE_SESSION_ID="blank-session" "$HESTIA_BIN" mcp 2>/dev/null | mcp_text)
assert_contains "$BLANK" "hestia" "it explains how to get set up"
assert_not_contains "$BLANK" "panic" "it did not panic"

summary
