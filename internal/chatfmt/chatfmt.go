// Package chatfmt reads and writes chat.jsonl, the append-only team transcript
// (DESIGN.md §6.1, reworked from a bespoke block format to JSON Lines).
//
// One message per line:
//
//	{"time":"2026-08-25T10:41:02Z","id":"msg-000042","from":"backend-ember","to":"frontend","type":"answer","re":"msg-000041","body":"…"}
//
// JSON Lines rather than a custom format because it is still `cat`-able and
// now `jq`-able, appending is a single line write, and message bodies need no
// escaping — the old format had to escape any line that looked like its own
// block separator, which was a real source of corruption for markdown bodies
// containing horizontal rules.
package chatfmt

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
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
var Roles = []string{"backend", "frontend", "qa"}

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
	From string    `json:"from"` // be | backend-ember | human-shreyash
	To   string    `json:"to"`   // all | be | fe | qa
	Type Type      `json:"type"`
	Re   string    `json:"re,omitempty"` // message ID this replies to
	Body string    `json:"body"`
}

const (
	idPrefix = "msg-"
	idWidth  = 6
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

// Header renders a one-line human summary of a message, for digests and logs.
func (m Message) Header() string {
	h := fmt.Sprintf("[%s] [%s] [from:%s] [to:%s] [type:%s]",
		m.Time.UTC().Format(time.RFC3339), m.ID, m.From, m.To, m.Type)
	if m.Re != "" {
		h += " [re:" + m.Re + "]"
	}
	return h
}

// Render returns the on-disk line for a message.
func (m Message) Render() string {
	b, err := json.Marshal(m)
	if err != nil {
		// A message that cannot be marshalled would break the log; record the
		// failure rather than writing nothing and losing it silently.
		b, _ = json.Marshal(Message{
			Time: m.Time, ID: m.ID, From: m.From, To: m.To, Type: m.Type, Re: m.Re,
			Body: "(message could not be encoded: " + err.Error() + ")",
		})
	}
	return string(b) + "\n"
}

// Append writes a message to w as one JSON line.
func Append(w io.Writer, m Message) error {
	_, err := io.WriteString(w, m.Render())
	return err
}

// Parse reads a whole chat log. A malformed line is skipped rather than
// failing the read: one bad line must never make the transcript unreadable.
func Parse(r io.Reader) ([]Message, error) {
	var out []Message
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || !strings.HasPrefix(line, "{") {
			continue
		}
		var m Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		if m.ID == "" {
			continue
		}
		out = append(out, m)
	}
	return out, sc.Err()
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

// IsEmber reports whether a From field belongs to a ember agent.
func IsEmber(from string) bool { return strings.HasSuffix(from, "-ember") }

// EmberName is the From value a role's ember posts under.
func EmberName(role string) string { return role + "-ember" }

// HumanName is the From value a person posts under.
func HumanName(name string) string { return "human-" + name }
