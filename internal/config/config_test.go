package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// M0: two HESTIA_HOMEs hold completely independent configs. This is what makes
// it possible to simulate a whole team on one machine.
func TestIndependentHomes(t *testing.T) {
	beHome, feHome := t.TempDir(), t.TempDir()

	t.Setenv("HESTIA_HOME", beHome)
	be, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	mustSet(t, be, "hub_url", "https://hub.example.com")
	mustSet(t, be, "default_role", "backend")
	if err := be.Save(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HESTIA_HOME", feHome)
	fe, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if fe.HubURL != "" || fe.DefaultRole != "" {
		t.Fatalf("the fe home picked up be's config: %+v", fe)
	}
	mustSet(t, fe, "default_role", "frontend")
	if err := fe.Save(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HESTIA_HOME", beHome)
	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.HubURL != "https://hub.example.com" || reloaded.DefaultRole != "backend" {
		t.Fatalf("be config did not round-trip: %+v", reloaded)
	}
	if _, err := os.Stat(filepath.Join(beHome, "config.json")); err != nil {
		t.Errorf("config.json missing: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClaudeBin != DefaultClaudeBin {
		t.Errorf("claude_bin = %q", cfg.ClaudeBin)
	}
	// Echo by default: a fresh install must never make a paid call by surprise.
	if cfg.EmberMode != "echo" {
		t.Errorf("ember_mode = %q, want echo", cfg.EmberMode)
	}
	if cfg.BootstrapTranscripts != DefaultBootstrapTranscripts {
		t.Errorf("bootstrap_transcripts = %d", cfg.BootstrapTranscripts)
	}
}

func TestSetValidatesKeysAndValues(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set("hub_ur1", "typo"); err == nil {
		t.Error("a typo'd key was silently accepted")
	}
	if err := cfg.Set("default_role", "pm"); err == nil {
		t.Error("an invalid role was accepted")
	}
	if err := cfg.Set("ember_mode", "expensive"); err == nil {
		t.Error("an invalid ember mode was accepted")
	}
	if err := cfg.Set("bootstrap_transcripts", "many"); err == nil {
		t.Error("a non-integer count was accepted")
	}
	mustSet(t, cfg, "bootstrap_transcripts", "5")
	if cfg.BootstrapTranscripts != 5 {
		t.Errorf("bootstrap_transcripts = %d, want 5", cfg.BootstrapTranscripts)
	}
	if v, err := cfg.Get("bootstrap_transcripts"); err != nil || v != "5" {
		t.Errorf("Get = %q, %v", v, err)
	}
}

func TestAllCoversEveryKey(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	cfg, _ := Load()
	if len(cfg.All()) != len(Keys()) {
		t.Errorf("All() returned %d pairs for %d keys", len(cfg.All()), len(Keys()))
	}
}

// A corrupt config must produce a clear error, not a panic or silent reset.
func TestCorruptConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HESTIA_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Error("a corrupt config.json loaded without an error")
	}
}

func mustSet(t *testing.T, c *Config, k, v string) {
	t.Helper()
	if err := c.Set(k, v); err != nil {
		t.Fatalf("set %s=%s: %v", k, v, err)
	}
}

func TestParseConnectURL(t *testing.T) {
	for _, tc := range []struct {
		name, in, wantURL, wantToken string
		wantErr                      bool
	}{
		{name: "the link the hub prints", in: "https://x-y-z.trycloudflare.com/?token=abc123",
			wantURL: "https://x-y-z.trycloudflare.com", wantToken: "abc123"},
		{name: "plain url", in: "https://x-y-z.trycloudflare.com", wantURL: "https://x-y-z.trycloudflare.com"},
		{name: "trailing slash", in: "http://127.0.0.1:7777/", wantURL: "http://127.0.0.1:7777"},
		{name: "deep link to a session", in: "http://127.0.0.1:7777/brave-otter-42?token=t",
			wantURL: "http://127.0.0.1:7777", wantToken: "t"},
		{name: "scheme assumed", in: "hub.example.com", wantURL: "https://hub.example.com"},
		{name: "whitespace", in: "  http://127.0.0.1:7777  ", wantURL: "http://127.0.0.1:7777"},
		{name: "empty", in: "   ", wantErr: true},
		{name: "no host", in: "https://", wantErr: true},
		{name: "wrong scheme", in: "ftp://hub.example.com", wantErr: true},
	} {
		gotURL, gotToken, err := ParseConnectURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: expected an error for %q", tc.name, tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if gotURL != tc.wantURL || gotToken != tc.wantToken {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", tc.name, gotURL, gotToken, tc.wantURL, tc.wantToken)
		}
	}
}

// The Stop hook fires for every Claude Code session on the machine. Only work
// in the joined project may reach the team's role file.
func TestInProject(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	root := t.TempDir()
	project := filepath.Join(root, "checkout-service")
	other := filepath.Join(root, "some-other-repo")
	nested := filepath.Join(project, "internal", "handlers")
	for _, d := range []string{project, other, nested} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &Config{ProjectDir: project}
	for _, tc := range []struct {
		name, cwd string
		want      bool
	}{
		{"the project itself", project, true},
		{"a subdirectory of it", nested, true},
		{"an unrelated repo", other, false},
		{"the parent of the project", root, false},
		{"a sibling with a shared prefix", project + "-v2", false},
		{"empty cwd", "", false},
	} {
		if got := cfg.InProject(tc.cwd); got != tc.want {
			t.Errorf("%s: InProject(%q) = %v, want %v", tc.name, tc.cwd, got, tc.want)
		}
	}

	// A subdirectory that does not exist on disk must still be recognised as
	// inside the project: half-resolved paths do not compare.
	if !cfg.InProject(filepath.Join(project, "not", "created", "yet")) {
		t.Error("a non-existent subdirectory of the project was treated as outside it")
	}

	// An unset ProjectDir must not silently disable syncing for configs
	// written before scoping existed.
	unscoped := &Config{}
	if !unscoped.InProject(other) {
		t.Error("an unset project_dir should match everything")
	}
}

// /tmp is a symlink to /private/tmp on macOS, so a plain string compare would
// wrongly reject a directory that really is inside the project.
func TestInProjectFollowsSymlinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link-to-project")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if !(&Config{ProjectDir: link}).InProject(real) {
		t.Error("a symlinked project dir did not match its real path")
	}
	if !(&Config{ProjectDir: real}).InProject(link) {
		t.Error("a real project dir did not match its symlinked path")
	}
}

// A member running several Claude Code sessions has several hestia processes
// writing one config.json. A fixed temp filename made whichever renamed second
// fail with ENOENT, which took down `hestia join`.
func TestConcurrentSavesDoNotCollide(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	const writers = 16
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cfg, err := Load()
			if err != nil {
				errs <- err
				return
			}
			cfg.ActiveSession = fmt.Sprintf("session-%02d", i)
			if err := cfg.Save(); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent save: %v", err)
	}

	// Whoever won, the file must be complete and parseable — never truncated
	// and never a leftover temp.
	cfg, err := Load()
	if err != nil {
		t.Fatalf("config unreadable after concurrent saves: %v", err)
	}
	if cfg.ActiveSession == "" {
		t.Error("config lost its contents")
	}
	entries, err := os.ReadDir(Home())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("left a temp file behind: %s", e.Name())
		}
	}
}

// The user id is generated once and then never moves: teammates and the
// dashboard identify a person by it across runs and across sessions.
func TestUserIDIsStable(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UserID != "" {
		t.Fatal("a fresh config should have no user id yet")
	}
	created, err := cfg.EnsureUserID()
	if err != nil || !created {
		t.Fatalf("EnsureUserID = %v, %v", created, err)
	}
	first := cfg.UserID
	if !strings.HasPrefix(first, "u-") || len(first) < 10 {
		t.Errorf("user id %q does not look generated", first)
	}
	if again, _ := cfg.EnsureUserID(); again {
		t.Error("EnsureUserID regenerated an existing id")
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}

	reloaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.UserID != first {
		t.Errorf("user id changed across runs: %q -> %q", first, reloaded.UserID)
	}

	// A different machine (a different home) is a different person.
	t.Setenv("HESTIA_HOME", t.TempDir())
	other, _ := Load()
	if _, err := other.EnsureUserID(); err != nil {
		t.Fatal(err)
	}
	if other.UserID == first {
		t.Error("two machines generated the same user id")
	}
}
