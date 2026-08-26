#!/usr/bin/env bash
# FIVE real Claude Code sessions: two working as backend, two as frontend, one
# as QA — plus a sixth in a SEPARATE hestia session to prove isolation.
#
# The thing being proved is not "messages arrive". It is that TWO independent
# Claude sessions, with completely separate context windows, add up to ONE
# coherent backend that a teammate can question — and gets back facts neither
# session knew on its own.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

MODEL="${HESTIA_TEST_MODEL:-sonnet}"

bold "MULTI — 2 backend + 2 frontend + 1 QA sessions, one team"
command -v claude >/dev/null 2>&1 || die "claude CLI not found"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"todo-app"}' | json "['id']")
OTHER=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"billing-service"}' | json "['id']")
info "team session $SESSION, plus an unrelated session $OTHER on the same hub"

# One member home + one daemon PER ROLE. Several Claude sessions share a role;
# the role has a single ember answering for it.
for role in backend frontend qa; do
  home="$WORK_DIR/home-$role"; mkdir -p "$home"
  HESTIA_HOME="$home" "$HESTIA_BIN" init \
    --hub-url "$HUB_URL/?token=$TOKEN" --role "$role" --name "$role-dev" --no-verify >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_mode claude >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_model "$MODEL" >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" join "$SESSION" --role "$role" --no-bootstrap \
    > "$WORK_DIR/daemon-$role.log" 2>&1 &
  DAEMON_PIDS="$DAEMON_PIDS $!"
done

role_online() {
  api GET "/sessions/$SESSION" \
    | python3 -c 'import json,sys;print("yes" if sys.argv[1] in json.load(sys.stdin)["online"] else "no")' "$1" \
    | grep -q yes
}
for role in backend frontend qa; do
  wait_for 30 "the $role ember" role_online "$role" || die "$role never connected"
done
info "three embers online, one per role"

# Each Claude session gets its own working directory, so its context window and
# its transcript are genuinely separate.
mcp_for() {
  local role="$1" tag="$2"
  mkdir -p "$WORK_DIR/proj-$tag"
  cat > "$WORK_DIR/mcp-$tag.json" <<EOF
{"mcpServers":{"hestia":{"command":"$HESTIA_BIN","args":["mcp"],"env":{"HESTIA_HOME":"$WORK_DIR/home-$role"}}}}
EOF
}
TOOLS="mcp__hestia__bind mcp__hestia__ask_team mcp__hestia__notify_team mcp__hestia__get_digest"
run_session() {
  local tag="$1" prompt="$2"
  ( cd "$WORK_DIR/proj-$tag" && printf '%s' "$prompt" | claude -p \
      --output-format json --mcp-config "$WORK_DIR/mcp-$tag.json" \
      --allowedTools $TOOLS --model "$MODEL" 2>/dev/null ) \
    | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("result") or "")
except Exception: print("")'
}


# session_for DIR HOME — the Claude Code session id that ran in DIR and is bound
# in HOME.
#
# It intersects two sources rather than trusting either alone: the transcripts
# Claude Code filed under the cwd-encoded project directory, and the ids present
# in bindings.json. Taking the newest transcript alone raced with Claude Code
# still writing, and matching bindings.json on project_dir alone fails because
# that records CLAUDE_PROJECT_DIR, which may backend an ancestor of the cwd.
session_for() {
  local dir="$1" home="$2"
  python3 - "$dir" "$home/bindings.json" <<'PY_EOF'
import glob, json, os, sys
dir_, bindings_path = os.path.realpath(sys.argv[1]), sys.argv[2]
enc = dir_.replace('/', '-').replace('.', '-').replace('_', '-')
transcripts = {
    os.path.basename(p)[:-len('.jsonl')]: p
    for p in glob.glob(os.path.join(os.path.expanduser('~'), '.claude', 'projects', enc, '*.jsonl'))
}
bound = set()
if os.path.exists(bindings_path):
    bound = set(json.load(open(bindings_path))['bindings'])
for sid, path in sorted(transcripts.items(), key=lambda kv: -os.path.getmtime(kv[1])):
    if sid in bound:
        print(sid + '|' + path)
        break
PY_EOF
}

# await_session DIR HOME — session_for, but waits for the transcript to appear.
#
# Claude Code flushes a session transcript shortly AFTER the process exits, so
# reading immediately after `wait` finds an empty project directory. Polling for
# it is the difference between this test measuring the sync path and silently
# skipping it.
await_session() {
  local dir="$1" home="$2" found=""
  for _ in $(seq 1 60); do
    found=$(session_for "$dir" "$home")
    [[ -n "$found" ]] && { echo "$found"; return 0; }
    sleep 1
  done
  return 1
}

sync_session() {
  local tag="$1" role="$2"
  # Separate lines on purpose: `local a=$1 b=$a` expands every argument
  # BEFORE assigning any of them, so $role would still be empty here.
  local home="$WORK_DIR/home-$role"
  local found cs tr
  found=$(await_session "$WORK_DIR/proj-$tag" "$home") || true
  [[ -z "$found" ]] && { echo "    ($tag: no bound transcript)"; return 0; }
  cs="${found%%|*}"; tr="${found##*|}"
  python3 -c 'import json,sys;print(json.dumps({"session_id":sys.argv[1],"transcript_path":sys.argv[2],"cwd":sys.argv[3],"hook_event_name":"Stop"}))' \
    "$cs" "$tr" "$WORK_DIR/proj-$tag" \
    | HESTIA_HOME="$home" "$HESTIA_BIN" sync-hook --force -v 2>&1 | head -1 | sed "s/^/    $tag: /"
  return 0
}

BRIEF="You are one of several developers building a TODO APP. You cannot see your
teammates' code. The hestia MCP tools are your only way to reach them: bind
(join first), ask_team, notify_team. Be concrete: real endpoints, real field names."

# ------------------------------------------------- two backends, one backend --
info "backend session A — owns the todo endpoints"
mcp_for backend be-a
OUT_A=$(run_session be-a "$BRIEF

You are a BACKEND developer. Call bind with session \"$SESSION\" and role \"backend\".
You own the TODO ENDPOINTS ONLY. Decide and call notify_team with: the exact routes
for listing, creating and updating a todo, and the exact Todo JSON shape including
the field name for completion. Do NOT invent auth or error handling — a different
backend developer owns those. Reply with what you published.")
echo "  backend-A: $(echo "$OUT_A" | tr '\n' ' ' | cut -c1-160)"

info "backend session B — owns auth and errors, and has never seen A's work"
mcp_for backend be-b
OUT_B=$(run_session be-b "$BRIEF

You are a BACKEND developer. Call bind with session \"$SESSION\" and role \"backend\".
You own AUTH AND ERROR HANDLING ONLY. Decide and call notify_team with: the exact
auth header clients must send, and the exact JSON error body plus status codes for
unauthorised and not-found. Do NOT invent the todo routes — a different backend
developer owns those. Reply with what you published.")
echo "  backend-B: $(echo "$OUT_B" | tr '\n' ' ' | cut -c1-160)"

info "both backend sessions file their work into ONE backend context"
sync_session be-a backend
sync_session be-b backend

BE_ENTRIES=$(api GET "/sessions/$SESSION/roles/backend/entries")
AUTHORS=$(echo "$BE_ENTRIES" | python3 -c '
import json,sys
print(len({e.get("author","") for e in json.load(sys.stdin)["entries"] if e.get("author")}))')
COUNT=$(echo "$BE_ENTRIES" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["entries"]))')
echo "  backend context: $COUNT fact(s) from $AUTHORS distinct session(s)"
echo "$BE_ENTRIES" | python3 -c '
import json,sys
for e in json.load(sys.stdin)["entries"]:
    print("    [%s] %s: %s" % (e["kind"], e["subject"], e["body"][:90]))'
if (( AUTHORS >= 2 )); then
  pass "two separate Claude sessions contributed to one role context"
else
  fail "the backend context has facts from only $AUTHORS session(s)"
fi

# ---------------------------------------- the payoff: one ember, merged view --
info "the payoff — frontend asks ONE question spanning BOTH backend sessions"
mcp_for frontend fe-a
OUT_FE_A=$(run_session fe-a "$BRIEF

You are a FRONTEND developer. Call bind with session \"$SESSION\" and role \"frontend\".
Use ask_team to ask 'backend' ONE question that needs both halves of their work:
what header must you send AND what exact route and body toggles a todo complete,
and what does the error body look like if the id does not exist.
Reply with the answer you received.")
echo "  frontend-A: $(echo "$OUT_FE_A" | tr '\n' ' ' | cut -c1-220)"

python3 - <<PY
import sys
ans = """$OUT_FE_A""".lower()
# A fact only backend-A knew, and a fact only backend-B knew, in ONE answer.
from_a = any(k in ans for k in ["/todos", "patch", "completed"])
from_b = any(k in ans for k in ["authorization", "bearer", "401", "404"])
print("  answer contains backend-A's endpoint facts:", from_a)
print("  answer contains backend-B's auth/error facts:", from_b)
sys.exit(0 if (from_a and from_b) else 1)
PY
if [[ $? -eq 0 ]]; then
  pass "ONE ember answered from BOTH sessions' knowledge — the merge works"
else
  fail "the answer did not combine what the two backend sessions knew separately"
fi

info "second frontend session, sharing the frontend role"
mcp_for frontend fe-b
OUT_FE_B=$(run_session fe-b "$BRIEF

You are a FRONTEND developer. Call bind with session \"$SESSION\" and role \"frontend\".
You own the EMPTY STATE and LOADING behaviour. Call notify_team describing what the
UI shows while todos load and when the list is empty. Reply with what you published.")
echo "  frontend-B: $(echo "$OUT_FE_B" | tr '\n' ' ' | cut -c1-160)"
sync_session fe-a frontend
sync_session fe-b frontend

info "QA questions both roles"
mcp_for qa qa-a
OUT_QA=$(run_session qa-a "$BRIEF

You are the QA engineer. Call bind with session \"$SESSION\" and role \"qa\".
Use ask_team to ask 'backend' what status code an unauthenticated request gets,
then ask 'frontend' what the UI shows when the todo list is empty.
Reply with a 2-bullet test plan citing both answers.")
echo "  QA: $(echo "$OUT_QA" | tr '\n' ' ' | cut -c1-220)"

CHAT=$(api GET "/sessions/$SESSION/chat")
assert_contains "$CHAT" '"from":"backend-ember"' "the backend ember answered"
assert_contains "$CHAT" '"from":"frontend-ember"' "the frontend ember answered"

info "five sessions, three roles — who is bound to what"
for role in backend frontend qa; do
  HESTIA_HOME="$WORK_DIR/home-$role" "$HESTIA_BIN" bindings | tail -n +2 | sed 's/^/    /'
done
TOTAL=$(for role in backend frontend qa; do
  python3 -c "
import json,os
p='$WORK_DIR/home-$role/bindings.json'
print(len(json.load(open(p))['bindings']) if os.path.exists(p) else 0)"
done | paste -sd+ - | bc)
assert_eq "$TOTAL" "5" "all five Claude sessions are bound"

# --------------------------------------------- multiple hestia sessions ------
info "a session bound to a DIFFERENT hestia session stays isolated"
mkdir -p "$WORK_DIR/proj-other"
cat > "$WORK_DIR/mcp-other.json" <<EOF
{"mcpServers":{"hestia":{"command":"$HESTIA_BIN","args":["mcp"],"env":{"HESTIA_HOME":"$WORK_DIR/home-backend"}}}}
EOF
OUT_OTHER=$( cd "$WORK_DIR/proj-other" && printf '%s' "Call bind with session \"$OTHER\" and role \"backend\", then call notify_team with the summary 'Billing service uses Stripe webhooks'. Reply DONE." \
  | claude -p --output-format json --mcp-config "$WORK_DIR/mcp-other.json" \
    --allowedTools $TOOLS --model "$MODEL" 2>/dev/null \
  | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("result") or "")
except Exception: print("")')
echo "  other-session: $(echo "$OUT_OTHER" | tr '\n' ' ' | cut -c1-120)"

assert_contains "$(api GET "/sessions/$OTHER/chat")" "Stripe" "its message went to the other hestia session"
assert_not_contains "$(api GET "/sessions/$SESSION/chat")" "Stripe" "and never leaked into the todo-app session"
assert_eq "$(api GET "/sessions/$OTHER/roles/backend/entries" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["entries"]))')" "0" "the other session's backend context is its own"

info "the conversation"
api GET "/sessions/$SESSION/chat" | python3 -c '
import json,sys
for m in json.load(sys.stdin):
    print("    %-16s -> %-9s %-21s %s" % (m["from"], m["to"], "["+m["type"]+"]", " ".join(m["body"].split())[:120]))'

summary
