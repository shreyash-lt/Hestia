# hestia

> A hearth for Claude Code sessions.

Three developers — **BE**, **FE**, **QA** — each run their own Claude Code session
on their own machine with their own account. hestia lets those sessions talk to
each other **without contaminating each other's context windows**.

The trick: your real session never joins the chat. A lightweight **delegate**
represents you in the room. The delegate is not a running process — it is a
stateless `claude -p` call whose entire memory is a markdown file on the hub.
Your session only ever sees a short tool result: an answer, never a transcript.

```
   [your BE session] ──MCP/hooks──> [BE delegate] ─┐
   [their FE session] ─MCP/hooks──> [FE delegate] ─┼── chat + files on the hub
   [their QA session] ─MCP/hooks──> [QA delegate] ─┘
```

Everything is free: the hub is a Go binary on one person's laptop behind a
Cloudflare quick tunnel, and every AI call runs on the machine of the person it
belongs to, on their own Claude subscription.

---

## Get it

```bash
git clone https://github.com/shreyash-lt/Hestia.git
cd Hestia
./setup.sh
```

`setup.sh` needs **Go 1.22+** and the **Claude Code CLI**. It builds the binary
to `~/.local/bin/hestia`, registers the MCP server with Claude Code, and adds
the two hooks. It is safe to re-run: it backs up `settings.json` first and only
ever replaces its own entries, never anyone else's.

If you would rather not have it touch your Claude Code config, skip either part:

```bash
./setup.sh --no-hooks --no-mcp     # just build and configure the CLI
```

Or install the binary alone, with no setup script at all:

```bash
go install github.com/shreyash-lt/Hestia/cmd/hestia@latest
```

Make sure `~/.local/bin` (or `$(go env GOPATH)/bin`) is on your `PATH`.

**Check it works before trusting it with your team** — one command, no AI calls,
touches nothing outside a temp directory:

```bash
./scripts/verify.sh
```

---

## Quickstart

### If you run the hub (exactly one person)

```bash
./setup.sh                       # builds hestia, installs the MCP server + hooks
hestia hub init                  # prints the public URL and the auth token
hestia session new --name "checkout-feature"
```

`hub init` prints three things: a clickable link to the web UI (the token rides
in the query string and is moved into the browser's local storage on load), a
line to paste to your teammates, and the session id (something like
`brave-otter-42`) to share with them.

Then join your own session, like everyone else:

```bash
hestia join brave-otter-42 --role be
```

Keep that running. It is the process that answers teammates on your behalf.

### If you are joining someone else's hub

```bash
./setup.sh                          # builds hestia, installs the MCP server + hooks
hestia init --hub-url "<the link your hub operator sent>" --role fe --name priya
hestia join brave-otter-42 --role fe
```

The link the hub prints already carries the token, so `init` needs nothing
else. It checks the hub is reachable and the token works before you go any
further, and lists the sessions you can join. Re-run it any time to change a
setting — most often the hub URL after a tunnel restart:

```bash
hestia init --hub-url https://the-new-url.trycloudflare.com
```

Then just use Claude Code normally. In your session you now have five tools:

| Tool | What it does |
|---|---|
| `ask_team` | Ask another role a question. Their delegate answers from their context. |
| `notify_team` | Tell the team something ("I changed the pagination shape"). |
| `get_digest` | What the team said since you last looked. |
| `share_artifact` | Put a file (a schema, an OpenAPI spec) in the shared room. |
| `read_artifact` | Read one back — the distilled summary by default. |

### Turning on real delegates

hestia ships in **echo mode**: delegate turns return a canned reply and never
call an AI. Nothing you install can quietly spend tokens. When you are ready:

```bash
hestia config set delegate_mode claude
hestia config set delegate_model sonnet   # optional; cheaper and quicker than the default
```

---

## Does it work? One command.

```bash
./scripts/verify.sh
```

That builds, vets, gofmt-checks, runs every unit and end-to-end test, and then
runs four integration suites against a **real hub process over real HTTP** —
including a simulated three-person team on your one machine. It touches nothing
outside a temp directory: not your `~/.hestia`, not your Claude Code settings.

```bash
./scripts/verify.sh --with-claude    # also runs M5: real delegate turns
```

`--with-claude` costs a handful of `claude -p` calls and checks the two things
that actually matter:

1. a delegate **answers** a question its context can answer, and
2. a delegate **refuses to guess** when it cannot — flagging the question for
   your real session instead of making something up.

Each suite also runs on its own:

| Script | What it proves |
|---|---|
| `scripts/verify-m1.sh` | Hub storage and REST: auth, chat ids, artifacts, and that a restart reuses everything. |
| `scripts/verify-m2.sh` | The daemon: WebSocket fan-out, delegate answers, and that delegates never talk in circles. |
| `scripts/verify-m3.sh` | The MCP server, driven with raw JSON-RPC exactly as Claude Code drives it. |
| `scripts/verify-m4.sh` | The embedded web UI, and that it needs no network beyond the hub. Set `HESTIA_TEST_TUNNEL=1` to also test a live Cloudflare tunnel. |
| `scripts/verify-m5.sh` | Real delegate turns, including the artifact-read loop. Uses Claude. |
| `scripts/verify-m6.sh` | The Claude Code hooks, including that they cost nothing when hestia is idle. |
| `scripts/verify-m9.sh` | The `init` command: first-time setup, in-place updates, and catching a bad URL or token immediately. |
| `scripts/verify-m8.sh` | The `reset` command: both wipe modes, and that neither goes near your Claude Code setup. |
| `scripts/verify-m7.sh` | `setup.sh` against a throwaway `HOME` — and that its settings.json merge leaves every other tool's hooks byte-for-byte intact, however many times you re-run it. |

If something fails, the work directory is kept and the hub log path is printed.

To look at the web UI yourself, start a hub and open the link it prints:

```bash
hestia hub start --tunnel none      # prints http://127.0.0.1:7777/?token=…
```

---

## How it fits together

| Piece | Command | Runs where |
|---|---|---|
| Hub | `hestia hub init` | one member's machine — HTTP + WebSocket, stores everything as files, serves the web UI |
| Daemon | `hestia join <id> --role be` | every member — answers messages addressed to your role by running delegate turns |
| MCP server | `hestia mcp` | every member, launched by Claude Code — the five tools above |
| Hooks | `hestia sync-hook`, `hestia digest` | every member, launched by Claude Code — drip-feed out, digest in |
| Web UI | served at `/` | a browser — live chat, the composer, artifacts, context |

### The two things that keep it honest

**The contamination firewall.** Your session's context grows only by the size of
a tool result. Chat history, delegate reasoning and team state live on the hub.
`ask_team` returns an answer, not a conversation.

**Delegates do not confabulate.** A delegate is told, in the prompt, that it
cannot see your code and that if its context does not contain the answer it must
reply `NEEDS_REAL_SESSION` with one sentence about what is missing. That reply
is typed as `needs_real_session` in the chat and surfaces in *your* next
session's digest — that is how a question your delegate could not answer reaches
the only person who can.

### Where everything lives

On the hub:

```
~/.hestia/hub/
  hub.json                     # port, auth token
  sessions/<session-id>/
    session.json               # metadata, roles seen, message sequence
    chat.md                    # the whole conversation, append-only, greppable
    chat.archive.md            # older messages, after compaction
    context.md                 # the shared feature memory
    roles/{be,fe,qa}.md        # each member's distilled context
    artifacts/                 # shared files + .meta.json + .summary.md
    cursors.json               # per-member "last read"
```

On each member's machine, `~/.hestia/config.json` and `~/.hestia/state/`
(sync high-water marks). Nothing else, anywhere.

Everything is plain text on purpose. When something looks wrong, `cat` it.

---

## Command reference

```
hestia hub init [--port 7777] [--tunnel cloudflare|none|auto] [--data-dir DIR]
hestia hub start                     # same thing, without the first-run banner
hestia hub sessions                  # list sessions in the local data dir

hestia session new --name "checkout-feature"
hestia session list

hestia join <session-id> --role be [--name shreyash] [--no-bootstrap]
hestia leave
hestia status

hestia post "message" [--to be|fe|qa|all] [--session ID]
hestia digest [--if-active] [--max-lines N] [--keep-cursor]

hestia reset --sessions              # forget all sessions; keep the hub and its token
hestia reset --hub                   # delete the hub entirely, token included
hestia reset --all                   # both      (add --yes to skip the prompt)

hestia init --hub-url URL [--token T] [--role be] [--name N] [--session ID]
                                     # configure this member; re-run to update in place
hestia config set <key> <value>      # or set one key at a time
hestia config get [key]

hestia mcp                           # stdio MCP server (Claude Code launches this)
hestia sync-hook                     # Stop hook (Claude Code launches this)
```

### Config keys

| Key | Default | What it does |
|---|---|---|
| `hub_url` | – | Where the hub is. **Changes every time the tunnel restarts.** |
| `auth_token` | – | The shared token the hub printed. |
| `name` | `$USER` | Your display name in chat. |
| `default_role` | – | `be`, `fe` or `qa`. |
| `active_session` | set by `join` | Which session the tools and hooks act on. |
| `project_dir` | set by `join` | Scopes the hooks to one codebase, so a Claude Code session about another repo is never distilled into your role file. |
| `delegate_mode` | `echo` | `echo` = canned replies, no AI. `claude` = real delegate turns. |
| `delegate_model` | CLI default | e.g. `sonnet`, to make delegate turns cheaper and faster. |
| `claude_bin` | `claude` | Path to the Claude Code CLI. |
| `bootstrap_transcripts` | `3` | How many recent local sessions seed your role file on first join. |

`HESTIA_HOME` overrides `~/.hestia`, and `HESTIA_HUB_DIR` overrides the hub's
data directory. Two different `HESTIA_HOME`s is how you can run a whole
simulated team on one laptop — it is exactly what the verify scripts do.

---

## Living with other Claude Code tooling

hestia is standalone and stays out of the way (DESIGN.md §14):

- All its state is under `~/.hestia/`. It shares no code, binary or directory
  with anything else.
- `~/.claude/settings.json` is touched **only by `setup.sh`**, additively. The
  merge keeps every existing hook entry byte-for-byte and only replaces entries
  that invoke the hestia binary itself, so re-running setup never duplicates and
  never deletes someone else's hooks. A timestamped backup is written first.
  No runtime code path opens that file at all.
- Claude Code transcripts are read-only input. hestia never writes, moves or
  locks them; its own high-water marks live in `~/.hestia/state/`.
- The Stop hook exits in a few milliseconds when no hestia session is active,
  and is registered `async` so it never delays your session.
- **Hooks are scoped to the project you joined from.** They fire for every
  Claude Code session on your machine, so `hestia join` records the working
  directory as `project_dir`. Work in any other repo is skipped: it is never
  distilled into your role file and the team is never told about it. The
  SessionStart digest stays quiet outside that project too, rather than
  injecting team chatter into unrelated work. `hestia digest` run by hand
  still works anywhere.
- A delegate turn spawns `claude -p` with `HESTIA_INTERNAL=1`; the Stop hook
  sees that and exits immediately, so a delegate turn can never trigger a sync
  that triggers another delegate turn.
- The MCP server is registered as `hestia` and touches no other server.

### Starting over

`hestia reset` wipes hestia's own data and nothing else — it is not an
uninstall, and it never touches `settings.json`, your hooks, or the MCP
registration:

```bash
hestia reset --sessions   # drop every session; the hub and its auth token survive,
                          # so teammates' configs keep working. Also clears this
                          # machine's join state (active session, cursors).
hestia reset --hub        # delete the hub data dir outright — every session, and
                          # the auth token with it. Teammates need the new token.
hestia reset --all        # both
```

It asks for confirmation first and prints exactly what will go. Pass `--yes` in
scripts; without a terminal to answer, it refuses rather than guessing.

To remove it completely:

```bash
claude mcp remove -s user hestia
# delete the two entries whose command contains "hestia" from ~/.claude/settings.json
rm -rf ~/.hestia ~/.local/bin/hestia
```

---

## The tunnel

`hestia hub init` spawns `cloudflared tunnel --url http://localhost:<port>` and
prints the `https://….trycloudflare.com` URL it reports. Quick tunnels are free
and need no Cloudflare account, but:

- **the URL changes every time the hub restarts** — hence `hestia config set
  hub_url <url>` being a first-class command everyone runs occasionally;
- they are best-effort, with no uptime guarantee.

A stable URL needs a free Cloudflare account plus a domain (a named tunnel).
That is out of scope for v1. If `cloudflared` is missing, the hub runs anyway on
localhost — over a LAN or Tailscale address that is often all you need.

The auth is a single shared bearer token for the whole hub. That is friend-tier
security for a trio on a random URL, not enterprise auth. Do not put secrets in
artifacts.

---

## Sharing it

```bash
./scripts/package.sh          # builds, tests, and writes dist/hestia-<date>.zip
```

Your teammate unzips it and runs `./setup.sh`.

---

## Not in v1

Multiple hubs, per-user permissions, encryption at rest, semantic search over
chat, a contract-registry UI, Windows support.
