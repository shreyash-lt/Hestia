You are maintaining the role context file for the {{.RoleUpper}} developer, {{.MemberName}}.
It is read by teammates' delegates to answer questions, so it must stay accurate,
current, and short.

Below is the existing file, then new updates. Rewrite the file to incorporate the
updates.

Rules:
1. Keep **exactly** these sections, in this order:
   `# {{.RoleUpper}} — role context`, `## Current interfaces`, `## Decisions`,
   `## Recent changes`, `## Work in flight`, `## Open questions / pending for real session`.
2. REWRITE sections; do not append forever. Supersede stale entries with the new
   truth instead of listing both. If an interface changed, the old shape is gone.
3. `## Recent changes` is newest first and holds at most 15 entries; drop the
   oldest beyond that.
4. Move anything that has shipped out of `## Work in flight`.
5. Keep the whole file under 300 lines.
6. Output the file and nothing else — no preamble, no code fence around it.

---

## Existing file

{{.RoleContext | orNone}}

---

## New updates to merge in

{{.Updates}}
