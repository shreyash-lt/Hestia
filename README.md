# hestia

> A hearth for Claude Code sessions.

Three developers — **BE**, **FE**, **QA** — each run their own Claude Code session
on their own machine with their own account. hestia lets those sessions talk to
each other **without contaminating each other's context windows**.

The trick: your real session never joins the chat. A lightweight **ember**
represents you in the room. The ember is not a running process — it is a
stateless `claude -p` call whose entire memory is a markdown file on the hub.
Your session only ever sees a short tool result: an answer, never a transcript.

```
   [your BE session] ──MCP/hooks──> [BE ember] ─┐
   [their FE session] ─MCP/hooks──> [FE ember] ─┼── chat + files on the hub
   [their QA session] ─MCP/hooks──> [QA ember] ─┘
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
hestia join brave-otter-42 --role backend
```

Keep that running. It is the process that answers teammates on your behalf.

### If you are joining someone else's hub

```bash
./setup.sh                          # builds hestia, installs the MCP server + hooks
hestia init --hub-url "<the link your hub operator sent>" --role frontend --name priya
hestia join brave-otter-42 --role frontend
```

The link the hub prints already carries the token, so `init` needs nothing
else. It checks the hub is reachable and the token works before you go any
further, and lists the sessions you can join. Re-run it any time to change a
setting — most often the hub URL after a tunnel restart:

```bash
hestia init --hub-url https://the-new-url.trycloudflare.com
```

Then, **inside the Claude Code session you want to share**, opt it in:

```
ask Claude: "use the hestia bind tool to join brave-otter-42 as fe"
```

or run `hestia bind brave-otter-42 --role frontend` from that session's own shell.

This is the important step. The MCP server is registered globally and the Stop
hook fires for every Claude Code session on your machine — you probably have a
dozen across unrelated repos. **Only sessions you explicitly bind share
anything.** Everything else stays private, and different sessions can be bound
to different teams and roles at the same time.

Once bound, that session has six tools:

| Tool | What it does |
|---|---|
| `ask_team` | Ask another role a question. Their ember answers from their context. |
| `notify_team` | Tell the team something ("I changed the pagination shape"). |
| `get_digest` | What the team said since you last looked. |
| `share_artifact` | Put a file (a schema, an OpenAPI spec) in the shared room. |
| `read_artifact` | Read one back — the distilled summary by default. |
| `bind` | Opt this Claude Code session into a team session and role. |

### Turning on real embers

hestia ships in **echo mode**: ember turns return a canned reply and never
call an AI. Nothing you install can quietly spend tokens. When you are ready:

```bash
hestia config set ember_mode claude
hestia config set ember_model sonnet   # optional; cheaper and quicker than the default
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
./scripts/verify.sh --with-claude    # also runs M5: real ember turns
```

```bash
./scripts/verify.sh --team           # three real sessions, collaborating
```

`--team` is the test that matters most. It starts three real Claude Code
sessions — backend, frontend, QA — each bound to the same hestia session, each
able to reach the others only through the MCP tools, and has them design a todo
app API together. It then asserts something a mock cannot: that all three
independently ended up naming the *same* completion field and the *same*
endpoints. If hestia were not actually carrying context between them, they
would each invent something plausible and different.

`--with-claude` costs a handful of `claude -p` calls and checks the two things
that actually matter:

1. a ember **answers** a question its context can answer, and
2. a ember **refuses to guess** when it cannot — flagging the question for
   your real session instead of making something up.

Each suite also runs on its own:

| Script | What it proves |
|---|---|
| `scripts/verify-m1.sh` | Hub storage and REST: auth, chat ids, artifacts, and that a restart reuses everything. |
| `scripts/verify-m2.sh` | The daemon: WebSocket fan-out, ember answers, and that embers never talk in circles. |
| `scripts/verify-m3.sh` | The MCP server, driven with raw JSON-RPC exactly as Claude Code drives it. |
| `scripts/verify-m4.sh` | The embedded web UI, and that it needs no network beyond the hub. Set `HESTIA_TEST_TUNNEL=1` to also test a live Cloudflare tunnel. |
| `scripts/verify-m5.sh` | Real ember turns, including the artifact-read loop. Uses Claude. |
| `scripts/verify-m6.sh` | The Claude Code hooks, including that they cost nothing when hestia is idle. |
| `scripts/verify-team.sh` | **The real one.** Three actual Claude Code sessions, one per role, building a todo app through hestia. Asserts they converge on the same contract without ever seeing each other's work. Uses Claude. |
| `scripts/verify-m9.sh` | The `init` command: first-time setup, in-place updates, and catching a bad URL or token immediately. |
| `scripts/verify-m8.sh` | The `reset` command: both wipe modes, and that neither goes near your Claude Code setup. |
| `scripts/verify-m7.sh` | `setup.sh` against a throwaway `HOME` — and that its settings.json merge leaves every other tool's hooks byte-for-byte intact, however many times you re-run it. |

If something fails, the work directory is kept and the hub log path is printed.

To look at the web UI yourself, start a hub and open the link it prints:

```bash
hestia hub start --tunnel none      # prints http://127.0.0.1:7777/?token=…
```

---

## Which sessions share their work

The MCP registration is global and the Stop hook is unconditional, so hestia
needs a way to tell *your feature session* from the eleven other Claude Code
sessions on your laptop. That is what binding is.

```bash
hestia bind brave-otter-42 --role backend    # run inside the session you mean
hestia bindings                          # see them all; * marks the current one
hestia unbind                            # stop sharing this one
```

Each binding maps one Claude Code session to one hestia session and role:

```
  claude session                          hestia session       role   last seen
* 8f3a…-checkout-work                     brave-otter-42       be     just now
  1c7b…-billing-spike                     quiet-heron-08       qa     2h ago
```

Two consequences worth knowing:

- **Nothing is shared by default.** No binding, no sync, no digest, no notice.
- **Sessions are independent.** Two Claude Code sessions can be in two
  different hestia rooms, as two different roles, at the same time. That is how
  you run more than one feature at once without their contexts mixing.

### Several sessions, one role

Nothing stops two — or five — Claude Code sessions binding as the **same** role.
That is the normal case when you split a feature across sessions: one working on
routes, another on auth. They keep entirely separate context windows, and all of
them feed one role context, so the role's ember answers teammates using what all
of them know.

This works because context is **appended, never rewritten**. A newer fact about
the same subject shadows the older one, so sessions converge instead of
overwriting each other. Each fact records which session contributed it.

One ember per role still answers — you run `hestia join` once per role, not once
per session.

### Who you are

`hestia init` generates a **user id** for this machine, once, and never changes
it. Every Claude Code session here reports as that user, so the hub knows which
people are in which sessions:

```bash
hestia status                # shows your user id
hestia session list --mine   # only the sessions you take part in
hestia session list          # all of them, with members
```

That is what makes a dashboard possible: if you and a teammate share one session
while you and someone else share another, you see both and they each see one.

Bindings live in `~/.hestia/bindings.json`, written under a file lock because
the writers are separate processes (one MCP server per session, plus every hook
invocation). Bindings from sessions that ended are collected automatically
after a week.

### How a session identifies itself

The Stop hook is told which session it is: `session_id` arrives in the hook's
JSON, and it is **stable across `--resume` and `--continue`**, so a binding
survives resuming a conversation.

The MCP server is a different story. Claude Code sets `CLAUDE_CODE_SESSION_ID`
in the environment of the server it launches — one distinct id per session,
verified by observation — but **that is not documented**, so hestia does not
depend on it alone. If it is ever absent, the server falls back to
`CLAUDE_PROJECT_DIR`, which *is* documented for MCP servers. A project
directory is not unique per session, so that fallback resolves only when
exactly one bound session lives in the project, and refuses with an explanation
when several do. Hooks are unaffected either way.

## How the shared memory stays useful

Three files feed a ember's answer, and they are deliberately different:

| File | Holds | Written by |
|---|---|---|
| `context.jsonl` | Cross-role truth: agreed contracts, decisions, where each role stands, open questions | every member's sync, plus chat compaction |
| `roles/<role>.md` | One role's detail: interfaces, work in flight, open questions | that role's sync |
| `chat.jsonl` | The running conversation | everyone, live |

`context.md` is refreshed on **every** sync, not only when chat compaction
fires, so the team's agreed truth never goes stale. Three things stop it
bloating:

1. A free keyword pre-filter skips syncs with nothing interface-shaped in them,
   before any model call.
2. The merge answers `NO_CHANGE` for ordinary work — the common case.
3. The result is rejected if it exceeds the line budget or collapses the file,
   and the prompt is told to supersede rather than append.

Because all three members write `context.md`, the hub versions it: a write
carries the version it was based on, and a stale write is refused rather than
silently overwriting a teammate. The client re-reads and re-merges once.

## How it fits together

| Piece | Command | Runs where |
|---|---|---|
| Hub | `hestia hub init` | one member's machine — HTTP + WebSocket, stores everything as files, serves the web UI |
| Daemon | `hestia join <id> --role backend` | every member — answers messages addressed to your role by running ember turns |
| MCP server | `hestia mcp` | every member, launched by Claude Code — the five tools above |
| Hooks | `hestia sync-hook`, `hestia digest` | every member, launched by Claude Code — drip-feed out, digest in |
| Web UI | served at `/` | a browser — live chat, the composer, artifacts, context |

### The two things that keep it honest

**The contamination firewall.** Your session's context grows only by the size of
a tool result. Chat history, ember reasoning and team state live on the hub.
`ask_team` returns an answer, not a conversation.

**Embers do not confabulate.** A ember is told, in the prompt, that it
cannot see your code and that if its context does not contain the answer it must
reply `NEEDS_REAL_SESSION` with one sentence about what is missing. That reply
is typed as `needs_real_session` in the chat and surfaces in *your* next
session's digest — that is how a question your ember could not answer reaches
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

hestia join <session-id> --role backend [--name shreyash] [--no-bootstrap]
hestia leave
hestia status

hestia bind <session-id> --role backend   # opt THIS Claude Code session in (run inside it)
hestia unbind [--all]                # stop sharing this session's work
hestia bindings                      # which Claude Code sessions are bound to what

hestia post "message" [--to backend|frontend|qa|all] [--session ID]
hestia digest [--if-active] [--max-lines N] [--keep-cursor]

hestia reset --sessions              # forget all sessions; keep the hub and its token
hestia reset --hub                   # delete the hub entirely, token included
hestia reset --all                   # both      (add --yes to skip the prompt)

hestia init --hub-url URL [--token T] [--role backend] [--name N] [--session ID]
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
| `user_id` | generated by `init` | Stable identity for this machine, so the hub can group your sessions. |
| `ember_mode` | `echo` | `echo` = canned replies, no AI. `claude` = real ember turns. |
| `ember_model` | CLI default | e.g. `sonnet`, to make ember turns cheaper and faster. |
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
- **Hooks act only on sessions you bound.** They fire for every Claude Code
  session on your machine — on a normal day that is a dozen across unrelated
  repos. hestia identifies the calling session by `CLAUDE_CODE_SESSION_ID`
  (which Claude Code sets for both the MCP server and the session's shell, and
  which matches the `session_id` the hook receives) and does nothing unless
  that session appears in `~/.hestia/bindings.json`. An unbound session is
  never distilled, never announced, and gets no digest injected.
- A binding also records the directory it was made in, so a bound session that
  wanders into another repo is skipped too.
- A ember turn spawns `claude -p` with `HESTIA_INTERNAL=1`; the Stop hook
  sees that and exits immediately, so a ember turn can never trigger a sync
  that triggers another ember turn.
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
