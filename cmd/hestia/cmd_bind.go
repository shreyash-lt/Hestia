package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/shreyash-lt/Hestia/internal/chatfmt"
	"github.com/shreyash-lt/Hestia/internal/config"
	"github.com/shreyash-lt/Hestia/internal/hubclient"
)

func init() {
	register(command{
		name:    "bind",
		usage:   "bind <session-id> --role backend",
		summary: "opt THIS Claude Code session into a hestia session (run it inside the session)",
		run:     runBind,
	})
	register(command{
		name:    "unbind",
		usage:   "unbind [--all]",
		summary: "stop syncing this Claude Code session",
		run:     runUnbind,
	})
	register(command{
		name:    "bindings",
		usage:   "bindings",
		summary: "list which Claude Code sessions are bound to which role",
		run:     runBindings,
	})
}

// claudeSessionOrExplain resolves the calling Claude Code session, explaining
// the situation rather than failing cryptically when run from a plain shell.
func claudeSessionOrExplain(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if id := config.CurrentSessionID(); id != "" {
		return id, nil
	}
	return "", fail("no Claude Code session detected (%s is not set).\n"+
		"Binding says \"THIS session's work belongs to that hestia session\", so it has to be\n"+
		"run from inside the session you mean — ask Claude to run it, or use the hestia\n"+
		"MCP tool `bind`. To bind another session explicitly:\n"+
		"  hestia bind <session-id> --role backend --claude-session <claude-session-id>\n"+
		"(`hestia bindings` lists the ones already bound.)", config.SessionIDEnv)
}

func runBind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bind", flag.ContinueOnError)
	role := fs.String("role", "", "role this session works as: be | fe | qa")
	claudeSession := fs.String("claude-session", "", "bind a different Claude Code session by id")
	projectDir := fs.String("project-dir", "", "restrict syncing to this directory (default: current)")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	sessionID := first(positional)
	if sessionID == "" {
		sessionID = cfg.ActiveSession
	}
	if sessionID == "" {
		return fail("usage: hestia bind <session-id> --role backend|fe|qa")
	}
	r, err := resolveRole(cfg, *role)
	if err != nil {
		return err
	}
	if !chatfmt.ValidRole(r) {
		return fail("role must be backend, frontend or qa (got %q)", r)
	}
	cs, err := claudeSessionOrExplain(*claudeSession)
	if err != nil {
		return err
	}

	dir := *projectDir
	if dir == "" {
		dir, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	// Confirm the session exists, so a typo surfaces now rather than as
	// silence at the next Stop hook. An unreachable hub is only a warning:
	// binding is local state and should still work offline.
	if cfg.HubURL != "" {
		if c, err := hubclient.New(cfg); err == nil {
			if _, err := c.GetSession(ctx, sessionID); err != nil {
				if hubclient.IsNotFound(err) {
					return fail("session %q is not on the hub (list them: hestia session list)", sessionID)
				}
				fprintf("warning: could not confirm the session with the hub (%v)\n", err)
			}
		}
	}

	// Claude Code sessions end without telling anyone, so bindings would
	// accumulate forever. Collect them here: binding is rare and already
	// touches the file, unlike the Stop hook which must stay cheap.
	if n, err := config.Prune(config.DefaultBindingTTL); err == nil && n > 0 {
		fprintf("cleaned up %d binding(s) from sessions that ended long ago\n", n)
	}
	if _, err := cfg.EnsureUserID(); err == nil {
		_ = cfg.Save()
	}
	if err := config.Bind(config.Binding{
		ClaudeSession: cs, Session: sessionID, Role: r, ProjectDir: dir, BoundAt: time.Now().UTC(),
	}); err != nil {
		return err
	}
	// Tell the hub this person is in that session, so it shows up in their
	// own session list and on the dashboard.
	if cfg.HubURL != "" {
		if c, err := hubclient.New(cfg); err == nil {
			if err := c.TouchUser(ctx, sessionID, cfg.UserID, cfg.DisplayName(), r); err != nil {
				fprintf("warning: could not register you with the hub (%v)\n", err)
			}
		}
	}
	fmt.Printf("bound this Claude Code session to %s as %s\n", sessionID, r)
	fmt.Printf("  claude session  %s\n", cs)
	fmt.Printf("  project         %s\n", dir)
	fmt.Println("\nOnly this session's work syncs to that role file. Other Claude Code")
	fmt.Println("sessions on this machine are unaffected. Undo with: hestia unbind")
	return nil
}

func runUnbind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("unbind", flag.ContinueOnError)
	all := fs.Bool("all", false, "remove every binding on this machine")
	claudeSession := fs.String("claude-session", "", "unbind a specific Claude Code session id")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}
	if *all {
		n, err := config.UnbindAll()
		if err != nil {
			return err
		}
		fmt.Printf("removed %d binding(s)\n", n)
		return nil
	}
	cs, err := claudeSessionOrExplain(*claudeSession)
	if err != nil {
		return err
	}
	removed, err := config.Unbind(cs)
	if err != nil {
		return err
	}
	if !removed {
		fmt.Println("this Claude Code session was not bound")
		return nil
	}
	fmt.Println("unbound — this session's work no longer syncs to the team")
	return nil
}

func runBindings(ctx context.Context, args []string) error {
	if n, err := config.Prune(config.DefaultBindingTTL); err == nil && n > 0 {
		fprintf("cleaned up %d stale binding(s)\n", n)
	}
	b, err := config.LoadBindings()
	if err != nil {
		return err
	}
	list := b.List()
	if len(list) == 0 {
		fmt.Println("no Claude Code sessions are bound.")
		fmt.Println("\nRun this inside the session you want to share:")
		fmt.Println("  hestia bind <session-id> --role backend")
		return nil
	}
	me := config.CurrentSessionID()
	fmt.Printf("%-3s %-38s %-20s %-5s %s\n", "", "claude session", "hestia session", "role", "last seen")
	for _, bind := range list {
		marker := "  "
		if bind.ClaudeSession == me {
			marker = "* " // this one
		}
		last := "never"
		if !bind.LastSeen.IsZero() {
			last = humanSince(bind.LastSeen)
		}
		fmt.Printf("%-3s %-38s %-20s %-5s %s\n", marker, bind.ClaudeSession, bind.Session, bind.Role, last)
	}
	if me != "" {
		fmt.Println("\n* = this Claude Code session")
	}
	return nil
}

func humanSince(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
