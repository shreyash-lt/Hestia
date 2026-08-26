You are preparing a briefing about this codebase's recent work for TEAMMATES in
other roles (BE, FE, QA) who cannot see your code.

Below is a condensed log of recent Claude Code sessions belonging to the {{.RoleUpper}}
developer, {{.MemberName}}.

Extract what teammates need in order to work against this person's code:
audience-facing behaviour and contracts over implementation internals. Prefer
concrete signatures, endpoints, payload shapes and decisions over narrative.

Output **exactly** this section structure, in markdown, with no preamble and no
closing commentary. Leave a section's body as "_nothing yet_" if the log has
nothing for it. Never invent anything that is not in the log.

# {{.RoleUpper}} — role context

## Current interfaces
<contracts and behaviour as they matter to teammates: endpoints, function
signatures, payload shapes, events, selectors — whatever this role exposes>

## Decisions
<decisions with dates where the log gives them>

## Recent changes
<newest first, one line each>

## Work in flight
<what is being built right now and is not finished>

## Open questions / pending for real session
<anything unresolved that a teammate might ask about>

---

## Session log

{{.Transcript}}
