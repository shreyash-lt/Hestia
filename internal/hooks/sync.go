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
	Skipped        string // non-empty when nothing was done, and why
	Updates        string // the distilled teammate-facing updates
	Notified       bool   // whether a notice was posted to chat
	ContextUpdated bool   // whether the shared memory gained anything
	TeamFacts      int    // entries filed into the shared memory
	RoleFacts      int    // entries filed into this role's own context
}

// Sync is the Stop hook entry point: it reads the hook JSON from stdin, works
// out whether this Claude Code session is bound to a hestia session at all,
// and if so runs one sync.
//
// The hook budget is the whole design here: it runs after every turn of every
// Claude Code session on this machine — there are routinely a dozen, across
// unrelated projects — so the guards are ordered cheapest-first and the
// overwhelmingly common answer is "not mine, do nothing".
func Sync(ctx context.Context, in io.Reader) (SyncResult, error) { return sync(ctx, in, false) }

// SyncForce runs a sync even when the delta looks too small to bother with.
func SyncForce(ctx context.Context, in io.Reader) (SyncResult, error) { return sync(ctx, in, true) }

func sync(ctx context.Context, in io.Reader, force bool) (SyncResult, error) {
	// Guard 1 — cheapest possible: this process was started by a ember
	// turn. Syncing here would spawn another `claude -p`, which would fire
	// this hook again. Bail before touching the disk.
	if distill.InternalInvocation() {
		return SyncResult{Skipped: "invoked by hestia itself"}, nil
	}

	var input HookInput
	if err := json.NewDecoder(io.LimitReader(in, 1<<20)).Decode(&input); err != nil && err != io.EOF {
		return SyncResult{Skipped: "unreadable hook input"}, nil
	}
	claudeSession := input.SessionID
	if claudeSession == "" {
		claudeSession = config.CurrentSessionID()
	}
	if claudeSession == "" {
		return SyncResult{Skipped: "no Claude Code session id in the hook input"}, nil
	}

	// Guard 2 — the opt-in. A session only syncs if someone explicitly bound
	// it, so work in every other session on this machine is left alone.
	bindings, err := config.LoadBindings()
	if err != nil {
		return SyncResult{Skipped: "bindings unreadable"}, nil
	}
	bind, ok := bindings.Get(claudeSession)
	if !ok {
		return SyncResult{Skipped: "this Claude Code session is not bound to a hestia session"}, nil
	}

	cfg, err := config.Load()
	if err != nil || cfg.HubURL == "" {
		return SyncResult{Skipped: "no hub configured"}, nil
	}
	if cfg.EmberMode == "echo" {
		return SyncResult{Skipped: "ember_mode is echo"}, nil
	}
	client, err := hubclient.New(cfg)
	if err != nil {
		return SyncResult{Skipped: "hub not configured"}, nil
	}

	config.TouchBinding(claudeSession)
	syncer := &Syncer{
		Config:        cfg,
		Client:        client,
		Runner:        distill.NewRunner(cfg.EmberMode, cfg.ClaudeBin, cfg.EmberModel, bind.Role),
		Session:       bind.Session,
		Role:          bind.Role,
		ProjectDir:    bind.ProjectDir,
		ClaudeSession: claudeSession,
		Force:         force,
	}
	return syncer.Run(ctx, input)
}

// Syncer performs one sync with explicit dependencies, so the whole pass can
// be exercised in tests without a hub over the network or a real model call.
//
// Session and Role come from the binding, not from global config: two Claude
// Code sessions on one machine can be bound to different hestia sessions and
// different roles at the same time.
type Syncer struct {
	Config     *config.Config
	Client     *hubclient.Client
	Runner     distill.Runner
	Session    string
	Role       string
	ProjectDir string

	// ClaudeSession is which Claude Code session produced this work. Several
	// sessions can share a role, so facts record where they came from.
	ClaudeSession string

	// Force skips the "is this delta worth a model call" heuristic. The hook
	// never sets it; `hestia sync-hook --force` does, for a developer who
	// wants their work shared now rather than at the next natural sync.
	Force bool
}

// Run distils the transcript delta for one Claude Code session into that
// binding's role file on the hub, folds anything cross-cutting into the shared
// context, and announces teammate-relevant changes.
func (s *Syncer) Run(ctx context.Context, input HookInput) (SyncResult, error) {
	if s.Session == "" || s.Role == "" {
		return SyncResult{Skipped: "no session bound"}, nil
	}
	if input.TranscriptPath == "" {
		return SyncResult{Skipped: "no transcript path in hook input"}, nil
	}

	// Defence in depth behind the binding: a bound session that has wandered
	// into another repo still must not report that work as this project's.
	if s.ProjectDir != "" {
		cwd := input.CWD
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		scoped := &config.Config{ProjectDir: s.ProjectDir}
		if !scoped.InProject(cwd) {
			return SyncResult{Skipped: "session is outside the bound project (" + s.ProjectDir + ")"}, nil
		}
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
	if delta.Trivial() && !s.Force {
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

	team, role, err := s.recordFacts(ctx, updates)
	if err != nil {
		// The hub did not take the facts. Leave the mark alone so the next
		// sync retries this delta rather than silently dropping it.
		return SyncResult{}, err
	}
	// Advance once the delta has been CONSIDERED, not only when it produced
	// entries: work with nothing worth recording has still been looked at, and
	// re-distilling it on every future sync would burn a model call each time.
	writeMark(mark, delta.LastUUID)
	if team+role == 0 {
		return SyncResult{Skipped: "nothing worth recording in this delta", Updates: updates}, nil
	}

	return SyncResult{
		Updates:        updates,
		Notified:       s.postNotice(ctx, updates),
		ContextUpdated: team > 0,
		TeamFacts:      team,
		RoleFacts:      role,
	}, nil
}

// distillUpdates turns the transcript delta into teammate-facing bullets.
func (s *Syncer) distillUpdates(ctx context.Context, delta transcript.Delta) (string, error) {
	prompt, err := distill.Render(distill.TemplateSyncUpdate, distill.Vars{
		Role:       s.Role,
		MemberName: s.Config.DisplayName(),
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

// postNotice announces the change in chat as one short line. Teammates'
// embers read chat, so this is the drip feed that keeps them current
// without anyone asking a question.
func (s *Syncer) postNotice(ctx context.Context, updates string) bool {
	line := headline(updates)
	if line == "" {
		return false
	}
	_, err := s.Client.Post(ctx, s.Session, hub.PostMessage{
		From: s.Role,
		To:   "all",
		Type: chatfmt.TypeNotice,
		Body: fmt.Sprintf("%s: %s", strings.ToUpper(s.Role), line),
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
