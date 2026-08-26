package hooks

import (
	"context"
	"strings"
	"testing"

	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
)

// The shared memory is updated on every sync, so the free pre-filter is what
// keeps that affordable: ordinary implementation work must not reach a model.
func TestLooksTeamRelevant(t *testing.T) {
	for _, tc := range []struct {
		updates string
		want    bool
	}{
		{"- `GET /users` now returns `{items, next_cursor}`", true},
		{"- decided to drop offset pagination", true},
		{"- renamed the response field `total` to `count`", true},
		{"- added a status code 429 for rate limits", true},
		{"", false},
		{"   \n  ", false},
		{"- tidied up variable names in the helper", false},
		{"- split a long function into two", false},
	} {
		if got := looksTeamRelevant(tc.updates); got != tc.want {
			t.Errorf("looksTeamRelevant(%q) = %v, want %v", tc.updates, got, tc.want)
		}
	}
}

// A context pass emits JSON lines. Models wrap output in fences and prose, so
// parsing keeps what is valid and drops the rest rather than failing.
func TestParseEntries(t *testing.T) {
	out := "Here are the entries:\n" +
		"```\n" +
		`{"scope":"team","kind":"contract","subject":"GET /users","body":"returns {items, next_cursor}"}` + "\n" +
		`{"kind":"decision","subject":"pagination","body":"cursor, not offset"}` + "\n" +
		"not json at all\n" +
		`{"kind":"nonsense","subject":"x","body":"bad kind"}` + "\n" +
		`{"kind":"contract","body":"no subject"}` + "\n" +
		"```\n"

	got := parseEntries(out, "backend", "cs-1")
	if len(got) != 2 {
		t.Fatalf("parsed %d entries, want 2: %+v", len(got), got)
	}
	if got[0].Kind != ctxfmt.KindContract || got[0].Subject != "GET /users" {
		t.Errorf("first entry = %+v", got[0])
	}
	for _, e := range got {
		if e.Role != "backend" {
			t.Errorf("entry attributed to %q, want the syncing role", e.Role)
		}
		if e.ID != "" {
			t.Errorf("entry carries id %q; the hub assigns ids", e.ID)
		}
	}
}

func TestParseEntriesNothingRelevant(t *testing.T) {
	for _, out := range []string{"NOTHING_RELEVANT", "  NOTHING_RELEVANT  ", "", "   "} {
		if got := parseEntries(out, "backend", "cs-1"); len(got) != 0 {
			t.Errorf("parseEntries(%q) returned %d entries", out, len(got))
		}
	}
}

// A sync describes one role's position once; extra status lines are noise.
func TestParseEntriesKeepsOneStatusAndCapsTheRest(t *testing.T) {
	var lines []string
	for i := 0; i < 3; i++ {
		lines = append(lines, `{"kind":"status","subject":"backend","body":"working"}`)
	}
	for i := 0; i < 12; i++ {
		lines = append(lines, `{"kind":"contract","subject":"e`+string(rune('a'+i))+`","body":"x"}`)
	}
	got := parseEntries(strings.Join(lines, "\n"), "backend", "cs-1")
	if len(got) > maxEntriesPerSync {
		t.Errorf("kept %d entries, cap is %d", len(got), maxEntriesPerSync)
	}
	statuses := 0
	for _, e := range got {
		if e.Kind == ctxfmt.KindStatus {
			statuses++
		}
	}
	if statuses > 1 {
		t.Errorf("kept %d status entries, want at most 1", statuses)
	}
}

// Work with nothing team-relevant must not cost a model call at all.
// Ordinary work still produces ROLE facts — only the shared memory is
// reserved for what every role needs.
func TestRecordFactsKeepsOrdinaryWorkOutOfSharedMemory(t *testing.T) {
	f := newSyncFixture(t)
	runner := runnerFnNew(func(string) (string, error) {
		return `{"scope":"role","kind":"status","subject":"backend","body":"refactoring the store"}`, nil
	})
	s := &Syncer{Config: f.cfg, Client: f.client, Runner: runner, Session: f.session.ID, Role: "backend"}

	team, role, err := s.recordFacts(context.Background(), "- split a long function into two")
	if err != nil {
		t.Fatal(err)
	}
	if team != 0 {
		t.Errorf("%d role-only fact(s) leaked into the shared memory", team)
	}
	if role == 0 {
		t.Error("the role's own context should still have recorded it")
	}
}

// The end-to-end shape: a contract change becomes an entry on the hub, and a
// later change to the SAME subject shadows it instead of piling up.
func TestContextMergeAppendsAndSupersedes(t *testing.T) {
	f := newSyncFixture(t)
	ctx := context.Background()

	first := runnerFnNew(func(string) (string, error) {
		return `{"scope":"team","kind":"contract","subject":"GET /users","body":"returns a plain array"}`, nil
	})
	s := &Syncer{Config: f.cfg, Client: f.client, Runner: first, Session: f.session.ID, Role: "backend"}
	if team, _, err := s.recordFacts(ctx, "- `GET /users` returns an array"); err != nil || team == 0 {
		t.Fatal("the first contract was not recorded")
	}

	second := runnerFnNew(func(prompt string) (string, error) {
		// The pass must be shown what the team already knows.
		if !strings.Contains(prompt, "plain array") {
			t.Error("the context pass was not given the existing memory")
		}
		return `{"scope":"team","kind":"contract","subject":"GET /users","body":"returns {items, next_cursor}"}`, nil
	})
	s.Runner = second
	if team, _, err := s.recordFacts(ctx, "- `GET /users` is now cursor paginated"); err != nil || team == 0 {
		t.Fatal("the changed contract was not recorded")
	}

	active, err := f.client.ContextEntries(ctx, f.session.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 {
		t.Fatalf("active memory holds %d entries after two facts about one subject, want 1: %+v", len(active), active)
	}
	if !strings.Contains(active[0].Body, "next_cursor") {
		t.Errorf("the newest fact did not win: %q", active[0].Body)
	}
	all, err := f.client.ContextEntries(ctx, f.session.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Errorf("the log holds %d entries, want both kept as history", len(all))
	}
}

// runnerFn is a distill.Runner backed by a closure, counting invocations.
type runnerFn struct {
	fn    func(string) (string, error)
	calls int
}

func runnerFnNew(fn func(string) (string, error)) *runnerFn { return &runnerFn{fn: fn} }

func (r *runnerFn) Mode() string { return "claude" }

func (r *runnerFn) Run(_ context.Context, prompt string) (string, error) {
	r.calls++
	return r.fn(prompt)
}
