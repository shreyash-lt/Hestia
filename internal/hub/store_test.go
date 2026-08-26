package hub

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(t.TempDir(), 7777)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustSession(t *testing.T, s *Store) Session {
	t.Helper()
	sess, err := s.CreateSession("checkout-feature")
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestAppendAssignsSequentialIDs(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)
	for i := 1; i <= 3; i++ {
		m, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "hi"})
		if err != nil {
			t.Fatal(err)
		}
		if want := chatfmt.FormatID(i); m.ID != want {
			t.Fatalf("message %d got id %q, want %q", i, m.ID, want)
		}
	}
	msgs, err := s.ReadChat(sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("read %d messages, want 3", len(msgs))
	}
	if got := len(mustChat(t, s, sess.ID, chatfmt.FormatID(1))); got != 2 {
		t.Fatalf("after msg-000001 got %d messages, want 2", got)
	}
}

func mustChat(t *testing.T, s *Store, id, after string) []chatfmt.Message {
	t.Helper()
	msgs, err := s.ReadChat(id, after)
	if err != nil {
		t.Fatal(err)
	}
	return msgs
}

// Reopening the data dir must reuse sessions and continue the ID sequence
// (DESIGN.md §4.1: never wipe anything).
func TestReopenReusesSessionsAndSequence(t *testing.T) {
	dir := t.TempDir()
	s1, err := OpenStore(dir, 7777)
	if err != nil {
		t.Fatal(err)
	}
	sess := mustSession(t, s1)
	if _, err := s1.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "first"}); err != nil {
		t.Fatal(err)
	}
	token := s1.Config().AuthToken

	s2, err := OpenStore(dir, 7777)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Config().AuthToken != token {
		t.Error("auth token changed across restart; teammates' configs would break")
	}
	sessions, err := s2.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != sess.ID {
		t.Fatalf("after restart got %v, want the original session", sessions)
	}
	m, err := s2.AppendMessage(sess.ID, chatfmt.Message{From: "frontend", To: "all", Type: chatfmt.TypeChat, Body: "second"})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != chatfmt.FormatID(2) {
		t.Fatalf("id after restart = %q, want msg-000002", m.ID)
	}
}

func TestRolesAndContext(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)

	if err := s.WriteRole(sess.ID, "backend", "# BE\n## Current interfaces\nGET /users\n"); err != nil {
		t.Fatal(err)
	}
	body, err := s.ReadRole(sess.ID, "backend")
	if err != nil || !strings.Contains(body, "GET /users") {
		t.Fatalf("role round-trip failed: %q, %v", body, err)
	}
	updated, err := s.GetSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.RolesSeen["backend"].LastSync.IsZero() {
		t.Error("writing a role file should stamp last sync time")
	}
	if _, err := s.ReadRole(sess.ID, "pm"); err == nil {
		t.Error("expected an error for an unknown role")
	}
	if _, err := s.WriteContext(sess.ID, "# Feature overview\n", -1); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ReadContext(sess.ID); got != "# Feature overview\n" {
		t.Errorf("context = %q", got)
	}
}

func TestArtifacts(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)

	art, err := s.PutArtifact(sess.ID, "openapi.yaml", "the API contract", "backend", []byte("openapi: 3.0.0"), "")
	if err != nil {
		t.Fatal(err)
	}
	if art.Version != 1 {
		t.Fatalf("first upload version = %d, want 1", art.Version)
	}
	art, err = s.PutArtifact(sess.ID, "openapi.yaml", "the API contract v2", "backend", []byte("openapi: 3.1.0"), "summary: two endpoints")
	if err != nil {
		t.Fatal(err)
	}
	if art.Version != 2 {
		t.Fatalf("second upload version = %d, want 2", art.Version)
	}

	if !art.HasSummary {
		t.Error("metadata must advertise the summary in the same write that stores it")
	}
	content, meta, err := s.GetArtifact(sess.ID, "openapi.yaml", true)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "summary: two endpoints" || !meta.HasSummary {
		t.Errorf("summary read = %q (has_summary=%v), want the summary", content, meta.HasSummary)
	}
	content, _, err = s.GetArtifact(sess.ID, "openapi.yaml", false)
	if err != nil || string(content) != "openapi: 3.1.0" {
		t.Errorf("full read = %q, %v", content, err)
	}

	if _, err := s.PutArtifact(sess.ID, "openapi.yaml", "v3", "backend", []byte("openapi: 3.1.1"), ""); err != nil {
		t.Fatal(err)
	}
	if _, meta, _ := s.GetArtifact(sess.ID, "openapi.yaml", true); !meta.HasSummary {
		t.Error("re-uploading without a summary silently stripped the existing one")
	}

	list, err := s.ListArtifacts(sess.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("artifact index = %v, %v", list, err)
	}
	if _, _, err := s.GetArtifact(sess.ID, "nope.yaml", false); err == nil {
		t.Error("expected not-found for a missing artifact")
	}
}

// An artifact name must never escape the artifacts directory.
func TestArtifactNameTraversalRejected(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)
	for _, name := range []string{"../../evil", "/etc/passwd", "..", "", "x.meta.json"} {
		if _, err := s.PutArtifact(sess.ID, name, "", "backend", []byte("x"), ""); err == nil {
			// filepath.Base collapses traversal, so also assert nothing landed outside.
			if _, statErr := os.Stat(filepath.Join(s.DataDir(), "evil")); statErr == nil {
				t.Fatalf("artifact %q escaped the session directory", name)
			}
		}
	}
}

func TestCursors(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)
	if err := s.SetCursor(sess.ID, "backend", chatfmt.FormatID(4)); err != nil {
		t.Fatal(err)
	}
	cur, err := s.Cursors(sess.ID)
	if err != nil || cur["backend"] != chatfmt.FormatID(4) {
		t.Fatalf("cursors = %v, %v", cur, err)
	}
}

func TestCompactionFoldsOldMessages(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.CompactThreshold = 5
	sess := mustSession(t, s)

	total := KeepAfterCompaction + 7
	for i := 0; i < total; i++ {
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "msg"}); err != nil {
			t.Fatal(err)
		}
	}
	flagged, err := s.MaybeFlagCompaction(sess.ID)
	if err != nil || !flagged {
		t.Fatalf("expected the session to be flagged: %v, %v", flagged, err)
	}
	ok, err := s.ClaimCompaction(sess.ID, "backend")
	if err != nil || !ok {
		t.Fatalf("first claim should succeed: %v, %v", ok, err)
	}
	if ok, _ := s.ClaimCompaction(sess.ID, "frontend"); ok {
		t.Error("a second claimer got the job; the lock does not hold")
	}

	folded, err := s.CommitCompaction(sess.ID, "backend", chatfmt.FormatID(7))
	if err != nil {
		t.Fatal(err)
	}
	if folded != 7 {
		t.Fatalf("folded %d messages, want 7", folded)
	}
	live, err := s.ReadChat(sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != KeepAfterCompaction {
		t.Fatalf("chat.md kept %d messages, want %d", len(live), KeepAfterCompaction)
	}
	if live[0].ID != chatfmt.FormatID(8) {
		t.Fatalf("oldest live message is %s, want msg-000008", live[0].ID)
	}
	archived, err := os.ReadFile(filepath.Join(s.sessionDir(sess.ID), "chat.archive.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := chatfmt.Parse(strings.NewReader(string(archived))); len(got) != 7 {
		t.Fatalf("archive holds %d messages, want 7", len(got))
	}
	// New messages keep counting up: IDs are never reused after a fold.
	m, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "after"})
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != chatfmt.FormatID(total+1) {
		t.Fatalf("post-compaction id = %s, want %s", m.ID, chatfmt.FormatID(total+1))
	}
}

func TestSlugsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		seen[NewSlug()] = true
	}
	if len(seen) < 40 {
		t.Errorf("only %d distinct slugs out of 50; collisions will be common", len(seen))
	}
}

// The live message count is maintained on append so the compaction check does
// not re-parse chat.md after every post. It must survive a restart and a fold.
func TestLiveCountTracksChat(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	sess := mustSession(t, s)
	for i := 0; i < 5; i++ {
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "hi"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LiveCount != 5 {
		t.Fatalf("LiveCount = %d, want 5", got.LiveCount)
	}

	// A session written before LiveCount existed is reconciled on startup.
	got.LiveCount = 0
	if err := s.putSessionLocked(got); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.ListSessions(); err != nil {
		t.Fatal(err)
	}
	reconciled, err := s2.GetSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reconciled.LiveCount != 5 {
		t.Errorf("LiveCount after reconcile = %d, want 5", reconciled.LiveCount)
	}
}

// Compaction must archive exactly what the claimer distilled. Teammates keep
// talking during the `claude -p` pass; those newer messages are not in the new
// context.md, so sweeping them into the archive would drop them out of the
// team's memory entirely — present on disk, absent from the summary that
// replaced the transcript.
func TestCompactionArchivesOnlyWhatWasDistilled(t *testing.T) {
	s := newStore(t)
	s.cfg.CompactThreshold = 5
	sess := mustSession(t, s)

	total := KeepAfterCompaction + 10
	for i := 0; i < total; i++ {
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "frontend", To: "all", Type: chatfmt.TypeChat, Body: "before the pass"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.MaybeFlagCompaction(sess.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimCompaction(sess.ID, "backend"); err != nil || !ok {
		t.Fatalf("claim failed: %v, %v", ok, err)
	}
	// The claimer was handed messages 1..10 to distil.
	claimed := 10
	throughID := chatfmt.FormatID(claimed)

	// While it distils, three more messages arrive.
	for i := 0; i < 3; i++ {
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "qa", To: "all", Type: chatfmt.TypeChat, Body: "posted during the pass"}); err != nil {
			t.Fatal(err)
		}
	}

	folded, err := s.CommitCompaction(sess.ID, "backend", throughID)
	if err != nil {
		t.Fatal(err)
	}
	if folded != claimed {
		t.Fatalf("archived %d messages, want exactly the %d that were distilled", folded, claimed)
	}

	live, err := s.ReadChat(sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != total+3-claimed {
		t.Fatalf("chat.md holds %d messages, want %d", len(live), total+3-claimed)
	}
	for _, m := range live {
		if seq, _ := chatfmt.ParseID(m.ID); seq <= claimed {
			t.Errorf("%s should have been archived", m.ID)
		}
	}
	// The messages posted mid-pass are still live, so the next round folds them.
	kept := 0
	for _, m := range live {
		if m.Body == "posted during the pass" {
			kept++
		}
	}
	if kept != 3 {
		t.Errorf("%d of the 3 mid-pass messages survived in chat.md; the rest were archived without being distilled", kept)
	}
	if got, err := s.GetSession(sess.ID); err != nil || got.LiveCount != len(live) {
		t.Errorf("LiveCount = %d, want %d", got.LiveCount, len(live))
	}
}

// A commit with no through-id releases the claim without archiving anything.
func TestCommitCompactionWithoutThroughIDArchivesNothing(t *testing.T) {
	s := newStore(t)
	s.cfg.CompactThreshold = 2
	sess := mustSession(t, s)
	for i := 0; i < 5; i++ {
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.MaybeFlagCompaction(sess.ID); err != nil {
		t.Fatal(err)
	}
	folded, err := s.CommitCompaction(sess.ID, "backend", "")
	if err != nil {
		t.Fatal(err)
	}
	if folded != 0 {
		t.Errorf("folded %d, want 0", folded)
	}
	if live, _ := s.ReadChat(sess.ID, ""); len(live) != 5 {
		t.Errorf("chat.md holds %d messages, want all 5", len(live))
	}
	got, err := s.GetSession(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CompactionPending {
		t.Error("the claim was not released")
	}
}

// context.md is written by all three members independently. A write built on a
// stale read must be refused, not silently applied over a teammate's update.
func TestContextOptimisticConcurrency(t *testing.T) {
	s := newStore(t)
	sess := mustSession(t, s)

	body, version, err := s.ReadContextVersioned(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" || version != 0 {
		t.Fatalf("fresh session: body=%q version=%d", body, version)
	}

	// BE reads v0 and writes.
	v1, err := s.WriteContext(sess.ID, "# ctx\nBE was here\n", 0)
	if err != nil || v1 != 1 {
		t.Fatalf("first write: v%d, %v", v1, err)
	}

	// FE also read v0, and must now lose.
	if _, err := s.WriteContext(sess.ID, "# ctx\nFE clobbers\n", 0); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale write got %v, want a version conflict", err)
	}
	got, _, _ := s.ReadContextVersioned(sess.ID)
	if !strings.Contains(got, "BE was here") {
		t.Errorf("the losing write was applied anyway: %q", got)
	}

	// After re-reading, FE succeeds.
	_, current, _ := s.ReadContextVersioned(sess.ID)
	if _, err := s.WriteContext(sess.ID, "# ctx\nBE and FE\n", current); err != nil {
		t.Fatalf("write after re-read: %v", err)
	}
	got, v3, _ := s.ReadContextVersioned(sess.ID)
	if !strings.Contains(got, "BE and FE") || v3 != 2 {
		t.Errorf("final context %q at v%d", got, v3)
	}

	// A negative version forces the write (compaction already holds a claim).
	if _, err := s.WriteContext(sess.ID, "# ctx\nforced\n", -1); err != nil {
		t.Fatalf("forced write: %v", err)
	}
}

// A person is one user across every session they take part in, so a dashboard
// can answer "which teams am I on".
func TestUsersAcrossSessions(t *testing.T) {
	s := newStore(t)
	one, err := s.CreateSession("checkout")
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.CreateSession("billing")
	if err != nil {
		t.Fatal(err)
	}

	// User A is in both; B only in the first; C only in the second.
	for _, tc := range []struct{ sess, user, name, role string }{
		{one.ID, "u-a", "ana", "backend"},
		{one.ID, "u-b", "ben", "frontend"},
		{two.ID, "u-a", "ana", "backend"},
		{two.ID, "u-c", "cara", "qa"},
		{one.ID, "u-a", "ana", "qa"}, // same person, second role
	} {
		if err := s.TouchUser(tc.sess, tc.user, tc.name, tc.role); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.GetSession(one.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Users) != 2 {
		t.Fatalf("checkout has %d users, want 2", len(got.Users))
	}
	ana := got.Users["u-a"]
	if ana.Name != "ana" || len(ana.Roles) != 2 {
		t.Errorf("ana in checkout = %+v, want both her roles recorded once each", ana)
	}
	if ana.LastSeen.IsZero() || ana.JoinedAt.IsZero() {
		t.Error("user timestamps were not stamped")
	}

	// Touching again must not duplicate a role.
	if err := s.TouchUser(one.ID, "u-a", "ana", "backend"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetSession(one.ID)
	if len(got.Users["u-a"].Roles) != 2 {
		t.Errorf("roles duplicated: %v", got.Users["u-a"].Roles)
	}

	// The dashboard question: which sessions is each person in?
	sessions, err := s.ListSessions()
	if err != nil {
		t.Fatal(err)
	}
	forUser := func(u string) []string {
		var out []string
		for _, sess := range sessions {
			if _, ok := sess.Users[u]; ok {
				out = append(out, sess.Name)
			}
		}
		sort.Strings(out)
		return out
	}
	if got := forUser("u-a"); len(got) != 2 {
		t.Errorf("ana is in %v, want both sessions", got)
	}
	if got := forUser("u-b"); len(got) != 1 || got[0] != "checkout" {
		t.Errorf("ben is in %v, want only checkout", got)
	}
	if got := forUser("u-c"); len(got) != 1 || got[0] != "billing" {
		t.Errorf("cara is in %v, want only billing", got)
	}
	if got := forUser("u-nobody"); len(got) != 0 {
		t.Errorf("an unknown user is in %v", got)
	}
}
