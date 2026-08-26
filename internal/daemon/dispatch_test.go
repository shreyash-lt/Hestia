package daemon

import (
	"testing"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

// The dispatch guards are what stop two embers from answering each other
// forever, so they get their own table.
func TestShouldAnswer(t *testing.T) {
	d := &Daemon{Role: "backend"}

	cases := []struct {
		name string
		msg  chatfmt.Message
		want bool
	}{
		{"question addressed to me", chatfmt.Message{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion}, true},
		{"human asking me directly", chatfmt.Message{From: "human-shreyash", To: "backend", Type: chatfmt.TypeHuman}, true},
		{"chat addressed to me", chatfmt.Message{From: "qa", To: "backend", Type: chatfmt.TypeChat}, true},

		{"my own message", chatfmt.Message{From: "backend", To: "backend", Type: chatfmt.TypeQuestion}, false},
		{"my own ember", chatfmt.Message{From: "backend-ember", To: "backend", Type: chatfmt.TypeQuestion}, false},
		{"another ember", chatfmt.Message{From: "frontend-ember", To: "backend", Type: chatfmt.TypeQuestion}, false},
		{"addressed to someone else", chatfmt.Message{From: "frontend", To: "qa", Type: chatfmt.TypeQuestion}, false},
		{"broadcast", chatfmt.Message{From: "frontend", To: "all", Type: chatfmt.TypeQuestion}, false},
		{"an answer", chatfmt.Message{From: "frontend", To: "backend", Type: chatfmt.TypeAnswer}, false},
		{"a notice", chatfmt.Message{From: "frontend", To: "backend", Type: chatfmt.TypeNotice}, false},
		{"a needs_real_session flag", chatfmt.Message{From: "frontend", To: "backend", Type: chatfmt.TypeNeedsRealSession}, false},
		{"an artifact announcement", chatfmt.Message{From: "frontend", To: "backend", Type: chatfmt.TypeArtifact}, false},
	}
	for _, tc := range cases {
		if got := d.shouldAnswer(tc.msg); got != tc.want {
			t.Errorf("%s: shouldAnswer(%+v) = %v, want %v", tc.name, tc.msg, got, tc.want)
		}
	}
}

// An answer must go back to the asker, and a ember's answer to another
// ember's message must never be addressable back to that ember.
func TestReplyTo(t *testing.T) {
	for _, tc := range []struct{ from, want string }{
		{"frontend", "frontend"},
		{"qa", "qa"},
		{"frontend-ember", "frontend"},
		{"human-shreyash", "all"},
		{"mystery", "all"},
	} {
		if got := replyTo(chatfmt.Message{From: tc.from}); got != tc.want {
			t.Errorf("replyTo(from=%q) = %q, want %q", tc.from, got, tc.want)
		}
	}
}
