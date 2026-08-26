package e2e

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/daemon"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// scriptedRunner stands in for `claude -p` in tests that must exercise a
// non-echo code path (compaction is skipped in echo mode by design).
type scriptedRunner struct {
	mu      sync.Mutex
	reply   string
	prompts []string
}

func (r *scriptedRunner) Mode() string { return "claude" }

func (r *scriptedRunner) Run(_ context.Context, prompt string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prompts = append(r.prompts, prompt)
	return r.reply, nil
}

func (r *scriptedRunner) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prompts...)
}

// Once the chat outgrows its threshold, exactly one member folds the old
// messages into context.md and the hub archives them — without losing anything
// posted while the distillation was running.
func TestCompactionFoldsChatIntoContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A hub whose threshold is low enough to trigger in a test. The value is
	// part of hub.json, so it is set the same way an operator would.
	dataDir := t.TempDir()
	threshold := hub.KeepAfterCompaction + 3
	writeHubConfig(t, dataDir, threshold)

	store, err := hub.OpenStore(dataDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := hub.New(store)
	srv.SetLogger(log.New(io.Discard, "", 0))
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cfg := &config.Config{HubURL: ts.URL, AuthToken: store.Config().AuthToken, Name: "shreyash", DefaultRole: "backend", EmberMode: "claude"}
	client, err := hubclient.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := client.CreateSession(ctx, "checkout-feature")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("HESTIA_HOME", t.TempDir())
	// The compaction pass now emits context ENTRIES, not a rewritten document.
	runner := &scriptedRunner{reply: `{"kind":"contract","subject":"GET /users","body":"returns {items, next_cursor}"}`}
	d := daemon.New(client, cfg, sess.ID, "backend", runner)
	go func() { _ = d.Run(ctx) }()
	waitFor(t, 5*time.Second, "the backend daemon to connect", func() bool { return srv.Online(sess.ID, "backend") })

	// Fill the chat past the threshold. These are notices, so no ember turn
	// is triggered and the only model call in this test is the compaction pass.
	for i := 0; i < threshold+1; i++ {
		if _, err := client.Post(ctx, sess.ID, hub.PostMessage{
			From: "frontend", To: "all", Type: chatfmt.TypeNotice, Body: "progress update",
		}); err != nil {
			t.Fatal(err)
		}
	}

	waitFor(t, 30*time.Second, "the compaction pass to run", func() bool {
		return len(runner.seen()) > 0
	})
	// chat.md is not trimmed to exactly KeepAfterCompaction: only the messages
	// the claimer actually distilled are archived, so anything posted during
	// the pass stays live for the next round. Wait for the archive to appear
	// rather than for a particular live count.
	archivePath := filepath.Join(dataDir, "sessions", sess.ID, "chat.archive.jsonl")
	waitFor(t, 30*time.Second, "the folded messages to be archived", func() bool {
		info, err := os.Stat(archivePath)
		return err == nil && info.Size() > 0
	})

	entries, err := client.ContextEntries(ctx, sess.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("compaction folded nothing into the shared memory")
	}
	found := false
	for _, e := range entries {
		if strings.Contains(e.Body, "next_cursor") {
			found = true
		}
	}
	if !found {
		t.Errorf("the compacted facts are missing from the shared memory: %+v", entries)
	}
	if prompt := runner.seen()[0]; !strings.Contains(prompt, "checkout-feature") || !strings.Contains(prompt, "progress update") {
		t.Error("the compaction prompt did not carry the session name and the messages being folded")
	}

	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("nothing was archived: %v", err)
	}
	archived, err := chatfmt.Parse(strings.NewReader(string(archive)))
	if err != nil {
		t.Fatal(err)
	}
	live, err := client.Chat(ctx, sess.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	// Nothing is lost and nothing is duplicated: archived + live accounts for
	// every message ever posted, exactly once.
	if got := len(archived) + len(live); got != threshold+1 {
		t.Errorf("archived %d + live %d = %d messages, want %d — compaction dropped or duplicated some",
			len(archived), len(live), got, threshold+1)
	}
	if len(archived) == 0 {
		t.Error("nothing was folded")
	}
	seen := map[string]bool{}
	for _, m := range append(append([]chatfmt.Message{}, archived...), live...) {
		if seen[m.ID] {
			t.Errorf("%s appears in both chat.md and the archive", m.ID)
		}
		seen[m.ID] = true
	}
	// Everything archived is older than everything still live.
	if len(archived) > 0 && len(live) > 0 {
		newestArchived, _ := chatfmt.ParseID(archived[len(archived)-1].ID)
		oldestLive, _ := chatfmt.ParseID(live[0].ID)
		if newestArchived >= oldestLive {
			t.Errorf("archive holds %s but chat.md still starts at %s — the split is out of order",
				archived[len(archived)-1].ID, live[0].ID)
		}
	}
	if sess, err := client.GetSession(ctx, sess.ID); err == nil && sess.CompactionPending {
		t.Error("the compaction flag was never cleared; it would run again forever")
	}

	// The session keeps working afterwards, with ids continuing upward.
	after, err := client.Post(ctx, sess.ID, hub.PostMessage{From: "frontend", To: "all", Type: chatfmt.TypeChat, Body: "still here"})
	if err != nil {
		t.Fatal(err)
	}
	if seq, ok := chatfmt.ParseID(after.ID); !ok || seq != threshold+2 {
		t.Errorf("post-compaction message id = %s, want the sequence to continue", after.ID)
	}
}

func writeHubConfig(t *testing.T, dataDir string, threshold int) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(hub.HubConfig{Port: 0, AuthToken: "test-token-for-compaction", CompactThreshold: threshold})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "hub.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}
