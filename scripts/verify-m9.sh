#!/usr/bin/env bash
# init — one-shot member setup, and re-running it to update in place.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

bold "init — configure and update a member"
build_binary
start_hub

SESSION=$(api POST /sessions -H 'Content-Type: application/json' -d '{"name":"checkout-feature"}' | json "['id']")
HOME_DIR=$(member_home frontend)
hh() { HESTIA_HOME="$HOME_DIR" "$HESTIA_BIN" "$@"; }

info "first init creates the config"
OUT=$(hh init --hub-url "$HUB_URL" --token "$TOKEN" --role frontend --name priya < /dev/null 2>&1)
assert_contains "$OUT" "initialised" "it reports a fresh init"
assert_contains "$OUT" "reachable, token accepted" "it verifies the hub and the token"
assert_eq "$(hh config get hub_url)" "$HUB_URL" "hub_url stored"
assert_eq "$(hh config get auth_token)" "$TOKEN" "auth_token stored"
assert_eq "$(hh config get default_role)" "frontend" "role stored"
assert_eq "$(hh config get name)" "priya" "name stored"
assert_contains "$OUT" "$SESSION" "it lists the sessions you can join"
assert_not_contains "$OUT" "$TOKEN" "the token is never echoed back to the terminal"

info "re-running updates in place instead of starting over"
OUT=$(hh init --role backend < /dev/null 2>&1)
assert_contains "$OUT" "updated" "it reports an update, not an init"
assert_contains "$OUT" "default_role: frontend -> backend" "it says exactly what changed"
assert_eq "$(hh config get default_role)" "backend" "the role was updated"
assert_eq "$(hh config get hub_url)" "$HUB_URL" "untouched settings are preserved"
assert_eq "$(hh config get name)" "priya" "name preserved"

info "re-running with nothing new is a no-op"
OUT=$(hh init --role backend < /dev/null 2>&1)
assert_contains "$OUT" "nothing changed" "it says nothing changed"

info "a pasted hub link carries its own token"
HOME2=$(member_home qa)
OUT=$(HESTIA_HOME="$HOME2" "$HESTIA_BIN" init --hub-url "$HUB_URL/?token=$TOKEN" --role qa < /dev/null 2>&1)
assert_contains "$OUT" "reachable, token accepted" "the link alone was enough to connect"
assert_eq "$(HESTIA_HOME="$HOME2" "$HESTIA_BIN" config get hub_url)" "$HUB_URL" "the token query was stripped from hub_url"
assert_eq "$(HESTIA_HOME="$HOME2" "$HESTIA_BIN" config get auth_token)" "$TOKEN" "the token was extracted from the link"
assert_eq "$(HESTIA_HOME="$HOME2" "$HESTIA_BIN" config get name)" "$(whoami)" "a name was defaulted"

info "a deep link to a session also works"
HOME3=$(member_home backend)
HESTIA_HOME="$HOME3" "$HESTIA_BIN" init --hub-url "$HUB_URL/$SESSION?token=$TOKEN" --role backend < /dev/null >/dev/null 2>&1
assert_eq "$(HESTIA_HOME="$HOME3" "$HESTIA_BIN" config get hub_url)" "$HUB_URL" "the session path was not baked into hub_url"

info "bad input is caught immediately, not at first use"
OUT=$(HESTIA_HOME="$(member_home bad)" "$HESTIA_BIN" init --hub-url "$HUB_URL" --token "wrong-token" --role backend < /dev/null 2>&1 || true)
assert_contains "$OUT" "REJECTED" "a bad token is reported at init time"
OUT=$(HESTIA_HOME="$(member_home bad2)" "$HESTIA_BIN" init --hub-url "http://127.0.0.1:1" --token t --role backend < /dev/null 2>&1 || true)
assert_contains "$OUT" "UNREACHABLE" "an unreachable hub is reported at init time"
assert_contains "$OUT" "tunnel URL changed" "it names the likeliest cause"
OUT=$(HESTIA_HOME="$(member_home bad3)" "$HESTIA_BIN" init --hub-url "ftp://nope" --role backend < /dev/null 2>&1 || true)
assert_contains "$OUT" "http or https" "a nonsense URL is rejected"
OUT=$(HESTIA_HOME="$(member_home bad4)" "$HESTIA_BIN" init --hub-url "$HUB_URL" --token t --role pm < /dev/null 2>&1 || true)
assert_contains "$OUT" "invalid value" "an invalid role is rejected"

info "init and reset are inverses"
hh reset --sessions --yes >/dev/null 2>&1
assert_eq "$(hh config get hub_url)" "$HUB_URL" "reset --sessions keeps what init configured"
assert_eq "$(hh config get active_session)" "" "but clears the joined session"

info "the whole quickstart is two commands"
HOME5=$(member_home quick)
HESTIA_HOME="$HOME5" "$HESTIA_BIN" init --hub-url "$HUB_URL/?token=$TOKEN" --role qa --session "$SESSION" < /dev/null >/dev/null 2>&1
assert_eq "$(HESTIA_HOME="$HOME5" "$HESTIA_BIN" config get active_session)" "$SESSION" "init can set the session directly"
STATUS=$(HESTIA_HOME="$HOME5" "$HESTIA_BIN" status 2>&1)
assert_contains "$STATUS" "reachable" "status confirms the member is ready"

summary
