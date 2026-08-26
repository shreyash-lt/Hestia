package chatfmt

import (
	"strings"
	"testing"
	"time"
)

func msgs() []Message {
	t0 := time.Date(2026, 8, 25, 10, 41, 2, 0, time.UTC)
	return []Message{
		{Time: t0, ID: FormatID(1), From: "human-shreyash", To: "all", Type: TypeHuman, Body: "kickoff"},
		{Time: t0.Add(time.Minute), ID: FormatID(2), From: "fe", To: "be", Type: TypeQuestion, Body: "what is the /users contract?"},
		{Time: t0.Add(2 * time.Minute), ID: FormatID(3), From: "be-delegate", To: "fe", Type: TypeAnswer, Re: FormatID(2),
			Body: "Cursor paginated:\n\n{ items: User[], next_cursor: string | null }\n\n---\n\nBreaking change landed today."},
		{Time: t0.Add(3 * time.Minute), ID: FormatID(4), From: "qa", To: "all", Type: TypeNotice, Body: ""},
	}
}

func TestRoundTrip(t *testing.T) {
	var b strings.Builder
	for _, m := range msgs() {
		if err := Append(&b, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Parse(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	want := msgs()
	if len(got) != len(want) {
		t.Fatalf("parsed %d messages, want %d\n%s", len(got), len(want), b.String())
	}
	for i := range want {
		if !got[i].Time.Equal(want[i].Time) {
			t.Errorf("msg %d time = %v, want %v", i, got[i].Time, want[i].Time)
		}
		got[i].Time = want[i].Time
		if got[i] != want[i] {
			t.Errorf("msg %d round-trip mismatch:\n got %#v\nwant %#v", i, got[i], want[i])
		}
	}
}

// A body containing a bare "---" line must not split the block in two.
func TestSeparatorInBodyIsEscaped(t *testing.T) {
	var b strings.Builder
	m := Message{Time: time.Now().UTC().Truncate(time.Second), ID: FormatID(7), From: "be", To: "all", Type: TypeChat,
		Body: "before\n---\nafter\n\\---\nliteral escape"}
	if err := Append(&b, m); err != nil {
		t.Fatal(err)
	}
	got, err := Parse(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d messages, want 1:\n%s", len(got), b.String())
	}
	if got[0].Body != m.Body {
		t.Errorf("body = %q, want %q", got[0].Body, m.Body)
	}
}

func TestParseSkipsGarbage(t *testing.T) {
	raw := "not a header at all\n---\n" + msgs()[0].Render() + "[bad] [header]\n"
	got, err := Parse(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != FormatID(1) {
		t.Fatalf("got %#v, want just msg-000001", got)
	}
}

func TestAfter(t *testing.T) {
	all := msgs()
	for _, tc := range []struct {
		cursor string
		want   int
	}{
		{"", 4}, {"garbage", 4}, {FormatID(0), 4}, {FormatID(2), 2}, {FormatID(4), 0}, {FormatID(99), 0},
	} {
		if got := len(After(all, tc.cursor)); got != tc.want {
			t.Errorf("After(%q) = %d messages, want %d", tc.cursor, got, tc.want)
		}
	}
}

func TestIDs(t *testing.T) {
	if FormatID(42) != "msg-000042" {
		t.Errorf("FormatID(42) = %q", FormatID(42))
	}
	if n, ok := ParseID("msg-000042"); !ok || n != 42 {
		t.Errorf("ParseID = %d, %v", n, ok)
	}
	if _, ok := ParseID("msg-abc"); ok {
		t.Error("ParseID accepted a non-numeric id")
	}
}

func TestNames(t *testing.T) {
	if !IsDelegate(DelegateName("be")) || IsDelegate(HumanName("shreyash")) || IsDelegate("be") {
		t.Error("delegate name detection is wrong")
	}
}
