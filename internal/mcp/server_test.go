package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/hub"
)

// serveLines feeds newline-delimited JSON-RPC through Serve and returns every
// stdout line, decoded. Serve exits at EOF with all replies flushed.
func serveLines(t *testing.T, lines ...string) []rpcResponse {
	t.Helper()
	var out bytes.Buffer
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	if err := Serve(context.Background(), in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var resps []rpcResponse
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	for sc.Scan() {
		var r rpcResponse
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("non-JSON line on stdout: %q", sc.Text())
		}
		resps = append(resps, r)
	}
	return resps
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// byID finds the response to a given request id; replies may arrive in any
// order because requests are handled concurrently.
func byID(t *testing.T, resps []rpcResponse, id int) rpcResponse {
	t.Helper()
	want := fmt.Sprint(id)
	for _, r := range resps {
		if string(r.ID) == want {
			return r
		}
	}
	t.Fatalf("no response with id %d in %d responses", id, len(resps))
	return rpcResponse{}
}

type toolResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

// callTool runs one tools/call through Serve and returns the decoded result.
func callTool(t *testing.T, name string, args map[string]any) toolResult {
	t.Helper()
	b, err := json.Marshal(map[string]any{"name": name, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	resps := serveLines(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":%s}`, b))
	r := byID(t, resps, 9)
	if r.Error != nil {
		t.Fatalf("tools/call %s returned protocol error: %+v", name, r.Error)
	}
	var res toolResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatalf("decode tool result: %v", err)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("tool result content = %+v, want one text block", res.Content)
	}
	return res
}

// writeConfig points HESTIA_HOME at a temp dir holding the given config.json.
func writeConfig(t *testing.T, cfg map[string]any) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HESTIA_HOME", home)
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// stubHub is a minimal in-memory hub: presence, chat post/get. If answer is
// set, every posted question immediately gets its reply appended.
type stubHub struct {
	mu     sync.Mutex
	online []string
	msgs   []chatfmt.Message
	answer func(question chatfmt.Message) chatfmt.Message
}

// start serves the stub and writes a member config pointing at it.
func (h *stubHub) start(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/sessions/test-sess", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(hub.SessionView{
			Session: hub.Session{ID: "test-sess"},
			Online:  h.online,
		})
	})
	mux.HandleFunc("POST /api/v1/sessions/test-sess/chat", func(w http.ResponseWriter, r *http.Request) {
		var body hub.PostMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		msg := chatfmt.Message{
			Time: time.Now().UTC(), ID: chatfmt.FormatID(len(h.msgs) + 1),
			From: body.From, To: body.To, Type: body.Type, Re: body.Re, Body: body.Body,
		}
		h.msgs = append(h.msgs, msg)
		if h.answer != nil && msg.Type == chatfmt.TypeQuestion {
			reply := h.answer(msg)
			reply.ID = chatfmt.FormatID(len(h.msgs) + 1)
			reply.Time = time.Now().UTC()
			h.msgs = append(h.msgs, reply)
		}
		h.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(msg)
	})
	mux.HandleFunc("GET /api/v1/sessions/test-sess/chat", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		msgs := chatfmt.After(h.msgs, r.URL.Query().Get("after"))
		h.mu.Unlock()
		json.NewEncoder(w).Encode(msgs)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	writeConfig(t, map[string]any{
		"hub_url": srv.URL, "auth_token": "tok", "name": "tester",
		"default_role": "fe", "active_session": "test-sess",
	})
}

func (h *stubHub) posted() []chatfmt.Message {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]chatfmt.Message(nil), h.msgs...)
}

// ------------------------------------------------------------------- tests --

func TestProtocol(t *testing.T) {
	resps := serveLines(t,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":4,"method":"no/such/method"}`,
		`this is not json at all`,
	)
	if len(resps) != 4 {
		t.Fatalf("got %d responses, want 4 (the notification and the garbage line must produce none)", len(resps))
	}

	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct{} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(byID(t, resps, 1).Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Errorf("protocolVersion = %q, want the client's version echoed", init.ProtocolVersion)
	}
	if init.Capabilities.Tools == nil {
		t.Error("capabilities.tools missing")
	}
	if init.ServerInfo.Name != "hestia" || init.ServerInfo.Version == "" {
		t.Errorf("serverInfo = %+v", init.ServerInfo)
	}

	var list struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(byID(t, resps, 2).Result, &list); err != nil {
		t.Fatal(err)
	}
	want := []string{"ask_team", "notify_team", "get_digest", "share_artifact", "read_artifact"}
	if len(list.Tools) != len(want) {
		t.Fatalf("tools/list returned %d tools, want %d", len(list.Tools), len(want))
	}
	for i, tl := range list.Tools {
		if tl.Name != want[i] {
			t.Errorf("tool %d = %q, want %q", i, tl.Name, want[i])
		}
		if tl.Description == "" {
			t.Errorf("tool %s has no description", tl.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tl.InputSchema, &schema); err != nil || schema["type"] != "object" {
			t.Errorf("tool %s inputSchema invalid: %v (%s)", tl.Name, err, tl.InputSchema)
		}
	}

	if r := byID(t, resps, 3); r.Error != nil || string(r.Result) != "{}" {
		t.Errorf("ping = %s / %+v, want {}", r.Result, r.Error)
	}
	if r := byID(t, resps, 4); r.Error == nil || r.Error.Code != codeMethodNotFound {
		t.Errorf("unknown method error = %+v, want code %d", r.Error, codeMethodNotFound)
	}
}

func TestAskTeamAnswered(t *testing.T) {
	const answerBody = "The /users endpoint is cursor-paginated: { items, next_cursor }."
	h := &stubHub{
		online: []string{"be"},
		answer: func(q chatfmt.Message) chatfmt.Message {
			return chatfmt.Message{
				From: chatfmt.DelegateName("be"), To: "fe",
				Type: chatfmt.TypeAnswer, Re: q.ID, Body: answerBody,
			}
		},
	}
	h.start(t)

	res := callTool(t, "ask_team", map[string]any{"role": "be", "question": "what is the /users contract?"})
	if res.IsError {
		t.Fatalf("isError = true: %s", res.Content[0].Text)
	}
	// The firewall: the answer body only, never the surrounding transcript.
	if res.Content[0].Text != answerBody {
		t.Errorf("text = %q, want just the answer body", res.Content[0].Text)
	}

	msgs := h.posted()
	if len(msgs) != 2 {
		t.Fatalf("hub has %d messages, want question + answer", len(msgs))
	}
	q := msgs[0]
	if q.From != "fe" || q.To != "be" || q.Type != chatfmt.TypeQuestion {
		t.Errorf("posted question = %+v, want from:fe to:be type:question", q)
	}
}

func TestAskTeamOffline(t *testing.T) {
	h := &stubHub{online: nil}
	h.start(t)

	start := time.Now()
	res := callTool(t, "ask_team", map[string]any{"role": "be", "question": "anyone there?"})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("offline ask took %s, must return immediately", elapsed)
	}
	if res.IsError {
		t.Fatalf("isError = true: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, "offline") || !strings.Contains(text, "msg-000001") {
		t.Errorf("text = %q, want an offline notice naming the queued message id", text)
	}
	if len(h.posted()) != 1 {
		t.Error("question must still be posted for the daemon to pick up later")
	}
}

func TestAskTeamTimeout(t *testing.T) {
	h := &stubHub{online: []string{"be"}} // online, but never answers
	h.start(t)

	start := time.Now()
	res := callTool(t, "ask_team", map[string]any{"role": "be", "question": "slow one", "timeout_s": 1})
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("timed-out ask took %s, want ~1s", elapsed)
	}
	if res.IsError {
		t.Fatalf("timeout must not be an error: %s", res.Content[0].Text)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, "No answer") || !strings.Contains(text, "msg-000001") || !strings.Contains(text, "get_digest") {
		t.Errorf("text = %q, want a helpful timeout message naming the message id and get_digest", text)
	}
}

func TestToolsCallUnconfigured(t *testing.T) {
	// Joined a hub but no active session: every tool must explain, not panic.
	writeConfig(t, map[string]any{"hub_url": "http://localhost:1", "auth_token": "tok"})
	res := callTool(t, "get_digest", map[string]any{})
	if !strings.Contains(res.Content[0].Text, "hestia join") {
		t.Errorf("text = %q, want guidance to run hestia join", res.Content[0].Text)
	}

	// No config at all: still a clear message, still no crash.
	t.Setenv("HESTIA_HOME", t.TempDir())
	res = callTool(t, "ask_team", map[string]any{"role": "be", "question": "hi"})
	if !strings.Contains(res.Content[0].Text, "hub_url") {
		t.Errorf("text = %q, want guidance to configure the hub url", res.Content[0].Text)
	}
}
