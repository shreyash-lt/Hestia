// Package ctxfmt is the shared team memory: an append-only JSONL log of facts,
// and the projection that turns it into the small "what is true right now"
// view embers actually answer from.
//
// It replaces a single markdown file that an AI pass rewrote wholesale on every
// sync. That had three problems this design removes:
//
//   - Bloat. The file only ever grew, and everything in it was fed to every
//     ember on every turn. Here the LOG grows but the ACTIVE VIEW does not:
//     a newer fact about the same subject simply shadows the older one.
//   - Lost updates. Rewriting meant read-modify-write, so two members syncing
//     at once could clobber each other. Appending cannot.
//   - Trusting a model with the whole file. A bad rewrite could silently
//     delete the team's memory. A bad append is one wrong line, and the line
//     it was wrong about is still there.
//
// It is still plain text on disk, one JSON object per line: `cat` it, `jq` it,
// diff it.
package ctxfmt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kind classifies an entry. The set is deliberately tiny — a bigger taxonomy
// would just move the guesswork into choosing a kind.
type Kind string

const (
	// KindContract is something another role builds or tests against: an
	// endpoint, a payload shape, an event, a selector.
	KindContract Kind = "contract"
	// KindDecision is a choice that constrains other roles, ideally dated.
	KindDecision Kind = "decision"
	// KindStatus is where one role currently stands. One per role stays live.
	KindStatus Kind = "status"
	// KindQuestion is an open cross-role question, resolved by a later entry.
	KindQuestion Kind = "question"
	// KindOverview is the one-paragraph description of the feature itself.
	KindOverview Kind = "overview"
)

// ValidKinds lists every accepted kind.
var ValidKinds = []Kind{KindContract, KindDecision, KindStatus, KindQuestion, KindOverview}

// ValidKind reports whether k is a known kind.
func ValidKind(k Kind) bool {
	for _, v := range ValidKinds {
		if v == k {
			return true
		}
	}
	return false
}

// Scope says which context an entry belongs to.
type Scope string

const (
	// ScopeTeam is a fact every role needs: a contract, a cross-cutting decision.
	ScopeTeam Scope = "team"
	// ScopeRole is detail only this role's ember answers from.
	ScopeRole Scope = "role"
)

// Entry is one fact in the shared memory.
type Entry struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Kind Kind      `json:"kind"`
	Role string    `json:"role"` // who contributed it: be | fe | qa
	// Subject is what the entry is ABOUT — "GET /users", "pagination",
	// "auth". It is the whole trick: a later entry with the same kind and
	// subject supersedes the earlier one, so superseding is computed rather
	// than asked of a model.
	Subject string `json:"subject"`
	Body    string `json:"body"`
	// Resolves marks a question answered by this entry.
	Resolves string `json:"resolves,omitempty"`
	// Scope routes the entry: ScopeTeam facts go to the shared memory every
	// role reads, ScopeRole facts to that role's own context. It is stored as
	// well as used, so a log line explains itself.
	Scope Scope `json:"scope,omitempty"`
	// Author is the Claude Code session that contributed the entry. Several
	// sessions can work as the same role, so the role alone no longer says
	// where a fact came from.
	Author string `json:"author,omitempty"`
}

const (
	idPrefix = "ctx-"
	idWidth  = 6
)

// FormatID renders a sequence number as an entry id.
func FormatID(seq int) string { return fmt.Sprintf("%s%0*d", idPrefix, idWidth, seq) }

// ParseID extracts the sequence number from an entry id.
func ParseID(id string) (int, bool) {
	if !strings.HasPrefix(id, idPrefix) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(id, idPrefix))
	if err != nil {
		return 0, false
	}
	return n, true
}

// key is what two entries must share for the newer to shadow the older.
func (e Entry) key() string {
	subject := strings.ToLower(strings.TrimSpace(e.Subject))
	if e.Kind == KindStatus {
		// One live status per role, whatever it is called.
		return string(e.Kind) + "\x00" + e.Role
	}
	if e.Kind == KindOverview {
		return string(e.Kind) // exactly one overview
	}
	return string(e.Kind) + "\x00" + subject
}

// Append writes one entry as a JSON line.
func Append(w io.Writer, e Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// Parse reads a whole context.jsonl. A malformed line is skipped rather than
// failing the read: one bad line must never make the memory unreadable.
func Parse(r io.Reader) ([]Entry, error) {
	var out []Entry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.ID == "" || !ValidKind(e.Kind) {
			continue
		}
		out = append(out, e)
	}
	return out, sc.Err()
}

// Active folds the log into what is true now: for each subject the newest
// entry wins, and answered questions drop out entirely.
//
// This is what bounds the ember prompt. The log may hold a thousand entries
// about an endpoint that changed a thousand times; the active view holds one.
func Active(entries []Entry) []Entry {
	newest := map[string]Entry{}
	resolved := map[string]bool{}
	for _, e := range entries {
		if e.Resolves != "" {
			resolved[e.Resolves] = true
		}
		prev, seen := newest[e.key()]
		if !seen || newerThan(e, prev) {
			newest[e.key()] = e
		}
	}
	out := make([]Entry, 0, len(newest))
	for _, e := range newest {
		if e.Kind == KindQuestion && resolved[e.ID] {
			continue
		}
		if strings.TrimSpace(e.Body) == "" {
			continue // an empty body is a deletion
		}
		out = append(out, e)
	}
	sortEntries(out)
	return out
}

// Superseded returns the entries the active view shadows — the history, for a
// UI that wants to show what a fact used to be.
func Superseded(entries []Entry) []Entry {
	active := map[string]bool{}
	for _, e := range Active(entries) {
		active[e.ID] = true
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		if !active[e.ID] {
			out = append(out, e)
		}
	}
	sortEntries(out)
	return out
}

// newerThan decides which of two facts about the same subject survives.
//
// Wall-clock time first, because the members write independently and the fact
// stated most recently is the one that is true. The id breaks ties, since two
// entries can share a timestamp at second resolution.
func newerThan(a, b Entry) bool {
	if !a.At.Equal(b.At) {
		return a.At.After(b.At)
	}
	return sequenceOf(a) >= sequenceOf(b)
}

func sequenceOf(e Entry) int {
	if n, ok := ParseID(e.ID); ok {
		return n
	}
	return 0
}

// sortEntries orders for reading: kinds in the order a person wants them, then
// newest first within a kind.
func sortEntries(entries []Entry) {
	rank := map[Kind]int{KindOverview: 0, KindContract: 1, KindDecision: 2, KindStatus: 3, KindQuestion: 4}
	sort.SliceStable(entries, func(i, j int) bool {
		if rank[entries[i].Kind] != rank[entries[j].Kind] {
			return rank[entries[i].Kind] < rank[entries[j].Kind]
		}
		// Newest first inside a section: a ember reading top-down, and a
		// prompt truncated from the bottom, both get the current facts.
		return newerThan(entries[i], entries[j])
	})
}

// MostRecent returns at most n entries, newest first, for a prompt that must
// stay small. Sections are preserved by Render; this only bounds volume.
func MostRecent(entries []Entry, n int) []Entry {
	if n <= 0 || len(entries) <= n {
		return entries
	}
	byTime := append([]Entry(nil), entries...)
	sort.SliceStable(byTime, func(i, j int) bool { return newerThan(byTime[i], byTime[j]) })
	kept := byTime[:n]
	sortEntries(kept)
	return kept
}

// Render turns entries into the markdown a ember prompt (or a human) reads.
// The projection is what keeps this short no matter how long the log gets.
func Render(entries []Entry) string {
	if len(entries) == 0 {
		return ""
	}
	headings := []struct {
		kind  Kind
		title string
	}{
		{KindOverview, "Feature overview"},
		{KindContract, "Agreed contracts"},
		{KindDecision, "Key decisions"},
		{KindStatus, "Current state per role"},
		{KindQuestion, "Unresolved"},
	}
	var b strings.Builder
	for _, h := range headings {
		var section []Entry
		for _, e := range entries {
			if e.Kind == h.kind {
				section = append(section, e)
			}
		}
		if len(section) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s\n", h.title)
		for _, e := range section {
			b.WriteString(renderEntry(e))
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func renderEntry(e Entry) string {
	body := strings.TrimSpace(e.Body)
	switch e.Kind {
	case KindOverview:
		return body + "\n"
	case KindStatus:
		return fmt.Sprintf("- **%s**: %s\n", strings.ToUpper(e.Role), body)
	default:
		prefix := ""
		if e.Subject != "" {
			prefix = "**" + e.Subject + "** — "
		}
		return fmt.Sprintf("- %s%s _(%s, %s)_\n", prefix, body, strings.ToUpper(e.Role), e.At.Format("2006-01-02"))
	}
}
