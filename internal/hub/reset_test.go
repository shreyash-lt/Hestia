package hub

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
)

func TestDeleteAllSessionsKeepsTheHubAndItsToken(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 7777)
	if err != nil {
		t.Fatal(err)
	}
	token := s.Config().AuthToken
	for i := 0; i < 3; i++ {
		sess, err := s.CreateSession("feature")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AppendMessage(sess.ID, chatfmt.Message{From: "backend", To: "all", Type: chatfmt.TypeChat, Body: "hi"}); err != nil {
			t.Fatal(err)
		}
	}

	n, err := s.DeleteAllSessions()
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("removed %d sessions, want 3", n)
	}
	left, err := s.ListSessions()
	if err != nil || len(left) != 0 {
		t.Fatalf("sessions left: %v (%v)", left, err)
	}
	// The token must survive: teammates' configs still point at this hub.
	if _, err := os.Stat(filepath.Join(dir, "hub.json")); err != nil {
		t.Errorf("hub.json was deleted: %v", err)
	}
	reopened, err := OpenStore(dir, 7777)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Config().AuthToken != token {
		t.Error("the auth token changed; every teammate would have to be re-issued one")
	}
	// The hub still works afterwards.
	if _, err := reopened.CreateSession("fresh start"); err != nil {
		t.Errorf("could not create a session after the reset: %v", err)
	}
}

func TestDeleteSession(t *testing.T) {
	s := newStore(t)
	keep := mustSession(t, s)
	drop, err := s.CreateSession("doomed")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSession(drop.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSession(drop.ID); err == nil {
		t.Error("the session is still readable after deletion")
	}
	if _, err := s.GetSession(keep.ID); err != nil {
		t.Errorf("deleting one session removed another: %v", err)
	}
	if err := s.DeleteSession("no-such-session"); err == nil {
		t.Error("deleting a missing session should report not-found")
	}
}

// A session id comes straight from the command line, so it must never be able
// to point the delete at something outside the sessions directory.
func TestDeleteSessionRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	canary := filepath.Join(dir, "hub.json")
	for _, bad := range []string{"../../etc", "..", ".", "", "  ", "../hub.json", "sessions/../../..", ".hidden"} {
		if err := s.DeleteSession(bad); err == nil {
			t.Errorf("DeleteSession(%q) was accepted", bad)
		}
	}
	if _, err := os.Stat(canary); err != nil {
		t.Fatalf("hub.json was destroyed by a traversal attempt: %v", err)
	}
}
