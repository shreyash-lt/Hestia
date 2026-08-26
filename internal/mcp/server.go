// Package mcp implements the stdio MCP server the outer Claude Code session
// launches as `hestia mcp` (DESIGN.md §9). JSON-RPC 2.0 is hand-rolled over
// newline-delimited JSON: five tools do not justify an SDK dependency.
//
// Two rules govern everything here:
//
//  1. Contamination firewall (DESIGN.md §2.1): every tool result is a compact
//     paragraph or two — never a raw chat transcript.
//  2. stdout carries JSON-RPC only. All diagnostics go to stderr; one stray
//     print on stdout corrupts the protocol stream.
//
// The server must start and answer initialize/tools/list even when hestia is
// completely unconfigured — Claude Code launches it in every session — so
// config and the hub client are built lazily inside each tool call.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"regexp"
	"sync"
)

const (
	// defaultProtocolVersion is offered when the client's requested version
	// is not a date-form MCP version we can simply echo back.
	defaultProtocolVersion = "2025-06-18"
	serverVersion          = "0.1.0"

	// maxLineBytes bounds one inbound JSON-RPC line; tool arguments are file
	// paths and questions, so anything near this limit is garbage input.
	maxLineBytes = 4 << 20
)

// JSON-RPC 2.0 error codes.
const (
	codeInvalidParams  = -32602
	codeMethodNotFound = -32601
	codeInternalError  = -32603
)

// dateVersion matches MCP's date-form protocol versions ("2025-06-18").
var dateVersion = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

var logf = log.New(os.Stderr, "hestia-mcp: ", 0).Printf

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type server struct {
	mu  sync.Mutex // serializes response lines: tool calls run concurrently
	out io.Writer
}

// Serve runs the MCP server until in reaches EOF or fails. It never returns
// an error for anything a client sends — malformed lines are logged to stderr
// and skipped — so a confused client cannot take the server down.
func Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s := &server{out: out}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineBytes)

	// Requests are handled concurrently so a long ask_team poll cannot block
	// a ping; the waitgroup keeps every response inside Serve's lifetime.
	var wg sync.WaitGroup
	defer wg.Wait()

	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			// No usable id to attach an error to; log and move on.
			logf("dropping unparseable line: %v", err)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.handle(ctx, req)
		}()
	}
	return sc.Err()
}

func (s *server) handle(ctx context.Context, req request) {
	defer func() {
		if r := recover(); r != nil {
			logf("panic in %s: %v", req.Method, r)
			if !isNotification(req.ID) {
				s.replyError(req.ID, codeInternalError, "internal error")
			}
		}
	}()

	// Notifications (no id, or id null) are never answered, whatever the
	// method — this covers notifications/initialized and anything future.
	if isNotification(req.ID) {
		return
	}

	switch req.Method {
	case "initialize":
		s.reply(req.ID, initializeResult(req.Params))
	case "ping":
		s.reply(req.ID, struct{}{})
	case "tools/list":
		s.reply(req.ID, map[string]any{"tools": toolList()})
	case "tools/call":
		s.handleToolsCall(ctx, req)
	default:
		s.replyError(req.ID, codeMethodNotFound, "method not found: "+req.Method)
	}
}

func isNotification(id json.RawMessage) bool {
	return len(id) == 0 || string(id) == "null"
}

func initializeResult(params json.RawMessage) any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p) // tolerate absent or odd params

	version := defaultProtocolVersion
	if dateVersion.MatchString(p.ProtocolVersion) {
		version = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "hestia", "version": serverVersion},
	}
}

func (s *server) handleToolsCall(ctx context.Context, req request) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.replyError(req.ID, codeInvalidParams, "invalid tools/call params: "+err.Error())
		return
	}
	t, ok := toolByName(p.Name)
	if !ok {
		s.replyError(req.ID, codeInvalidParams, "unknown tool: "+p.Name)
		return
	}
	text, isError := t.run(ctx, p.Arguments)
	s.reply(req.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	})
}

func (s *server) reply(id json.RawMessage, result any) {
	s.send(response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *server) replyError(id json.RawMessage, code int, msg string) {
	s.send(response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}})
}

func (s *server) send(resp response) {
	b, err := json.Marshal(resp)
	if err != nil {
		logf("marshal response: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.out.Write(append(b, '\n')); err != nil {
		logf("write response: %v", err)
	}
}
