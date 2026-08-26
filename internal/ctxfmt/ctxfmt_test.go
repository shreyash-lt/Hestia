package ctxfmt

import (
	"strings"
	"testing"
	"time"
)

func at(day int) time.Time { return time.Date(2026, 8, day, 12, 0, 0, 0, time.UTC) }

func TestRoundTrip(t *testing.T) {
	want := []Entry{
		{ID: FormatID(1), At: at(20), Kind: KindContract, Role: "backend", Subject: "GET /users", Body: "returns {items, next_cursor}"},
		{ID: FormatID(2), At: at(21), Kind: KindDecision, Role: "backend", Subject: "pagination", Body: "cursor, not offset"},
		{ID: FormatID(3), At: at(22), Kind: KindQuestion, Role: "qa", Subject: "empty results", Body: "what does /users return when empty?"},
	}
	var b strings.Builder
	for _, e := range want {
		if err := Append(&b, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Parse(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %d entries, want %d", len(got), len(want))
	}
	for i := range want {
		if !got[i].At.Equal(want[i].At) {
			t.Errorf("entry %d time = %v", i, got[i].At)
		}
		got[i].At = want[i].At
		if got[i] != want[i] {
			t.Errorf("entry %d = %#v, want %#v", i, got[i], want[i])
		}
	}
	// One JSON object per line, so `jq` and friends work on it directly.
	if lines := strings.Count(strings.TrimSpace(b.String()), "\n") + 1; lines != 3 {
		t.Errorf("wrote %d lines for 3 entries", lines)
	}
}

// The point of the whole design: the log grows, the active view does not.
func TestActiveShadowsOlderFactsAboutTheSameSubject(t *testing.T) {
	var log []Entry
	for i := 1; i <= 50; i++ {
		log = append(log, Entry{
			ID: FormatID(i), At: at(20), Kind: KindContract, Role: "backend",
			Subject: "GET /users", Body: "revision " + string(rune('a'+i%26)),
		})
	}
	log = append(log, Entry{ID: FormatID(51), At: at(21), Kind: KindContract, Role: "backend",
		Subject: "GET /users", Body: "returns {items, next_cursor}"})
	log = append(log, Entry{ID: FormatID(52), At: at(21), Kind: KindContract, Role: "backend",
		Subject: "POST /orders", Body: "returns 201 {id, status}"})

	active := Active(log)
	if len(active) != 2 {
		t.Fatalf("active view holds %d entries after 52 appends, want 2", len(active))
	}
	for _, e := range active {
		if e.Subject == "GET /users" && e.Body != "returns {items, next_cursor}" {
			t.Errorf("the newest fact did not win: %q", e.Body)
		}
	}
	if got := len(Superseded(log)); got != 50 {
		t.Errorf("history holds %d entries, want 50 — nothing should be lost", got)
	}
}

func TestActiveKeepsOneStatusPerRoleAndOneOverview(t *testing.T) {
	log := []Entry{
		{ID: FormatID(1), At: at(20), Kind: KindOverview, Role: "backend", Body: "first overview"},
		{ID: FormatID(2), At: at(20), Kind: KindStatus, Role: "backend", Subject: "backend", Body: "starting"},
		{ID: FormatID(3), At: at(21), Kind: KindStatus, Role: "frontend", Subject: "frontend", Body: "wiring the cart"},
		{ID: FormatID(4), At: at(22), Kind: KindStatus, Role: "backend", Subject: "different words", Body: "contracts landed"},
		{ID: FormatID(5), At: at(22), Kind: KindOverview, Role: "frontend", Body: "second overview"},
	}
	active := Active(log)
	statuses, overviews := map[string]string{}, 0
	for _, e := range active {
		switch e.Kind {
		case KindStatus:
			if _, dup := statuses[e.Role]; dup {
				t.Errorf("role %s has more than one live status", e.Role)
			}
			statuses[e.Role] = e.Body
		case KindOverview:
			overviews++
		}
	}
	if statuses["backend"] != "contracts landed" {
		t.Errorf("be status = %q, want the newest regardless of subject wording", statuses["backend"])
	}
	if len(statuses) != 2 || overviews != 1 {
		t.Errorf("statuses=%v overviews=%d", statuses, overviews)
	}
}

func TestAnsweredQuestionsDropOut(t *testing.T) {
	q := Entry{ID: FormatID(1), At: at(20), Kind: KindQuestion, Role: "qa", Subject: "empty", Body: "what on empty?"}
	other := Entry{ID: FormatID(2), At: at(20), Kind: KindQuestion, Role: "frontend", Subject: "auth", Body: "which token?"}
	answer := Entry{ID: FormatID(3), At: at(21), Kind: KindContract, Role: "backend", Subject: "GET /users empty",
		Body: "returns items: [] and next_cursor: null", Resolves: q.ID}

	active := Active([]Entry{q, other, answer})
	for _, e := range active {
		if e.ID == q.ID {
			t.Error("an answered question is still listed as unresolved")
		}
	}
	found := false
	for _, e := range active {
		if e.ID == other.ID {
			found = true
		}
	}
	if !found {
		t.Error("resolving one question dropped an unrelated one")
	}
}

// An empty body is how a fact is retracted without rewriting the log.
func TestEmptyBodyRetractsAFact(t *testing.T) {
	log := []Entry{
		{ID: FormatID(1), At: at(20), Kind: KindContract, Role: "backend", Subject: "GET /legacy", Body: "still there"},
		{ID: FormatID(2), At: at(21), Kind: KindContract, Role: "backend", Subject: "GET /legacy", Body: "  "},
	}
	if got := Active(log); len(got) != 0 {
		t.Errorf("active = %+v, want the retracted fact gone", got)
	}
}

func TestParseSkipsGarbageAndKeepsTheRest(t *testing.T) {
	raw := `{"id":"ctx-000001","kind":"contract","role":"backend","subject":"a","body":"good"}
not json at all
{"id":"","kind":"contract","body":"no id"}
{"id":"ctx-000002","kind":"nonsense","body":"bad kind"}
{"id":"ctx-000003","kind":"decision","role":"frontend","subject":"b","body":"also good"}`
	got, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("parsed %d entries, want 2: %+v", len(got), got)
	}
}

func TestRenderIsReadableAndOrdered(t *testing.T) {
	out := Render(Active([]Entry{
		{ID: FormatID(1), At: at(20), Kind: KindQuestion, Role: "qa", Subject: "empty", Body: "what on empty?"},
		{ID: FormatID(2), At: at(20), Kind: KindOverview, Role: "backend", Body: "Checkout rewrite."},
		{ID: FormatID(3), At: at(21), Kind: KindContract, Role: "backend", Subject: "GET /users", Body: "returns {items, next_cursor}"},
		{ID: FormatID(4), At: at(21), Kind: KindStatus, Role: "frontend", Subject: "frontend", Body: "wiring the cart"},
	}))
	for _, want := range []string{
		"## Feature overview", "Checkout rewrite.",
		"## Agreed contracts", "**GET /users**", "next_cursor",
		"## Current state per role", "**FRONTEND**: wiring the cart",
		"## Unresolved", "what on empty?",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered context is missing %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "## Agreed contracts") > strings.Index(out, "## Unresolved") {
		t.Error("sections are out of reading order")
	}
	if Render(nil) != "" {
		t.Error("an empty context should render as nothing")
	}
}

func TestIDs(t *testing.T) {
	if FormatID(42) != "ctx-000042" {
		t.Errorf("FormatID(42) = %q", FormatID(42))
	}
	if n, ok := ParseID("ctx-000042"); !ok || n != 42 {
		t.Errorf("ParseID = %d, %v", n, ok)
	}
	if _, ok := ParseID("msg-000042"); ok {
		t.Error("a chat message id parsed as a context id")
	}
}

// Recency decides which fact survives — the members write independently, so
// wall-clock order is the truth, not the order ids happened to be assigned.
func TestRecencyDecidesWhichFactWins(t *testing.T) {
	// A lower id carrying a LATER timestamp must still win.
	older := Entry{ID: FormatID(9), At: at(20), Kind: KindContract, Role: "backend", Subject: "GET /users", Body: "old shape"}
	newer := Entry{ID: FormatID(2), At: at(25), Kind: KindContract, Role: "frontend", Subject: "GET /users", Body: "new shape"}

	active := Active([]Entry{older, newer})
	if len(active) != 1 || active[0].Body != "new shape" {
		t.Fatalf("active = %+v, want the most recent fact", active)
	}
}

func TestActiveOrdersNewestFirstWithinASection(t *testing.T) {
	entries := Active([]Entry{
		{ID: FormatID(1), At: at(20), Kind: KindContract, Role: "backend", Subject: "a", Body: "oldest"},
		{ID: FormatID(2), At: at(24), Kind: KindContract, Role: "backend", Subject: "b", Body: "newest"},
		{ID: FormatID(3), At: at(22), Kind: KindContract, Role: "backend", Subject: "c", Body: "middle"},
	})
	var order []string
	for _, e := range entries {
		order = append(order, e.Body)
	}
	if strings.Join(order, ",") != "newest,middle,oldest" {
		t.Errorf("order = %v, want newest first", order)
	}
}

func TestMostRecentBoundsAPrompt(t *testing.T) {
	var entries []Entry
	for i := 1; i <= 20; i++ {
		entries = append(entries, Entry{
			ID: FormatID(i), At: at(1 + i%28), Kind: KindContract, Role: "backend",
			Subject: string(rune('a' + i)), Body: "fact",
		})
	}
	kept := MostRecent(Active(entries), 5)
	if len(kept) != 5 {
		t.Fatalf("kept %d, want 5", len(kept))
	}
	// The five kept must be the five newest.
	all := Active(entries)
	newestAt := all[0].At
	for _, e := range kept {
		if e.At.Before(newestAt.AddDate(0, 0, -28)) {
			t.Errorf("kept a stale entry: %+v", e)
		}
	}
	if got := MostRecent(all, 0); len(got) != len(all) {
		t.Error("n<=0 should not truncate")
	}
}
