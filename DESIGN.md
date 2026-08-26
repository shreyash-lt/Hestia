# hestia — a hearth for Claude Code sessions

> Named for Hestia, Greek goddess of the hearth — keeper of the communal fire every
> household member gathers around. The hub is the hearth; the shared context is the
> fire that never goes out.

**Status:** design + implementation plan. This document is written to be handed to a
Claude Code session, which should implement it **milestone by milestone**, verifying each
milestone locally before moving to the next. Do not skip verification steps. Do not
implement a later milestone before an earlier one is green.

---

## 1. What this is

Three developers (roles: **BE**, **FE**, **QA**) each run their own Claude Code session on
their own machine with their own account. `hestia` lets those sessions talk to each
other through a shared chatroom **without contaminating their own context**.

The trick: each person's real ("outer") Claude Code session never joins the chat
directly. Instead, a lightweight **delegate agent** represents them inside the chat. The
delegate is not a long-running process — it is a stateless `claude -p` invocation whose
entire state lives in markdown files. The outer session interacts with the team only
through 3–4 MCP tools that return **compact final answers**, never raw chat transcripts.

```
   [outer BE session] ──hooks/MCP──> [BE delegate] ─┐
   [outer FE session] ──hooks/MCP──> [FE delegate] ─┼── chat session (md files on hub)
   [outer QA session] ──hooks/MCP──> [QA delegate] ─┘
```

## 2. Design principles (do not violate these)

1. **Contamination firewall.** The outer session's context only ever grows by the size of
   a tool result (a paragraph or two). All chat history, delegate reasoning, and team
   state live on the hub, outside the outer session's context window.
2. **Dumb hub.** The hub stores files and routes messages. It never calls any AI API. All
   AI work (delegate turns, distillation) runs on members' machines using their own
   Claude Code auth. This is what makes the system free.
3. **Files are the source of truth.** Everything is markdown/JSON on disk on the hub.
   Debuggable with `cat`. No database in v1.
4. **Delegates must not confabulate.** If a delegate's context doesn't contain the
   answer, it says so and flags the question for the real session. This is enforced in
   the delegate prompt template.
5. **Everything is free.** Hub = Go binary on one member's machine, exposed via a
   Cloudflare quick tunnel. Delegate tokens = each member's own Claude subscription.

## 3. Components

One Go module, one binary: `hestia`. Subcommands select the mode.

| Component | Command | Runs where | What it does |
|---|---|---|---|
| Hub | `hestia hub init` / `hestia hub start` | one member's machine | HTTP + WebSocket server; stores sessions, chat, role files, artifacts; serves web UI; optional cloudflared tunnel |
| Daemon | `hestia join <session-id> --role be` | every member's machine | connects to hub over WebSocket; answers messages addressed to its role by spawning delegate turns via `claude -p` |
| MCP server | `hestia mcp` (stdio) | every member's machine, launched by Claude Code | exposes `ask_team`, `notify_team`, `share_artifact`, `get_digest`, `read_artifact` to the outer session; talks to the local daemon (or directly to hub) over HTTP |
| Hook helper | `hestia sync-hook` | every member's machine, launched by Claude Code hooks | Stop hook: distills the outer session's transcript delta into the member's role file on the hub |
| Web UI | served by hub at `/` | browser | live chat view, human message composer, artifacts panel, context panel |

## 4. Directory layouts

### 4.1 Hub data (central, reusable)

The hub keeps ALL state under a fixed home so that stopping and re-running
`hestia hub init` **reuses existing sessions and artifacts instead of recreating
them**. Default: `~/.hestia/hub`, overridable with `--data-dir` or `HESTIA_HUB_DIR`.

```
~/.hestia/hub/
  hub.json                      # hub config: port, auth token, created_at
  sessions/
    <session-id>/
      session.json              # metadata: name, created_at, roles seen, artifact index
      chat.md                   # append-only chat transcript (see §6.1 format)
      context.md                # distilled overall feature context ("shared memory")
      roles/
        be.md                   # BE delegate context (see §6.2 structure)
        fe.md
        qa.md
      artifacts/
        openapi.yaml
        openapi.yaml.meta.json  # {description, uploaded_by, uploaded_at, version}
        openapi.yaml.summary.md # auto-distilled summary for large artifacts (client-side)
      cursors.json              # per-member "last read" chat line, for digests/diffs
```

On `hub init`/`hub start`: if the data dir exists, load it; list existing sessions in the
startup output. Never wipe anything. `session-id` is a short human-shareable slug like
`brave-otter-42` (generate with a word-word-number scheme).

### 4.2 Client config (each member)

```
~/.hestia/config.json
{
  "hub_url": "https://something.trycloudflare.com",   // settable any time
  "auth_token": "…",                                   // from hub operator
  "name": "shreyash",
  "default_role": "be",
  "active_session": "brave-otter-42"                   // set by `hestia join`
}
```

CLI for config (must exist — the hub URL changes whenever the tunnel restarts):

```
hestia config set hub_url <url>
hestia config set auth_token <token>
hestia config get
```

`HESTIA_HOME` env var overrides `~/.hestia` (needed to simulate multiple members on
one machine during verification).

## 5. CLI surface (complete)

```
hestia hub init [--port 7777] [--tunnel cloudflare|none] [--data-dir DIR]
    # first run: create data dir + hub.json with a generated auth token
    # every run: start hub, print auth token, print local URL,
    # and if tunnel=cloudflare, spawn `cloudflared tunnel --url http://localhost:PORT`,
    # parse the https://*.trycloudflare.com URL from its stderr, print it prominently.
hestia hub start            # alias: init without first-run ceremony
hestia hub sessions         # list sessions in the data dir

hestia session new --name "checkout-feature"     # -> prints session id
hestia join <session-id> --role be [--name shreyash]
    # bootstrap role file if empty (§8.1), then run daemon in foreground
hestia leave
hestia status               # hub reachable? session? role? last sync time?

hestia config set|get …
hestia mcp                  # stdio MCP server (registered into Claude Code by setup.sh)
hestia sync-hook            # invoked by Claude Code Stop hook, reads hook JSON on stdin
hestia post "msg" [--to fe] # manual human message from the CLI (web UI also does this)
```

## 6. File formats

### 6.1 chat.md — append-only, machine-parseable, human-readable

One message = one block. Blocks separated by `\n---\n`.

```
[2026-08-25T10:41:02Z] [msg-000042] [from:be-delegate] [to:fe] [type:answer] [re:msg-000041]
The /users endpoint returns cursor-paginated results:
{ items: User[], next_cursor: string | null }. Breaking change landed today.
---
```

`type` ∈ `chat | question | answer | notice | artifact | needs_real_session | human`.
`to` ∈ `all | be | fe | qa`. IDs are zero-padded sequence numbers assigned by the hub.

### 6.2 roles/<role>.md — fixed sections, updated in place (not append-only prose)

```
# BE — role context
## Current interfaces        <- contracts/behavior as they matter to teammates
## Decisions                 <- with dates
## Recent changes            <- newest first, pruned by distillation passes
## Work in flight
## Open questions / pending for real session
```

Distillation passes REWRITE sections; they do not append forever. Keep each file under
~1500 lines; the sync pass is responsible for pruning.

### 6.3 context.md — the shared feature memory

Same idea: `## Feature overview`, `## Agreed contracts`, `## Key decisions`,
`## Current state per role`, `## Unresolved`. Rewritten by compaction passes (§8.4).

## 7. Protocol

### 7.1 REST (all under `/api/v1`, `Authorization: Bearer <token>`)

```
POST /sessions                          {name} -> {id}
GET  /sessions
GET  /sessions/{id}                     -> session.json
GET  /sessions/{id}/chat?after=msg-N    -> messages (parsed JSON)
POST /sessions/{id}/chat                {from,to,type,re,body} -> {id}
GET  /sessions/{id}/context             -> context.md
PUT  /sessions/{id}/roles/{role}        body = full md (used by sync + bootstrap)
GET  /sessions/{id}/roles/{role}
GET  /sessions/{id}/artifacts           -> index (names + descriptions + versions)
POST /sessions/{id}/artifacts           multipart {file, description}
GET  /sessions/{id}/artifacts/{name}
PUT  /sessions/{id}/context             (compaction pass result)
GET  /sessions/{id}/digest?cursor=…     -> compact md digest since cursor + new cursor
POST /sessions/{id}/cursors/{member}    {cursor}
```

### 7.2 WebSocket `/api/v1/sessions/{id}/ws?role=be&name=shreyash`

Hub → client events: `{event:"message", data:<chat msg>}`, `{event:"artifact", …}`,
`{event:"presence", …}`. Client → hub: chat messages (same shape as REST POST). The hub
fans out every message to all connected clients; each daemon decides locally whether the
message is addressed to it (`to == its role` or explicit mention).

Auth: single shared bearer token per hub (printed on `hub init`). Fine for a trio over a
random trycloudflare URL; note in README that this is friend-tier security, not
enterprise auth.

## 8. AI passes (all client-side, all via `claude -p`)

General mechanics: run `claude -p <prompt-file-or-stdin> --output-format json` with tools
disabled/none needed; parse the `result` field. Before first use, the implementing agent
MUST run `claude --help` and `claude -p --help` locally and adapt to the exact flags
available in the installed version (flag names have changed across versions — verify,
don't assume). Add config keys `claude_bin` (default `claude`) and `delegate_model`
(default: whatever `claude -p` defaults to; allow overriding to a smaller model for
cost).

### 8.1 Join-time bootstrap (deep distill)

On `hestia join` with an empty/missing role file:
1. Locate Claude Code transcripts: `~/.claude/projects/<encoded-cwd>/*.jsonl`, where
   encoded-cwd is the CWD with `/` replaced by `-`. Take the N most recent (config:
   `bootstrap_transcripts`, default 3), extract user + assistant text messages only.
2. Run a distillation prompt: *"You are preparing a briefing about this codebase's
   recent work for TEAMMATES in other roles (FE, QA). Extract: current interfaces and
   contracts, decisions, recent changes, work in flight, open questions. Audience-facing
   behavior over implementation internals. Output exactly the section structure: …"*
3. `PUT` the result as the role file. Post a `notice` to chat: "BE joined; context
   bootstrapped."
If transcripts can't be found, create the role file with empty sections and warn.

### 8.2 Delegate turn (the heart of the system)

Trigger: daemon receives a chat message with `to == role` (or `type:question` @ role).

Prompt assembly (in this order):
1. Role card: *"You are the BE delegate in a team chatroom, representing shreyash's
   backend work. You answer teammates' delegates. You are NOT the real session."*
2. `context.md`
3. `roles/<role>.md` (own file only)
4. Artifact index (names + descriptions only)
5. Last 20 chat messages
6. The incoming message
7. Rules: *"Answer only from the context above and artifacts you request. Keep answers
   under 200 words unless asked for detail. If the context does not contain the answer,
   reply exactly with type:needs_real_session and one sentence saying what's missing —
   NEVER guess about code you cannot see. To read an artifact, reply with the single
   line `READ_ARTIFACT: <name>` and you will be re-invoked with its content."*

The `READ_ARTIFACT` loop: max 2 rounds, then force an answer. Post the final text back
to chat as `[from:<role>-delegate] [type:answer] [re:<msg-id>]`.

Concurrency guard: one delegate turn per role at a time; queue further triggers.

### 8.3 Stop-hook sync (drip feed)

`hestia sync-hook` reads the hook JSON from stdin (`session_id`, `transcript_path`,
`cwd`). If no active hestia session in config → exit 0 fast (hooks must never slow the
outer session; do all real work after forking/detaching, or with `async` hook config).
Otherwise:
1. Read the transcript JSONL; keep a high-water mark per session_id in
   `~/.hestia/state/` so only the delta since last sync is processed. Skip if delta is
   trivial (< ~10 messages, no file edits — cheap heuristic before any AI call).
2. Distill delta → "updates for teammates" via `claude -p`.
3. Merge into the role file (a second small `claude -p` pass: "update these sections
   with this new info, prune stale entries") and `PUT` it.
4. If the delta contains teammate-relevant changes (contract/behavior changes), post a
   one-line `notice` to chat: "BE: switched /users to cursor pagination."

### 8.4 Chat compaction

When `chat.md` exceeds a threshold (config, default 300 messages), the hub sets a flag in
`session.json`; the next idle daemon claims it (simple lock file via the API), folds
messages older than the last 100 into `context.md` via a distillation pass, PUTs the new
context.md, and the hub truncates the folded messages into `chat.archive.md`.

### 8.5 Artifact summaries

Client-side on upload: if the file exceeds ~20KB, the uploading client runs a summary
pass and uploads `<name>.summary.md` alongside. Delegates read the summary by default.

## 9. MCP tools (outer session ⇄ team)

`hestia mcp` is a stdio MCP server. Implement with the official Go MCP SDK
(`github.com/modelcontextprotocol/go-sdk`) — check its current README for the server API
before writing code; if it's unsuitable, hand-rolling stdio JSON-RPC for 5 tools is
acceptable. Tools:

| Tool | Input | Returns (compact!) |
|---|---|---|
| `ask_team` | `role`, `question`, optional `timeout_s` (default 120) | the delegate's answer text, or "queued for real session" if flagged/timeout |
| `notify_team` | `summary`, optional `to` | ack |
| `get_digest` | – | md digest of chat since this member's cursor; advances cursor |
| `share_artifact` | `path`, `description` | ack + artifact name |
| `read_artifact` | `name`, optional `full` (default: summary if present) | content |

`ask_team` is synchronous end-to-end: MCP → hub POST (type:question) → target daemon
runs delegate turn → answer posted → MCP long-polls `GET /chat?after=` for the `re:` reply
→ returns just the answer body. Timeout ⇒ helpful message, not an error.

Also install a **SessionStart hook** that runs `hestia digest --if-active --max-lines 15`:
prints a short team digest to stdout (SessionStart stdout is injected as session
context), or nothing if no active session. This is how pending `needs_real_session`
questions reach the real session.

## 10. Web UI

Single static page embedded in the hub binary via `go:embed`. No build step: plain HTML +
vanilla JS (or a single-file Preact via CDN is acceptable). Connects to the same
WebSocket with a token entered once (stored in localStorage).

Must have: chat view (color-coded per role; human vs delegate visually distinct; `notice`
messages rendered subtly), composer (post as `[from:human-<name>]` — humans talking in
the room is a feature, it's the approval gate), artifacts panel (list, upload with
description, download), context panel (rendered context.md + each role's last-sync time),
and pending `needs_real_session` items highlighted.

## 11. Cloudflare tunnel

`hestia hub init --tunnel cloudflare` (default if `cloudflared` binary is found):
- Spawn `cloudflared tunnel --url http://localhost:<port>` as a child process.
- Parse the `https://<random>.trycloudflare.com` URL from cloudflared's stderr (it prints
  it in a banner; grep for `trycloudflare.com`).
- Print: tunnel URL + auth token + copy-paste line for friends:
  `hestia config set hub_url https://… && hestia config set auth_token …`
- On hub exit, kill cloudflared.

Caveats to document in README: quick tunnels are free and need no Cloudflare account, but
the URL **changes on every restart** (hence `config set hub_url` being a first-class
command), and they're best-effort with no uptime SLA. A stable URL needs a free
Cloudflare account + a domain (named tunnel) — out of scope for v1, leave a note.
If `cloudflared` is missing, print install instructions and continue with `--tunnel none`
(LAN/Tailscale URL still works).

## 12. Repo layout

```
hestia/
  cmd/hestia/main.go        # cobra or stdlib flag-based subcommands
  internal/hub/               # server, storage, ws, api
  internal/daemon/            # join, ws client, delegate runner, queue
  internal/mcp/               # stdio MCP server
  internal/distill/           # claude -p invocation + prompt templates
  internal/hooks/             # sync-hook, digest
  internal/config/
  internal/chatfmt/           # chat.md parse/append
  web/                        # embedded UI
  prompts/                    # ALL prompt templates as .md files, go:embed'd
  DESIGN.md                   # this file
  setup.sh
  README.md                   # written in M7
```

Go 1.22+. Keep dependencies minimal: stdlib + `nhooyr.io/websocket` (or
`gorilla/websocket`) + MCP SDK if used. Everything else stdlib.

---

## 13. Milestones — implement in order, verify each locally

**Rules for the implementing agent:** After each milestone, run the verification exactly
as written. If it fails, fix before proceeding. Simulate multiple members on ONE machine
by using different `HESTIA_HOME` dirs (e.g. `/tmp/tc-be`, `/tmp/tc-fe`) — this is the
standard way to verify without real teammates. Milestones M0–M4 must be verifiable with
NO Claude API/CLI calls (use the fake delegate, below), so tests are free and fast.

**Fake delegate mode:** config key `delegate_mode: "echo"` makes delegate turns return
`"[echo from <role>] re: <question>"` without calling `claude`. All plumbing tests use
this. `delegate_mode: "claude"` is the real thing (M5+).

### M0 — skeleton + config
Build the binary with `hub`, `config`, `status` stubs. `hestia config set/get` works
against `HESTIA_HOME`.
**Verify:** `go build ./... && go vet ./...`; set/get hub_url round-trips; two different
`HESTIA_HOME`s hold independent configs.

### M1 — hub storage + REST
Data dir creation, session create/list, chat append/read (chatfmt parser round-trips),
role file PUT/GET, artifact upload/download, auth token enforcement, **reuse**: restart
hub, previous sessions still listed.
**Verify:** `go test ./internal/chatfmt ./internal/hub` (write real tests: chat append →
parse → same messages; restart hub process → GET previous session succeeds; wrong token
→ 401). Plus a curl script `scripts/verify-m1.sh` that exercises every endpoint.

### M2 — WebSocket + daemon (echo mode)
`hestia join` connects, receives fan-out, answers questions addressed to its role in
echo mode. `hestia post` works.
**Verify (single machine):** terminal A: hub. Terminal B: `HESTIA_HOME=/tmp/tc-be
hestia join <id> --role be`. Terminal C: `HESTIA_HOME=/tmp/tc-fe hestia post
"what is the contract?" --to be`. Expect an echo answer from be-delegate in chat within
2s. Script this as `scripts/verify-m2.sh`.

### M3 — MCP server (echo mode)
All five tools working end-to-end against the hub, `ask_team` long-poll included.
**Verify:** MCP protocol test WITHOUT Claude Code: pipe JSON-RPC `initialize` +
`tools/list` + `tools/call ask_team` into `hestia mcp` and assert on stdout (write
`scripts/verify-m3.sh`; a daemon in echo mode must be running so ask_team gets an
answer). Then register into Claude Code (`claude mcp add hestia -- hestia mcp` —
verify exact syntax via `claude mcp --help`) and confirm the tools appear.

### M4 — web UI + tunnel
UI over the hub; cloudflared spawn + URL parsing.
**Verify:** open localhost, see live chat while `verify-m2.sh` runs; post as human from
UI; upload artifact from UI. If cloudflared is installed: `hub init --tunnel cloudflare`
prints a trycloudflare URL and `curl -H "Authorization: Bearer …" <url>/api/v1/sessions`
works from the tunnel URL.

### M5 — real delegates + distillation
`delegate_mode: claude`: real delegate turns with the §8.2 prompt (incl. READ_ARTIFACT
loop and needs_real_session), join bootstrap (§8.1), artifact summaries (§8.5).
**Verify:** seed `/tmp/tc-be`'s role file with a fabricated contract ("GET /users returns
{items, next_cursor}"), ask via fe's `ask_team`, assert the answer mentions next_cursor.
Then ask something NOT in context ("does line 40 handle empty arrays?") and assert a
needs_real_session reply. These two tests are the core correctness check of the whole
system — make them repeatable in `scripts/verify-m5.sh` (they cost a few real claude -p
calls; that's fine).

### M6 — hooks
`sync-hook` (Stop) with high-water mark + fast exit; SessionStart digest; settings
snippets documented.
**Verify:** feed a captured hook JSON + a synthetic transcript JSONL into `hestia
sync-hook` manually; assert role file updated on hub and notice posted. Run it twice;
assert second run is a no-op (high-water mark works). Assert exit is <100ms when no
active session.

### M7 — packaging
README.md (quickstart for the hub operator + for friends), `scripts/package.sh` that
builds and zips source for sharing, final pass of setup.sh against a clean
`HESTIA_HOME`.
**Verify:** run setup.sh in a fresh environment; `hestia status` reports configured.

## 14. Coexistence with other Claude Code tooling (hard requirement)

hestia must be fully standalone and must coexist with any other hooks, MCP servers, or
ambient tooling the user already runs (e.g. personal memory/capture systems that also
register Stop/PostToolUse/PreCompact/SessionStart hooks). Concretely:

1. **No shared code, imports, binaries, or data dirs with any other tool.** All hestia
   state lives under `~/.hestia/` (or `HESTIA_HOME`) only.
2. **settings.json is modified ONLY by setup.sh, additively.** The merge preserves every
   existing hook entry byte-for-byte and only removes/re-adds entries whose command
   invokes the hestia binary itself (idempotency). The implementing agent must never
   add code that rewrites, reorders, or prunes non-hestia entries — and runtime code
   must never touch settings.json at all.
3. **Transcript files are read-only input.** `sync-hook` and join-bootstrap read the
   `~/.claude/projects/**/*.jsonl` transcripts but never write, move, or lock them; other
   tools reading the same files concurrently must be unaffected. hestia's high-water
   marks live in `~/.hestia/state/`, not next to the transcripts.
4. **Hooks are additive by design in Claude Code** (all registered hooks for an event
   run), so hestia hooks running alongside others is expected. hestia's Stop hook
   must exit fast / run async so it never delays the outer session or other hooks.
5. **MCP server name is `hestia`** — never register under, replace, or remove any other
   server name.

## 15. Non-goals for v1
Multi-hub, per-user auth/permissions, message encryption at rest, semantic search
(FTS/embeddings — v2), contract-registry versioning UI (v2; artifact versions in
meta.json lay the groundwork), Windows support (Linux/macOS only).
