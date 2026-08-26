package hub

import (
	"encoding/json"
	"sort"
	"sync"
	"time"
)

// Event is one hub -> client push over the WebSocket (DESIGN.md §7.2).
type Event struct {
	Event string          `json:"event"` // message | artifact | presence | hello
	Data  json.RawMessage `json:"data,omitempty"`
}

// Presence describes who is currently connected to a session.
type Presence struct {
	Roles   []string `json:"roles"`
	Members []Member `json:"members"`
}

// Member is one connected client.
type Member struct {
	Role     string    `json:"role"`
	Name     string    `json:"name,omitempty"`
	Since    time.Time `json:"since"`
	IsViewer bool      `json:"is_viewer,omitempty"` // web UI, not a daemon
}

type subscriber struct {
	member Member
	ch     chan Event
}

// broker fans out events to every client connected to a session and tracks
// presence. Presence is what lets ask_team fail fast and helpfully when the
// target role has no daemon running, instead of silently timing out.
type broker struct {
	mu   sync.Mutex
	subs map[string]map[*subscriber]struct{} // session id -> subscribers
}

func newBroker() *broker { return &broker{subs: map[string]map[*subscriber]struct{}{}} }

// subscribe registers a client and returns its event channel plus the function
// that unregisters it. The channel is closed by that function and by nothing
// else, so a reader can rely on a closed channel meaning "you are gone".
func (b *broker) subscribe(sessionID string, m Member) (<-chan Event, func()) {
	// A buffer, not an unbounded queue: a client too slow to keep up is
	// dropped rather than allowed to grow the hub's memory without bound.
	s := &subscriber{member: m, ch: make(chan Event, 64)}

	b.mu.Lock()
	if b.subs[sessionID] == nil {
		b.subs[sessionID] = map[*subscriber]struct{}{}
	}
	b.subs[sessionID][s] = struct{}{}
	b.mu.Unlock()

	b.publishPresence(sessionID)
	return s.ch, func() {
		b.mu.Lock()
		if set := b.subs[sessionID]; set != nil {
			delete(set, s)
			if len(set) == 0 {
				delete(b.subs, sessionID)
			}
		}
		// Closed while still holding the lock, so it cannot race with a
		// fan-out in progress. Publishing sends under the same lock, which is
		// only safe because that send never blocks (see publish).
		close(s.ch)
		b.mu.Unlock()

		b.publishPresence(sessionID)
	}
}

// publish delivers an event to every subscriber of a session.
//
// The send happens under the lock. That is safe only because it is a
// non-blocking send: a client too slow to keep up has its event dropped rather
// than being allowed to stall the fan-out or grow the hub's memory. It can
// always re-read the chat over REST. Holding the lock across the send is what
// makes closing a subscriber's channel on unsubscribe race-free.
func (b *broker) publish(sessionID string, ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()

	for s := range b.subs[sessionID] {
		select {
		case s.ch <- ev:
		default:
		}
	}
}

func (b *broker) publishJSON(sessionID, name string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	b.publish(sessionID, Event{Event: name, Data: raw})
}

// presence returns who is connected to a session.
func (b *broker) presence(sessionID string) Presence {
	b.mu.Lock()
	defer b.mu.Unlock()

	p := Presence{Roles: []string{}, Members: []Member{}}
	seen := map[string]bool{}
	for s := range b.subs[sessionID] {
		p.Members = append(p.Members, s.member)
		if s.member.Role != "" && !s.member.IsViewer && !seen[s.member.Role] {
			seen[s.member.Role] = true
			p.Roles = append(p.Roles, s.member.Role)
		}
	}
	sort.Strings(p.Roles)
	sort.Slice(p.Members, func(i, j int) bool { return p.Members[i].Since.Before(p.Members[j].Since) })
	return p
}

// roleOnline reports whether a daemon for the given role is connected.
func (b *broker) roleOnline(sessionID, role string) bool {
	for _, r := range b.presence(sessionID).Roles {
		if r == role {
			return true
		}
	}
	return false
}

func (b *broker) publishPresence(sessionID string) {
	b.publishJSON(sessionID, "presence", b.presence(sessionID))
}
