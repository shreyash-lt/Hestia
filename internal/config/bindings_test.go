package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestBindLookupAndUnbind(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	if b, _ := LoadBindings(); len(b.Bindings) != 0 {
		t.Fatal("a fresh home should have no bindings")
	}
	if err := Bind(Binding{ClaudeSession: "cs-1", Session: "checkout", Role: "backend", ProjectDir: "/repo/a"}); err != nil {
		t.Fatal(err)
	}
	b, err := LoadBindings()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := b.Get("cs-1")
	if !ok || got.Session != "checkout" || got.Role != "backend" || got.ProjectDir != "/repo/a" {
		t.Fatalf("binding = %+v, ok=%v", got, ok)
	}
	if got.BoundAt.IsZero() {
		t.Error("BoundAt was not stamped")
	}
	if _, ok := b.Get("cs-unknown"); ok {
		t.Error("an unbound session resolved")
	}
	if _, ok := b.Get(""); ok {
		t.Error("an empty session id resolved")
	}

	// Re-binding moves a session rather than duplicating it.
	if err := Bind(Binding{ClaudeSession: "cs-1", Session: "billing", Role: "qa"}); err != nil {
		t.Fatal(err)
	}
	b, _ = LoadBindings()
	if len(b.Bindings) != 1 {
		t.Fatalf("re-binding created %d entries, want 1", len(b.Bindings))
	}
	if got, _ := b.Get("cs-1"); got.Session != "billing" || got.Role != "qa" {
		t.Errorf("re-bind did not move the session: %+v", got)
	}

	removed, err := Unbind("cs-1")
	if err != nil || !removed {
		t.Fatalf("unbind: %v, %v", removed, err)
	}
	if removed, _ := Unbind("cs-1"); removed {
		t.Error("unbinding twice reported a second removal")
	}
	if err := Bind(Binding{Session: "x", Role: "backend"}); err == nil {
		t.Error("binding with no Claude session id was accepted")
	}
}

// The point of the whole design: sessions are independent.
func TestBindingsAreIndependentPerSession(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	for _, b := range []Binding{
		{ClaudeSession: "cs-backend", Session: "checkout", Role: "backend"},
		{ClaudeSession: "cs-frontend", Session: "checkout", Role: "frontend"},
		{ClaudeSession: "cs-other", Session: "billing", Role: "backend"},
	} {
		if err := Bind(b); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := LoadBindings()
	if len(all.List()) != 3 {
		t.Fatalf("got %d bindings, want 3", len(all.List()))
	}
	be, _ := all.Get("cs-backend")
	fe, _ := all.Get("cs-frontend")
	other, _ := all.Get("cs-other")
	if be.Role != "backend" || fe.Role != "frontend" {
		t.Error("two sessions in the same hestia session got their roles crossed")
	}
	if other.Session != "billing" {
		t.Error("a session bound to a different hestia session was not kept separate")
	}
}

// Claude Code runs one MCP server process per session, and every Stop hook is
// its own process, so bindings.json has genuinely concurrent writers. Each
// goroutine opens its own descriptor, which is what flock arbitrates.
func TestConcurrentBindWritersDoNotLoseEntries(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	const writers = 24
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := Bind(Binding{
				ClaudeSession: fmt.Sprintf("cs-%02d", i),
				Session:       "checkout",
				Role:          []string{"backend", "frontend", "qa"}[i%3],
			}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent bind: %v", err)
	}

	b, err := LoadBindings()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Bindings) != writers {
		t.Fatalf("kept %d of %d bindings — concurrent writers lost updates", len(b.Bindings), writers)
	}
	for i := 0; i < writers; i++ {
		if _, ok := b.Get(fmt.Sprintf("cs-%02d", i)); !ok {
			t.Errorf("binding cs-%02d was lost", i)
		}
	}
}

func TestPruneDropsStaleBindings(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := Bind(Binding{ClaudeSession: "ancient", Session: "s", Role: "backend", BoundAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := Bind(Binding{ClaudeSession: "fresh", Session: "s", Role: "frontend"}); err != nil {
		t.Fatal(err)
	}
	n, err := Prune(DefaultBindingTTL)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned %d, want 1", n)
	}
	b, _ := LoadBindings()
	if _, ok := b.Get("ancient"); ok {
		t.Error("a long-dead session's binding survived")
	}
	if _, ok := b.Get("fresh"); !ok {
		t.Error("prune removed a live binding")
	}

	// Use keeps a binding alive.
	TouchBinding("fresh")
	b, _ = LoadBindings()
	if got, _ := b.Get("fresh"); got.LastSeen.IsZero() {
		t.Error("TouchBinding did not record last use")
	}
}

func TestCurrentSessionID(t *testing.T) {
	t.Setenv(SessionIDEnv, "  abc-123  ")
	if got := CurrentSessionID(); got != "abc-123" {
		t.Errorf("CurrentSessionID() = %q", got)
	}
	t.Setenv(SessionIDEnv, "")
	if got := CurrentSessionID(); got != "" {
		t.Errorf("outside Claude Code it should be empty, got %q", got)
	}
}

func TestCorruptBindingsFileIsAnError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HESTIA_HOME", home)
	if err := os.WriteFile(BindingsPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBindings(); err == nil {
		t.Error("a corrupt bindings.json loaded without an error")
	}
}

// The project-directory fallback exists because CLAUDE_CODE_SESSION_ID reaching
// an MCP server is observed but undocumented. A project dir is not a unique
// key, so it must resolve only when there is exactly one candidate.
func TestResolveForProject(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	root := t.TempDir()
	checkout := filepath.Join(root, "checkout-service")
	billing := filepath.Join(root, "billing-service")
	nested := filepath.Join(checkout, "internal", "api")
	for _, d := range []string{checkout, billing, nested} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := Bind(Binding{ClaudeSession: "cs-1", Session: "checkout", Role: "backend", ProjectDir: checkout}); err != nil {
		t.Fatal(err)
	}
	b, _ := LoadBindings()

	got, err := b.ResolveForProject(checkout)
	if err != nil || got.ClaudeSession != "cs-1" {
		t.Fatalf("exact project: %+v, %v", got, err)
	}
	if got, err := b.ResolveForProject(nested); err != nil || got.ClaudeSession != "cs-1" {
		t.Errorf("a subdirectory should resolve to the same binding: %+v, %v", got, err)
	}
	if _, err := b.ResolveForProject(billing); err == nil {
		t.Error("an unrelated project resolved to a binding")
	}
	if _, err := b.ResolveForProject(""); err == nil {
		t.Error("an empty project dir resolved")
	}

	// A second session in the SAME project makes it ambiguous — refuse rather
	// than speak for the wrong team.
	if err := Bind(Binding{ClaudeSession: "cs-2", Session: "checkout", Role: "frontend", ProjectDir: checkout}); err != nil {
		t.Fatal(err)
	}
	b, _ = LoadBindings()
	if _, err := b.ResolveForProject(checkout); !errors.Is(err, ErrAmbiguousBinding) {
		t.Errorf("two sessions in one project gave %v, want ErrAmbiguousBinding", err)
	}
}
