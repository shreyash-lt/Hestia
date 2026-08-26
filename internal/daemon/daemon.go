// Package daemon is the member-side process started by `hestia join`. It holds
// a WebSocket to the hub and answers messages addressed to its role by running
// delegate turns locally (DESIGN.md §3, §8.2).
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// Daemon represents one member's role inside one session.
type Daemon struct {
	Client    *hubclient.Client
	SessionID string
	Role      string
	Name      string
	Runner    distill.Runner
	Log       *log.Logger

	// Queue depth: a delegate turn takes seconds, and a trio does not generate
	// bursts. Overflow is dropped with a log line rather than blocking the
	// WebSocket reader.
	queue chan chatfmt.Message

	// answered guards against doing the same work twice after a reconnect
	// replays messages we already handled.
	answered  map[string]bool
	cursor    string
	firstJoin bool
}

// New builds a daemon. The runner decides whether delegate turns are real
// (`claude -p`) or the free echo mode used by the plumbing tests.
func New(c *hubclient.Client, cfg *config.Config, sessionID, role string, runner distill.Runner) *Daemon {
	return &Daemon{
		Client:    c,
		SessionID: sessionID,
		Role:      role,
		Name:      cfg.DisplayName(),
		Runner:    runner,
		Log:       log.New(os.Stderr, "", log.LstdFlags),
		queue:     make(chan chatfmt.Message, 64),
		answered:  map[string]bool{},
	}
}

// Run connects, catches up on anything missed, then serves until ctx ends.
// It reconnects with backoff: a Cloudflare quick tunnel drops connections, and
// a daemon that gives up on the first drop is useless in practice.
func (d *Daemon) Run(ctx context.Context) error {
	d.cursor = d.loadCursor()
	firstJoin := d.cursor == ""

	d.firstJoin = firstJoin

	worker := make(chan struct{})
	go func() {
		defer close(worker)
		d.serveQueue(ctx) // one delegate turn at a time (DESIGN.md §8.2)
	}()

	backoff := time.Second
	for ctx.Err() == nil {
		err := d.connectAndServe(ctx)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			d.Log.Printf("connection lost (%v) — reconnecting in %s", err, backoff)
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	<-worker
	return ctx.Err()
}

// connectAndServe holds one WebSocket connection for its lifetime.
func (d *Daemon) connectAndServe(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	url := d.Client.WSURL(d.SessionID, d.Role, d.Name, false)
	conn, resp, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		if resp != nil && resp.StatusCode == 401 {
			return errors.New("hub rejected the auth token (hestia config set auth_token <token>)")
		}
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8 << 20)

	d.Log.Printf("connected to %s as %s (%s), delegate mode: %s", d.SessionID, d.Role, d.Name, d.Runner.Mode())

	// Catch up over REST before trusting the live stream: anything posted
	// while we were disconnected is only in chat.md.
	if err := d.catchUp(ctx); err != nil {
		d.Log.Printf("catch-up: %v", err)
	}

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var ev hub.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			continue
		}
		switch ev.Event {
		case "message":
			var m chatfmt.Message
			if err := json.Unmarshal(ev.Data, &m); err != nil {
				continue
			}
			d.observe(m)
		case "compaction_pending":
			go d.tryCompaction(ctx)
		}
	}
}

// backlogWindow bounds how far back a first-time joiner looks for questions
// that are still waiting for it.
const backlogWindow = 50

// catchUp replays messages posted while this daemon was not connected.
//
// On a first join there is no cursor, and replaying the whole chat as if it
// were new would have the delegate answer conversations that finished days
// ago. So a first join fast-forwards to the end — except for questions
// addressed to this role that nobody has answered yet, which are exactly what
// a teammate is still waiting on.
func (d *Daemon) catchUp(ctx context.Context) error {
	if d.firstJoin {
		d.firstJoin = false
		return d.catchUpFirstJoin(ctx)
	}
	msgs, err := d.Client.Chat(ctx, d.SessionID, d.cursor)
	if err != nil {
		return err
	}
	if len(msgs) > 0 {
		d.Log.Printf("catching up on %d message(s) since %s", len(msgs), orStart(d.cursor))
	}
	for _, m := range msgs {
		d.observe(m)
	}
	return nil
}

func (d *Daemon) catchUpFirstJoin(ctx context.Context) error {
	msgs, err := d.Client.Chat(ctx, d.SessionID, "")
	if err != nil {
		return err
	}
	if len(msgs) == 0 {
		return nil
	}
	d.cursor = msgs[len(msgs)-1].ID
	d.saveCursor(d.cursor)

	window := msgs
	if len(window) > backlogWindow {
		window = window[len(window)-backlogWindow:]
	}
	replied := map[string]bool{}
	me := chatfmt.DelegateName(d.Role)
	for _, m := range msgs {
		if m.From == me && m.Re != "" {
			replied[m.Re] = true
		}
	}
	pending := 0
	for _, m := range window {
		if replied[m.ID] || !d.shouldAnswer(m) {
			continue
		}
		pending++
		select {
		case d.queue <- m:
		default:
		}
	}
	if pending > 0 {
		d.Log.Printf("first join: %d unanswered question(s) waiting for %s", pending, d.Role)
	}
	return nil
}

// observe advances the cursor and enqueues a delegate turn if the message
// warrants one.
func (d *Daemon) observe(m chatfmt.Message) {
	if seq, ok := chatfmt.ParseID(m.ID); ok {
		if cur, ok2 := chatfmt.ParseID(d.cursor); !ok2 || seq > cur {
			d.cursor = m.ID
			d.saveCursor(m.ID)
		}
	}
	if !d.shouldAnswer(m) {
		return
	}
	select {
	case d.queue <- m:
	default:
		d.Log.Printf("delegate queue full — dropping %s (it stays in chat; ask again)", m.ID)
	}
}

// serveQueue runs delegate turns strictly one at a time.
func (d *Daemon) serveQueue(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case m := <-d.queue:
			if d.answered[m.ID] {
				continue
			}
			// Marked before the turn runs, so a retry can never pay for the
			// same expensive delegate turn twice…
			d.answered[m.ID] = true
			err := d.handle(ctx, m)
			if err != nil && ctx.Err() == nil {
				d.Log.Printf("delegate turn for %s failed: %v", m.ID, err)
				err = d.postError(ctx, m, err)
			}
			// …but if nothing reached the chat at all — the hub was down for
			// both the answer and the failure notice — then this question is
			// still unanswered. Unmark it so the next reconnect picks it up
			// instead of it being silently dropped for the process's lifetime.
			if err != nil && ctx.Err() == nil {
				delete(d.answered, m.ID)
			}
		}
	}
}

// postError tells the asker that the delegate could not run, instead of
// leaving ask_team to time out in silence. It returns the posting error, so
// the caller can tell "we told them it failed" from "we could not even do
// that".
func (d *Daemon) postError(ctx context.Context, m chatfmt.Message, cause error) error {
	body := fmt.Sprintf("%s delegate could not answer: %v. Ask %s's real session.",
		strings.ToUpper(d.Role), cause, d.Name)
	_, err := d.Client.Post(ctx, d.SessionID, hub.PostMessage{
		From: chatfmt.DelegateName(d.Role), To: replyTo(m), Type: chatfmt.TypeNeedsRealSession, Re: m.ID, Body: body,
	})
	if err != nil {
		d.Log.Printf("posting the failure notice also failed: %v", err)
	}
	return err
}

// ------------------------------------------------------------- local state --

// cursorName is the last-seen message per session+role, kept under the hestia
// home — never next to the Claude Code transcripts (DESIGN.md §14.3).
func (d *Daemon) cursorName() string {
	return fmt.Sprintf("cursor-%s-%s", d.SessionID, d.Role)
}

func (d *Daemon) loadCursor() string { return config.ReadState(d.cursorName()) }

func (d *Daemon) saveCursor(id string) {
	if err := config.WriteState(d.cursorName(), id); err != nil {
		d.Log.Printf("save cursor: %v", err)
	}
}

func orStart(cursor string) string {
	if cursor == "" {
		return "the start"
	}
	return cursor
}
