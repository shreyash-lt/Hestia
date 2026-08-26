package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/ctxfmt"
)

// contextFile is the append-only shared memory (DESIGN.md §6.3, reworked:
// JSONL entries rather than a rewritten markdown file).
const contextFile = "context.jsonl"

// legacyContextFile is the markdown context earlier versions kept. It is
// imported once, so upgrading a hub does not lose the team's memory.
const legacyContextFile = "context.md"

// AppendContextEntries adds facts to the shared memory and returns them with
// their assigned ids.
//
// Appending is why this design is simpler than the markdown one it replaced:
// there is no read-modify-write, so two members syncing at the same moment
// cannot lose each other's updates and no version negotiation is needed.
func (s *Store) AppendContextEntries(id string, entries []ctxfmt.Entry) ([]ctxfmt.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return nil, err
	}
	if err := s.importLegacyContextLocked(id, &sess); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(filepath.Join(s.sessionDir(id), contextFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make([]ctxfmt.Entry, 0, len(entries))
	for _, e := range entries {
		if e.At.IsZero() {
			e.At = time.Now().UTC()
		}
		sess.ContextSeq++
		e.ID = ctxfmt.FormatID(sess.ContextSeq)
		if err := ctxfmt.Append(f, e); err != nil {
			return out, err
		}
		out = append(out, e)
	}
	sess.ContextVersion++
	return out, s.putSessionLocked(sess)
}

// ContextEntries returns the whole log, oldest first.
func (s *Store) ContextEntries(id string) ([]ctxfmt.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contextEntriesLocked(id)
}

func (s *Store) contextEntriesLocked(id string) ([]ctxfmt.Entry, error) {
	sess, err := s.getSessionLocked(id)
	if err != nil {
		return nil, err
	}
	if err := s.importLegacyContextLocked(id, &sess); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(s.sessionDir(id), contextFile))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	return ctxfmt.Parse(f)
}

// ActiveContext returns what is true now — the projection embers read.
func (s *Store) ActiveContext(id string) ([]ctxfmt.Entry, error) {
	all, err := s.ContextEntries(id)
	if err != nil {
		return nil, err
	}
	return ctxfmt.Active(all), nil
}

// CompactContext rewrites the log keeping only what is still true, and returns
// how many superseded entries were dropped.
//
// The active view is already bounded, so this is housekeeping for the file on
// disk, not something the team's memory depends on. It is the only operation
// that rewrites the log, which is why it takes the lock for the whole job.
func (s *Store) CompactContext(id string) (dropped int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	all, err := s.contextEntriesLocked(id)
	if err != nil {
		return 0, err
	}
	active := ctxfmt.Active(all)
	if len(all) == len(active) {
		return 0, nil
	}
	var buf []byte
	w := byteWriter{&buf}
	for _, e := range active {
		if err := ctxfmt.Append(w, e); err != nil {
			return 0, err
		}
	}
	if err := writeFileAtomic(filepath.Join(s.sessionDir(id), contextFile), buf); err != nil {
		return 0, err
	}
	return len(all) - len(active), nil
}

// importLegacyContextLocked folds a pre-JSONL context.md into the log once, so
// an existing hub keeps its memory across the upgrade. Caller holds the lock.
func (s *Store) importLegacyContextLocked(id string, sess *Session) error {
	if sess.ContextImported {
		return nil
	}
	dir := s.sessionDir(id)
	body, err := os.ReadFile(filepath.Join(dir, legacyContextFile))
	if err != nil || len(body) == 0 {
		// Nothing to import; record that so we do not stat it again.
		sess.ContextImported = true
		return s.putSessionLocked(*sess)
	}
	f, err := os.OpenFile(filepath.Join(dir, contextFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	sess.ContextSeq++
	entry := ctxfmt.Entry{
		ID:      ctxfmt.FormatID(sess.ContextSeq),
		At:      time.Now().UTC(),
		Kind:    ctxfmt.KindOverview,
		Role:    "backend",
		Subject: "imported",
		Body:    string(body),
	}
	if err := ctxfmt.Append(f, entry); err != nil {
		return err
	}
	sess.ContextImported = true
	sess.ContextVersion++
	return s.putSessionLocked(*sess)
}

// byteWriter lets ctxfmt.Append build an in-memory file.
type byteWriter struct{ buf *[]byte }

func (w byteWriter) Write(p []byte) (int, error) {
	*w.buf = append(*w.buf, p...)
	return len(p), nil
}

// roleFile is one role's own context, in the same append-only entry format as
// the shared memory.
func roleFile(role string) string { return filepath.Join("roles", role+".jsonl") }

// AppendRoleEntries adds facts to one role's context.
//
// Appending is what lets SEVERAL Claude Code sessions work as the same role at
// once. They all contribute to one role context, and because a newer fact about
// a subject shadows the older one, three backend sessions converge instead of
// overwriting each other — which a read-modify-write of a document could not do.
func (s *Store) AppendRoleEntries(id, role string, entries []ctxfmt.Entry) ([]ctxfmt.Entry, error) {
	if !chatfmt.ValidRole(role) {
		return nil, fmt.Errorf("role %q: %w", role, ErrNotFound)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sess, err := s.getSessionLocked(id)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(s.sessionDir(id), roleFile(role))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make([]ctxfmt.Entry, 0, len(entries))
	for _, e := range entries {
		if e.At.IsZero() {
			e.At = time.Now().UTC()
		}
		e.Scope = ctxfmt.ScopeRole
		sess.ContextSeq++
		e.ID = ctxfmt.FormatID(sess.ContextSeq)
		if err := ctxfmt.Append(f, e); err != nil {
			return out, err
		}
		out = append(out, e)
	}
	info, ok := sess.RolesSeen[role]
	if !ok {
		info.JoinedAt = time.Now().UTC()
	}
	info.LastSync = time.Now().UTC()
	sess.RolesSeen[role] = info
	return out, s.putSessionLocked(sess)
}

// RoleEntries returns one role's whole log, oldest first.
func (s *Store) RoleEntries(id, role string) ([]ctxfmt.Entry, error) {
	if !chatfmt.ValidRole(role) {
		return nil, fmt.Errorf("role %q: %w", role, ErrNotFound)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.getSessionLocked(id); err != nil {
		return nil, err
	}
	f, err := os.Open(filepath.Join(s.sessionDir(id), roleFile(role)))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	return ctxfmt.Parse(f)
}

// ActiveRoleContext returns what is true now for one role.
func (s *Store) ActiveRoleContext(id, role string) ([]ctxfmt.Entry, error) {
	all, err := s.RoleEntries(id, role)
	if err != nil {
		return nil, err
	}
	return ctxfmt.Active(all), nil
}
