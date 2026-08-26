#!/usr/bin/env bash
# hestia setup — run this after unzipping. Works for the hub operator and for friends.
#
# Usage: ./setup.sh [--hub-url URL] [--token TOKEN] [--role backend|fe|qa] [--name NAME]
#                   [--no-hooks] [--no-mcp] [--yes]
#
# Everything hestia writes lives under ~/.hestia (or $HESTIA_HOME) and, for the
# two Claude Code integrations, under ~/.claude/settings.json — where it only
# ever ADDS its own entries and never disturbs anyone else's (DESIGN.md §14).
set -euo pipefail

HUB_URL="${HUB_URL:-}"; TOKEN="${TOKEN:-}"; ROLE="${ROLE:-}"; NAME="${NAME:-$(whoami)}"
INSTALL_HOOKS=1; INSTALL_MCP=1; ASSUME_YES=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --hub-url)  HUB_URL="$2"; shift 2 ;;
    --token)    TOKEN="$2";   shift 2 ;;
    --role)     ROLE="$2";    shift 2 ;;
    --name)     NAME="$2";    shift 2 ;;
    --no-hooks) INSTALL_HOOKS=0; shift ;;
    --no-mcp)   INSTALL_MCP=0;   shift ;;
    --yes|-y)   ASSUME_YES=1;    shift ;;
    -h|--help)  sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown arg: $1"; exit 1 ;;
  esac
done

say()  { printf '\033[1;36m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarn:\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

# ask PROMPT VARNAME — skipped entirely with --yes or on a non-interactive tty.
ask() {
  local prompt="$1" __var="$2" reply=""
  if [[ "$ASSUME_YES" == "1" || ! -t 0 ]]; then return 0; fi
  read -rp "$prompt" reply || true
  printf -v "$__var" '%s' "$reply"
}

cd "$(dirname "$0")"

# ---- 1. dependency checks ----------------------------------------------------
say "Checking dependencies"
command -v go >/dev/null 2>&1 || die "Go is required (1.22+). Install from https://go.dev/dl/"
GOVER=$(go version | grep -oE 'go[0-9]+\.[0-9]+' | head -1 | tr -d 'go')
GOMAJ=${GOVER%%.*}; GOMIN=${GOVER##*.}
if (( GOMAJ < 1 || (GOMAJ == 1 && GOMIN < 22) )); then
  die "Go $GOVER found, but hestia needs 1.22+."
fi
say "  go $GOVER ok"

if command -v claude >/dev/null 2>&1; then
  say "  claude CLI found ($(claude --version 2>/dev/null | head -1 || echo 'version unknown'))"
else
  warn "claude CLI not found. hestia needs Claude Code for ember turns and hooks."
  warn "Install it first: https://docs.claude.com/en/docs/claude-code/overview"
fi

if command -v cloudflared >/dev/null 2>&1; then
  say "  cloudflared found (hub tunnel available)"
else
  warn "cloudflared not found — only needed if YOU run the hub with a public URL."
  warn "Install: https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/"
fi

command -v jq >/dev/null 2>&1 || warn "jq not found — hook auto-install will be skipped (manual snippet will be printed)."

# ---- 2. build & install ------------------------------------------------------
say "Building hestia"
mkdir -p "$HOME/.local/bin"
go build -o "$HOME/.local/bin/hestia" ./cmd/hestia || die "build failed"
say "  installed to ~/.local/bin/hestia"
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) warn "~/.local/bin is not on your PATH. Add:  export PATH=\"\$HOME/.local/bin:\$PATH\"" ;;
esac
TC="$HOME/.local/bin/hestia"

# ---- 3. configure ------------------------------------------------------------
say "Configuring"
if [[ -z "$HUB_URL" ]]; then
  ask "Hub URL (from your hub operator, e.g. https://xxx.trycloudflare.com — leave empty if you're the hub): " HUB_URL
fi
if [[ -n "$HUB_URL" ]]; then
  "$TC" config set hub_url "$HUB_URL"
  if [[ -z "$TOKEN" ]]; then ask "Auth token (printed by the hub on start): " TOKEN; fi
  [[ -n "$TOKEN" ]] && "$TC" config set auth_token "$TOKEN"
else
  say "  no hub URL set — you can set it any time: hestia config set hub_url <url>"
fi
if [[ -z "$ROLE" ]]; then
  ask "Your role [backend/frontend/qa]: " ROLE
fi
if [[ -n "$ROLE" ]]; then
  case "$ROLE" in
    backend|frontend|qa) "$TC" config set default_role "$ROLE" ;;
    *) warn "'$ROLE' is not one of backend/frontend/qa — skipping. Set it later: hestia config set default_role be" ; ROLE="" ;;
  esac
fi
"$TC" config set name "$NAME"

# Embers stay in the free echo mode until you opt in, so nothing you install
# today can quietly spend tokens tomorrow.
"$TC" config get ember_mode >/dev/null 2>&1 || true
say "  ember_mode is '$("$TC" config get ember_mode)' — switch on real embers with:"
say "    hestia config set ember_mode claude"

# ---- 4. register MCP server with Claude Code ---------------------------------
if [[ "$INSTALL_MCP" == "1" ]] && command -v claude >/dev/null 2>&1; then
  say "Registering hestia MCP server with Claude Code (user scope)"
  # -s user makes it available in every project. The server name is always
  # "hestia" — never replace or remove any other server (DESIGN.md §14.5).
  if claude mcp add -s user hestia -- "$TC" mcp >/dev/null 2>&1; then
    say "  MCP registered — 'hestia' tools will appear in your sessions"
  else
    warn "MCP registration failed (already registered?). To do it manually:"
    warn "  claude mcp remove -s user hestia; claude mcp add -s user hestia -- $TC mcp"
  fi
elif [[ "$INSTALL_MCP" == "1" ]]; then
  warn "Skipping MCP registration (no claude CLI)."
fi

# ---- 5. install hooks (Stop sync + SessionStart digest) ----------------------
SETTINGS="$HOME/.claude/settings.json"
HOOKS_JSON=$(cat <<EOF
{
  "hooks": {
    "Stop": [
      { "hooks": [ { "type": "command", "command": "$TC sync-hook", "async": true } ] }
    ],
    "SessionStart": [
      { "hooks": [ { "type": "command", "command": "$TC digest --if-active --max-lines 15" } ] }
    ]
  }
}
EOF
)
if [[ "$INSTALL_HOOKS" == "1" ]] && command -v jq >/dev/null 2>&1; then
  say "Installing Claude Code hooks into $SETTINGS"
  mkdir -p "$HOME/.claude"
  [[ -f "$SETTINGS" ]] || echo '{}' > "$SETTINGS"
  cp "$SETTINGS" "$SETTINGS.bak.$(date +%s)"
  # Merge rules (MUST NOT disturb other tools' hooks, e.g. other Stop/SessionStart
  # entries you already have):
  #   1. Every existing hook entry that does NOT invoke this hestia binary is
  #      preserved byte-for-byte, in order.
  #   2. Idempotency is achieved by removing ONLY prior entries that invoke "$TC",
  #      then appending ours. Re-running setup.sh never duplicates and never deletes
  #      anything that isn't hestia's.
  jq --argjson new "$HOOKS_JSON" --arg tc "$TC" '
    .hooks = ((.hooks // {}) as $h
      | $h + ( $new.hooks | to_entries | map(
          .key as $k | {($k):
            ( (($h[$k] // []) | map(select(
                ((.hooks // []) | any(.command // "" | contains($tc))) | not )))
              + .value )}
        ) | add ))
  ' "$SETTINGS" > "$SETTINGS.tmp" && mv "$SETTINGS.tmp" "$SETTINGS"
  say "  hooks installed (backup saved next to settings.json)"
elif [[ "$INSTALL_HOOKS" == "1" ]]; then
  warn "jq missing — add this to $SETTINGS yourself (merge into existing \"hooks\"):"
  echo "$HOOKS_JSON"
fi

# ---- 6. done -----------------------------------------------------------------
say "Verifying install"
"$TC" status || true

cat <<EOF

──────────────────────────────────────────────────────────
 hestia is set up.

 If you run the HUB (one person only):
   hestia hub init                   # starts hub + cloudflare tunnel,
                                     # prints the URL + token to share
   hestia session new --name "my-feature"

 Everyone (including the hub operator):
   hestia config set hub_url <url>     # whenever the tunnel URL changes
   hestia join <session-id> --role ${ROLE:-be}
   # keep that running; then use your Claude Code session normally.
   # Its hestia MCP tools: ask_team / notify_team / share_artifact /
   # get_digest / read_artifact

 Turn on real embers (uses your own Claude subscription):
   hestia config set ember_mode claude

 Check anytime:  hestia status
──────────────────────────────────────────────────────────
EOF
