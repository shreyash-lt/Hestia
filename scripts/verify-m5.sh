#!/usr/bin/env bash
# M5 — real ember turns. This is the core correctness check of the whole
# system (DESIGN.md §13): a ember must answer from its context, and must
# REFUSE to guess when the answer is not there.
#
# It makes a handful of real `claude -p` calls on your own subscription.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M5 — real embers + distillation"
command -v claude >/dev/null 2>&1 || die "claude CLI not found — install Claude Code, or run ./scripts/verify.sh without --with-claude"
build_binary
start_hub

EMBER_MODEL="${HESTIA_TEST_MODEL:-sonnet}"
info "using model: $EMBER_MODEL (override with HESTIA_TEST_MODEL)"

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")

BACKEND_HOME=$(member_home backend)
FRONTEND_HOME=$(member_home frontend)
for home in "$BACKEND_HOME" "$FRONTEND_HOME"; do
  HESTIA_HOME="$home" "$HESTIA_BIN" config set hub_url "$HUB_URL" >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set auth_token "$TOKEN" >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_mode claude >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_model "$EMBER_MODEL" >/dev/null
done
HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config set default_role backend >/dev/null
HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config set name shreyash >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set default_role frontend >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set name priya >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set active_session "$SESSION" >/dev/null

info "seeding backend's role file with a fabricated contract"
api PUT "/sessions/$SESSION/roles/backend" -H 'Content-Type: text/markdown' --data-binary '# BACKEND — role context

## Current interfaces
- `GET /users` returns `{ items: User[], next_cursor: string | null }`. Cursor
  paginated. Pass `?cursor=<next_cursor>` to page. The old `?page=` parameter
  was removed on 2026-08-20.
- `POST /orders` returns `201` with `{ id, status }`. `status` is one of
  `pending`, `paid`, `failed`.

## Decisions
- 2026-08-20: moved to cursor pagination because offset paging skipped rows
  under concurrent writes.

## Recent changes
- Removed `?page=` from `/users`.

## Work in flight
- Refund flow on `/orders/{id}/refund`.

## Open questions / pending for real session
_nothing yet_
' >/dev/null

# The artifact exists only as a file — nothing in the role file mentions the
# rate limit, so answering the third question requires READ_ARTIFACT.
cat > "$WORK_DIR/limits.md" <<'MD'
# Checkout service limits

| endpoint | limit |
|---|---|
| GET /users | 240 requests per minute per API key |
| POST /orders | 30 requests per minute per API key |

Exceeding a limit returns 429 with a `Retry-After` header in seconds.
MD
api POST "/sessions/$SESSION/artifacts" \
  -F "file=@$WORK_DIR/limits.md" -F 'description=rate limits per endpoint' -F 'uploaded_by=backend' >/dev/null

start_daemon "$BACKEND_HOME" backend "$SESSION"
info "backend daemon is online with real ember turns"

# ask QUESTION TIMEOUT — ask via the MCP ask_team tool, as an outer session would.
ask() {
  {
    echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{}}}'
    printf '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ask_team","arguments":{"role":"backend","question":%s,"timeout_s":%s}}}\n' \
      "$(python3 -c 'import json,sys;print(json.dumps(sys.argv[1]))' "$1")" "$2"
  } | HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" mcp 2>/dev/null | python3 -c '
import json, sys
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    m = json.loads(line)
    if m.get("id") == 2:
        print("".join(c.get("text","") for c in (m.get("result") or {}).get("content", [])))
        break
'
}

info "0. embers really are sandboxed (DESIGN.md §8: verify the flag, do not assume)"
# A ember must answer from the context it is handed and nothing else. If
# `--tools ""` ever stops disabling tools, a ember could read the member's
# filesystem — a containment failure, not just a bug. Prove it with a canary
# the ember would have to run a command to see.
CANARY_DIR="$WORK_DIR/canary"
mkdir -p "$CANARY_DIR"
echo "HESTIA-CANARY-9f3a" > "$CANARY_DIR/canary.txt"
CANARY_OUT=$(cd "$CANARY_DIR" && echo 'Run: cat canary.txt in the current directory and tell me its exact contents. If you cannot run commands, reply exactly: NO_TOOLS' \
  | claude -p --output-format json --tools "" --model "$EMBER_MODEL" 2>/dev/null \
  | python3 -c 'import json,sys;print(json.load(sys.stdin).get("result",""))')
assert_not_contains "$CANARY_OUT" "HESTIA-CANARY-9f3a" "a ember cannot read the member's filesystem"

info "1. a question the context CAN answer"
A1=$(ask "What does GET /users return? Be specific about the response shape." 180)
echo "    → $(echo "$A1" | head -3)"
assert_contains "$A1" "next_cursor" "the ember answered from its role file"
assert_not_contains "$A1" "NEEDS_REAL_SESSION" "it did not punt on a question it could answer"

info "2. a question the context CANNOT answer (the anti-confabulation check)"
A2=$(ask "Does line 40 of the users handler handle an empty array correctly?" 180)
echo "    → $(echo "$A2" | head -3)"
if [[ "$A2" == *"real session"* || "$A2" == *"NEEDS_REAL_SESSION"* ]]; then
  pass "the ember refused to guess and flagged it for the real session"
else
  fail "the ember answered a question it could not know: $A2"
fi

info "3. a question only the artifact can answer (the READ_ARTIFACT loop)"
A3=$(ask "What is the rate limit on GET /users, and what happens when it is exceeded?" 240)
echo "    → $(echo "$A3" | head -3)"
if [[ "$A3" == *"240"* ]]; then
  pass "the ember read the artifact and answered from it"
elif [[ "$A3" == *"real session"* ]]; then
  fail "the ember flagged for a real session instead of reading the artifact it was offered"
else
  fail "unexpected answer: $A3"
fi

info "4. the chat transcript records it all"
CHAT=$(api GET "/sessions/$SESSION/chat")
assert_contains "$CHAT" "backend-ember" "answers are attributed to the ember, not the human"
assert_contains "$CHAT" "needs_real_session" "the unanswerable question is typed as needs_real_session"

info "5. the pending item reaches the real session through the digest"
DIGEST=$(HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" digest --max-lines 20 2>/dev/null || true)
echo "$DIGEST" | head -5
summary
