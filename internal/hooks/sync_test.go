package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

// fakeRunner stands in for `claude -p`: it records prompts and replies with a
// canned answer per template, so the whole sync pass runs without a model.
type fakeRunner struct {
	prompts []string
	replies []string
}

func (f *fakeRunner) Mode() string { return "claude" }

func (f *fakeRunner) Run(_ context.Context, prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.replies) == 0 {
		return "", fmt.Errorf("fakeRunner ran out of replies")
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	return reply, nil
}

// syncFixture is a live hub, a session, a member config and a synthetic
// Claude Code transcript.
type syncFixture struct {
	t          *testing.T
	client     *hubclient.Client
	cfg        *config.Config
	session    hub.Session
	transcript string
	projectDir string
}

func newSyncFixture(t *testing.T) *syncFixture {
	t.Helper()
	t.Setenv("HESTIA_HOME", t.TempDir())

	store, err := hub.OpenStore(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	srv := hub.New(store)
	srv.SetLogger(log.New(io.Discard, "", 0))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	cfg := &config.Config{
		HubURL: ts.URL, AuthToken: store.Config().AuthToken,
		Name: "shreyash", DefaultRole: "backend", EmberMode: "claude",
	}
	client, err := hubclient.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := client.CreateSession(context.Background(), "checkout")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ActiveSession = sess.ID

	return &syncFixture{t: t, client: client, cfg: cfg, session: sess, transcript: writeTranscript(t, 14)}
}

// writeTranscript builds a synthetic transcript JSONL with n turns and a file
// edit, so it clears the "trivial delta" heuristic.
func writeTranscript(t *testing.T, turns int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	enc := json.NewEncoder(f)
	for i := 0; i < turns; i++ {
		role := "user"
		content := []map[string]any{{"type": "text", "text": fmt.Sprintf("please switch /users to cursor pagination (%d)", i)}}
		if i%2 == 1 {
			role = "assistant"
			content = []map[string]any{
				{"type": "text", "text": fmt.Sprintf("done — /users now returns {items, next_cursor} (%d)", i)},
				{"type": "tool_use", "name": "Edit"},
			}
		}
		if err := enc.Encode(map[string]any{
			"type": role, "uuid": fmt.Sprintf("uuid-%03d", i),
			"message": map[string]any{"role": role, "content": content},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func (f *syncFixture) syncer(runner *fakeRunner) *Syncer {
	return &Syncer{
		Config:     f.cfg,
		Client:     f.client,
		Runner:     runner,
		Session:    f.session.ID,
		Role:       "backend",
		ProjectDir: f.projectDir,
	}
}

func (f *syncFixture) input() HookInput {
	return HookInput{SessionID: "claude-session-1", TranscriptPath: f.transcript, CWD: "/tmp/project", HookEventName: "Stop"}
}

// M6: a sync updates the role file on the hub and posts one notice.
func TestSyncUpdatesRoleFileAndPostsNotice(t *testing.T) {
	f := newSyncFixture(t)
	runner := &fakeRunner{replies: []string{
		"- `/users` now returns `{items, next_cursor}` — breaking change\n- old `page` parameter removed",
		`{"scope":"team","kind":"contract","subject":"GET /users","body":"returns {items, next_cursor}"}`,
	}}

	res, err := f.syncer(runner).Run(context.Background(), f.input())
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "" {
		t.Fatalf("sync skipped: %s", res.Skipped)
	}
	if !res.Notified {
		t.Error("no notice was posted; teammates would never learn about the change")
	}

	entries, err := f.client.ContextEntries(context.Background(), f.session.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if strings.Contains(e.Body, "next_cursor") {
			found = true
		}
	}
	if !found {
		t.Errorf("the contract never reached the shared memory: %+v", entries)
	}

	msgs, err := f.client.Chat(context.Background(), f.session.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("posted %d messages, want exactly 1", len(msgs))
	}
	if msgs[0].Type != chatfmt.TypeNotice || !strings.HasPrefix(msgs[0].Body, "BACKEND: ") {
		t.Errorf("notice = %+v", msgs[0])
	}
	if !strings.Contains(msgs[0].Body, "+1 more") {
		t.Errorf("notice should mention the extra bullet: %q", msgs[0].Body)
	}
	// The prompts must carry the actual transcript, not just the template.
	if !strings.Contains(runner.prompts[0], "cursor pagination") {
		t.Error("the distillation prompt did not include the transcript delta")
	}
}

// M6: running twice must be a no-op the second time (high-water mark works).
func TestSyncIsIdempotent(t *testing.T) {
	f := newSyncFixture(t)
	first := &fakeRunner{replies: []string{"- `/users` is now cursor paginated", `{"scope":"team","kind":"contract","subject":"GET /users","body":"cursor paginated"}`}}
	if _, err := f.syncer(first).Run(context.Background(), f.input()); err != nil {
		t.Fatal(err)
	}

	// A runner with no replies fails loudly if the second run tries to distil.
	second := &fakeRunner{}
	res, err := f.syncer(second).Run(context.Background(), f.input())
	if err != nil {
		t.Fatalf("second run should not have called the model: %v", err)
	}
	if res.Skipped != "no new turns" {
		t.Errorf("second run skipped with %q, want \"no new turns\"", res.Skipped)
	}
	if len(second.prompts) != 0 {
		t.Errorf("second run made %d model calls, want 0", len(second.prompts))
	}
}

// A delta the model deems irrelevant advances the mark but posts nothing.
func TestSyncSkipsIrrelevantWork(t *testing.T) {
	f := newSyncFixture(t)
	runner := &fakeRunner{replies: []string{"NOTHING_RELEVANT"}}

	res, err := f.syncer(runner).Run(context.Background(), f.input())
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped == "" || res.Notified {
		t.Fatalf("result = %+v, want a skip with no notice", res)
	}
	msgs, _ := f.client.Chat(context.Background(), f.session.ID, "")
	if len(msgs) != 0 {
		t.Errorf("posted %d messages for irrelevant work, want 0", len(msgs))
	}
	// The mark advanced, so this delta is not reconsidered.
	if res2, _ := f.syncer(&fakeRunner{}).Run(context.Background(), f.input()); res2.Skipped != "no new turns" {
		t.Errorf("second run = %q, want \"no new turns\"", res2.Skipped)
	}
}

// A small delta with no edits must never reach the model.
func TestSyncSkipsTrivialDeltas(t *testing.T) {
	f := newSyncFixture(t)
	f.transcript = writeTinyTranscript(t)
	runner := &fakeRunner{}

	res, err := f.syncer(runner).Run(context.Background(), f.input())
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "delta too small to be worth a sync" {
		t.Errorf("skipped with %q", res.Skipped)
	}
	if len(runner.prompts) != 0 {
		t.Error("a trivial delta reached the model; the cheap heuristic is not working")
	}
}

func writeTinyTranscript(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tiny.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for i := 0; i < 3; i++ {
		enc.Encode(map[string]any{
			"type": "user", "uuid": fmt.Sprintf("tiny-%d", i),
			"message": map[string]any{"role": "user", "content": "what does this do?"},
		})
	}
	return path
}

// The Stop hook runs after every turn of every session on this machine. With
// no hestia session configured it must cost effectively nothing.
func TestSyncExitsFastWithoutActiveSession(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_SESSION_ID", "some-unbound-session")

	start := time.Now()
	res, err := Sync(context.Background(), strings.NewReader(`{"session_id":"x","transcript_path":"/nope","cwd":"/tmp"}`))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Skipped, "not bound") {
		t.Errorf("skipped with %q, want the binding guard", res.Skipped)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("took %s with no session configured; the hook must exit in well under 100ms", elapsed)
	}
}

// A ember turn spawning `claude -p` must not trigger a sync, which would
// spawn another ember turn, forever.
func TestSyncRefusesToRecurse(t *testing.T) {
	t.Setenv("HESTIA_HOME", t.TempDir())
	t.Setenv("HESTIA_INTERNAL", "1")

	res, err := Sync(context.Background(), strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "invoked by hestia itself" {
		t.Errorf("skipped with %q, want the recursion guard", res.Skipped)
	}
}

func TestHeadline(t *testing.T) {
	if got := headline("- first thing\n- second thing"); got != "first thing (+1 more in my role file)" {
		t.Errorf("headline = %q", got)
	}
	if got := headline("  \n\n"); got != "" {
		t.Errorf("empty updates should give an empty headline, got %q", got)
	}
	long := "- " + strings.Repeat("x", 400)
	if got := headline(long); len(got) > 250 {
		t.Errorf("headline is %d chars; it must stay chat-sized", len(got))
	}
}

// The scenario that matters in daily use: you are mid-feature with hestia
// joined for one repo, and you open a Claude Code session on something else
// entirely. That work must not be distilled into your role file, and the team
// must not be told about it.
func TestSyncIgnoresSessionsFromAnotherProject(t *testing.T) {
	f := newSyncFixture(t)
	f.projectDir = t.TempDir() // the repo we bound from

	elsewhere := t.TempDir() // an unrelated repo, same machine
	input := f.input()
	input.CWD = elsewhere

	// No replies queued: if the sync tried to distil, the runner would error.
	runner := &fakeRunner{}
	res, err := f.syncer(runner).Run(context.Background(), input)
	if err != nil {
		t.Fatalf("the hook must never fail the outer session: %v", err)
	}
	if !strings.Contains(res.Skipped, "outside the bound project") {
		t.Errorf("skipped with %q, want the project guard", res.Skipped)
	}
	if len(runner.prompts) != 0 {
		t.Errorf("%d model call(s) made for unrelated work", len(runner.prompts))
	}

	body, err := f.client.Role(context.Background(), f.session.ID, "backend")
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(body) != "" {
		t.Errorf("the role file was polluted by another project:\n%s", body)
	}
	msgs, err := f.client.Chat(context.Background(), f.session.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Errorf("the team was told about unrelated work: %+v", msgs)
	}

	// And the same delta from inside the project DOES sync — proving the guard
	// is scoping, not just switching syncing off.
	inside := filepath.Join(f.projectDir, "internal", "handlers")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	input.CWD = inside
	ok := &fakeRunner{replies: []string{"- `/users` is now cursor paginated", `{"scope":"team","kind":"contract","subject":"GET /users","body":"cursor paginated"}`}}
	res, err = f.syncer(ok).Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != "" {
		t.Fatalf("work inside the project was skipped: %s", res.Skipped)
	}
	if !res.Notified {
		t.Error("work inside the project should reach the team")
	}
}

// The feature: several Claude Code sessions can work as the SAME role at once
// and all contribute to that role's context.
//
// This is only safe because facts are appended. A read-modify-write of a role
// document would let the second session's write land on a copy the first had
// already changed, and one of them would vanish.
func TestSeveralSessionsShareOneRole(t *testing.T) {
	f := newSyncFixture(t)
	ctx := context.Background()

	// Three backend sessions, each learning a different part of the system.
	work := []struct{ session, subject, body string }{
		{"cs-1", "auth middleware", "validates the bearer token before every handler"},
		{"cs-2", "retry policy", "three attempts with exponential backoff"},
		{"cs-3", "db pool", "max 20 connections, 5s acquire timeout"},
	}
	for _, w := range work {
		runner := runnerFnNew(func(string) (string, error) {
			return `{"scope":"role","kind":"contract","subject":"` + w.subject + `","body":"` + w.body + `"}`, nil
		})
		s := &Syncer{
			Config: f.cfg, Client: f.client, Runner: runner,
			Session: f.session.ID, Role: "backend", ClaudeSession: w.session,
		}
		if _, role, err := s.recordFacts(ctx, "- changed the "+w.subject+" interface"); err != nil || role == 0 {
			t.Fatalf("%s contributed nothing: role=%d err=%v", w.session, role, err)
		}
	}

	entries, err := f.client.RoleEntries(ctx, f.session.ID, "backend", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("backend context holds %d facts from 3 sessions, want 3 — one clobbered another: %+v", len(entries), entries)
	}
	bySubject := map[string]string{}
	authors := map[string]bool{}
	for _, e := range entries {
		bySubject[e.Subject] = e.Body
		authors[e.Author] = true
		if e.Role != "backend" {
			t.Errorf("fact attributed to %q, want backend", e.Role)
		}
	}
	for _, w := range work {
		if bySubject[w.subject] != w.body {
			t.Errorf("%q is missing or wrong: %q", w.subject, bySubject[w.subject])
		}
	}
	// Each fact remembers which session contributed it, since the role alone
	// no longer identifies where it came from.
	if len(authors) != 3 {
		t.Errorf("facts came from %d distinct sessions, want 3: %v", len(authors), authors)
	}

	// And a fourth session correcting an earlier one supersedes rather than
	// duplicating — the same projection that bounds the shared memory.
	corrector := runnerFnNew(func(string) (string, error) {
		return `{"scope":"role","kind":"contract","subject":"retry policy","body":"five attempts, jittered backoff"}`, nil
	})
	s := &Syncer{
		Config: f.cfg, Client: f.client, Runner: corrector,
		Session: f.session.ID, Role: "backend", ClaudeSession: "cs-4",
	}
	if _, role, err := s.recordFacts(ctx, "- changed the retry policy interface"); err != nil || role == 0 {
		t.Fatalf("the correction was not recorded: %v", err)
	}
	entries, _ = f.client.RoleEntries(ctx, f.session.ID, "backend", false)
	if len(entries) != 3 {
		t.Fatalf("after a correction the context holds %d facts, want 3", len(entries))
	}
	for _, e := range entries {
		if e.Subject == "retry policy" && !strings.Contains(e.Body, "five attempts") {
			t.Errorf("the correction did not win: %q", e.Body)
		}
	}
}
