package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SessionIDEnv is the environment variable Claude Code sets for every process
// it launches for a session: the stdio MCP server, and the shell behind the
// Bash tool. It carries the same id the Stop hook receives as `session_id`,
// and the same id that names the session's transcript file.
//
// It is the only identity that lets hestia tell one Claude Code session from
// another, which is what makes per-session binding possible at all.
const SessionIDEnv = "CLAUDE_CODE_SESSION_ID"

// CurrentSessionID returns the Claude Code session this process belongs to,
// or "" when hestia is being run from an ordinary terminal.
func CurrentSessionID() string { return strings.TrimSpace(os.Getenv(SessionIDEnv)) }

// Binding ties one Claude Code session to one hestia session and role.
//
// Binding is explicit and per-session by design. The MCP server is registered
// globally and the Stop hook fires for every Claude Code session on the
// machine, so without an opt-in every unrelated session on the box would write
// into the same role file. No binding means hestia does nothing.
type Binding struct {
	ClaudeSession string    `json:"claude_session"`
	Session       string    `json:"session"` // hestia session id
	Role          string    `json:"role"`
	ProjectDir    string    `json:"project_dir,omitempty"`
	BoundAt       time.Time `json:"bound_at"`
	LastSeen      time.Time `json:"last_seen,omitempty"`
}

// Bindings is the on-disk set, keyed by Claude Code session id.
type Bindings struct {
	Bindings map[string]Binding `json:"bindings"`
}

// BindingsPath is where the set lives, alongside the member config.
func BindingsPath() string { return filepath.Join(Home(), "bindings.json") }

// LoadBindings reads the binding set. A missing file is an empty set.
func LoadBindings() (*Bindings, error) {
	b := &Bindings{Bindings: map[string]Binding{}}
	raw, err := os.ReadFile(BindingsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return b, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return b, nil
	}
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, fmt.Errorf("parse %s: %w", BindingsPath(), err)
	}
	if b.Bindings == nil {
		b.Bindings = map[string]Binding{}
	}
	return b, nil
}

// Get returns the binding for a Claude Code session.
func (b *Bindings) Get(claudeSession string) (Binding, bool) {
	if claudeSession == "" {
		return Binding{}, false
	}
	bind, ok := b.Bindings[claudeSession]
	return bind, ok
}

// ErrAmbiguousBinding means a project directory has more than one Claude Code
// session bound to it, so it cannot identify a single one.
var ErrAmbiguousBinding = errors.New("more than one bound session in this project")

// ResolveForProject finds the binding for a project directory.
//
// This is the fallback for the case where a process cannot see
// CLAUDE_CODE_SESSION_ID. That variable is what Claude Code actually passes to
// an MCP server today — verified by observation, one distinct id per session —
// but it is not documented, so hestia must degrade sensibly if it ever stops
// arriving. CLAUDE_PROJECT_DIR *is* documented for MCP servers.
//
// A project directory is NOT a unique key: several Claude Code sessions
// routinely run in one project. So this resolves only when exactly one binding
// matches, and reports ambiguity rather than guessing which session's team to
// speak for.
func (b *Bindings) ResolveForProject(projectDir string) (Binding, error) {
	if projectDir == "" {
		return Binding{}, errors.New("no project directory")
	}
	scoped := &Config{ProjectDir: projectDir}
	var matches []Binding
	for _, bind := range b.Bindings {
		if bind.ProjectDir == "" {
			continue
		}
		// Match either direction: the binding may have been made in a
		// subdirectory of the project, or vice versa.
		inner := &Config{ProjectDir: bind.ProjectDir}
		if scoped.InProject(bind.ProjectDir) || inner.InProject(projectDir) {
			matches = append(matches, bind)
		}
	}
	switch len(matches) {
	case 0:
		return Binding{}, errors.New("no binding for this project")
	case 1:
		return matches[0], nil
	default:
		return Binding{}, ErrAmbiguousBinding
	}
}

// List returns every binding, newest first.
func (b *Bindings) List() []Binding {
	out := make([]Binding, 0, len(b.Bindings))
	for _, v := range b.Bindings {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BoundAt.After(out[j].BoundAt) })
	return out
}

// Bind records (or replaces) one binding and saves the set.
//
// Different Claude Code sessions may be bound to different hestia sessions and
// different roles at the same time; that is the point. Re-binding the same
// Claude session simply moves it.
func Bind(bind Binding) error {
	return mutateBindings(func(b *Bindings) error {
		if bind.ClaudeSession == "" {
			return fmt.Errorf("no Claude Code session id")
		}
		if bind.BoundAt.IsZero() {
			bind.BoundAt = time.Now().UTC()
		}
		b.Bindings[bind.ClaudeSession] = bind
		return nil
	})
}

// Unbind removes a binding. Removing one that does not exist is not an error.
func Unbind(claudeSession string) (bool, error) {
	removed := false
	err := mutateBindings(func(b *Bindings) error {
		if _, ok := b.Bindings[claudeSession]; ok {
			delete(b.Bindings, claudeSession)
			removed = true
		}
		return nil
	})
	return removed, err
}

// UnbindAll clears every binding, returning how many were removed.
func UnbindAll() (int, error) {
	n := 0
	err := mutateBindings(func(b *Bindings) error {
		n = len(b.Bindings)
		b.Bindings = map[string]Binding{}
		return nil
	})
	return n, err
}

// TouchBinding records that a binding was just used, so `hestia bindings` can
// show which are live and which are leftovers from finished sessions.
func TouchBinding(claudeSession string) {
	_ = mutateBindings(func(b *Bindings) error {
		if bind, ok := b.Bindings[claudeSession]; ok {
			bind.LastSeen = time.Now().UTC()
			b.Bindings[claudeSession] = bind
		}
		return nil
	})
}

// Prune drops bindings whose Claude Code session has not been seen for the
// given age. Sessions end without telling anyone, so bindings.json would grow
// forever otherwise.
func Prune(maxAge time.Duration) (int, error) {
	n := 0
	err := mutateBindings(func(b *Bindings) error {
		cutoff := time.Now().Add(-maxAge)
		for k, v := range b.Bindings {
			last := v.LastSeen
			if last.IsZero() {
				last = v.BoundAt
			}
			if last.Before(cutoff) {
				delete(b.Bindings, k)
				n++
			}
		}
		return nil
	})
	return n, err
}

// DefaultBindingTTL is how long an unused binding survives. Long enough to
// span a lunch break, short enough that a machine does not accumulate them.
const DefaultBindingTTL = 7 * 24 * time.Hour

// mutateBindings applies a change under a cross-process file lock.
//
// The writers here are separate PROCESSES — one MCP server per Claude Code
// session, plus hook invocations — so a mutex would not help. Read-modify-write
// happens while holding an exclusive lock file, and the result is written
// atomically.
func mutateBindings(fn func(*Bindings) error) error {
	if err := os.MkdirAll(Home(), 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(BindingsPath() + ".lock")
	if err != nil {
		return err
	}
	defer unlock()

	b, err := LoadBindings()
	if err != nil {
		return err
	}
	if err := fn(b); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(BindingsPath(), append(raw, '\n'))
}
