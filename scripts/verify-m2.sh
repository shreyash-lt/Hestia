#!/usr/bin/env bash
# M2 — WebSocket fan-out + the member daemon in echo mode.
#
# Simulates a three-person team on this one machine by giving each member its
# own HESTIA_HOME, exactly as DESIGN.md §13 prescribes. No AI calls.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M2 — WebSocket + daemon (echo mode)"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")
info "session $SESSION"

BACKEND_HOME=$(member_home backend)
FRONTEND_HOME=$(member_home frontend)
for home in "$BACKEND_HOME" "$FRONTEND_HOME"; do
  HESTIA_HOME="$home" "$HESTIA_BIN" config set hub_url "$HUB_URL" >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set auth_token "$TOKEN" >/dev/null
done
HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config set name shreyash >/dev/null
HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config set default_role backend >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set name priya >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config set default_role frontend >/dev/null

info "config is per-member"
assert_eq "$(HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" config get name)" "shreyash" "backend home has its own name"
assert_eq "$(HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" config get name)" "priya" "frontend home has its own name"

info "backend joins"
start_daemon "$BACKEND_HOME" backend "$SESSION"
pass "the hub reports backend online"
assert_contains "$(HESTIA_HOME="$BACKEND_HOME" "$HESTIA_BIN" status)" "$SESSION" "hestia status shows the active session"

info "frontend asks backend a question"
# frontend has not joined yet, so it names the session explicitly — the exact
# three-terminal flow from DESIGN.md §13.
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" post "what is the /users contract?" --to backend --session "$SESSION" >/dev/null

answered() { api GET "/sessions/$SESSION/chat" | grep -q 'backend-ember'; }
wait_for 10 "the backend ember to answer" answered && pass "the backend ember answered within 10s"

ANSWER=$(api GET "/sessions/$SESSION/chat" | python3 -c '
import json,sys
for m in json.load(sys.stdin):
    if m["from"] == "backend-ember":
        print(json.dumps(m)); break
')
assert_contains "$ANSWER" '"type": "answer"' "the reply is typed as an answer"
assert_contains "$ANSWER" '"to": "frontend"' "the reply is addressed back to the asker"
assert_contains "$ANSWER" '[echo from backend]' "echo mode produced a canned answer (no AI call)"
assert_contains "$ANSWER" '/users contract' "the answer quotes the question"
assert_contains "$ANSWER" '"re": "msg-000001"' "the reply references the question id"

info "no echo loop: a live frontend daemon must not answer backend's answer"
start_daemon "$FRONTEND_HOME" frontend "$SESSION"
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" post "how is everyone doing?" --to all >/dev/null
sleep 2
COUNTS=$(api GET "/sessions/$SESSION/chat" | python3 -c '
import json, sys, collections
c = collections.Counter(m["from"] for m in json.load(sys.stdin))
print("backend-ember=%d frontend-ember=%d" % (c["backend-ember"], c["frontend-ember"]))
')
assert_eq "$COUNTS" "backend-ember=1 frontend-ember=0" "each ember spoke exactly once; nothing ping-ponged"

info "a broadcast does not wake every ember"
BEFORE=$(api GET "/sessions/$SESSION/chat" | count)
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" post "team, standup in 5" --to all >/dev/null
sleep 2
AFTER=$(api GET "/sessions/$SESSION/chat" | count)
assert_eq "$((AFTER - BEFORE))" "1" "the broadcast added exactly one message and no ember replies"

info "a question asked while a member is away is picked up when they join"
QA_HOME=$(member_home qa)
HESTIA_HOME="$QA_HOME" "$HESTIA_BIN" config set hub_url "$HUB_URL" >/dev/null
HESTIA_HOME="$QA_HOME" "$HESTIA_BIN" config set auth_token "$TOKEN" >/dev/null
HESTIA_HOME="$QA_HOME" "$HESTIA_BIN" config set default_role qa >/dev/null
HESTIA_HOME="$FRONTEND_HOME" "$HESTIA_BIN" post "did the regression suite pass?" --to qa >/dev/null
start_daemon "$QA_HOME" qa "$SESSION"
qa_answered() { api GET "/sessions/$SESSION/chat" | grep -q 'qa-ember'; }
wait_for 10 "the qa ember to catch up" qa_answered && pass "a question waiting offline is answered on join"

info "the transcript on disk stays readable"
assert_contains "$(cat "$HUB_DIR/sessions/$SESSION/chat.jsonl")" '"from":"backend-ember"' "the transcript is greppable with cat"

summary
