#!/usr/bin/env bash
# M4 — the embedded web UI, and (optionally) the Cloudflare tunnel.
#
# The tunnel check reaches the public internet and takes ~30s, so it is opt-in:
#   HESTIA_TEST_TUNNEL=1 ./scripts/verify-m4.sh
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "M4 — web UI + tunnel"
build_binary
start_hub

info "the UI is served by the binary itself"
INDEX=$(curl -fsS "$HUB_URL/")
assert_contains "$INDEX" "<title>hestia</title>" "index.html is served at /"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/app.js")" "200" "app.js is served"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/styles.css")" "200" "styles.css is served"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/some/deep/path")" "200" "unknown paths fall back to the app shell"

info "the UI needs no network beyond the hub"
ASSETS="$INDEX$(curl -fsS "$HUB_URL/app.js")$(curl -fsS "$HUB_URL/styles.css")"
EXTERNAL=$(printf '%s' "$ASSETS" | grep -oE 'https?://[a-zA-Z0-9./-]+' | grep -vE 'w3\.org|localhost|127\.0\.0\.1' | sort -u || true)
if [[ -z "$EXTERNAL" ]]; then
  pass "no external URLs — the UI works offline"
else
  fail "the UI references external resources: $(echo "$EXTERNAL" | tr '\n' ' ')"
fi
assert_not_contains "$ASSETS" "cdn." "no CDN dependency"

info "the UI is unauthenticated but the API behind it is not"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/")" "200" "the page itself loads without a token"
assert_eq "$(curl -s -o /dev/null -w '%{http_code}' "$HUB_URL/api/v1/sessions")" "401" "the API still demands one"
assert_contains "$INDEX" "token" "the page asks for a token"

info "the UI's data is there to render"
SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")
for m in \
  '{"from":"human-shreyash","to":"all","type":"human","body":"kicking off checkout"}' \
  '{"from":"frontend","to":"backend","type":"question","body":"what does GET /users return?"}' \
  '{"from":"backend-ember","to":"frontend","type":"answer","re":"msg-000002","body":"cursor paginated: {items, next_cursor}"}' \
  '{"from":"qa","to":"all","type":"notice","body":"QA: regression suite added"}' \
  '{"from":"backend-ember","to":"frontend","type":"needs_real_session","re":"msg-000002","body":"I cannot see the handler source"}' ; do
  api POST "/sessions/$SESSION/chat" -H 'Content-Type: application/json' -d "$m" >/dev/null
done
assert_eq "$(api GET "/sessions/$SESSION/chat" | count)" "5" "the seeded conversation is readable over the API"

info "the WebSocket the UI uses accepts a token in the query string"
WS_STATUS=$(curl -s -o /dev/null -w '%{http_code}' \
  -H "Connection: Upgrade" -H "Upgrade: websocket" -H "Sec-WebSocket-Version: 13" \
  -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" \
  "$HUB_URL/api/v1/sessions/$SESSION/ws?role=&name=browser&viewer=1&token=$TOKEN")
assert_eq "$WS_STATUS" "101" "a browser-style handshake is upgraded"
WS_DENIED=$(curl -s -o /dev/null -w '%{http_code}' \
  -H "Connection: Upgrade" -H "Upgrade: websocket" -H "Sec-WebSocket-Version: 13" \
  -H "Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==" \
  "$HUB_URL/api/v1/sessions/$SESSION/ws?viewer=1&token=nope")
assert_eq "$WS_DENIED" "401" "a bad token is rejected before the upgrade"

if [[ "${HESTIA_TEST_TUNNEL:-0}" == "1" ]]; then
  info "cloudflare quick tunnel (reaches the public internet)"
  command -v cloudflared >/dev/null 2>&1 || die "cloudflared is not installed"

  TUNNEL_DIR="$WORK_DIR/tunnel-hub"
  TUNNEL_PORT="$(free_port)"
  HESTIA_HUB_DIR="$TUNNEL_DIR" "$HESTIA_BIN" hub init --port "$TUNNEL_PORT" --tunnel cloudflare \
    >"$WORK_DIR/tunnel.log" 2>&1 &
  TUNNEL_PID=$!
  DAEMON_PIDS="$DAEMON_PIDS $TUNNEL_PID"

  PUBLIC=""
  for _ in $(seq 1 60); do
    PUBLIC=$(grep -oE 'https://[a-z0-9-]+\.trycloudflare\.com' "$WORK_DIR/tunnel.log" | head -1 || true)
    [[ -n "$PUBLIC" ]] && break
    sleep 1
  done
  if [[ -z "$PUBLIC" ]]; then
    fail "no trycloudflare URL appeared within 60s"
  else
    pass "the hub printed its public URL ($PUBLIC)"
    TUNNEL_TOKEN="$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["auth_token"])' "$TUNNEL_DIR/hub.json")"
    CODE=$(curl -s -m 45 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TUNNEL_TOKEN" "$PUBLIC/api/v1/sessions")
    assert_eq "$CODE" "200" "the API answers from the public URL"
    CODE=$(curl -s -m 45 -o /dev/null -w '%{http_code}' "$PUBLIC/api/v1/sessions")
    assert_eq "$CODE" "401" "auth is still enforced over the tunnel"
    assert_contains "$(cat "$WORK_DIR/tunnel.log")" "hestia config set hub_url $PUBLIC" "it prints the exact line to send to teammates"
  fi
else
  info "cloudflare tunnel: skipped (set HESTIA_TEST_TUNNEL=1 to include it)"
fi

summary
