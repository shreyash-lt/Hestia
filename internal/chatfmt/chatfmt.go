// Package chatfmt reads and writes chat.md, the append-only team transcript
// (DESIGN.md §6.1). The format is deliberately both machine-parseable and
// readable with `cat`:
//
//	[2026-08-25T10:41:02Z] [msg-000042] [from:be-delegate] [to:fe] [type:answer] [re:msg-000041]
//	The /users endpoint returns cursor-paginated results.
//	---
package chatfmt

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Type is the kind of a chat message.
type Type string

const (
	TypeChat             Type = "chat"
	TypeQuestion         Type = "question"
	TypeAnswer           Type = "answer"
	TypeNotice           Type = "notice"
	TypeArtifact         Type = "artifact"
	TypeNeedsRealSession Type = "needs_real_session"
	TypeHuman            Type = "human"
)

// ValidTypes lists every accepted message type.
var ValidTypes = []Type{TypeChat, TypeQuestion, TypeAnswer, TypeNotice, TypeArtifact, TypeNeedsRealSession, TypeHuman}

// ValidType reports whether t is a known message type.
func ValidType(t Type) bool {
	for _, v := range ValidTypes {
		if v == t {
			return true
		}
	}
	return false
}

// Roles are the three fixed member roles. "all" is a broadcast address.
var Roles = []string{"be", "fe", "qa"}

// ValidRole reports whether r is one of the three member roles.
func ValidRole(r string) bool {
	for _, v := range Roles {
		if v == r {
			return true
		}
	}
	return false
}

// ValidTo reports whether an address is deliverable: a role or "all".
func ValidTo(to string) bool { return to == "all" || ValidRole(to) }

// Message is one chat block.
type Message struct {
	Time time.Time `json:"time"`
	ID   string    `json:"id"`   // msg-000042, assigned by the hub
	From string    `json:"from"` // be | be-delegate | human-shreyash
	To   string    `json:"to"`   // all | be | fe | qa
	Type Type      `json:"type"`
	Re   string    `json:"re,omitempty"` // message ID this replies to
	Body string    `json:"body"`
}

const (
	sep         = "---"
	escapedSep  = `\---`
	idPrefix    = "msg-"
	idWidth     = 6
	timeLayout  = time.RFC3339
	headerParts = 5
)

// FormatID renders a sequence number as a zero-padded message ID.
func FormatID(seq int) string { return fmt.Sprintf("%s%0*d", idPrefix, idWidth, seq) }

// ParseID extracts the sequence number from a message ID.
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

var headerRe = regexp.MustCompile(`^\[([^\]]*)\] \[([^\]]*)\] \[from:([^\]]*)\] \[to:([^\]]*)\] \[type:([^\]]*)\](?: \[re:([^\]]*)\])?\s*$`)

// Header renders the single-line header of a message block.
func (m Message) Header() string {
	h := fmt.Sprintf("[%s] [%s] [from:%s] [to:%s] [type:%s]",
		m.Time.UTC().Format(timeLayout), m.ID, m.From, m.To, m.Type)
	if m.Re != "" {
		h += " [re:" + m.Re + "]"
	}
	return h
}

// Render returns the complete on-disk block for a message, separator included.
// Body lines that would collide with the block separator are escaped so that
// arbitrary markdown (including horizontal rules) round-trips exactly.
func (m Message) Render() string {
	var b strings.Builder
	b.WriteString(m.Header())
	b.WriteByte('\n')
	body := strings.TrimRight(m.Body, "\n")
	if body != "" {
		b.WriteString(escapeBody(body))
		b.WriteByte('\n')
	}
	b.WriteString(sep)
	b.WriteByte('\n')
	return b.String()
}

func escapeBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if l == sep || (strings.HasPrefix(l, `\`) && strings.TrimLeft(l, `\`) == sep) {
			lines[i] = `\` + l
		}
	}
	return strings.Join(lines, "\n")
}

func unescapeBody(body string) string {
	lines := strings.Split(body, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, `\`) && strings.TrimLeft(l, `\`) == sep {
			lines[i] = l[1:]
		}
	}
	return strings.Join(lines, "\n")
}

// Append writes a rendered message to w.
func Append(w io.Writer, m Message) error {
	_, err := io.WriteString(w, m.Render())
	return err
}

// Parse reads a whole chat.md. Malformed blocks are skipped rather than
// failing the read: a corrupt line must never make the transcript unreadable.
func Parse(r io.Reader) ([]Message, error) {
	var (
		out     []Message
		cur     *Message
		body    []string
		scanner = bufio.NewScanner(r)
	)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)

	flush := func() {
		if cur != nil {
			cur.Body = unescapeBody(strings.TrimRight(strings.Join(body, "\n"), "\n"))
			out = append(out, *cur)
			cur, body = nil, nil
		}
	}

	for scanner.Scan() {
		line := scanner.Text()
		if cur != nil && line == sep {
			flush()
			continue
		}
		if m, ok := parseHeader(line); ok {
			flush()
			cur, body = &m, nil
			continue
		}
		if cur != nil {
			body = append(body, line)
		}
	}
	flush()
	return out, scanner.Err()
}

func parseHeader(line string) (Message, bool) {
	g := headerRe.FindStringSubmatch(line)
	if g == nil {
		return Message{}, false
	}
	ts, err := time.Parse(timeLayout, g[1])
	if err != nil {
		return Message{}, false
	}
	if _, ok := ParseID(g[2]); !ok {
		return Message{}, false
	}
	return Message{Time: ts, ID: g[2], From: g[3], To: g[4], Type: Type(g[5]), Re: g[6]}, true
}

// After returns the messages that follow the given message ID. An empty or
// unparseable cursor means "everything".
func After(msgs []Message, cursor string) []Message {
	n, ok := ParseID(cursor)
	if !ok {
		return msgs
	}
	for i, m := range msgs {
		if seq, ok := ParseID(m.ID); ok && seq > n {
			return msgs[i:]
		}
	}
	return nil
}

// IsDelegate reports whether a From field belongs to a delegate agent.
func IsDelegate(from string) bool { return strings.HasSuffix(from, "-delegate") }

// DelegateName is the From value a role's delegate posts under.
func DelegateName(role string) string { return role + "-delegate" }

// HumanName is the From value a person posts under.
func HumanName(name string) string { return "human-" + name }
