package hub

import (
	"sync"
	"testing"
	"time"
)

// A client disconnecting while a message is being fanned out is the normal
// case, not an edge case: browsers close tabs, laptops sleep, tunnels drop.
// Sending to a subscriber whose channel had already been closed would panic
// and take the whole hub down with it, so hammer that exact interleaving.
func TestSubscribeUnsubscribeDoesNotRaceWithPublish(t *testing.T) {
	b := newBroker()
	const session = "brave-otter-42"

	stop := make(chan struct{})
	var publishers sync.WaitGroup
	for i := 0; i < 4; i++ {
		publishers.Add(1)
		go func() {
			defer publishers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					b.publishJSON(session, "message", map[string]string{"body": "hello"})
				}
			}
		}()
	}

	var clients sync.WaitGroup
	for i := 0; i < 200; i++ {
		clients.Add(1)
		go func(i int) {
			defer clients.Done()
			events, unsubscribe := b.subscribe(session, Member{Role: "backend"})
			// Drain a little, like a real client, then leave mid-fan-out.
			for j := 0; j < 3; j++ {
				select {
				case <-events:
				default:
				}
			}
			unsubscribe()
		}(i)
	}
	clients.Wait()
	close(stop)
	publishers.Wait()

	if got := len(b.presence(session).Members); got != 0 {
		t.Errorf("%d subscribers left registered after every client unsubscribed", got)
	}
}

// A client that never reads must not block the fan-out or grow the hub's
// memory without bound.
func TestSlowSubscriberIsDropped(t *testing.T) {
	b := newBroker()
	const session = "calm-lynx-11"
	_, unsubscribe := b.subscribe(session, Member{Role: "frontend"})
	defer unsubscribe()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			b.publishJSON(session, "message", map[string]int{"n": i})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fan-out blocked on a subscriber that never reads")
	}
}

func TestPresenceIgnoresViewers(t *testing.T) {
	b := newBroker()
	const session = "tidy-yak-30"
	_, closeDaemon := b.subscribe(session, Member{Role: "backend"})
	defer closeDaemon()
	_, closeBrowser := b.subscribe(session, Member{Role: "backend", IsViewer: true})
	defer closeBrowser()

	p := b.presence(session)
	if len(p.Roles) != 1 || p.Roles[0] != "backend" {
		t.Errorf("roles = %v, want just [be] — a browser tab is not a ember", p.Roles)
	}
	if len(p.Members) != 2 {
		t.Errorf("members = %d, want 2 (the UI should still show the viewer)", len(p.Members))
	}
	if !b.roleOnline(session, "backend") || b.roleOnline(session, "frontend") {
		t.Error("roleOnline is wrong")
	}
}
