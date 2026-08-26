package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"
)

// handleWS upgrades a client connection, streams every session event to it and
// accepts chat messages on the same socket (DESIGN.md §7.2).
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if _, err := s.store.GetSession(sessionID); err != nil {
		writeStoreErr(w, err)
		return
	}
	q := r.URL.Query()
	member := Member{
		Role:     q.Get("role"),
		Name:     q.Get("name"),
		Since:    time.Now().UTC(),
		IsViewer: q.Get("viewer") == "1" || q.Get("viewer") == "true",
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The web UI is served from the hub itself, but through a tunnel the
		// Origin host differs from the Host header, so skip the check: the
		// bearer token is the actual gate.
		InsecureSkipVerify: true,
	})
	if err != nil {
		s.logf("ws accept: %v", err)
		return
	}
	defer conn.CloseNow()

	if member.Role != "" && !member.IsViewer {
		if err := s.store.TouchRole(sessionID, member.Role, member.Name, false); err != nil {
			s.logf("touch role: %v", err)
		}
		if user := q.Get("user"); user != "" {
			if err := s.store.TouchUser(sessionID, user, member.Name, member.Role); err != nil {
				s.logf("touch user: %v", err)
			}
		}
	}

	events, unsubscribe := s.broker.subscribe(sessionID, member)
	defer unsubscribe()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// Reader: client -> hub chat messages, and connection liveness.
	go func() {
		defer cancel()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				if !errors.Is(err, context.Canceled) && websocket.CloseStatus(err) == -1 {
					s.logf("ws read (%s/%s): %v", sessionID, member.Role, err)
				}
				return
			}
			var body PostMessage
			if err := json.Unmarshal(data, &body); err != nil {
				s.logf("ws message from %s: %v", member.Role, err)
				continue
			}
			if _, err := s.PostMessage(sessionID, body); err != nil {
				s.logf("ws post from %s: %v", member.Role, err)
			}
		}
	}()

	// A hello event lets a client know its own presence view immediately.
	presence, _ := json.Marshal(s.broker.presence(sessionID))
	if err := writeEvent(ctx, conn, Event{Event: "hello", Data: presence}); err != nil {
		return
	}

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if err := writeEvent(ctx, conn, ev); err != nil {
				return
			}
		case <-ping.C:
			// Keeps idle connections alive through the Cloudflare tunnel.
			pctx, cancelPing := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancelPing()
			if err != nil {
				return
			}
		}
	}
}

func writeEvent(ctx context.Context, conn *websocket.Conn, ev Event) error {
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, b)
}
