#!/usr/bin/env bash
# TEN real Claude Code sessions across TWO hestia sessions on ONE hub.
#
#   todo-app : 2 backend + 2 frontend + 1 QA
#   billing  : 2 backend + 2 frontend + 1 QA
#
# All ten share three member homes — so one bindings.json, one config, two
# teams. What is being proved:
#
#   1. Ten sessions bind CONCURRENTLY without losing an entry (real processes,
#      real file lock).
#   2. Two sessions working as one role merge into a single context that a
#      teammate can question, and the answer contains facts NEITHER session
#      knew alone. The backends are forbidden from posting to chat, so the only
#      path for their knowledge is the merged role context.
#   3. The two features never bleed into each other.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

MODEL="${HESTIA_TEST_MODEL:-sonnet}"
bold "DEVIOUS — 10 Claude sessions, 2 hestia sessions, 2 features, 1 hub"
command -v claude >/dev/null 2>&1 || die "claude CLI not found"
build_binary
start_hub

TODO=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"todo-app"}' | json "['id']")
BILL=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"billing"}' | json "['id']")
info "hestia sessions: todo-app=$TODO  billing=$BILL"

# One home per ROLE, shared by both features — the devious part. Routing must
# come from the binding, not from filesystem separation.
for role in backend frontend qa; do
  home="$WORK_DIR/home-$role"; mkdir -p "$home"
  HESTIA_HOME="$home" "$HESTIA_BIN" init \
    --hub-url "$HUB_URL/?token=$TOKEN" --role "$role" --name "$role-dev" --no-verify >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_mode claude >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_model "$MODEL" >/dev/null
  cat > "$WORK_DIR/mcp-$role.json" <<EOF
{"mcpServers":{"hestia":{"command":"$HESTIA_BIN","args":["mcp"],"env":{"HESTIA_HOME":"$home"}}}}
EOF
  # One ember per (hestia session, role): six daemons in total.
  for sess in "$TODO" "$BILL"; do
    HESTIA_HOME="$home" "$HESTIA_BIN" join "$sess" --role "$role" --no-bootstrap \
      > "$WORK_DIR/daemon-$role-$sess.log" 2>&1 &
    DAEMON_PIDS="$DAEMON_PIDS $!"
  done
done
online() {
  api GET "/sessions/$1" \
    | python3 -c 'import json,sys;print("yes" if sys.argv[1] in json.load(sys.stdin)["online"] else "no")' "$2" | grep -q yes
}
for sess in "$TODO" "$BILL"; do
  for role in backend frontend qa; do
    wait_for 40 "the $role ember in $sess" online "$sess" "$role" || die "$role/$sess never connected"
  done
done
info "six embers online — one per role per feature"

TOOLS="mcp__hestia__bind mcp__hestia__ask_team mcp__hestia__notify_team mcp__hestia__get_digest"
# run_bg TAG ROLE PROMPT — one Claude session, in its own directory, in the
# background. Output and the binding it creates are captured for later.
run_bg() {
  local tag="$1" role="$2" prompt="$3"
  mkdir -p "$WORK_DIR/proj-$tag"
  (
    cd "$WORK_DIR/proj-$tag" && printf '%s' "$prompt" | claude -p \
      --output-format json --mcp-config "$WORK_DIR/mcp-$role.json" \
      --allowedTools $TOOLS --model "$MODEL" 2>/dev/null \
    | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("result") or "")
except Exception: print("")' > "$WORK_DIR/out-$tag.txt"
  ) &
  SESSION_PIDS="$SESSION_PIDS $!"
}

BRIEF="You are one of several developers on a feature. You CANNOT see your teammates'
code. The hestia MCP tools are your only channel. Call bind FIRST. Be concrete:
real routes, real field names."

# --------------------------------------------------- round 1, all in parallel --
# Ten sessions binding at once: ten separate processes writing one bindings.json.
info "round 1 — all 10 sessions start at once (concurrent binding)"
SESSION_PIDS=""

run_bg todo-be1 backend "$BRIEF
Call bind with session \"$TODO\" and role \"backend\". Feature: a TODO APP.
You own ONLY the todo ROUTES. Decide the exact routes to list, create and toggle a
todo, and the exact Todo JSON shape including the completion field name.
IMPORTANT: do NOT call notify_team. Just reply with your decisions in detail."

run_bg todo-be2 backend "$BRIEF
Call bind with session \"$TODO\" and role \"backend\". Feature: a TODO APP.
You own ONLY auth and errors. Decide the exact auth header and the exact JSON error
body plus status codes for unauthorised and not-found.
IMPORTANT: do NOT call notify_team. Just reply with your decisions in detail."

run_bg todo-fe1 frontend "$BRIEF
Call bind with session \"$TODO\" and role \"frontend\". Feature: a TODO APP.
You own the list view. Reply describing how you will render the list. Do not call notify_team."

run_bg todo-fe2 frontend "$BRIEF
Call bind with session \"$TODO\" and role \"frontend\". Feature: a TODO APP.
You own empty and loading states. Reply describing them. Do not call notify_team."

run_bg todo-qa1 qa "$BRIEF
Call bind with session \"$TODO\" and role \"qa\". Feature: a TODO APP.
Reply with what you will need to know to test it. Do not call notify_team."

run_bg bill-be1 backend "$BRIEF
Call bind with session \"$BILL\" and role \"backend\". Feature: a BILLING SERVICE.
You own ONLY the subscription routes. Decide the exact routes to create and cancel a
subscription and the exact Subscription JSON shape.
IMPORTANT: do NOT call notify_team. Just reply with your decisions in detail."

run_bg bill-be2 backend "$BRIEF
Call bind with session \"$BILL\" and role \"backend\". Feature: a BILLING SERVICE.
You own ONLY webhooks. Decide the exact webhook endpoint, the signature header used
to verify it, and which event names you handle.
IMPORTANT: do NOT call notify_team. Just reply with your decisions in detail."

run_bg bill-fe1 frontend "$BRIEF
Call bind with session \"$BILL\" and role \"frontend\". Feature: a BILLING SERVICE.
You own the pricing page. Reply describing it. Do not call notify_team."

run_bg bill-fe2 frontend "$BRIEF
Call bind with session \"$BILL\" and role \"frontend\". Feature: a BILLING SERVICE.
You own the payment form. Reply describing it. Do not call notify_team."

run_bg bill-qa1 qa "$BRIEF
Call bind with session \"$BILL\" and role \"qa\". Feature: a BILLING SERVICE.
Reply with what you will need to test it. Do not call notify_team."

for pid in $SESSION_PIDS; do wait "$pid" 2>/dev/null; done
info "all 10 sessions finished"

# ------------------------------------------------------- concurrent binding --
info "did ten concurrent binders lose anything?"
BOUND=0
for role in backend frontend qa; do
  n=$(python3 -c "
import json,os
p='$WORK_DIR/home-$role/bindings.json'
print(len(json.load(open(p))['bindings']) if os.path.exists(p) else 0)")
  echo "    $role home: $n binding(s)"
  BOUND=$((BOUND + n))
done
assert_eq "$BOUND" "10" "all ten concurrent bindings survived the file lock"

SPLIT=$(python3 -c "
import json, collections
c = collections.Counter()
for role in ['backend','frontend','qa']:
    b = json.load(open('$WORK_DIR/home-%s/bindings.json' % role))['bindings']
    for v in b.values(): c[v['session']] += 1
print('%d/%d' % (c['$TODO'], c['$BILL']))")
assert_eq "$SPLIT" "5/5" "bindings split evenly across the two hestia sessions"

# ------------------------------------------------------------------ syncing --
# Each session's real transcript, through the real hook, into its role context.

# sync_tag TAG ROLE — file one session's work into its role context, using the
# binding that session created and a transcript carrying its real reply.
sync_tag() {
  local tag="$1" role="$2"
  # Separate lines on purpose: `local a=$1 b=$a` expands every argument
  # BEFORE assigning any of them, so $role would still be empty here.
  local home="$WORK_DIR/home-$role"
  local helper="$REPO_ROOT/scripts/lib-session.py"
  local cs tr
  cs=$(python3 "$helper" binding "$home/bindings.json" "$WORK_DIR/proj-$tag")
  [[ -z "$cs" ]] && { echo "    $tag: no binding"; return 0; }
  tr="$WORK_DIR/transcript-$tag.jsonl"
  python3 "$helper" transcript "$WORK_DIR/out-$tag.txt" "$tr"
  python3 "$helper" hook "$cs" "$tr" "$WORK_DIR/proj-$tag" \
    | HESTIA_HOME="$home" "$HESTIA_BIN" sync-hook --force -v 2>&1 | head -1 | sed "s/^/    $tag: /"
  return 0
}

info "each session files its work into its own team's context"
for spec in "todo-be1 backend $TODO" "todo-be2 backend $TODO" \
            "bill-be1 backend $BILL" "bill-be2 backend $BILL" \
            "todo-fe1 frontend $TODO" "bill-fe1 frontend $BILL"; do
  sync_tag $spec
done

# ------------------------------------------------- 2 sessions -> 1 context ---
info "two backend sessions, one backend context, per feature"
show_ctx() {
  api GET "/sessions/$1/roles/backend/entries" | python3 -c '
import json,sys
d=json.load(sys.stdin)["entries"]
print("      %d fact(s) from %d session(s)" % (len(d), len({e.get("author","") for e in d if e.get("author")})))
for e in d: print("      - [%s] %s: %s" % (e["kind"], e["subject"], e["body"][:80]))'
}
echo "    todo-app backend context:";  show_ctx "$TODO"
echo "    billing backend context:";   show_ctx "$BILL"

# Count distinct contributing sessions across BOTH contexts: a backend fact may
# land in the shared memory (a contract every role needs) or in the role's own
# context (internal detail). Either way it came from one of the two sessions.
authors_for() {
  python3 "$REPO_ROOT/scripts/lib-session.py" contributors "$HUB_URL" "$TOKEN" "$1"
}

if (( $(authors_for "$TODO") >= 2 )); then
  pass "todo-app's backend context merges BOTH of its sessions"
else
  fail "todo-app's backend context has facts from fewer than 2 sessions"
fi
if (( $(authors_for "$BILL") >= 2 )); then
  pass "billing's backend context merges BOTH of its sessions"
else
  fail "billing's backend context has facts from fewer than 2 sessions"
fi

# ------------------------------------------------------ no cross-bleeding ---
info "the two features never bleed into each other"
# Checks the SHARED memory and every role context, not just backend's: a
# cross-cutting fact normally lands in the shared one, so a single-file check
# can pass while the bleeding it looks for sits one file over.
BLEED="python3 $REPO_ROOT/scripts/lib-session.py bleed $HUB_URL $TOKEN"
if $BLEED "$TODO" "subscription,webhook,invoice,pricing,stripe"; then
  pass "no billing concepts anywhere in todo-app's contexts"
else
  fail "billing concepts leaked into todo-app"
fi
if $BLEED "$BILL" "todo,todos"; then
  pass "no todo concepts anywhere in billing's contexts"
else
  fail "todo concepts leaked into billing"
fi

# ------------------------------------------- the payoff, with chat empty ----
info "THE PAYOFF — the backends never spoke in chat, so an answer can only come from merged context"
PRE_CHAT=$(api GET "/sessions/$TODO/chat" | count)
echo "    todo-app chat before asking: $PRE_CHAT message(s)"

mkdir -p "$WORK_DIR/proj-todo-ask"
ASK=$( cd "$WORK_DIR/proj-todo-ask" && printf '%s' "Call bind with session \"$TODO\" and role \"frontend\".
Then use ask_team to ask 'backend' ONE question: what auth header must I send, AND
what exact route and body toggles a todo complete, AND what is the error body when
the id is unknown? Reply with the answer verbatim." \
  | claude -p --output-format json --mcp-config "$WORK_DIR/mcp-frontend.json" \
    --allowedTools $TOOLS --model "$MODEL" 2>/dev/null \
  | python3 -c 'import json,sys
try: print(json.load(sys.stdin).get("result") or "")
except Exception: print("")')
echo "    answer: $(echo "$ASK" | tr '\n' ' ' | cut -c1-300)"

python3 - <<PY
import sys
a = """$ASK""".lower()
routes = any(k in a for k in ["/todos", "patch", "completed", "/api/todos"])
auth   = any(k in a for k in ["authorization", "bearer", "401", "x-api-key", "token"])
print("  contains facts only backend-session-1 knew (routes):", routes)
print("  contains facts only backend-session-2 knew (auth/errors):", auth)
sys.exit(0 if routes and auth else 1)
PY
if [[ $? -eq 0 ]]; then
  pass "ONE ember answered from TWO sessions' merged context"
else
  fail "the answer did not combine both backend sessions' knowledge"
fi
assert_not_contains "$(echo "$ASK" | tr 'A-Z' 'a-z')" "subscription" "and knew nothing about the other feature"

info "chat across both features"
for s in "$TODO" "$BILL"; do
  echo "    --- $s ---"
  api GET "/sessions/$s/chat" | python3 -c '
import json,sys
for m in json.load(sys.stdin):
    print("      %-16s -> %-9s %-14s %s" % (m["from"], m["to"], "["+m["type"]+"]", " ".join(m["body"].split())[:100]))'
done

summary
