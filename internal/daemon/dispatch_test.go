package daemon

import (
	"testing"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

// The dispatch guards are what stop two delegates from answering each other
// forever, so they get their own table.
func TestShouldAnswer(t *testing.T) {
	d := &Daemon{Role: "be"}

	cases := []struct {
		name string
		msg  chatfmt.Message
		want bool
	}{
		{"question addressed to me", chatfmt.Message{From: "fe", To: "be", Type: chatfmt.TypeQuestion}, true},
		{"human asking me directly", chatfmt.Message{From: "human-shreyash", To: "be", Type: chatfmt.TypeHuman}, true},
		{"chat addressed to me", chatfmt.Message{From: "qa", To: "be", Type: chatfmt.TypeChat}, true},

		{"my own message", chatfmt.Message{From: "be", To: "be", Type: chatfmt.TypeQuestion}, false},
		{"my own delegate", chatfmt.Message{From: "be-delegate", To: "be", Type: chatfmt.TypeQuestion}, false},
		{"another delegate", chatfmt.Message{From: "fe-delegate", To: "be", Type: chatfmt.TypeQuestion}, false},
		{"addressed to someone else", chatfmt.Message{From: "fe", To: "qa", Type: chatfmt.TypeQuestion}, false},
		{"broadcast", chatfmt.Message{From: "fe", To: "all", Type: chatfmt.TypeQuestion}, false},
		{"an answer", chatfmt.Message{From: "fe", To: "be", Type: chatfmt.TypeAnswer}, false},
		{"a notice", chatfmt.Message{From: "fe", To: "be", Type: chatfmt.TypeNotice}, false},
		{"a needs_real_session flag", chatfmt.Message{From: "fe", To: "be", Type: chatfmt.TypeNeedsRealSession}, false},
		{"an artifact announcement", chatfmt.Message{From: "fe", To: "be", Type: chatfmt.TypeArtifact}, false},
	}
	for _, tc := range cases {
		if got := d.shouldAnswer(tc.msg); got != tc.want {
			t.Errorf("%s: shouldAnswer(%+v) = %v, want %v", tc.name, tc.msg, got, tc.want)
		}
	}
}

// An answer must go back to the asker, and a delegate's answer to another
// delegate's message must never be addressable back to that delegate.
func TestReplyTo(t *testing.T) {
	for _, tc := range []struct{ from, want string }{
		{"fe", "fe"},
		{"qa", "qa"},
		{"fe-delegate", "fe"},
		{"human-shreyash", "all"},
		{"mystery", "all"},
	} {
		if got := replyTo(chatfmt.Message{From: tc.from}); got != tc.want {
			t.Errorf("replyTo(from=%q) = %q, want %q", tc.from, got, tc.want)
		}
	}
}

func TestEmptyRoleFileHasAllSections(t *testing.T) {
	body := EmptyRoleFile("be")
	for _, section := range []string{
		"# BE — role context", "## Current interfaces", "## Decisions",
		"## Recent changes", "## Work in flight", "## Open questions / pending for real session",
	} {
		if !contains(body, section) {
			t.Errorf("empty role file is missing %q:\n%s", section, body)
		}
	}
	if hasContent(body) {
		t.Error("the empty skeleton must not count as content, or re-joining would never bootstrap")
	}
	if !hasContent(body + "\nGET /users -> {items, next_cursor}\n") {
		t.Error("a real line must count as content")
	}
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
