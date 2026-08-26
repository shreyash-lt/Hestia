// Package hub is the "dumb hub" (DESIGN.md §2.2): it stores files and routes
// messages, and never calls an AI API. All state is markdown/JSON on disk so
// the whole system stays debuggable with `cat`.
package hub

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
)

// chatFile is the append-only transcript; chatArchiveFile holds messages
// folded away by compaction. Both are JSON Lines.
const (
	chatFile        = "chat.jsonl"
	chatArchiveFile = "chat.archive.jsonl"
	legacyChatFile  = "chat.md"
)

// ErrNotFound is returned for unknown sessions, roles and artifacts.
var ErrNotFound = errors.New("not found")

// UserInfo is one person taking part in a session. A person is identified by
// a stable id generated on their machine, so the same human shows up as one
// user across every session they join and across all their Claude Code
// sessions — which is what lets a dashboard say "these are your sessions".
type UserInfo struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	Roles    []string  `json:"roles,omitempty"`
	JoinedAt time.Time `json:"joined_at"`
	LastSeen time.Time `json:"last_seen"`
}

// RoleInfo records what the hub knows about one role in a session.
type RoleInfo struct {
	Name     string    `json:"name,omitempty"`
	JoinedAt time.Time `json:"joined_at"`
	LastSync time.Time `json:"last_sync,omitempty"`
}

// Session is the metadata stored in session.json.
type Session struct {
	ID        string              `json:"id"`
	Name      string              `json:"name"`
	CreatedAt time.Time           `json:"created_at"`
	RolesSeen map[string]RoleInfo `json:"roles_seen"`
	Users     map[string]UserInfo `json:"users,omitempty"`
	LastSeq   int                 `json:"last_seq"`

	// LiveCount is how many messages are currently in chat.md (the archive
	// excluded). Tracking it means the compaction check on every post is a
	// comparison rather than a full re-parse of the transcript.
	LiveCount int `json:"live_count"`

	// ContextVersion increments on every write to context.md. All three
	// members distil into that one shared file independently, so a writer
	// sends the version it read and the hub rejects anything built on a stale
	// copy instead of silently dropping someone's update.
	ContextVersion int `json:"context_version"`

	// ContextSeq is the last id assigned in context.jsonl.
	ContextSeq int `json:"context_seq"`

	// ContextImported records that a pre-JSONL context.md was folded in, so
	// the import happens exactly once per session.
	ContextImported bool `json:"context_imported,omitempty"`

	// Compaction bookkeeping (DESIGN.md §8.4). The hub only ever sets the
	// pending flag and records the claim; the folding itself is client-side.
	CompactionPending   bool      `json:"compaction_pending,omitempty"`
	CompactionClaimedBy string    `json:"compaction_claimed_by,omitempty"`
	CompactionClaimedAt time.Time `json:"compaction_claimed_at,omitempty"`
}

// Artifact is one shared file, described by <name>.meta.json.
type Artifact struct {
	Name        string    `json:"name"`
	Description string    `json:"description"`
	UploadedBy  string    `json:"uploaded_by"`
	UploadedAt  time.Time `json:"uploaded_at"`
	Version     int       `json:"version"`
	Size        int64     `json:"size"`
	HasSummary  bool      `json:"has_summary"`
}

// HubConfig is hub.json: the settings that must survive a hub restart.
type HubConfig struct {
	Port      int       `json:"port"`
	AuthToken string    `json:"auth_token"`
	CreatedAt time.Time `json:"created_at"`

	// CompactThreshold is the chat length (messages) past which the hub flags
	// the session for compaction.
	CompactThreshold int `json:"compact_threshold"`
}

// DefaultCompactThreshold matches DESIGN.md §8.4.
const DefaultCompactThreshold = 300

// Store is the hub's filesystem. Every mutation goes through one mutex.
//
// ponytail: one global lock for the whole data dir. A trio's traffic is a few
// messages a minute; switch to per-session locks only if that ever shows up in
// a profile.
type Store struct {
	mu      sync.Mutex
	dataDir string
	cfg     HubConfig
}

// DefaultDataDir is ~/.hestia/hub, overridable by --data-dir or HESTIA_HUB_DIR.
func DefaultDataDir() string {
	if d := os.Getenv("HESTIA_HUB_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".hestia-hub"
	}
	return filepath.Join(home, ".hestia", "hub")
}

// OpenStore loads an existing data dir or creates a fresh one. It never wipes
// anything: re-running `hub init` reuses existing sessions (DESIGN.md §4.1).
func OpenStore(dataDir string, port int) (*Store, error) {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "sessions"), 0o700); err != nil {
		return nil, err
	}
	s := &Store{dataDir: dataDir}
	cfgPath := filepath.Join(dataDir, "hub.json")
	if err := readJSON(cfgPath, &s.cfg); err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		token, err := randomToken()
		if err != nil {
			return nil, err
		}
		s.cfg = HubConfig{Port: port, AuthToken: token, CreatedAt: time.Now().UTC()}
	}
	if port != 0 {
		s.cfg.Port = port
	}
	if s.cfg.CompactThreshold == 0 {
		s.cfg.CompactThreshold = DefaultCompactThreshold
	}
	if err := writeJSON(cfgPath, s.cfg); err != nil {
		return nil, err
	}
	return s, nil
}

// Config returns the hub config (token, port, thresholds).
func (s *Store) Config() HubConfig { return s.cfg }

// DataDir returns the root of the hub's storage.
func (s *Store) DataDir() string { return s.dataDir }

func (s *Store) sessionDir(id string) string { return filepath.Join(s.dataDir, "sessions", id) }

// ---------------------------------------------------------------- sessions --

// CreateSession makes a new session directory with a human-shareable slug ID.
func (s *Store) CreateSession(name string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var id string
	for i := 0; ; i++ {
		id = NewSlug()
		if _, err := os.Stat(s.sessionDir(id)); os.IsNotExist(err) {
			break
		}
		if i > 20 {
			return Session{}, errors.New("could not allocate a free session id")
		}
	}
	dir := s.sessionDir(id)
	for _, sub := range []string{"roles", "artifacts"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return Session{}, err
		}
	}
	if name == "" {
		name = id
	}
	sess := Session{ID: id, Name: name, CreatedAt: time.Now().UTC(),
		RolesSeen: map[string]RoleInfo{}, Users: map[string]UserInfo{}}
	if err := s.putSessionLocked(sess); err != nil {
		return Session{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, chatFile), nil, 0o600); err != nil {
		return Session{}, err
	}
	return sess, nil
}

// safeSessionID rejects anything that could escape the sessions directory.
// Deletion takes a path from the user, so this is the one place that must not
// be sloppy about it.
func safeSessionID(id string) (string, error) {
	clean := filepath.Base(strings.TrimSpace(id))
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, ".") || clean != strings.TrimSpace(id) {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	return clean, nil
}

// DeleteSession permanently removes one session: chat, context, role files and
// artifacts. There is no undo.
func (s *Store) DeleteSession(id string) error {
	clean, err := safeSessionID(id)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.sessionDir(clean)
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("session %q: %w", id, ErrNotFound)
	}
	return os.RemoveAll(dir)
}

// DeleteAllSessions removes every session but leaves hub.json alone, so the
// auth token and port survive — teammates' configs keep working against a
// freshly emptied hub. It returns how many sessions were removed.
func (s *Store) DeleteAllSessions() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	root := filepath.Join(s.dataDir, "sessions")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

// ListSessions returns every session on disk, newest first.
func (s *Store) ListSessions() ([]Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entries, err := os.ReadDir(filepath.Join(s.dataDir, "sessions"))
	if err != nil {
		return nil, err
	}
	out := make([]Session, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sess, err := s.getSessionLocked(e.Name())
		if err != nil {
			continue // a half-created directory must not break the listing
		}
		if sess, err = s.reconcileLiveCount(sess); err != nil {
			continue
		}
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// GetSession loads one session's metadata.
func (s *Store) GetSession(id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getSessionLocked(id)
}

func (s *Store) getSessionLocked(id string) (Session, error) {
	var sess Session
	err := readJSON(filepath.Join(s.sessionDir(id), "session.json"), &sess)
	if os.IsNotExist(err) {
		return Session{}, fmt.Errorf("session %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return Session{}, err
	}
	if sess.RolesSeen == nil {
		sess.RolesSeen = map[string]RoleInfo{}
	}
	if sess.Users == nil {
		sess.Users = map[string]UserInfo{}
	}
	return sess, nil
}

// TouchUser records that a person is taking part in a session, in a role.
func (s *Store) TouchUser(id, userID, name, role string) error {
	if userID == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return err
	}
	u, ok := sess.Users[userID]
	if !ok {
		u = UserInfo{ID: userID, JoinedAt: time.Now().UTC()}
	}
	if name != "" {
		u.Name = name
	}
	if role != "" && !contains(u.Roles, role) {
		u.Roles = append(u.Roles, role)
		sort.Strings(u.Roles)
	}
	u.LastSeen = time.Now().UTC()
	sess.Users[userID] = u
	return s.putSessionLocked(sess)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// reconcileLiveCount fills in LiveCount for a session written before it
// existed, by counting chat.md once. Called on hub startup only.
func (s *Store) reconcileLiveCount(sess Session) (Session, error) {
	if sess.LiveCount > 0 || sess.LastSeq == 0 {
		return sess, nil
	}
	msgs, err := s.readChatLocked(sess.ID, "")
	if err != nil {
		return sess, err
	}
	sess.LiveCount = len(msgs)
	return sess, s.putSessionLocked(sess)
}

func (s *Store) putSessionLocked(sess Session) error {
	return writeJSON(filepath.Join(s.sessionDir(sess.ID), "session.json"), sess)
}

// TouchRole records that a role is present in the session, optionally stamping
// a sync time. It is how the context panel knows who last synced when.
func (s *Store) TouchRole(id, role, name string, synced bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return err
	}
	info, ok := sess.RolesSeen[role]
	if !ok {
		info.JoinedAt = time.Now().UTC()
	}
	if name != "" {
		info.Name = name
	}
	if synced {
		info.LastSync = time.Now().UTC()
	}
	sess.RolesSeen[role] = info
	return s.putSessionLocked(sess)
}

// -------------------------------------------------------------------- chat --

// AppendMessage assigns the next sequence ID and appends the message to
// chat.md. ID assignment and the append happen under the same lock, so
// concurrent posters can never collide on an ID or interleave a block.
func (s *Store) AppendMessage(id string, m chatfmt.Message) (chatfmt.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return m, err
	}
	if m.Time.IsZero() {
		m.Time = time.Now().UTC()
	}
	sess.LastSeq++
	sess.LiveCount++
	m.ID = chatfmt.FormatID(sess.LastSeq)

	f, err := os.OpenFile(filepath.Join(s.sessionDir(id), chatFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return m, err
	}
	if err := chatfmt.Append(f, m); err != nil {
		f.Close()
		return m, err
	}
	if err := f.Close(); err != nil {
		return m, err
	}
	if err := s.putSessionLocked(sess); err != nil {
		return m, err
	}
	return m, nil
}

// ReadChat returns messages after the given cursor ("" for all).
func (s *Store) ReadChat(id, after string) ([]chatfmt.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readChatLocked(id, after)
}

func (s *Store) readChatLocked(id, after string) ([]chatfmt.Message, error) {
	if _, err := s.getSessionLocked(id); err != nil {
		return nil, err
	}
	path := filepath.Join(s.sessionDir(id), chatFile)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		// A hub written before JSONL keeps its transcript in chat.md. Convert
		// it once so upgrading does not lose the conversation.
		if err := s.importLegacyChatLocked(id); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	msgs, err := chatfmt.Parse(f)
	if err != nil {
		return nil, err
	}
	return chatfmt.After(msgs, after), nil
}

// ------------------------------------------------------- context and roles --

// importLegacyChatLocked converts a pre-JSONL chat.md into chat.jsonl. The old
// format is parsed by the tiny reader below rather than kept alive in chatfmt:
// this runs once per session, ever.
func (s *Store) importLegacyChatLocked(id string) error {
	dir := s.sessionDir(id)
	raw, err := os.ReadFile(filepath.Join(dir, legacyChatFile))
	if err != nil {
		return nil // nothing to import
	}
	msgs := parseLegacyChat(string(raw))
	if len(msgs) == 0 {
		return nil
	}
	var buf []byte
	w := byteWriter{&buf}
	for _, m := range msgs {
		if err := chatfmt.Append(w, m); err != nil {
			return err
		}
	}
	return writeFileAtomic(filepath.Join(dir, chatFile), buf)
}

var legacyHeaderRe = regexp.MustCompile(`^\[([^\]]*)\] \[([^\]]*)\] \[from:([^\]]*)\] \[to:([^\]]*)\] \[type:([^\]]*)\](?: \[re:([^\]]*)\])?\s*$`)

// parseLegacyChat reads the original block format: a header line, a body, and
// a "---" separator, with body lines that looked like the separator escaped.
func parseLegacyChat(raw string) []chatfmt.Message {
	var (
		out  []chatfmt.Message
		cur  *chatfmt.Message
		body []string
	)
	flush := func() {
		if cur == nil {
			return
		}
		lines := make([]string, len(body))
		for i, l := range body {
			if strings.HasPrefix(l, `\`) && strings.TrimLeft(l, `\`) == "---" {
				l = l[1:]
			}
			lines[i] = l
		}
		cur.Body = strings.TrimRight(strings.Join(lines, "\n"), "\n")
		out = append(out, *cur)
		cur, body = nil, nil
	}
	for _, line := range strings.Split(raw, "\n") {
		if cur != nil && line == "---" {
			flush()
			continue
		}
		if g := legacyHeaderRe.FindStringSubmatch(line); g != nil {
			ts, err := time.Parse(time.RFC3339, g[1])
			if err == nil {
				flush()
				cur = &chatfmt.Message{Time: ts, ID: g[2], From: g[3], To: g[4], Type: chatfmt.Type(g[5]), Re: g[6]}
				continue
			}
		}
		if cur != nil {
			body = append(body, line)
		}
	}
	flush()
	return out
}

// ReadContext returns context.md, the shared feature memory.
func (s *Store) ReadContext(id string) (string, error) { return s.readSessionFile(id, "context.md") }

// ErrVersionConflict means context.md changed since the caller read it.
var ErrVersionConflict = errors.New("context was modified by someone else")

// ReadContextVersioned returns context.md with the version it is at.
func (s *Store) ReadContextVersioned(id string) (string, int, error) {
	body, err := s.readSessionFile(id, "context.md")
	if err != nil {
		return "", 0, err
	}
	sess, err := s.GetSession(id)
	if err != nil {
		return "", 0, err
	}
	return body, sess.ContextVersion, nil
}

// WriteContext replaces context.md and returns the new version.
//
// ifVersion < 0 forces the write. Otherwise it must match the current version,
// or ErrVersionConflict is returned so the caller can re-read, re-merge and
// try again. The check and the write happen under one lock, so two members
// syncing at the same instant cannot both believe they won.
func (s *Store) WriteContext(id, body string, ifVersion int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return 0, err
	}
	if ifVersion >= 0 && ifVersion != sess.ContextVersion {
		return sess.ContextVersion, fmt.Errorf("%w (yours %d, current %d)", ErrVersionConflict, ifVersion, sess.ContextVersion)
	}
	if err := writeFileAtomic(filepath.Join(s.sessionDir(id), "context.md"), []byte(body)); err != nil {
		return sess.ContextVersion, err
	}
	sess.ContextVersion++
	return sess.ContextVersion, s.putSessionLocked(sess)
}

// ReadRole returns the rendered view of one role's context.
func (s *Store) ReadRole(id, role string) (string, error) {
	active, err := s.ActiveRoleContext(id, role)
	if err != nil {
		return "", err
	}
	return ctxfmt.Render(active), nil
}

// WriteRole replaces a role's context with one narrative entry.
//
// It exists for the join-time bootstrap and for anyone setting a role's
// context by hand. Because an overview entry is a singleton, appending one
// simply shadows the previous — no rewrite, so it cannot race with a
// concurrent sync from another session working as the same role.
func (s *Store) WriteRole(id, role, body string) error {
	_, err := s.AppendRoleEntries(id, role, []ctxfmt.Entry{{
		Kind: ctxfmt.KindOverview, Role: role, Subject: "overview", Body: body,
	}})
	return err
}

func (s *Store) readSessionFile(id, rel string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(s.sessionDir(id), rel))
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(b), err
}

func (s *Store) writeSessionFile(id, rel, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return err
	}
	path := filepath.Join(s.sessionDir(id), rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(body))
}

// ----------------------------------------------------------------- cursors --

// Cursors maps member key -> last read message ID.
func (s *Store) Cursors(id string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursorsLocked(id)
}

func (s *Store) cursorsLocked(id string) (map[string]string, error) {
	if _, err := s.getSessionLocked(id); err != nil {
		return nil, err
	}
	cur := map[string]string{}
	if err := readJSON(filepath.Join(s.sessionDir(id), "cursors.json"), &cur); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return cur, nil
}

// SetCursor records a member's last read message ID.
func (s *Store) SetCursor(id, member, cursor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	cur, err := s.cursorsLocked(id)
	if err != nil {
		return err
	}
	cur[member] = cursor
	return writeJSON(filepath.Join(s.sessionDir(id), "cursors.json"), cur)
}

// --------------------------------------------------------------- artifacts --

func artifactPaths(dir, name string) (data, meta, summary string) {
	return filepath.Join(dir, name), filepath.Join(dir, name+".meta.json"), filepath.Join(dir, name+".summary.md")
}

// safeArtifactName rejects anything that could escape the artifacts directory.
func safeArtifactName(name string) (string, error) {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("invalid artifact name")
	}
	if strings.HasSuffix(name, ".meta.json") || strings.HasSuffix(name, ".summary.md") {
		return "", fmt.Errorf("reserved artifact suffix")
	}
	return name, nil
}

// PutArtifact stores (or re-versions) an artifact, its optional distilled
// summary, and its metadata — all under one lock, so a reader never sees
// metadata that advertises a summary which is not on disk yet.
//
// An empty summary leaves any existing one in place: re-uploading a file
// without re-summarising it should not silently strip the summary teammates'
// embers have been reading.
func (s *Store) PutArtifact(id, name, description, uploadedBy string, content []byte, summary string) (Artifact, error) {
	name, err := safeArtifactName(name)
	if err != nil {
		return Artifact{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return Artifact{}, err
	}
	dir := filepath.Join(s.sessionDir(id), "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Artifact{}, err
	}
	dataPath, metaPath, summaryPath := artifactPaths(dir, name)

	var meta Artifact
	if err := readJSON(metaPath, &meta); err != nil && !os.IsNotExist(err) {
		return Artifact{}, err
	}
	meta.Name = name
	meta.Version++
	meta.Description = description
	meta.UploadedBy = uploadedBy
	meta.UploadedAt = time.Now().UTC()
	meta.Size = int64(len(content))

	if err := writeFileAtomic(dataPath, content); err != nil {
		return Artifact{}, err
	}
	if summary != "" {
		if err := writeFileAtomic(summaryPath, []byte(summary)); err != nil {
			return Artifact{}, err
		}
	}
	_, statErr := os.Stat(summaryPath)
	meta.HasSummary = statErr == nil

	if err := writeJSON(metaPath, meta); err != nil {
		return Artifact{}, err
	}
	return meta, nil
}

// ListArtifacts builds the artifact index by scanning the directory, so the
// metadata files stay the single source of truth.
func (s *Store) ListArtifacts(id string) ([]Artifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.sessionDir(id), "artifacts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Artifact
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".meta.json") {
			continue
		}
		var meta Artifact
		if err := readJSON(filepath.Join(dir, e.Name()), &meta); err != nil {
			continue
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetArtifact returns an artifact's bytes. When summary is true and a summary
// exists, the summary is returned instead.
func (s *Store) GetArtifact(id, name string, summary bool) ([]byte, Artifact, error) {
	name, err := safeArtifactName(name)
	if err != nil {
		return nil, Artifact{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return nil, Artifact{}, err
	}
	dir := filepath.Join(s.sessionDir(id), "artifacts")
	dataPath, metaPath, summaryPath := artifactPaths(dir, name)

	var meta Artifact
	if err := readJSON(metaPath, &meta); err != nil {
		if os.IsNotExist(err) {
			return nil, Artifact{}, fmt.Errorf("artifact %q: %w", name, ErrNotFound)
		}
		return nil, Artifact{}, err
	}
	path := dataPath
	if summary && meta.HasSummary {
		path = summaryPath
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, Artifact{}, fmt.Errorf("artifact %q: %w", name, ErrNotFound)
	}
	return b, meta, err
}

// -------------------------------------------------------------- compaction --

// MaybeFlagCompaction sets the pending flag once chat.md passes the threshold.
// It runs after every post, so it must stay cheap: the live message count is
// maintained on append rather than counted here.
func (s *Store) MaybeFlagCompaction(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil || sess.CompactionPending || sess.LiveCount < s.cfg.CompactThreshold {
		return false, err
	}
	sess.CompactionPending = true
	return true, s.putSessionLocked(sess)
}

// ClaimStaleAfter is how long a compaction claim is honoured before another
// daemon may take over (a claimer can crash mid-pass).
const ClaimStaleAfter = 10 * time.Minute

// ClaimCompaction hands the compaction job to exactly one caller.
func (s *Store) ClaimCompaction(id, by string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return false, err
	}
	if !sess.CompactionPending {
		return false, nil
	}
	if sess.CompactionClaimedBy != "" && time.Since(sess.CompactionClaimedAt) < ClaimStaleAfter {
		return false, nil
	}
	sess.CompactionClaimedBy = by
	sess.CompactionClaimedAt = time.Now().UTC()
	return true, s.putSessionLocked(sess)
}

// KeepAfterCompaction is how many recent messages stay in chat.md.
const KeepAfterCompaction = 100

// CommitCompaction archives the messages the claimer actually distilled —
// everything up to and including throughID — and clears the pending flag.
//
// throughID is the crux. Distillation takes a `claude -p` call, and teammates
// keep talking during it. Archiving "everything except the last N" at commit
// time would sweep those newer messages out of chat.md even though they were
// never fed to the pass that produced context.md: still on disk in the
// archive, but silently missing from the summary that replaces it. Archiving
// exactly the claimed set instead leaves anything newer live, to be folded by
// the next round.
//
// An empty throughID archives nothing and just releases the claim.
func (s *Store) CommitCompaction(id, by, throughID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return 0, err
	}
	release := func() (int, error) {
		sess.CompactionPending = false
		sess.CompactionClaimedBy = ""
		sess.CompactionClaimedAt = time.Time{}
		return 0, s.putSessionLocked(sess)
	}

	through, ok := chatfmt.ParseID(throughID)
	if !ok {
		return release()
	}
	msgs, err := s.readChatLocked(id, "")
	if err != nil {
		return 0, err
	}

	var (
		fold []chatfmt.Message
		live strings.Builder
	)
	for _, m := range msgs {
		if seq, ok := chatfmt.ParseID(m.ID); ok && seq <= through {
			fold = append(fold, m)
			continue
		}
		live.WriteString(m.Render())
	}
	if len(fold) == 0 {
		return release()
	}

	dir := s.sessionDir(id)
	archive, err := os.OpenFile(filepath.Join(dir, chatArchiveFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	for _, m := range fold {
		if err := chatfmt.Append(archive, m); err != nil {
			archive.Close()
			return 0, err
		}
	}
	if err := archive.Close(); err != nil {
		return 0, err
	}
	if err := writeFileAtomic(filepath.Join(dir, chatFile), []byte(live.String())); err != nil {
		return 0, err
	}

	sess.LiveCount = len(msgs) - len(fold)
	sess.CompactionPending = false
	sess.CompactionClaimedBy = ""
	sess.CompactionClaimedAt = time.Time{}
	return len(fold), s.putSessionLocked(sess)
}
