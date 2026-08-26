package hub

import (
	"fmt"
	"strings"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

// Digest is a compact summary of what happened since a member's cursor.
// It is built by plain formatting, not by an AI pass: the hub never calls a
// model (DESIGN.md §2.2).
type Digest struct {
	Markdown string `json:"markdown"`
	Cursor   string `json:"cursor"` // new cursor: the last message included
	Count    int    `json:"count"`
	Pending  int    `json:"pending"` // items awaiting this member's real session
}

// DigestContext is what a digest needs from outside its own message window:
// which questions this role's delegate has already dealt with, and the bodies
// of the messages being replied to.
type DigestContext struct {
	// Handled marks a question id this role's delegate has already replied to,
	// whether it answered or refused. A refusal produces its own, more useful
	// digest line, so the question must not also be listed as unanswered.
	Handled map[string]bool
	ByID    map[string]chatfmt.Message
}

// BuildDigest renders messages for one role. Items the real session must act
// on come first, because this is what a SessionStart hook shows a developer
// in the first seconds of their session.
func BuildDigest(msgs []chatfmt.Message, role string, maxLines int, dc DigestContext) Digest {
	d := Digest{Count: len(msgs)}
	if len(msgs) == 0 {
		return d
	}
	d.Cursor = msgs[len(msgs)-1].ID

	var forYou, notices, other []string
	for _, m := range msgs {
		switch {
		case needsThisSession(m, role):
			d.Pending++
			forYou = append(forYou, pendingLine(m, role, dc))
		case m.Type == chatfmt.TypeQuestion && addressed(m, role) && !dc.Handled[m.ID]:
			d.Pending++
			forYou = append(forYou, digestLine(m))
		case m.Type == chatfmt.TypeNotice || m.Type == chatfmt.TypeArtifact:
			notices = append(notices, digestLine(m))
		default:
			other = append(other, digestLine(m))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "## hestia — %d new message(s)\n", len(msgs))
	budget := maxLines
	section := func(title string, lines []string) {
		if len(lines) == 0 || budget <= 0 {
			return
		}
		fmt.Fprintf(&b, "\n**%s**\n", title)
		for _, l := range lines {
			if budget <= 0 {
				b.WriteString("- …(truncated; run `hestia digest` for the rest)\n")
				return
			}
			b.WriteString(l + "\n")
			budget--
		}
	}
	section("Needs your real session", forYou)
	section("Notices", notices)
	section("Chat", other)
	d.Markdown = b.String()
	return d
}

// needsThisSession reports whether a message is waiting on this member
// personally.
//
// The subtle case, and the reason this exists: when a delegate cannot answer,
// it replies `needs_real_session` addressed to whoever ASKED. The person who
// actually has to act is the one the delegate speaks for — so their own
// delegate's refusals must land in their digest, even though the message is
// addressed to someone else.
func needsThisSession(m chatfmt.Message, role string) bool {
	if m.Type != chatfmt.TypeNeedsRealSession {
		return false
	}
	return m.From == chatfmt.DelegateName(role) || addressed(m, role)
}

// pendingLine renders an item awaiting this member, quoting the original
// question when the refusal came from their own delegate.
func pendingLine(m chatfmt.Message, role string, dc DigestContext) string {
	if m.From != chatfmt.DelegateName(role) {
		return digestLine(m)
	}
	asked := "a teammate"
	question := oneLine(m.Body)
	if orig, ok := dc.ByID[m.Re]; ok {
		asked = orig.From
		question = oneLine(orig.Body)
	}
	return fmt.Sprintf("- [%s] your delegate could not answer %s: %q — %s",
		m.ID, asked, question, oneLine(m.Body))
}

func addressed(m chatfmt.Message, role string) bool {
	return role != "" && (m.To == role || m.To == "all")
}

func digestLine(m chatfmt.Message) string {
	return fmt.Sprintf("- [%s] %s → %s (%s): %s", m.ID, m.From, m.To, m.Type, oneLine(m.Body))
}

// oneLine flattens a message body to a single readable line. A digest is
// injected into someone's context window, so every line has to earn its place.
func oneLine(body string) string {
	body = strings.TrimSpace(body)
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = strings.TrimSpace(body[:i]) + " …"
	}
	const max = 160
	if len(body) > max {
		body = body[:max] + "…"
	}
	return body
}
