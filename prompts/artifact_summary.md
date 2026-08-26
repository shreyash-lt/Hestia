Summarise the artifact "{{.ArtifactName}}" for teammates' delegate agents, which
will read this summary instead of the full file when answering questions.

Description given by the uploader: {{.ArtifactDescription | orNone}}

Produce a dense reference, not prose:
- What this file is and what it governs.
- Every contract it defines: endpoints/paths, methods, request and response
  shapes, required fields, error cases, enums, or the equivalent for its format.
- Anything a consumer would get wrong without reading it.

Stay under 150 lines. Output markdown only, no preamble.

---

{{.ArtifactContent}}
