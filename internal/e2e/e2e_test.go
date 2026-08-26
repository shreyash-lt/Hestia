// Package e2e wires the real hub, the real client and the real daemon
// together in-process. These tests are the fast, free version of the manual
// verification steps in DESIGN.md §13 — no Claude calls, no ports to guess,
// no sleeps longer than they need.
package e2e

import (
	"context"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/daemon"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// team is a running hub plus whatever members a test has joined.
type team struct {
	t       *testing.T
	hub     *hub.Server
	url     string
	token   string
	session hub.Session
}

func newTeam(t *testing.T) *team {
	t.Helper()
	store, err := hub.OpenStore(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := hub.New(store)
	srv.SetLogger(log.New(io.Discard, "", 0))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	tm := &team{t: t, hub: srv, url: ts.URL, token: store.Config().AuthToken}
	sess, err := tm.client("operator", "").CreateSession(context.Background(), "checkout-feature")
	if err != nil {
		t.Fatal(err)
	}
	tm.session = sess
	return tm
}

// client builds a hub client for one member, with its own HESTIA_HOME so that
// members on the same machine never share config or state.
func (tm *team) client(name, role string) *hubclient.Client {
	tm.t.Helper()
	c, err := hubclient.New(&config.Config{HubURL: tm.url, AuthToken: tm.token, Name: name, DefaultRole: role})
	if err != nil {
		tm.t.Fatal(err)
	}
	return c
}

// join starts a member daemon in echo mode and waits until the hub sees it.
func (tm *team) join(ctx context.Context, role, name string) *daemon.Daemon {
	tm.t.Helper()

	// Each member gets a private home, exactly like the HESTIA_HOME trick the
	// design prescribes for simulating a team on one machine.
	home := filepath.Join(tm.t.TempDir(), "home-"+role)
	if err := os.MkdirAll(home, 0o700); err != nil {
		tm.t.Fatal(err)
	}
	tm.t.Setenv("HESTIA_HOME", home)

	cfg := &config.Config{HubURL: tm.url, AuthToken: tm.token, Name: name, DefaultRole: role, EmberMode: "echo"}
	d := daemon.New(tm.client(name, role), cfg, tm.session.ID, role, distill.NewRunner("echo", "", "", role))
	go func() { _ = d.Run(ctx) }()

	waitFor(tm.t, 5*time.Second, "daemon "+role+" to connect", func() bool {
		return tm.hub.Online(tm.session.ID, role)
	})
	return d
}

func (tm *team) post(ctx context.Context, m hub.PostMessage) chatfmt.Message {
	tm.t.Helper()
	msg, err := tm.client("poster", "").Post(ctx, tm.session.ID, m)
	if err != nil {
		tm.t.Fatal(err)
	}
	return msg
}

func (tm *team) chat(ctx context.Context) []chatfmt.Message {
	tm.t.Helper()
	msgs, err := tm.client("reader", "").Chat(ctx, tm.session.ID, "")
	if err != nil {
		tm.t.Fatal(err)
	}
	return msgs
}

// replyTo returns the ember reply to a message, or nil if there is none yet.
func (tm *team) replyTo(ctx context.Context, id string) *chatfmt.Message {
	for _, m := range tm.chat(ctx) {
		if m.Re == id {
			return &m
		}
	}
	return nil
}

func waitFor(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", limit, what)
}

// M2: a question addressed to a role is answered by that role's ember.
func TestQuestionGetsEmberAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tm := newTeam(t)
	tm.join(ctx, "backend", "shreyash")

	q := tm.post(ctx, hub.PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "what is the /users contract?"})

	var answer *chatfmt.Message
	waitFor(t, 10*time.Second, "the be ember to answer", func() bool {
		answer = tm.replyTo(ctx, q.ID)
		return answer != nil
	})
	if answer.From != "backend-ember" {
		t.Errorf("answer came from %q, want backend-ember", answer.From)
	}
	if answer.To != "frontend" {
		t.Errorf("answer addressed to %q, want fe (back to the asker)", answer.To)
	}
	if answer.Type != chatfmt.TypeAnswer {
		t.Errorf("answer type = %q, want answer", answer.Type)
	}
	if !strings.Contains(answer.Body, "[echo from backend]") || !strings.Contains(answer.Body, "/users contract") {
		t.Errorf("echo answer = %q, want it to quote the question", answer.Body)
	}
}

// The failure mode that would sink the system: embers answering each other
// forever. An answer, a broadcast and another ember's message must all be
// inert.
func TestNoEmberEchoLoop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tm := newTeam(t)
	tm.join(ctx, "backend", "shreyash")
	tm.join(ctx, "frontend", "priya")

	q := tm.post(ctx, hub.PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "contract?"})
	waitFor(t, 10*time.Second, "the be ember to answer", func() bool { return tm.replyTo(ctx, q.ID) != nil })

	// The answer is addressed to fe, whose daemon is live. If answers
	// triggered turns, the two embers would now ping-pong.
	inert := []hub.PostMessage{
		{From: "qa", To: "all", Type: chatfmt.TypeQuestion, Body: "how is everyone doing?"},
		{From: "qa-ember", To: "backend", Type: chatfmt.TypeQuestion, Body: "ember to ember"},
		{From: "qa", To: "backend", Type: chatfmt.TypeNotice, Body: "just a notice"},
	}
	for _, m := range inert {
		tm.post(ctx, m)
	}
	time.Sleep(1500 * time.Millisecond) // long enough for any loop to be visible

	counts := map[string]int{}
	for _, m := range tm.chat(ctx) {
		counts[m.From]++
	}
	if counts["backend-ember"] != 1 {
		t.Errorf("backend-ember posted %d times, want exactly 1:\n%s", counts["backend-ember"], dump(tm.chat(ctx)))
	}
	if counts["frontend-ember"] != 0 {
		t.Errorf("frontend-ember posted %d times, want 0 — it answered an answer:\n%s", counts["frontend-ember"], dump(tm.chat(ctx)))
	}
}

// A question asked while a member is offline is answered when they join, and
// answered exactly once.
func TestCatchUpAfterJoin(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tm := newTeam(t)
	// Someone must already be in the room, otherwise the joiner starts its
	// cursor at the end of the chat and treats the backlog as history.
	tm.join(ctx, "frontend", "priya")
	q := tm.post(ctx, hub.PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "asked while be was away"})

	tm.join(ctx, "backend", "shreyash")

	var answer *chatfmt.Message
	waitFor(t, 10*time.Second, "the be ember to catch up", func() bool {
		answer = tm.replyTo(ctx, q.ID)
		return answer != nil
	})
	if !strings.Contains(answer.Body, "asked while be was away") {
		t.Errorf("catch-up answer = %q", answer.Body)
	}

	time.Sleep(500 * time.Millisecond)
	replies := 0
	for _, m := range tm.chat(ctx) {
		if m.Re == q.ID {
			replies++
		}
	}
	if replies != 1 {
		t.Errorf("question answered %d times, want exactly 1", replies)
	}
}

// A digest tells a real session what needs it, and does not repeat itself.
func TestDigestFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tm := newTeam(t)
	c := tm.client("shreyash", "backend")
	tm.post(ctx, hub.PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeNeedsRealSession, Body: "only the real BE session can confirm the retry count"})

	d, err := c.Digest(ctx, tm.session.ID, "backend", "backend", "", 15, true)
	if err != nil {
		t.Fatal(err)
	}
	if d.Pending != 1 || !strings.Contains(d.Markdown, "retry count") {
		t.Fatalf("digest = %+v", d)
	}
	d2, err := c.Digest(ctx, tm.session.ID, "backend", "backend", "", 15, true)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Count != 0 {
		t.Errorf("second digest repeated %d messages; the cursor did not advance", d2.Count)
	}
}

func dump(msgs []chatfmt.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Header() + "\n  " + strings.TrimSpace(m.Body) + "\n")
	}
	return b.String()
}
