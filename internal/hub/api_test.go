package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

type testHub struct {
	*Server
	http  *httptest.Server
	token string
}

func newTestHub(t *testing.T) *testHub {
	t.Helper()
	store, err := OpenStore(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(store)
	srv.SetLogger(log.New(io.Discard, "", 0))
	ts := httptest.NewServer(srv.routes())
	t.Cleanup(ts.Close)
	return &testHub{Server: srv, http: ts, token: store.Config().AuthToken}
}

func (h *testHub) req(t *testing.T, method, path string, body io.Reader, contentType string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, h.http.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := h.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func (h *testHub) json(t *testing.T, method, path string, in, out any) *http.Response {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	resp := h.req(t, method, path, body, "application/json")
	if out != nil && resp.StatusCode < 300 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return resp
}

func (h *testHub) newSession(t *testing.T) Session {
	t.Helper()
	var sess Session
	resp := h.json(t, http.MethodPost, "/api/v1/sessions", map[string]string{"name": "checkout"}, &sess)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session: status %d", resp.StatusCode)
	}
	return sess
}

func TestAuthRequired(t *testing.T) {
	h := newTestHub(t)

	resp, err := http.Get(h.http.URL + "/api/v1/sessions")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: status %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, h.http.URL+"/api/v1/sessions", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err = h.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: status %d, want 401", resp.StatusCode)
	}

	if resp := h.req(t, http.MethodGet, "/api/v1/sessions", nil, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("correct token: status %d, want 200", resp.StatusCode)
	}
	// The UI itself is unauthenticated; it prompts for the token in-browser.
	resp, err = http.Get(h.http.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("web UI: status %d, want 200", resp.StatusCode)
	}
}

func TestChatEndpoints(t *testing.T) {
	h := newTestHub(t)
	sess := h.newSession(t)

	var posted chatfmt.Message
	resp := h.json(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat",
		PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "what is the /users contract?"}, &posted)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("post chat: status %d", resp.StatusCode)
	}
	if posted.ID != chatfmt.FormatID(1) {
		t.Fatalf("assigned id = %q", posted.ID)
	}

	var msgs []chatfmt.Message
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/chat", nil, &msgs)
	if len(msgs) != 1 || msgs[0].Body != "what is the /users contract?" {
		t.Fatalf("chat = %#v", msgs)
	}

	msgs = nil
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/chat?after="+posted.ID, nil, &msgs)
	if len(msgs) != 0 {
		t.Fatalf("after cursor: got %d messages, want 0", len(msgs))
	}

	for _, bad := range []PostMessage{
		{From: "", To: "backend", Body: "x"},
		{From: "frontend", To: "pm", Body: "x"},
		{From: "frontend", To: "backend", Type: "gossip", Body: "x"},
		{From: "frontend", To: "backend", Body: "   "},
	} {
		if resp := h.json(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat", bad, nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("invalid post %+v: status %d, want 400", bad, resp.StatusCode)
		}
	}
	if resp := h.json(t, http.MethodGet, "/api/v1/sessions/nope/chat", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session: status %d, want 404", resp.StatusCode)
	}
}

func TestRoleContextAndDigestEndpoints(t *testing.T) {
	h := newTestHub(t)
	sess := h.newSession(t)

	body := "# BE — role context\n## Current interfaces\nGET /users -> {items, next_cursor}\n"
	if resp := h.req(t, http.MethodPut, "/api/v1/sessions/"+sess.ID+"/roles/backend", strings.NewReader(body), "text/markdown"); resp.StatusCode != http.StatusOK {
		t.Fatalf("put role: status %d", resp.StatusCode)
	}
	// A role's context is a projection over entries now, so PUT round-trips
	// through an overview entry rather than storing the bytes verbatim.
	resp := h.req(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/roles/backend", nil, "")
	got, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(got), "GET /users -> {items, next_cursor}") {
		t.Errorf("role context = %q, want it to contain what was written", got)
	}
	if resp := h.req(t, http.MethodPut, "/api/v1/sessions/"+sess.ID+"/roles/pm", strings.NewReader("x"), "text/markdown"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown role: status %d, want 404", resp.StatusCode)
	}

	if resp := h.req(t, http.MethodPut, "/api/v1/sessions/"+sess.ID+"/context", strings.NewReader("# Feature overview\ncheckout\n"), "text/markdown"); resp.StatusCode != http.StatusOK {
		t.Fatalf("put context: status %d", resp.StatusCode)
	}
	resp = h.req(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/context", nil, "")
	if got, _ := io.ReadAll(resp.Body); !strings.Contains(string(got), "checkout") {
		t.Errorf("context = %q", got)
	}

	// Digest: excludes the reader's own messages, surfaces what needs a human.
	for _, m := range []PostMessage{
		{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "mine, should not appear"},
		{From: "frontend", To: "backend", Type: chatfmt.TypeNeedsRealSession, Body: "need the real BE session to check line 40"},
		{From: "qa", To: "all", Type: chatfmt.TypeNotice, Body: "QA: added a regression suite"},
	} {
		h.json(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat", m, nil)
	}
	var d Digest
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/digest?member=backend&role=backend", nil, &d)
	if strings.Contains(d.Markdown, "should not appear") {
		t.Error("digest echoes the reader's own messages back at them")
	}
	if d.Pending != 1 || !strings.Contains(d.Markdown, "line 40") {
		t.Errorf("digest missed the needs_real_session item:\n%s", d.Markdown)
	}
	if !strings.Contains(d.Markdown, "regression suite") {
		t.Errorf("digest missed the notice:\n%s", d.Markdown)
	}

	// The cursor advanced, so a second digest is empty.
	var d2 Digest
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/digest?member=backend&role=backend", nil, &d2)
	if d2.Count != 0 {
		t.Errorf("second digest returned %d messages, want 0 (cursor did not advance)", d2.Count)
	}
}

func TestArtifactEndpoints(t *testing.T) {
	h := newTestHub(t)
	sess := h.newSession(t)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("description", "the API contract")
	mw.WriteField("uploaded_by", "backend")
	mw.WriteField("summary", "one endpoint: GET /users")
	fw, _ := mw.CreateFormFile("file", "openapi.yaml")
	fw.Write([]byte("openapi: 3.1.0\n"))
	mw.Close()

	var art Artifact
	resp := h.req(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/artifacts", &buf, mw.FormDataContentType())
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload: status %d: %s", resp.StatusCode, b)
	}
	json.NewDecoder(resp.Body).Decode(&art)
	if art.Name != "openapi.yaml" || art.Version != 1 {
		t.Fatalf("artifact = %+v", art)
	}

	var index []Artifact
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/artifacts", nil, &index)
	if len(index) != 1 || index[0].Description != "the API contract" {
		t.Fatalf("index = %+v", index)
	}

	// Default download is the summary; ?full=true is the real file.
	resp = h.req(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/artifacts/openapi.yaml", nil, "")
	if got, _ := io.ReadAll(resp.Body); string(got) != "one endpoint: GET /users" {
		t.Errorf("default download = %q, want the summary", got)
	}
	resp = h.req(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/artifacts/openapi.yaml?full=true", nil, "")
	if got, _ := io.ReadAll(resp.Body); string(got) != "openapi: 3.1.0\n" {
		t.Errorf("full download = %q", got)
	}
	if resp := h.req(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/artifacts/missing.yaml", nil, ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing artifact: status %d, want 404", resp.StatusCode)
	}
}

// A message posted over REST must reach every WebSocket client, and presence
// must reflect who is connected.
func TestWebSocketFanoutAndPresence(t *testing.T) {
	h := newTestHub(t)
	sess := h.newSession(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsURL := strings.Replace(h.http.URL, "http://", "ws://", 1) +
		"/api/v1/sessions/" + sess.ID + "/ws?role=backend&name=shreyash&token=" + h.token
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	if ev := readEvent(t, ctx, conn); ev.Event != "hello" {
		t.Fatalf("first event = %q, want hello", ev.Event)
	}
	// Presence is what lets ask_team fail fast when nobody is home.
	deadline := time.Now().Add(2 * time.Second)
	for !h.Online(sess.ID, "backend") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !h.Online(sess.ID, "backend") {
		t.Fatal("hub does not report the backend daemon as online")
	}

	h.json(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat",
		PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "ping"}, nil)

	for {
		ev := readEvent(t, ctx, conn)
		if ev.Event == "presence" {
			continue
		}
		if ev.Event != "message" {
			t.Fatalf("event = %q, want message", ev.Event)
		}
		var m chatfmt.Message
		if err := json.Unmarshal(ev.Data, &m); err != nil {
			t.Fatal(err)
		}
		if m.Body != "ping" || m.To != "backend" {
			t.Fatalf("fanned-out message = %+v", m)
		}
		break
	}

	// Client -> hub over the same socket.
	out, _ := json.Marshal(PostMessage{From: "backend-ember", To: "frontend", Type: chatfmt.TypeAnswer, Re: chatfmt.FormatID(1), Body: "cursor paginated"})
	if err := conn.Write(ctx, websocket.MessageText, out); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		msgs, err := h.Store().ReadChat(sess.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) == 2 && msgs[1].From == "backend-ember" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("message sent over the WebSocket never reached chat.md")
}

func readEvent(t *testing.T, ctx context.Context, conn *websocket.Conn) Event {
	t.Helper()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ev Event
	if err := json.Unmarshal(data, &ev); err != nil {
		t.Fatal(err)
	}
	return ev
}

// The digest is how a `needs_real_session` item reaches the person who can
// actually answer it. That message is addressed to whoever asked, so the
// naive "hide my own messages" filter would lose it entirely.
func TestDigestSurfacesOwnEmberRefusals(t *testing.T) {
	h := newTestHub(t)
	sess := h.newSession(t)
	post := func(m PostMessage) chatfmt.Message {
		var out chatfmt.Message
		h.json(t, http.MethodPost, "/api/v1/sessions/"+sess.ID+"/chat", m, &out)
		return out
	}

	q1 := post(PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "what does GET /users return?"})
	post(PostMessage{From: "backend-ember", To: "frontend", Type: chatfmt.TypeAnswer, Re: q1.ID, Body: "cursor paginated"})
	q2 := post(PostMessage{From: "frontend", To: "backend", Type: chatfmt.TypeQuestion, Body: "does line 40 handle empty arrays?"})
	post(PostMessage{From: "backend-ember", To: "frontend", Type: chatfmt.TypeNeedsRealSession, Re: q2.ID, Body: "I cannot see the handler source"})

	var d Digest
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/digest?member=backend&role=backend", nil, &d)

	if d.Pending != 1 {
		t.Errorf("pending = %d, want 1 (only the unanswered one)\n%s", d.Pending, d.Markdown)
	}
	if !strings.Contains(d.Markdown, "your ember could not answer") {
		t.Errorf("backend's own ember's refusal never reached be:\n%s", d.Markdown)
	}
	if !strings.Contains(d.Markdown, "does line 40 handle empty arrays?") {
		t.Errorf("the refusal does not quote the question it refused:\n%s", d.Markdown)
	}
	parts := strings.SplitN(d.Markdown, "**Needs your real session**", 2)
	if len(parts) < 2 {
		t.Fatalf("digest has no pending section:\n%s", d.Markdown)
	}
	pendingSection, _, _ := strings.Cut(parts[1], "\n**")
	if strings.Contains(pendingSection, "what does GET /users return?") {
		t.Errorf("an already-answered question was listed as needing a human:\n%s", d.Markdown)
	}
	if strings.Count(pendingSection, "line 40") != 1 {
		t.Errorf("the refused question is listed twice:\n%s", d.Markdown)
	}

	// And the asker sees the refusal too, as a message addressed to them.
	var feDigest Digest
	h.json(t, http.MethodGet, "/api/v1/sessions/"+sess.ID+"/digest?member=frontend&role=frontend", nil, &feDigest)
	if feDigest.Pending != 1 || !strings.Contains(feDigest.Markdown, "cannot see the handler source") {
		t.Errorf("the asker's digest missed the refusal:\n%s", feDigest.Markdown)
	}
}
