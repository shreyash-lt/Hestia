// Package distill runs the client-side AI passes. Every pass is a stateless
// `claude -p` invocation on the member's own machine using their own Claude
// auth — the hub never calls a model (DESIGN.md §2.2, §8).
package distill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// GuardEnv marks a `claude` process that hestia itself started. hestia's Stop
// hook checks for it and exits immediately, so a delegate turn can never
// trigger a sync, which would trigger another delegate turn, forever.
const GuardEnv = "HESTIA_INTERNAL"

// Runner executes one AI pass and returns the model's final text.
type Runner interface {
	Run(ctx context.Context, prompt string) (string, error)
	Mode() string
}

// EchoRunner is the free, offline delegate used by every plumbing test
// (DESIGN.md §13, "fake delegate mode"). It never calls an API.
type EchoRunner struct{ Role string }

// Mode identifies this runner in status output.
func (EchoRunner) Mode() string { return "echo" }

// Run returns a deterministic canned answer derived from the prompt's incoming
// message, so tests can assert on it.
func (e EchoRunner) Run(_ context.Context, prompt string) (string, error) {
	return fmt.Sprintf("[echo from %s] re: %s", e.Role, lastQuestion(prompt)), nil
}

// lastQuestion pulls the incoming message out of an assembled delegate prompt
// so the echo answer quotes it back.
//
// This is the one place that knows the delegate template's shape: after
// MessageMarker comes a "From: …" metadata line, then the body. A test asserts
// the template still contains the marker, so the coupling cannot rot silently.
func lastQuestion(prompt string) string {
	i := strings.LastIndex(prompt, MessageMarker)
	if i < 0 {
		return strings.TrimSpace(firstLine(prompt))
	}
	rest := strings.TrimSpace(prompt[i+len(MessageMarker):])
	for _, line := range strings.Split(rest, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "From:") || strings.HasPrefix(line, "#") {
			continue
		}
		return line
	}
	return strings.TrimSpace(firstLine(rest))
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// ClaudeRunner shells out to the Claude Code CLI in print mode.
type ClaudeRunner struct {
	Bin     string        // default "claude"
	Model   string        // optional; empty means the CLI default
	Timeout time.Duration // per pass
}

// DefaultTimeout bounds one AI pass. A delegate that has not answered in this
// long is not going to.
const DefaultTimeout = 3 * time.Minute

// Mode identifies this runner in status output.
func (ClaudeRunner) Mode() string { return "claude" }

// claudeResult is the subset of `claude -p --output-format json` we rely on.
type claudeResult struct {
	Result   string `json:"result"`
	IsError  bool   `json:"is_error"`
	Subtype  string `json:"subtype"`
	APIError string `json:"api_error_status"`
}

// Run executes one `claude -p` pass with the prompt on stdin.
//
// Tools are disabled: a delegate answers from the context it was handed and
// must never wander off into the filesystem. Hooks and project context are
// irrelevant here, so the working directory is a temp dir.
func (c ClaudeRunner) Run(ctx context.Context, prompt string) (string, error) {
	bin := c.Bin
	if bin == "" {
		bin = "claude"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return "", fmt.Errorf("%s not found on PATH — install Claude Code, or set delegate_mode=echo", bin)
	}
	timeout := c.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := []string{"-p", "--output-format", "json", "--tools", ""}
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Env = append(os.Environ(), GuardEnv+"=1")
	if dir, err := os.MkdirTemp("", "hestia-delegate-"); err == nil {
		cmd.Dir = dir
		defer os.RemoveAll(dir)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("claude -p timed out after %s", timeout)
		}
		return "", fmt.Errorf("claude -p failed: %w: %s", err, strings.TrimSpace(tail(stderr.String(), 400)))
	}

	var res claudeResult
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		// Some CLI versions can emit plain text; treat that as the answer
		// rather than failing the whole turn.
		if text := strings.TrimSpace(stdout.String()); text != "" && !strings.HasPrefix(text, "{") {
			return text, nil
		}
		return "", fmt.Errorf("could not parse claude output: %w", err)
	}
	if res.IsError {
		return "", fmt.Errorf("claude reported an error (%s%s)", res.Subtype, optional(": ", res.APIError))
	}
	if strings.TrimSpace(res.Result) == "" {
		return "", errors.New("claude returned an empty result")
	}
	return strings.TrimSpace(res.Result), nil
}

func optional(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "…" + s[len(s)-n:]
}

// NewRunner picks a runner from config values.
func NewRunner(mode, bin, model, role string) Runner {
	if mode == "claude" {
		return ClaudeRunner{Bin: bin, Model: model}
	}
	return EchoRunner{Role: role}
}

// InternalInvocation reports whether the current process was started by hestia
// itself (used by the Stop hook to bail out instantly).
func InternalInvocation() bool { return os.Getenv(GuardEnv) != "" }
