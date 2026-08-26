package hub

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
)

// maxArtifactBytes caps a single upload. Artifacts are contracts and schemas,
// not binaries; a cap keeps a stray `share_artifact ~/Downloads/foo.iso` from
// filling the operator's disk.
const maxArtifactBytes = 32 << 20 // 32 MiB

// SessionView is what GET /sessions/{id} returns: stored metadata plus live
// presence, which is not persisted.
type SessionView struct {
	Session
	Online []string `json:"online"`
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Web UI (embedded) and its health check are the only unauthenticated
	// routes; the UI asks for the token itself and calls the API with it.
	// Registered without a method so that the more specific "/api/v1/" pattern
	// wins for API paths (a method-qualified "GET /" would be ambiguous).
	mux.Handle("/", s.uiHandler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })

	api := http.NewServeMux()
	api.HandleFunc("POST /api/v1/sessions", s.handleCreateSession)
	api.HandleFunc("GET /api/v1/sessions", s.handleListSessions)
	api.HandleFunc("GET /api/v1/sessions/{id}", s.handleGetSession)
	api.HandleFunc("GET /api/v1/sessions/{id}/chat", s.handleGetChat)
	api.HandleFunc("POST /api/v1/sessions/{id}/chat", s.handlePostChat)
	api.HandleFunc("GET /api/v1/sessions/{id}/context", s.handleGetContext)
	api.HandleFunc("PUT /api/v1/sessions/{id}/context", s.handlePutContext)
	api.HandleFunc("GET /api/v1/sessions/{id}/context/entries", s.handleGetContextEntries)
	api.HandleFunc("POST /api/v1/sessions/{id}/context/entries", s.handlePostContextEntries)
	api.HandleFunc("POST /api/v1/sessions/{id}/context/compact", s.handleCompactContext)
	api.HandleFunc("GET /api/v1/sessions/{id}/roles/{role}", s.handleGetRole)
	api.HandleFunc("PUT /api/v1/sessions/{id}/roles/{role}", s.handlePutRole)
	api.HandleFunc("GET /api/v1/sessions/{id}/roles/{role}/entries", s.handleGetRoleEntries)
	api.HandleFunc("POST /api/v1/sessions/{id}/roles/{role}/entries", s.handlePostRoleEntries)
	api.HandleFunc("GET /api/v1/sessions/{id}/artifacts", s.handleListArtifacts)
	api.HandleFunc("POST /api/v1/sessions/{id}/artifacts", s.handlePostArtifact)
	api.HandleFunc("GET /api/v1/sessions/{id}/artifacts/{name}", s.handleGetArtifact)
	api.HandleFunc("GET /api/v1/sessions/{id}/digest", s.handleDigest)
	api.HandleFunc("POST /api/v1/sessions/{id}/cursors/{member}", s.handlePostCursor)
	api.HandleFunc("POST /api/v1/sessions/{id}/compaction/claim", s.handleClaimCompaction)
	api.HandleFunc("POST /api/v1/sessions/{id}/compaction/commit", s.handleCommitCompaction)
	api.HandleFunc("POST /api/v1/sessions/{id}/users", s.handleTouchUser)
	api.HandleFunc("GET /api/v1/sessions/{id}/ws", s.handleWS)

	mux.Handle("/api/v1/", s.withAuth(api))
	return s.logRequests(mux)
}

// withAuth enforces the single shared bearer token (DESIGN.md §7.2). The
// WebSocket route also accepts the token as a query parameter, because
// browsers cannot set headers on a WebSocket handshake.
func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.store.Config().AuthToken)) != 1 {
			writeErr(w, http.StatusUnauthorized, errors.New("invalid or missing auth token"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if r.URL.Path != "/healthz" {
			s.logf("%s %s (%s)", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}

// ------------------------------------------------------------- handlers ----

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	sess, err := s.store.CreateSession(body.Name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	s.logf("session created: %s (%s)", sess.ID, sess.Name)
	writeJSONResp(w, http.StatusCreated, sess)
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.store.ListSessions()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	views := make([]SessionView, 0, len(sessions))
	for _, sess := range sessions {
		views = append(views, SessionView{Session: sess, Online: s.broker.presence(sess.ID).Roles})
	}
	writeJSONResp(w, http.StatusOK, views)
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.store.GetSession(r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSONResp(w, http.StatusOK, SessionView{Session: sess, Online: s.broker.presence(sess.ID).Roles})
}

// handleTouchUser records a person's participation in a session.
func (s *Server) handleTouchUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
		Name   string `json:"name"`
		Role   string `json:"role"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if body.UserID == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("user_id is required"))
		return
	}
	if err := s.store.TouchUser(r.PathValue("id"), body.UserID, body.Name, body.Role); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleGetChat(w http.ResponseWriter, r *http.Request) {
	msgs, err := s.store.ReadChat(r.PathValue("id"), r.URL.Query().Get("after"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if msgs == nil {
		msgs = []chatfmt.Message{}
	}
	writeJSONResp(w, http.StatusOK, msgs)
}

// PostMessage is the request body for posting to chat.
type PostMessage struct {
	From string       `json:"from"`
	To   string       `json:"to"`
	Type chatfmt.Type `json:"type"`
	Re   string       `json:"re,omitempty"`
	Body string       `json:"body"`
}

func (s *Server) handlePostChat(w http.ResponseWriter, r *http.Request) {
	var body PostMessage
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	msg, err := s.PostMessage(r.PathValue("id"), body)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSONResp(w, http.StatusCreated, msg)
}

// PostMessage validates, stores and fans out one chat message. Every path
// into chat.md (REST, WebSocket, the CLI) goes through here, so validation
// and fan-out can never diverge between them.
func (s *Server) PostMessage(sessionID string, body PostMessage) (chatfmt.Message, error) {
	if body.From == "" {
		return chatfmt.Message{}, badRequest("from is required")
	}
	if body.To == "" {
		body.To = "all"
	}
	if !chatfmt.ValidTo(body.To) {
		return chatfmt.Message{}, badRequest("to must be one of all, be, fe, qa")
	}
	if body.Type == "" {
		body.Type = chatfmt.TypeChat
	}
	if !chatfmt.ValidType(body.Type) {
		return chatfmt.Message{}, badRequest("unknown message type %q", body.Type)
	}
	if strings.TrimSpace(body.Body) == "" {
		return chatfmt.Message{}, badRequest("body is required")
	}

	msg, err := s.store.AppendMessage(sessionID, chatfmt.Message{
		From: body.From, To: body.To, Type: body.Type, Re: body.Re, Body: body.Body,
	})
	if err != nil {
		return chatfmt.Message{}, err
	}
	s.broker.publishJSON(sessionID, "message", msg)

	if flagged, err := s.store.MaybeFlagCompaction(sessionID); err == nil && flagged {
		s.logf("session %s: chat passed the compaction threshold", sessionID)
		s.broker.publishJSON(sessionID, "compaction_pending", map[string]string{"session": sessionID})
	}
	return msg, nil
}

// handleGetContext renders what is true NOW, not the whole log. This is the
// endpoint embers and the UI read, and the projection is what keeps it
// small however long the team works.
func (s *Server) handleGetContext(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	active, err := s.store.ActiveContext(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	sess, err := s.store.GetSession(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	w.Header().Set("X-Hestia-Context-Version", strconv.Itoa(sess.ContextVersion))
	writeMarkdown(w, ctxfmt.Render(active))
}

// handleGetContextEntries serves the structured memory: the active view by
// default, the full log with ?all=true, for a UI that wants to show history.
func (s *Server) handleGetContextEntries(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	all, err := s.store.ContextEntries(id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	entries := ctxfmt.Active(all)
	if r.URL.Query().Get("all") == "true" {
		entries = all
	}
	if entries == nil {
		entries = []ctxfmt.Entry{}
	}
	writeJSONResp(w, http.StatusOK, map[string]any{
		"entries":    entries,
		"total":      len(all),
		"superseded": len(all) - len(ctxfmt.Active(all)),
	})
}

func (s *Server) handlePostContextEntries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Entries []ctxfmt.Entry `json:"entries"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	for i, e := range body.Entries {
		if !ctxfmt.ValidKind(e.Kind) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("entry %d: unknown kind %q", i, e.Kind))
			return
		}
		if strings.TrimSpace(e.Role) != "" && !chatfmt.ValidRole(e.Role) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("entry %d: unknown role %q", i, e.Role))
			return
		}
	}
	id := r.PathValue("id")
	added, err := s.store.AppendContextEntries(id, body.Entries)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if len(added) > 0 {
		s.broker.publishJSON(id, "context", map[string]any{"session": id, "added": len(added)})
	}
	writeJSONResp(w, http.StatusCreated, map[string]any{"entries": added})
}

func (s *Server) handleCompactContext(w http.ResponseWriter, r *http.Request) {
	dropped, err := s.store.CompactContext(r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	s.logf("session %s: dropped %d superseded context entries", r.PathValue("id"), dropped)
	writeJSONResp(w, http.StatusOK, map[string]any{"dropped": dropped})
}

func (s *Server) handlePutContext(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// No If-Match means an unconditional write (the compaction pass, which
	// already holds the compaction claim). With If-Match it is optimistic
	// concurrency: a write built on a stale read is rejected rather than
	// silently overwriting a teammate's update.
	ifVersion := -1
	if v := r.Header.Get("If-Match"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("If-Match must be a version number"))
			return
		}
		ifVersion = n
	}
	id := r.PathValue("id")
	version, err := s.store.WriteContext(id, string(body), ifVersion)
	w.Header().Set("X-Hestia-Context-Version", strconv.Itoa(version))
	if errors.Is(err, ErrVersionConflict) {
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	s.broker.publishJSON(id, "context", map[string]any{"session": id, "version": version})
	writeJSONResp(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
}

func (s *Server) handleGetRole(w http.ResponseWriter, r *http.Request) {
	body, err := s.store.ReadRole(r.PathValue("id"), r.PathValue("role"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeMarkdown(w, body)
}

func (s *Server) handlePutRole(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	id, role := r.PathValue("id"), r.PathValue("role")
	if err := s.store.WriteRole(id, role, string(body)); err != nil {
		writeStoreErr(w, err)
		return
	}
	s.broker.publishJSON(id, "role", map[string]string{"session": id, "role": role})
	writeJSONResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleGetRoleEntries(w http.ResponseWriter, r *http.Request) {
	all, err := s.store.RoleEntries(r.PathValue("id"), r.PathValue("role"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	entries := ctxfmt.Active(all)
	if r.URL.Query().Get("all") == "true" {
		entries = all
	}
	if entries == nil {
		entries = []ctxfmt.Entry{}
	}
	writeJSONResp(w, http.StatusOK, map[string]any{
		"entries": entries, "total": len(all), "superseded": len(all) - len(ctxfmt.Active(all)),
	})
}

func (s *Server) handlePostRoleEntries(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Entries []ctxfmt.Entry `json:"entries"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	for i, e := range body.Entries {
		if !ctxfmt.ValidKind(e.Kind) {
			writeErr(w, http.StatusBadRequest, fmt.Errorf("entry %d: unknown kind %q", i, e.Kind))
			return
		}
	}
	id, role := r.PathValue("id"), r.PathValue("role")
	added, err := s.store.AppendRoleEntries(id, role, body.Entries)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if len(added) > 0 {
		s.broker.publishJSON(id, "role", map[string]any{"session": id, "role": role, "added": len(added)})
	}
	writeJSONResp(w, http.StatusCreated, map[string]any{"entries": added})
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	arts, err := s.store.ListArtifacts(r.PathValue("id"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if arts == nil {
		arts = []Artifact{}
	}
	writeJSONResp(w, http.StatusOK, arts)
}

func (s *Server) handlePostArtifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("expected a multipart form: %w", err))
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("missing file field: %w", err))
		return
	}
	defer file.Close()

	content, err := io.ReadAll(io.LimitReader(file, maxArtifactBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if len(content) > maxArtifactBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("artifact exceeds %d bytes", maxArtifactBytes))
		return
	}
	name := r.FormValue("name")
	if name == "" {
		name = header.Filename
	}
	uploadedBy := r.FormValue("uploaded_by")
	if uploadedBy == "" {
		uploadedBy = "unknown"
	}

	art, err := s.store.PutArtifact(id, name, r.FormValue("description"), uploadedBy, content, r.FormValue("summary"))
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	s.broker.publishJSON(id, "artifact", art)
	writeJSONResp(w, http.StatusCreated, art)
}

func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	// Default to the distilled summary when one exists: embers should pay
	// for the summary, not the whole file (DESIGN.md §8.5).
	full := r.URL.Query().Get("full") == "true" || r.URL.Query().Get("full") == "1"
	content, meta, err := s.store.GetArtifact(r.PathValue("id"), r.PathValue("name"), !full)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Hestia-Artifact-Version", strconv.Itoa(meta.Version))
	w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(meta.Name))
	w.Write(content)
}

func (s *Server) handleDigest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q := r.URL.Query()
	member, role := q.Get("member"), q.Get("role")
	cursor := q.Get("cursor")

	if cursor == "" && member != "" {
		if cursors, err := s.store.Cursors(id); err == nil {
			cursor = cursors[member]
		}
	}
	// The whole transcript, not just the unread part: a digest needs to know
	// which questions already have an answer and what a reply refers to.
	all, err := s.store.ReadChat(id, "")
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	msgs := chatfmt.After(all, cursor)
	maxLines := 40
	if n, err := strconv.Atoi(q.Get("max_lines")); err == nil && n > 0 {
		maxLines = n
	}

	dc := DigestContext{Handled: map[string]bool{}, ByID: make(map[string]chatfmt.Message, len(all))}
	myEmber := chatfmt.EmberName(role)
	for _, m := range all {
		dc.ByID[m.ID] = m
		if m.Re != "" && m.From == myEmber {
			dc.Handled[m.Re] = true
		}
	}

	// A digest excludes the reader's own chatter — except their ember's
	// refusals, which are precisely what they need to act on.
	filtered := make([]chatfmt.Message, 0, len(msgs))
	for _, m := range msgs {
		mine := role != "" && (m.From == role || m.From == myEmber)
		if mine && m.Type != chatfmt.TypeNeedsRealSession {
			continue
		}
		filtered = append(filtered, m)
	}
	d := BuildDigest(filtered, role, maxLines, dc)
	if len(msgs) > 0 {
		// Always advance past everything read, including filtered-out messages.
		d.Cursor = msgs[len(msgs)-1].ID
	}
	if d.Cursor != "" && member != "" && q.Get("advance") != "false" {
		if err := s.store.SetCursor(id, member, d.Cursor); err != nil {
			s.logf("advance cursor for %s: %v", member, err)
		}
	}
	writeJSONResp(w, http.StatusOK, d)
}

func (s *Server) handlePostCursor(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Cursor string `json:"cursor"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := s.store.SetCursor(r.PathValue("id"), r.PathValue("member"), body.Cursor); err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSONResp(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleClaimCompaction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		By string `json:"by"`
	}
	_ = decodeJSON(r, &body)
	ok, err := s.store.ClaimCompaction(r.PathValue("id"), body.By)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	if !ok {
		writeJSONResp(w, http.StatusConflict, map[string]any{"claimed": false})
		return
	}
	msgs, err := s.store.ReadChat(r.PathValue("id"), "")
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	fold := 0
	if len(msgs) > KeepAfterCompaction {
		fold = len(msgs) - KeepAfterCompaction
	}
	writeJSONResp(w, http.StatusOK, map[string]any{"claimed": true, "fold": msgs[:fold]})
}

func (s *Server) handleCommitCompaction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		By string `json:"by"`
		// ThroughID is the last message the claimer actually distilled.
		ThroughID string `json:"through_id"`
	}
	_ = decodeJSON(r, &body)
	folded, err := s.store.CommitCompaction(r.PathValue("id"), body.By, body.ThroughID)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	s.logf("session %s: compacted %d messages into chat.archive.md", r.PathValue("id"), folded)
	writeJSONResp(w, http.StatusOK, map[string]any{"folded": folded})
}

// ------------------------------------------------------------- plumbing ----

type httpError struct {
	code int
	err  error
}

func (e httpError) Error() string { return e.err.Error() }

func badRequest(format string, args ...any) error {
	return httpError{http.StatusBadRequest, fmt.Errorf(format, args...)}
}

func decodeJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<20))
	if err := dec.Decode(v); err != nil && err != io.EOF {
		return fmt.Errorf("invalid JSON body: %w", err)
	}
	return nil
}

func readBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	return io.ReadAll(io.LimitReader(r.Body, 8<<20))
}

func writeJSONResp(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	// A write failure here means the client hung up; there is nothing useful
	// left to do with the error.
	_ = json.NewEncoder(w).Encode(v)
}

func writeMarkdown(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	io.WriteString(w, body)
}

func writeErr(w http.ResponseWriter, code int, err error) {
	writeJSONResp(w, code, map[string]string{"error": err.Error()})
}

// writeStoreErr maps storage and validation errors onto status codes.
func writeStoreErr(w http.ResponseWriter, err error) {
	var he httpError
	switch {
	case errors.As(err, &he):
		writeErr(w, he.code, he.err)
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, err)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}
