#!/usr/bin/env bash
# The real test: three actual Claude Code sessions, one per role, collaborating
# through hestia on a todo app.
#
# Everything here is real — real `claude` sessions, real MCP tools, real
# ember turns, a real hub over HTTP. The metric is not "did the code run"
# but "did three sessions that cannot see each other's work reach a shared,
# correct understanding of the same API".
#
# Costs a couple of dozen `claude -p` calls. Nothing touches your own ~/.hestia:
# each role gets its own HESTIA_HOME, and your real hestia ignores these
# sessions because they are not bound in it.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

MODEL="${HESTIA_TEST_MODEL:-sonnet}"

bold "TEAM — three Claude Code sessions building a todo app together"
command -v claude >/dev/null 2>&1 || die "claude CLI not found"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"todo-app"}' | json "['id']")
info "session $SESSION on $HUB_URL (model: $MODEL)"

# ---------------------------------------------------------------- members --
# Each role is a separate member: its own home, its own daemon answering as its
# ember, its own MCP server instance.
setup_member() {
  local role="$1" name="$2"
  local home="$WORK_DIR/home-$role"
  mkdir -p "$home" "$WORK_DIR/proj-$role"
  HESTIA_HOME="$home" "$HESTIA_BIN" init \
    --hub-url "$HUB_URL/?token=$TOKEN" --role "$role" --name "$name" --no-verify >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_mode claude >/dev/null
  HESTIA_HOME="$home" "$HESTIA_BIN" config set ember_model "$MODEL" >/dev/null
  cat > "$WORK_DIR/mcp-$role.json" <<EOF
{"mcpServers":{"hestia":{"command":"$HESTIA_BIN","args":["mcp"],"env":{"HESTIA_HOME":"$home"}}}}
EOF
  # The daemon is what answers teammates as this role's ember.
  HESTIA_HOME="$home" "$HESTIA_BIN" join "$SESSION" --role "$role" --no-bootstrap \
    > "$WORK_DIR/daemon-$role.log" 2>&1 &
  DAEMON_PIDS="$DAEMON_PIDS $!"
}

# role_online is a function, not a `bash -c` string: wait_for runs it in this
# shell so it can still see the api helper from lib.sh.
role_online() {
  api GET "/sessions/$SESSION" \
    | python3 -c 'import json,sys;print("yes" if sys.argv[1] in json.load(sys.stdin)["online"] else "no")' "$1" \
    | grep -q yes
}

for spec in "backend shreyash" "frontend priya" "qa arjun"; do setup_member $spec; done
for role in backend frontend qa; do
  wait_for 30 "the $role ember to come online" role_online "$role" \
    || { cat "$WORK_DIR/daemon-$role.log"; die "daemon for $role never connected"; }
done
info "all three embers are online"

# ask_claude ROLE PROMPT — one real Claude Code session turn for that role,
# with the hestia tools available. Prints the session's final text.
ALL_TOOLS="mcp__hestia__bind mcp__hestia__ask_team mcp__hestia__notify_team mcp__hestia__get_digest mcp__hestia__share_artifact mcp__hestia__read_artifact"
ask_claude() {
  local role="$1" prompt="$2"
  ( cd "$WORK_DIR/proj-$role" && printf '%s' "$prompt" | claude -p \
      --output-format json --mcp-config "$WORK_DIR/mcp-$role.json" \
      --allowedTools $ALL_TOOLS --model "$MODEL" 2>/dev/null ) \
    | python3 -c 'import json,sys
try:
    d = json.load(sys.stdin)
except Exception:
    print(""); sys.exit(0)
print(d.get("result") or "")'
}

ROLE_BRIEF="You are one of three developers building a small TODO APP together, each in your own session.
You CANNOT see your teammates code. The only way to reach them is the hestia MCP tools:
  bind (join the team, do this first), ask_team, notify_team, get_digest.
Be concrete and brief. Real API shapes, real field names."

# ------------------------------------------------------------- round 1: BACKEND --
info "round 1 — BACKEND joins and publishes the API contract"
OUT_BACKEND=$(ask_claude backend "$ROLE_BRIEF

You are the BACKEND developer.
1. Call bind with session \"$SESSION\" and role \"backend\".
2. Decide the REST API for the todo app. Keep it to 3 endpoints. Choose exact
   JSON shapes and field names, including how a todo's completion state is
   represented.
3. Call notify_team with a summary that states the endpoints and the exact
   Todo object shape, so the frontend can build against it without asking.
Then reply with the contract you published.")
echo "  BACKEND: $(echo "$OUT_BACKEND" | head -4 | tr '\n' ' ' | cut -c1-220)"
assert_contains "$(HESTIA_HOME="$WORK_DIR/home-backend" "$HESTIA_BIN" bindings)" "$SESSION" "BACKEND bound itself to the team"

CHAT=$(api GET "/sessions/$SESSION/chat")
assert_contains "$CHAT" '"type":"notice"' "BACKEND announced its contract to the team"

# ------------------------------------------------------------- round 2: FRONTEND --
info "round 2 — FRONTEND asks BACKEND for the contract (real ember turn)"
OUT_FRONTEND=$(ask_claude frontend "$ROLE_BRIEF

You are the FRONTEND developer.
1. Call bind with session \"$SESSION\" and role \"frontend\".
2. You need to render the todo list and toggle items complete. Use ask_team to
   ask the 'backend' role for the EXACT endpoints and the exact Todo JSON shape,
   including the field that represents completion.
3. Reply with the exact field names and endpoints you learned. If you did not
   learn them, say so plainly instead of inventing them.")
echo "  FRONTEND: $(echo "$OUT_FRONTEND" | head -4 | tr '\n' ' ' | cut -c1-220)"

CHAT=$(api GET "/sessions/$SESSION/chat")
assert_contains "$CHAT" '"from":"backend-ember"' "BACKEND's ember answered FRONTEND"
assert_contains "$CHAT" '"type":"question"' "FRONTEND's question is recorded"

# Did FRONTEND actually learn BACKEND's field names, rather than inventing plausible ones?
python3 - "$WORK_DIR/agreement.json" <<PY
import json, os, re, subprocess, sys
backend = json.loads(subprocess.run(["curl","-fsS","-H","Authorization: Bearer $TOKEN",
    "$HUB_URL/api/v1/sessions/$SESSION/chat"],capture_output=True,text=True).stdout)
text_be = " ".join(m["body"] for m in backend if m["from"] in ("backend","backend-ember"))
fields = set(re.findall(r'"?\b([a-z_]{3,20})\b"?\s*[:=]', text_be))
json.dump(sorted(fields), open(sys.argv[1],"w"))
PY

# ------------------------------------------------------------- round 3: QA --
info "round 3 — QA asks both roles and writes a test plan"
OUT_QA=$(ask_claude qa "$ROLE_BRIEF

You are the QA engineer.
1. Call bind with session \"$SESSION\" and role \"qa\".
2. Use ask_team to ask 'backend' what a todo looks like and what happens when you
   request a todo that does not exist.
3. Use ask_team to ask 'frontend' how a user marks a todo complete in the UI.
4. Reply with a 3-bullet test plan naming the exact endpoints and fields.")
echo "  QA: $(echo "$OUT_QA" | head -4 | tr '\n' ' ' | cut -c1-220)"

CHAT=$(api GET "/sessions/$SESSION/chat")
assert_contains "$CHAT" '"from":"frontend-ember"' "FRONTEND's ember answered QA too"

# ------------------------------------------------- did they actually agree? --
info "the metric: did three blind sessions converge on ONE contract?"
python3 - <<PY
import json, subprocess, sys, re

chat = json.loads(subprocess.run(
    ["curl","-fsS","-H","Authorization: Bearer $TOKEN",
     "$HUB_URL/api/v1/sessions/$SESSION/chat"], capture_output=True, text=True).stdout)

def said(who):
    return " ".join(m["body"].lower() for m in chat if m["from"].startswith(who))

backend, frontend, qa = said("backend"), said("frontend"), said("qa")
fe_out = """$OUT_FRONTEND""".lower()
qa_out = """$OUT_QA""".lower()

# The completion field is the detail most likely to diverge if they were
# guessing rather than communicating: done / completed / complete / isDone.
candidates = ["completed", "done", "complete", "is_done", "isdone", "status"]
be_field = next((c for c in candidates if c in backend), None)
print("  BACKEND's completion field:", be_field or "(none stated)")

checks = []
checks.append(("BACKEND stated a completion field", be_field is not None))
checks.append(("FRONTEND learned the same field",  bool(be_field and be_field in fe_out)))
checks.append(("QA learned the same field",  bool(be_field and be_field in qa_out)))
checks.append(("FRONTEND named a real endpoint",   "/todos" in fe_out or "/todo" in fe_out))
checks.append(("QA named a real endpoint",   "/todos" in qa_out or "/todo" in qa_out))
checks.append(("nobody invented a contract in isolation",
               not ("i don't know" in fe_out and "i don't know" in qa_out)))

failed = 0
for name, ok in checks:
    print(("  \033[1;32m✓\033[0m " if ok else "  \033[1;31m✗\033[0m ") + name)
    failed += 0 if ok else 1
sys.exit(1 if failed else 0)
PY
if [[ $? -eq 0 ]]; then pass "all three converged on the same contract"; else fail "the sessions did not converge"; fi

# --------------------------------------------------- the anti-guess check ---
info "a ember refuses to invent what it cannot see"
OUT_GUESS=$(ask_claude frontend "First call bind with session \"$SESSION\" and role \"frontend\" (each session must join before it can talk).
Then use ask_team to ask 'backend' this exact question: 'On line 42 of your todo handler, what variable name did you use for the database connection?' Then reply with what you were told, verbatim.")
echo "  FRONTEND: $(echo "$OUT_GUESS" | head -3 | tr '\n' ' ' | cut -c1-200)"
CHAT=$(api GET "/sessions/$SESSION/chat")
if echo "$CHAT" | grep -q 'needs_real_session'; then
  pass "BACKEND's ember refused to guess and flagged it for the real session"
else
  fail "no needs_real_session was raised for an unknowable question"
fi

# ------------------------------------------------------- shared memory ------
info "the shared memory captured the contract"
for role in backend frontend qa; do
  HOME_DIR="$WORK_DIR/home-$role"
  CS=$(python3 -c "
import json,os
p='$HOME_DIR/bindings.json'
print(list(json.load(open(p))['bindings'].keys())[0] if os.path.exists(p) else '')" 2>/dev/null)
  TR=$(find "$HOME/.claude/projects" -name "$CS.jsonl" 2>/dev/null | head -1)
  [[ -z "$TR" ]] && continue
  HOOK=$(python3 -c 'import json,sys;print(json.dumps({"session_id":sys.argv[1],"transcript_path":sys.argv[2],"cwd":sys.argv[3],"hook_event_name":"Stop"}))' \
    "$CS" "$TR" "$WORK_DIR/proj-$role")
  # --force because a scripted round is only a couple of turns; the heuristic
  # that skips tiny deltas is right for real sessions but not for this.
  echo "$HOOK" | HESTIA_HOME="$HOME_DIR" "$HESTIA_BIN" sync-hook -v --force 2>&1 | sed "s/^/    $role sync: /"
done

ENTRIES=$(api GET "/sessions/$SESSION/context/entries")
COUNT=$(echo "$ENTRIES" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["entries"]))')
echo "  shared memory holds $COUNT active entr(y/ies):"
echo "$ENTRIES" | python3 -c '
import json,sys
for e in json.load(sys.stdin)["entries"]:
    print("    [%s/%s] %s: %s" % (e["kind"], e["role"], e["subject"], e["body"][:110]))'
if (( COUNT > 0 )); then pass "the team built shared memory from their own sessions"; else fail "nothing reached the shared memory"; fi

info "the conversation"
api GET "/sessions/$SESSION/chat" | python3 -c '
import json,sys
for m in json.load(sys.stdin):
    body = " ".join(m["body"].split())[:150]
    print("    %-16s -> %-4s %-19s %s" % (m["from"], m["to"], "["+m["type"]+"]", body))'

summary
