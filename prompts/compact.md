You are compacting a team chatroom's memory for the feature "{{.SessionName}}".

Below is the current shared context, then the older chat messages that are about
to be archived. Fold everything durable out of those messages into the context so
nothing important is lost when they are archived.

Rules:
1. Keep **exactly** these sections, in this order:
   `# {{.SessionName}} — shared context`, `## Feature overview`, `## Agreed contracts`,
   `## Key decisions`, `## Current state per role`, `## Unresolved`.
2. REWRITE, do not append. Supersede stale facts with newer ones.
3. Keep agreed contracts verbatim where they were stated precisely.
4. Drop chatter, greetings, and questions that were answered — keep the answer.
5. Keep the file under 400 lines.
6. Output the file and nothing else.

---

## Existing shared context

{{.Context | orNone}}

---

## Messages being archived (oldest first)

{{.RecentChat}}
