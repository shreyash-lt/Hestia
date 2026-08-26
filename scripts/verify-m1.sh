#!/usr/bin/env bash
# M1 — hub storage + REST. Exercises every endpoint over real HTTP, including
# auth enforcement and the "restart reuses everything" guarantee.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M1 — hub storage + REST"
build_binary
start_hub

info "auth"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/api/v1/sessions")" "401" "no token is rejected"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer wrong' "$HUB_URL/api/v1/sessions")" "401" "wrong token is rejected"
assert_eq "$(api_status GET /sessions)" "200" "correct token is accepted"

info "sessions"
SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")
assert_contains "$SESSION" "-" "session id is a readable slug ($SESSION)"
assert_contains "$(api GET /sessions)" "$SESSION" "the session is listed"
assert_contains "$(api GET "/sessions/$SESSION" | json "['name']")" "checkout-feature" "session metadata round-trips"
assert_eq "$(api_status GET /sessions/no-such-session)" "404" "unknown session is a 404"

info "chat"
MSG1=$(api POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' \
  -d '{"from":"frontend","to":"backend","type":"question","body":"what is the /users contract?"}' | json "['id']")
assert_eq "$MSG1" "msg-000001" "first message gets msg-000001"
MSG2=$(api POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' \
  -d "{\"from\":\"backend-ember\",\"to\":\"frontend\",\"type\":\"answer\",\"re\":\"$MSG1\",\"body\":\"cursor paginated: {items, next_cursor}\"}" | json "['id']")
assert_eq "$MSG2" "msg-000002" "ids are sequential"
assert_eq "$(api GET "/sessions/$SESSION/chat" | count)" "2" "both messages are readable"
assert_eq "$(api GET "/sessions/$SESSION/chat?after=$MSG1" | count)" "1" "?after= returns only newer messages"
assert_eq "$(api_status POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' -d '{"from":"frontend","to":"pm","body":"x"}')" "400" "an invalid recipient is rejected"

info "the transcript on disk is queryable JSON Lines"
CHAT_FILE="$HUB_DIR/sessions/$SESSION/chat.jsonl"
assert_eq "$(wc -l < "$CHAT_FILE" | tr -d ' ')" "2" "one line per message"
assert_eq "$(python3 -c 'import json,sys
for l in open(sys.argv[1]):
    m=json.loads(l)
    if m["from"]=="backend-ember": print(m["re"]); break' "$CHAT_FILE")" "msg-000001" "each line is a self-contained JSON object"
if command -v jq >/dev/null 2>&1; then
  assert_eq "$(jq -r 'select(.type=="answer") | .from' "$CHAT_FILE")" "backend-ember" "jq can query the transcript directly"
fi

info "role files and context"
api PUT "/sessions/$SESSION/roles/backend" -H 'Content-Type: text/markdown' \
  --data-binary '# BACKEND — role context
## Current interfaces
GET /users -> {items, next_cursor}
' >/dev/null
assert_contains "$(api GET "/sessions/$SESSION/roles/backend")" "next_cursor" "role file round-trips"
assert_eq "$(api_status PUT "/sessions/$SESSION/roles/pm" -H 'Content-Type: text/markdown' --data-binary 'x')" "404" "an unknown role is rejected"
info "shared memory is an append-only JSONL log with a projected view"
api POST "/sessions/$SESSION/context/entries" -H 'Content-Type: application/json' -d '{"entries":[
  {"kind":"contract","role":"backend","subject":"GET /users","body":"returns a plain array"},
  {"kind":"decision","role":"backend","subject":"pagination","body":"offset paging for now"}]}' >/dev/null
assert_contains "$(api GET "/sessions/$SESSION/context")" "plain array" "entries render into the shared view"

# A newer fact about the same subject shadows the older one.
api POST "/sessions/$SESSION/context/entries" -H 'Content-Type: application/json' -d '{"entries":[
  {"kind":"contract","role":"backend","subject":"GET /users","body":"returns {items, next_cursor}"}]}' >/dev/null
VIEW=$(api GET "/sessions/$SESSION/context")
assert_contains "$VIEW" "next_cursor" "the newest fact is what the team sees"
assert_not_contains "$VIEW" "plain array" "the superseded fact is gone from the view"
assert_eq "$(api GET "/sessions/$SESSION/context/entries" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["entries"]))')" "2" "the active view stays small"
assert_eq "$(api GET "/sessions/$SESSION/context/entries?all=true" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)["entries"]))')" "3" "but nothing is lost from the log"
CTX_FILE="$HUB_DIR/sessions/$SESSION/context.jsonl"
assert_eq "$(wc -l < "$CTX_FILE" | tr -d ' ')" "3" "the log on disk is one JSON object per line"
DROPPED=$(api POST "/sessions/$SESSION/context/compact" -H 'Content-Type: application/json' -d '{}' | json "['dropped']")
assert_eq "$DROPPED" "1" "compaction drops the superseded entry from disk"
assert_contains "$(api GET "/sessions/$SESSION/context")" "next_cursor" "and the view is unchanged by it"

info "artifacts"
echo 'openapi: 3.1.0' > "$WORK_DIR/openapi.yaml"
ART=$(api POST "/sessions/$SESSION/artifacts" \
  -F "file=@$WORK_DIR/openapi.yaml" -F 'description=the API contract' -F 'uploaded_by=backend' -F 'summary=one endpoint: GET /users')
assert_eq "$(echo "$ART" | json "['version']")" "1" "first upload is version 1"
ART2=$(api POST "/sessions/$SESSION/artifacts" -F "file=@$WORK_DIR/openapi.yaml" -F 'description=v2' -F 'uploaded_by=backend')
assert_eq "$(echo "$ART2" | json "['version']")" "2" "re-upload bumps the version"
assert_contains "$(api GET "/sessions/$SESSION/artifacts")" "openapi.yaml" "the artifact index lists it"
assert_contains "$(api GET "/sessions/$SESSION/artifacts/openapi.yaml")" "one endpoint" "download defaults to the summary"
assert_contains "$(api GET "/sessions/$SESSION/artifacts/openapi.yaml?full=true")" "openapi: 3.1.0" "?full=true downloads the real file"
assert_eq "$(api_status GET "/sessions/$SESSION/artifacts/missing.yaml")" "404" "a missing artifact is a 404"

info "digest and cursors"
DIGEST=$(api GET "/sessions/$SESSION/digest?member=qa&role=qa")
assert_contains "$DIGEST" "/users contract" "digest reports unread messages"
assert_eq "$(api GET "/sessions/$SESSION/digest?member=qa&role=qa" | json "['count']")" "0" "the cursor advanced, so the digest is now empty"

info "restart reuses the data dir (nothing is ever wiped)"
kill "$HUB_PID"; wait "$HUB_PID" 2>/dev/null || true; HUB_PID=""
OLD_TOKEN="$TOKEN"
start_hub
assert_eq "$TOKEN" "$OLD_TOKEN" "the auth token survives a restart"
assert_contains "$(api GET /sessions)" "$SESSION" "the previous session is still listed"
assert_contains "$(api GET "/sessions/$SESSION/roles/backend")" "next_cursor" "role files survive a restart"
MSG3=$(api POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' -d '{"from":"qa","to":"all","type":"chat","body":"still here"}' | json "['id']")
assert_eq "$MSG3" "msg-000003" "message ids continue where they left off"

summary
