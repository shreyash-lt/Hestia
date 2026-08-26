package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeJSONL(t *testing.T, lines []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func userText(uuid, text string) map[string]any {
	return map[string]any{"type": "user", "uuid": uuid,
		"message": map[string]any{"role": "user", "content": text}}
}

func assistantBlocks(uuid string, blocks ...map[string]any) map[string]any {
	return map[string]any{"type": "assistant", "uuid": uuid,
		"message": map[string]any{"role": "assistant", "content": blocks}}
}

func TestReadExtractsOnlyHumanReadableTurns(t *testing.T) {
	path := writeJSONL(t, []map[string]any{
		{"type": "queue-operation", "operation": "enqueue", "content": "noise"},
		userText("u1", "switch /users to cursor pagination"),
		assistantBlocks("a1",
			map[string]any{"type": "thinking", "thinking": "hmm"},
			map[string]any{"type": "text", "text": "done, it returns {items, next_cursor}"},
			map[string]any{"type": "tool_use", "name": "Edit"},
		),
		{"type": "user", "uuid": "u2", "message": map[string]any{"role": "user",
			"content": []map[string]any{{"type": "tool_result", "content": "ok"}}}},
		{"type": "attachment", "uuid": "x1", "attachment": map[string]any{"type": "hook_success"}},
		userText("u3", "great\n<system-reminder>ignore this entirely</system-reminder>"),
	})

	d, err := Read(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 3 {
		t.Fatalf("extracted %d entries, want 3: %+v", len(d.Entries), d.Entries)
	}
	if d.Entries[1].Text != "done, it returns {items, next_cursor}" {
		t.Errorf("assistant text = %q (thinking or tool blocks leaked in)", d.Entries[1].Text)
	}
	if strings.Contains(d.Entries[2].Text, "system-reminder") || strings.Contains(d.Entries[2].Text, "ignore this") {
		t.Errorf("system reminders were not stripped: %q", d.Entries[2].Text)
	}
	if d.FileEdits != 1 {
		t.Errorf("FileEdits = %d, want 1", d.FileEdits)
	}
	if d.LastUUID != "u3" {
		t.Errorf("LastUUID = %q, want u3", d.LastUUID)
	}
}

// The high-water mark is what makes the Stop hook cheap on every later run.
func TestReadResumesFromMark(t *testing.T) {
	path := writeJSONL(t, []map[string]any{
		userText("u1", "first"), userText("u2", "second"), userText("u3", "third"),
	})
	d, err := Read(path, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 2 || d.Entries[0].Text != "second" {
		t.Fatalf("delta = %+v, want the two turns after u1", d.Entries)
	}

	// An unknown mark (transcript rotated) falls back to the whole file rather
	// than silently returning nothing.
	d, err = Read(path, "uuid-from-another-life")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 3 {
		t.Fatalf("unknown mark gave %d entries, want all 3", len(d.Entries))
	}
}

func TestTrivialHeuristic(t *testing.T) {
	small := Delta{Entries: make([]Entry, 4)}
	if !small.Trivial() {
		t.Error("a 4-turn delta with no edits should be trivial")
	}
	withEdit := Delta{Entries: make([]Entry, 4), FileEdits: 1}
	if withEdit.Trivial() {
		t.Error("any file edit makes a delta worth syncing")
	}
	long := Delta{Entries: make([]Entry, 12)}
	if long.Trivial() {
		t.Error("a 12-turn delta should not be trivial")
	}
}

// A truncated last line (the session is still being written) must not fail
// the read: hestia reads live transcripts.
func TestReadToleratesTruncatedLastLine(t *testing.T) {
	path := writeJSONL(t, []map[string]any{userText("u1", "hello")})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"user","uuid":"u2","mess`)
	f.Close()

	d, err := Read(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(d.Entries))
	}
}

func TestFormatKeepsTheTailWhenCapped(t *testing.T) {
	d := Delta{Entries: []Entry{{Role: "user", Text: strings.Repeat("a", 500)}, {Role: "user", Text: "THE-RECENT-BIT"}}}
	out := d.Format(200)
	if !strings.Contains(out, "THE-RECENT-BIT") {
		t.Error("capping dropped the most recent turn instead of the oldest")
	}
	if len(out) > 260 {
		t.Errorf("capped output is %d chars, want ~200 plus the elision marker", len(out))
	}
}

func TestProjectDirEncodesThePath(t *testing.T) {
	dir := ProjectDir("/Users/shreyash/dev/my_project")
	if !strings.HasSuffix(dir, "-Users-shreyash-dev-my-project") {
		t.Errorf("ProjectDir = %q", dir)
	}
}
