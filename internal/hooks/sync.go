// Package hooks implements the two Claude Code hook helpers: the Stop hook
// that drip-feeds the outer session's work to the team, and the SessionStart
// digest that brings pending team items back (DESIGN.md §8.3, §9).
package hooks

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/distill"
	"github.com/shreyash-lt/Hestia/internal/hub"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
	"github.com/shreyash-lt/Hestia/internal/transcript"
)

// HookInput is the JSON Claude Code writes to a hook's stdin. Only the fields
// hestia needs are declared; unknown fields are ignored by design, so a new
// Claude Code version cannot break the hook.
type HookInput struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
}

// syncMaxChars caps the transcript delta fed to the distillation pass.
const syncMaxChars = 60_000

// SyncResult describes what a sync run did, for logging and tests.
type SyncResult struct {
	Skipped  string // non-empty when nothing was done, and why
	Updates  string // the distilled teammate-facing updates
	Notified bool   // whether a notice was posted to chat
}

// Sync is the Stop hook entry point: it reads the hook JSON from stdin, wires
// up config, hub client and AI runner, and runs one sync.
//
// The hook budget is the whole design here: it must cost nothing when hestia
// is not in use, because it runs after every turn of every session on this
// machine, alongside whatever other tooling the developer already has. Every
// guard below is ordered cheapest-first for that reason.
func Sync(ctx context.Context, in io.Reader) (SyncResult, error) {
	// Guard 1 — cheapest possible: this process was started by a delegate
	// turn. Syncing here would spawn another `claude -p`, which would fire
	// this hook again. Bail before touching the disk.
	if distill.InternalInvocation() {
		return SyncResult{Skipped: "invoked by hestia itself"}, nil
	}

	var input HookInput
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&input); err != nil && err != io.EOF {
		return SyncResult{Skipped: "unreadable hook input"}, nil
	}

	// Guard 2 — no active hestia session means there is nothing to sync to.
	cfg, err := config.Load()
	if err != nil || cfg.ActiveSession == "" || cfg.HubURL == "" || cfg.DefaultRole == "" {
		return SyncResult{Skipped: "no active hestia session"}, nil
	}
	if cfg.DelegateMode == "echo" {
		return SyncResult{Skipped: "delegate_mode is echo"}, nil
	}
	client, err := hubclient.New(cfg)
	if err != nil {
		return SyncResult{Skipped: "hub not configured"}, nil
	}
	syncer := &Syncer{
		Config: cfg,
		Client: client,
		Runner: distill.NewRunner(cfg.DelegateMode, cfg.ClaudeBin, cfg.DelegateModel, cfg.DefaultRole),
	}
	return syncer.Run(ctx, input)
}

// Syncer performs one sync with explicit dependencies, so the whole pass can
// be exercised in tests without a hub over the network or a real model call.
type Syncer struct {
	Config *config.Config
	Client *hubclient.Client
	Runner distill.Runner
}

// Run distils the transcript delta for one Claude Code session into this
// member's role file on the hub, and announces anything teammate-relevant.
func (s *Syncer) Run(ctx context.Context, input HookInput) (SyncResult, error) {
	if input.TranscriptPath == "" {
		return SyncResult{Skipped: "no transcript path in hook input"}, nil
	}

	// This hook fires for EVERY Claude Code session on the machine, in every
	// directory. Work in an unrelated repo must never be distilled into this
	// member's role file, or the team gets told about a feature they have
	// nothing to do with. The check lives here rather than in Sync so that no
	// entry point can bypass it.
	cwd := input.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if !s.Config.InProject(cwd) {
		return SyncResult{Skipped: "session is outside the joined project (" + s.Config.ProjectDir + ")"}, nil
	}

	// Guard 3 — the cheap heuristic, before any model call: has enough
	// happened since last time to be worth a teammate's attention?
	mark := markName(input.SessionID)
	delta, err := transcript.Read(input.TranscriptPath, readMark(mark))
	if err != nil {
		return SyncResult{Skipped: "transcript unreadable"}, nil
	}
	if delta.Empty() {
		return SyncResult{Skipped: "no new turns"}, nil
	}
	if delta.Trivial() {
		writeMark(mark, delta.LastUUID)
		return SyncResult{Skipped: "delta too small to be worth a sync"}, nil
	}

	updates, err := s.distillUpdates(ctx, delta)
	if err != nil {
		return SyncResult{}, err
	}
	if updates == "" {
		// Nothing a teammate would care about. Still advance the mark: this
		// work has been considered and does not need reconsidering.
		writeMark(mark, delta.LastUUID)
		return SyncResult{Skipped: "nothing teammate-relevant in this delta"}, nil
	}

	if err := s.mergeIntoRoleFile(ctx, updates); err != nil {
		return SyncResult{}, err
	}
	// The mark only advances once the hub has the update: a failure halfway
	// must leave the work to be retried, not silently dropped.
	writeMark(mark, delta.LastUUID)

	return SyncResult{Updates: updates, Notified: s.postNotice(ctx, updates)}, nil
}

// distillUpdates turns the transcript delta into teammate-facing bullets.
func (s *Syncer) distillUpdates(ctx context.Context, delta transcript.Delta) (string, error) {
	prompt, err := distill.Render(distill.TemplateSyncUpdate, distill.Vars{
		Role:       s.Config.DefaultRole,
		MemberName: s.Config.Name,
		Transcript: delta.Format(syncMaxChars),
	})
	if err != nil {
		return "", err
	}
	out, err := s.Runner.Run(ctx, prompt)
	if err != nil {
		return "", fmt.Errorf("sync distillation: %w", err)
	}
	out = strings.TrimSpace(out)
	if out == "" || strings.Contains(out, distill.NothingRelevant) {
		return "", nil
	}
	return out, nil
}

// mergeIntoRoleFile rewrites the role file with the new updates folded in.
func (s *Syncer) mergeIntoRoleFile(ctx context.Context, updates string) error {
	existing, err := s.Client.Role(ctx, s.Config.ActiveSession, s.Config.DefaultRole)
	if err != nil {
		return err
	}
	prompt, err := distill.Render(distill.TemplateSyncMerge, distill.Vars{
		Role:        s.Config.DefaultRole,
		MemberName:  s.Config.Name,
		RoleContext: existing,
		Updates:     updates,
	})
	if err != nil {
		return err
	}
	merged, err := s.Runner.Run(ctx, prompt)
	if err != nil {
		return fmt.Errorf("role file merge: %w", err)
	}
	if strings.TrimSpace(merged) == "" {
		return fmt.Errorf("role file merge produced nothing")
	}
	return s.Client.PutRole(ctx, s.Config.ActiveSession, s.Config.DefaultRole, merged)
}

// postNotice announces the change in chat as one short line. Teammates'
// delegates read chat, so this is the drip feed that keeps them current
// without anyone asking a question.
func (s *Syncer) postNotice(ctx context.Context, updates string) bool {
	line := headline(updates)
	if line == "" {
		return false
	}
	_, err := s.Client.Post(ctx, s.Config.ActiveSession, hub.PostMessage{
		From: s.Config.DefaultRole,
		To:   "all",
		Type: chatfmt.TypeNotice,
		Body: fmt.Sprintf("%s: %s", strings.ToUpper(s.Config.DefaultRole), line),
	})
	return err == nil
}

// headline compresses the update bullets into one chat-sized line.
func headline(updates string) string {
	var bullets []string
	for _, l := range strings.Split(updates, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-*• "))
		if l != "" && !strings.HasPrefix(l, "#") {
			bullets = append(bullets, l)
		}
	}
	if len(bullets) == 0 {
		return ""
	}
	line := bullets[0]
	if len(bullets) > 1 {
		line += fmt.Sprintf(" (+%d more in my role file)", len(bullets)-1)
	}
	const max = 240
	if len(line) > max {
		line = line[:max] + "…"
	}
	return line
}

// ------------------------------------------------------- high-water marks --

// markName is where the last-synced transcript UUID lives for one Claude Code
// session. Under the hestia home, never beside the transcripts themselves
// (DESIGN.md §14.3).
func markName(claudeSessionID string) string {
	if claudeSessionID == "" {
		claudeSessionID = "unknown"
	}
	return "sync-" + filepath.Base(claudeSessionID)
}

func readMark(name string) string { return config.ReadState(name) }

func writeMark(name, uuid string) {
	if uuid == "" {
		return
	}
	_ = config.WriteState(name, uuid)
}

// SyncTimeout bounds a whole sync run so a Stop hook can never hang a session.
const SyncTimeout = 5 * time.Minute
