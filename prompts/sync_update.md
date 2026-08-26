Below is the delta of a Claude Code session belonging to the {{.RoleUpper}} developer,
{{.MemberName}} — only what happened since the last sync.

Summarise it as **updates for teammates in other roles** who cannot see this code.
Include only things that change what a teammate would build or test against:
contracts, behaviour, decisions, new or removed capabilities, breaking changes.

Ignore: refactors with no external effect, formatting, tooling chatter, debugging
that led nowhere.

Output markdown bullets, one fact per bullet, no preamble. If there is nothing a
teammate would care about, output exactly:

NOTHING_RELEVANT

---

## Session delta

{{.Transcript}}
