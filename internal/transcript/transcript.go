// Package transcript reads Claude Code session transcripts.
//
// These files belong to Claude Code, not to hestia: they are opened read-only,
// never written, moved or locked, so other tooling reading the same files is
// unaffected (DESIGN.md §14.3).
package transcript

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Entry is one extracted human-readable turn.
type Entry struct {
	Role string // "user" or "assistant"
	Text string
	UUID string
}

// Delta is the result of reading a transcript: the turns plus cheap signals
// used to decide whether a sync is worth an AI call at all.
type Delta struct {
	Entries   []Entry
	FileEdits int    // Edit / Write / NotebookEdit tool calls seen
	LastUUID  string // high-water mark for the next read
}

// Empty reports whether there is nothing worth distilling.
func (d Delta) Empty() bool { return len(d.Entries) == 0 }

// Trivial applies the cheap pre-AI heuristic from DESIGN.md §8.3: a short
// delta with no file edits is not worth a model call.
func (d Delta) Trivial() bool { return d.FileEdits == 0 && len(d.Entries) < 10 }

// rawLine is the subset of a transcript record we care about.
type rawLine struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type contentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

// systemReminderRe strips the harness's injected reminders: they are noise in
// a teammate briefing and can be very large.
var systemReminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

var editTools = map[string]bool{"Edit": true, "Write": true, "NotebookEdit": true, "MultiEdit": true}

// Read extracts user and assistant text from a transcript JSONL file. If
// afterUUID is non-empty, only entries after that UUID are returned — this is
// how the Stop hook processes just the delta since the last sync.
func Read(path, afterUUID string) (Delta, error) {
	f, err := os.Open(path)
	if err != nil {
		return Delta{}, err
	}
	defer f.Close()

	var (
		d       Delta
		started = afterUUID == ""
		sc      = bufio.NewScanner(f)
	)
	sc.Buffer(make([]byte, 0, 256*1024), 32*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var raw rawLine
		if err := json.Unmarshal(line, &raw); err != nil {
			continue // a partially written last line must not fail the read
		}
		if raw.UUID != "" {
			d.LastUUID = raw.UUID
		}
		if !started {
			if raw.UUID == afterUUID {
				started = true
			}
			continue
		}
		if raw.Type != "user" && raw.Type != "assistant" {
			continue
		}
		text, edits := extract(raw.Message.Content)
		d.FileEdits += edits
		if text = clean(text); text != "" {
			d.Entries = append(d.Entries, Entry{Role: raw.Type, Text: text, UUID: raw.UUID})
		}
	}
	if err := sc.Err(); err != nil {
		return d, err
	}
	// An unknown afterUUID (transcript rotated or compacted away) means we have
	// no reliable delta; fall back to the whole file and let the caller's size
	// cap bound it.
	if !started {
		return Read(path, "")
	}
	return d, nil
}

// extract pulls plain text out of a content field and counts edit tool calls.
func extract(content json.RawMessage) (string, int) {
	if len(content) == 0 {
		return "", 0
	}
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s, 0
	}
	var blocks []contentBlock
	if json.Unmarshal(content, &blocks) != nil {
		return "", 0
	}
	var parts []string
	edits := 0
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "tool_use":
			if editTools[b.Name] {
				edits++
			}
		}
	}
	return strings.Join(parts, "\n"), edits
}

func clean(text string) string {
	text = systemReminderRe.ReplaceAllString(text, "")
	return strings.TrimSpace(text)
}

// Format renders entries for a prompt, newest last, capped at maxChars so a
// huge session cannot blow up the prompt.
func (d Delta) Format(maxChars int) string {
	var b strings.Builder
	for _, e := range d.Entries {
		fmt.Fprintf(&b, "### %s\n%s\n\n", e.Role, e.Text)
	}
	s := strings.TrimSpace(b.String())
	if maxChars > 0 && len(s) > maxChars {
		// Keep the tail: the most recent work is the most relevant.
		s = "…(earlier turns omitted)\n\n" + s[len(s)-maxChars:]
	}
	return s
}

// ProjectDir returns the Claude Code transcript directory for a working
// directory. Claude Code encodes the path by replacing separators with "-".
func ProjectDir(cwd string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	encoded := strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(abs)
	return filepath.Join(home, ".claude", "projects", encoded)
}

// Recent returns the n most recently modified transcripts for a working
// directory, newest first.
func Recent(cwd string, n int) ([]string, error) {
	dir := ProjectDir(cwd)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("no Claude Code transcripts for %s (looked in %s): %w", cwd, dir, err)
	}
	type file struct {
		path string
		mod  int64
	}
	var files []file
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, file{filepath.Join(dir, e.Name()), info.ModTime().UnixNano()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod > files[j].mod })
	if n > 0 && len(files) > n {
		files = files[:n]
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.path)
	}
	return out, nil
}
