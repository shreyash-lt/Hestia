package daemon

import (
	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

// shouldAnswer decides whether an observed message triggers a ember turn.
//
// This is the containment for the failure mode that would otherwise sink the
// whole system: two embers answering each other forever, burning both
// members' tokens. Three independent guards, any one of which breaks the loop:
//
//  1. Never answer ourselves (our role, or our own ember).
//  2. Never answer another ember at all. Embers answer humans and real
//     sessions; they never converse with each other.
//  3. Only questions get answers. An `answer`, `notice`, `artifact` or
//     `needs_real_session` message never triggers a turn — otherwise every
//     answer would produce another answer.
//
// A fourth rule keeps broadcasts cheap: only messages addressed to this role
// specifically are answered, never `to:all`. A team-wide "how's it going" must
// not spawn three ember turns.
func (d *Daemon) shouldAnswer(m chatfmt.Message) bool {
	if m.From == d.Role || m.From == chatfmt.EmberName(d.Role) {
		return false
	}
	if chatfmt.IsEmber(m.From) {
		return false
	}
	if m.To != d.Role {
		return false
	}
	switch m.Type {
	case chatfmt.TypeQuestion, chatfmt.TypeChat, chatfmt.TypeHuman:
		return true
	default:
		return false
	}
}

// replyTo picks the address for a ember's reply: back to whoever asked.
func replyTo(m chatfmt.Message) string {
	if role := senderRole(m.From); role != "" {
		return role
	}
	// A human asked (from the web UI or the CLI); the whole room should see it.
	return "all"
}

// senderRole maps a From field back to a role, if it is one.
func senderRole(from string) string {
	if chatfmt.ValidRole(from) {
		return from
	}
	if chatfmt.IsEmber(from) {
		if base := from[:len(from)-len("-ember")]; chatfmt.ValidRole(base) {
			return base
		}
	}
	return ""
}
