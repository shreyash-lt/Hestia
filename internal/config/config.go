// Package config owns ~/.hestia (or $HESTIA_HOME): the per-member client config
// and the small amount of local state hestia keeps between runs.
//
// Everything hestia writes lives under this home. Nothing here ever touches
// ~/.claude/settings.json — only setup.sh does that (DESIGN.md §14).
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Config is the member-side configuration, persisted as $HESTIA_HOME/config.json.
type Config struct {
	HubURL    string `json:"hub_url,omitempty"`
	AuthToken string `json:"auth_token,omitempty"`
	Name      string `json:"name,omitempty"`

	// UserID identifies this person across every hestia session they take
	// part in. It is generated once per hestia home — that is, once per
	// machine for a normal install — so every Claude Code session on this
	// machine reports the same user, and a dashboard can answer "which
	// sessions is this person in".
	UserID        string `json:"user_id,omitempty"`
	DefaultRole   string `json:"default_role,omitempty"`
	ActiveSession string `json:"active_session,omitempty"`

	// ProjectDir scopes the Claude Code hooks to one codebase. The Stop hook
	// runs after every turn of every session on this machine, so without this
	// a session about an unrelated repo would be distilled into this member's
	// role file and announced to the team.
	ProjectDir string `json:"project_dir,omitempty"`

	// AI knobs (DESIGN.md §8). EmberMode "echo" keeps every plumbing test
	// free and offline; "claude" is the real thing.
	ClaudeBin            string `json:"claude_bin,omitempty"`
	EmberModel           string `json:"ember_model,omitempty"`
	EmberMode            string `json:"ember_mode,omitempty"`
	BootstrapTranscripts int    `json:"bootstrap_transcripts,omitempty"`
}

// Defaults applied on load for any unset value.
const (
	DefaultClaudeBin            = "claude"
	DefaultEmberMode            = "echo"
	DefaultBootstrapTranscripts = 3
)

// Home returns the hestia home directory: $HESTIA_HOME, else ~/.hestia.
func Home() string {
	if h := os.Getenv("HESTIA_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".hestia"
	}
	return filepath.Join(home, ".hestia")
}

// Path is the location of config.json.
func Path() string { return filepath.Join(Home(), "config.json") }

// StateDir holds local bookkeeping (sync high-water marks). Never next to the
// Claude Code transcripts we read (DESIGN.md §14.3).
func StateDir() string { return filepath.Join(Home(), "state") }

// ReadState reads a small local state file (a cursor, a sync high-water mark)
// from the hestia home. A missing file reads as the empty string.
func ReadState(name string) string {
	b, err := os.ReadFile(filepath.Join(StateDir(), name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// WriteState writes one of those files atomically (temp file + rename), so a
// crash mid-write cannot leave a truncated cursor behind for the next run to
// misread.
func WriteState(name, value string) error {
	dir := StateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	tmp, err := os.CreateTemp(dir, "."+name+".tmp*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(value + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ParseConnectURL pulls a hub URL and, if present, an auth token out of one
// pasted string.
//
// The hub prints its web UI link with the token already in the query string,
// so `hestia init --hub-url "https://xyz.trycloudflare.com/?token=abc"` is the
// shortest path from "operator sent me a link" to "configured". A plain URL
// with no token works too — the token just comes from --token instead.
func ParseConnectURL(raw string) (hubURL, token string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", fmt.Errorf("empty hub URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("not a usable URL: %w", err)
	}
	if u.Host == "" {
		return "", "", fmt.Errorf("URL %q has no host", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", fmt.Errorf("URL scheme must be http or https, got %q", u.Scheme)
	}
	token = u.Query().Get("token")
	// Keep only scheme+host. The client appends the hub's API paths itself, and
	// a pasted link often carries a session deep-link path (/brave-otter-42)
	// that would otherwise end up baked into every request.
	return u.Scheme + "://" + u.Host, token, nil
}

// InProject reports whether a working directory belongs to the project this
// member joined from — the directory itself or anything beneath it.
//
// An unset ProjectDir means "not scoped": every directory matches, which keeps
// a config written before this existed behaving as it did before.
//
// Paths are resolved through symlinks on both sides before comparing, because
// /tmp is a symlink to /private/tmp on macOS and a plain string compare would
// reject a directory that is genuinely inside the project.
func (c *Config) InProject(cwd string) bool {
	if c.ProjectDir == "" {
		return true
	}
	if cwd == "" {
		return false
	}
	project, cwd := resolvePath(c.ProjectDir), resolvePath(cwd)
	if project == cwd {
		return true
	}
	rel, err := filepath.Rel(project, cwd)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolvePath makes a path absolute and symlink-free.
//
// It resolves the longest ancestor that actually exists and re-appends the
// rest, because resolving only when the whole path exists gives two paths that
// cannot be compared: on macOS an existing project dir resolves to
// /private/var/... while a missing subdirectory of it stays /var/..., and the
// subdirectory would then look like it belongs to a different project.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	cur, rest := abs, ""
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs // nothing along the path exists
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// ClearState removes the local bookkeeping this machine keeps about sessions
// it has joined: per-role chat cursors and Stop-hook high-water marks. It
// returns how many files were removed.
func ClearState() (int, error) {
	entries, err := os.ReadDir(StateDir())
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if err := os.Remove(filepath.Join(StateDir(), e.Name())); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// Load reads config.json, applying defaults. A missing file is not an error:
// it yields a default config, so first-run commands work.
func Load() (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(Path())
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	} else if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", Path(), err)
	}
	c.applyDefaults()
	return c, nil
}

func (c *Config) applyDefaults() {
	if c.ClaudeBin == "" {
		c.ClaudeBin = DefaultClaudeBin
	}
	if c.EmberMode == "" {
		c.EmberMode = DefaultEmberMode
	}
	if c.BootstrapTranscripts == 0 {
		c.BootstrapTranscripts = DefaultBootstrapTranscripts
	}
}

// EnsureUserID generates this machine's user id if it does not have one yet,
// and reports whether it created one. Stable thereafter: teammates and the
// dashboard identify a person by it, so it must not change between runs.
func (c *Config) EnsureUserID() (bool, error) {
	if c.UserID != "" {
		return false, nil
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return false, err
	}
	c.UserID = "u-" + hex.EncodeToString(b)
	return true, nil
}

// DisplayName is how this member appears to teammates: their configured name,
// else the OS username, else the literal "member". Every component uses this
// so a person never shows up under two different names.
func (c *Config) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "member"
}

var saveMu sync.Mutex

// Save writes config.json atomically.
//
// It goes through writeFileAtomic, which names its temp file uniquely. A fixed
// "config.json.tmp" was a real bug: two hestia processes in the same home —
// which is exactly what happens when a member runs several Claude Code
// sessions, or joins two hestia sessions at once — would both write that one
// path, and whichever renamed second failed with ENOENT because the first had
// already consumed it. The in-process mutex could not help, because the
// contenders are separate processes.
func (c *Config) Save() error {
	saveMu.Lock()
	defer saveMu.Unlock()

	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(Path(), append(b, '\n'))
}

// field describes one settable config key.
type field struct {
	get func(*Config) string
	set func(*Config, string) error
}

func strField(p func(*Config) *string) field {
	return field{
		get: func(c *Config) string { return *p(c) },
		set: func(c *Config, v string) error { *p(c) = v; return nil },
	}
}

func enumField(p func(*Config) *string, allowed ...string) field {
	f := strField(p)
	set := f.set
	f.set = func(c *Config, v string) error {
		for _, a := range allowed {
			if v == a {
				return set(c, v)
			}
		}
		return fmt.Errorf("invalid value %q (allowed: %s)", v, strings.Join(allowed, ", "))
	}
	return f
}

func intField(p func(*Config) *int) field {
	return field{
		get: func(c *Config) string { return strconv.Itoa(*p(c)) },
		set: func(c *Config, v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return fmt.Errorf("expected an integer, got %q", v)
			}
			*p(c) = n
			return nil
		},
	}
}

// fields is the complete set of keys `hestia config set/get` accepts. Unknown
// keys are rejected so a typo can't silently do nothing.
var fields = map[string]field{
	"hub_url":               strField(func(c *Config) *string { return &c.HubURL }),
	"auth_token":            strField(func(c *Config) *string { return &c.AuthToken }),
	"name":                  strField(func(c *Config) *string { return &c.Name }),
	"default_role":          enumField(func(c *Config) *string { return &c.DefaultRole }, "backend", "frontend", "qa"),
	"active_session":        strField(func(c *Config) *string { return &c.ActiveSession }),
	"project_dir":           strField(func(c *Config) *string { return &c.ProjectDir }),
	"claude_bin":            strField(func(c *Config) *string { return &c.ClaudeBin }),
	"ember_model":           strField(func(c *Config) *string { return &c.EmberModel }),
	"ember_mode":            enumField(func(c *Config) *string { return &c.EmberMode }, "echo", "claude"),
	"bootstrap_transcripts": intField(func(c *Config) *int { return &c.BootstrapTranscripts }),
}

// Keys returns every valid config key, sorted.
func Keys() []string {
	ks := make([]string, 0, len(fields))
	for k := range fields {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// Set assigns one key. It does not persist; call Save.
func (c *Config) Set(key, value string) error {
	f, ok := fields[key]
	if !ok {
		return fmt.Errorf("unknown config key %q (valid: %s)", key, strings.Join(Keys(), ", "))
	}
	return f.set(c, value)
}

// Get reads one key as a string.
func (c *Config) Get(key string) (string, error) {
	f, ok := fields[key]
	if !ok {
		return "", fmt.Errorf("unknown config key %q (valid: %s)", key, strings.Join(Keys(), ", "))
	}
	return f.get(c), nil
}

// All returns every key/value pair, sorted by key, for `hestia config get`.
func (c *Config) All() [][2]string {
	out := make([][2]string, 0, len(fields))
	for _, k := range Keys() {
		v, _ := c.Get(k)
		out = append(out, [2]string{k, v})
	}
	return out
}
