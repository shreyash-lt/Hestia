"""Helpers the verify scripts use to connect a working directory to the Claude
Code session that ran in it.

Kept as a file rather than inline heredocs: nesting a heredoc inside a command
substitution inside a shell function is fragile, and debugging that is not what
these tests are for.
"""
import json
import os
import sys


def binding_for(bindings_path: str, project_dir: str) -> str:
    """The Claude Code session id bound from project_dir, or ""."""
    proj = os.path.realpath(project_dir)
    if not os.path.exists(bindings_path):
        return ""
    for sid, b in json.load(open(bindings_path))["bindings"].items():
        if os.path.realpath(b.get("project_dir", "")) == proj:
            return sid
    return ""


def write_transcript(out_path: str, dest: str) -> None:
    """Synthesise a transcript carrying a session's real reply.

    Claude Code flushes its own transcript well after the process exits, so a
    scripted test cannot rely on reading it. The CONTENT here is the session's
    genuine output, so the distillation still has real material to work with.
    """
    text = open(out_path).read() if os.path.exists(out_path) else ""
    with open(dest, "w") as f:
        for i in range(6):
            f.write(json.dumps({"type": "user", "uuid": "u%d" % i,
                                "message": {"role": "user", "content": "continue"}}) + "\n")
            f.write(json.dumps({"type": "assistant", "uuid": "a%d" % i,
                                "message": {"role": "assistant", "content": [
                                    {"type": "text", "text": text},
                                    {"type": "tool_use", "name": "Edit"}]}}) + "\n")


def hook_json(session_id: str, transcript: str, cwd: str) -> str:
    return json.dumps({"session_id": session_id, "transcript_path": transcript,
                       "cwd": cwd, "hook_event_name": "Stop"})


def contributors(hub: str, token: str, session: str) -> int:
    """How many distinct Claude Code sessions contributed facts to a role.

    Counts across BOTH the role's own context and the shared memory: a fact may
    legitimately land in either, depending on whether the whole team needs it.
    """
    import urllib.request
    authors = set()
    for path in ("roles/backend/entries", "context/entries"):
        req = urllib.request.Request(
            "%s/api/v1/sessions/%s/%s" % (hub, session, path),
            headers={"Authorization": "Bearer " + token})
        with urllib.request.urlopen(req) as r:
            for e in json.load(r).get("entries", []):
                if e.get("author"):
                    authors.add(e["author"])
    return len(authors)


def bleed(hub: str, token: str, session: str, terms: str) -> int:
    """Foreign-feature terms found anywhere in a session's contexts.

    Checks the SHARED memory as well as every role context: a cross-cutting
    fact usually lands in the shared one, so checking a single role file can
    miss the bleeding it is meant to catch. Matching is on word boundaries --
    "incomplete" is a legitimate subscription status and must not count as the
    todo app's "complete".
    """
    import re
    import urllib.request

    def get(path):
        req = urllib.request.Request(
            "%s/api/v1/sessions/%s/%s" % (hub, session, path),
            headers={"Authorization": "Bearer " + token})
        with urllib.request.urlopen(req) as r:
            return json.load(r)

    paths = ["context/entries"]
    for role in ("backend", "frontend", "qa"):
        paths.append("roles/%s/entries" % role)
    pats = [(t, re.compile(r"\b%s\b" % re.escape(t), re.I))
            for t in terms.split(",") if t]
    found = 0
    for path in paths:
        try:
            entries = get(path).get("entries", [])
        except Exception:
            continue
        for e in entries:
            blob = "%s %s" % (e.get("subject", ""), e.get("body", ""))
            for term, pat in pats:
                if pat.search(blob):
                    found += 1
                    print("   BLEED in %s [%s] %s" % (path, term, e.get("subject", "")[:60]))
    return found


if __name__ == "__main__":
    cmd = sys.argv[1]
    if cmd == "binding":
        print(binding_for(sys.argv[2], sys.argv[3]))
    elif cmd == "transcript":
        write_transcript(sys.argv[2], sys.argv[3])
    elif cmd == "hook":
        print(hook_json(sys.argv[2], sys.argv[3], sys.argv[4]))
    elif cmd == "contributors":
        print(contributors(sys.argv[2], sys.argv[3], sys.argv[4]))
    elif cmd == "bleed":
        sys.exit(1 if bleed(*sys.argv[2:6]) else 0)
